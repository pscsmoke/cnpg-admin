package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/console"
	"github.com/pscsmoke/cnpg-admin/internal/core/inspect"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

// ErrDrift is returned by "database drift" when it finds drift; main exits 3.
var ErrDrift = errors.New("drift found")

func managedWords(by, resource string) string {
	switch by {
	case inspect.ManagedDatabase:
		return "Database " + resource
	case inspect.ManagedRole:
		return "DatabaseRole " + resource
	case inspect.ManagedClusterSpec:
		return "Cluster spec"
	case inspect.ManagedNone:
		return "UNMANAGED"
	}
	return by
}

type liveDatabaseTable struct{ items []inspect.Database }

func (t liveDatabaseTable) Headers() []string {
	return []string{"DATABASE", "OWNER", "SIZE", "CONNECTIONS", "ACTIVE", "XID AGE", "MANAGED BY", "DRIFT"}
}

func (t liveDatabaseTable) Rows() [][]string {
	var rows [][]string
	for _, d := range t.items {
		size := "-"
		if d.SizeBytes != nil {
			size = output.HumanBytes(*d.SizeBytes)
		}
		drift := "-"
		if d.Drift > 0 {
			drift = strconv.Itoa(d.Drift)
		}
		if !d.Exists {
			rows = append(rows, []string{d.Name, d.Owner, "MISSING", "-", "-", "-", managedWords(d.ManagedBy, d.Resource), drift})
			continue
		}
		rows = append(rows, []string{d.Name, d.Owner, size, strconv.Itoa(d.Connections.Total), strconv.Itoa(d.Connections.Active), strconv.FormatInt(d.XIDAge, 10), managedWords(d.ManagedBy, d.Resource), drift})
	}
	return rows
}

type driftTable struct{ items []inspect.Drift }

func (t driftTable) Headers() []string {
	return []string{"KIND", "NAME", "PROBLEM", "FIELD", "DECLARED", "ACTUAL", "RESOURCE"}
}

func (t driftTable) Rows() [][]string {
	var rows [][]string
	for _, d := range t.items {
		name := d.Name
		if d.Database != "" {
			name = d.Database + "." + d.Name
		}
		rows = append(rows, []string{d.Kind, name, d.Problem, orNone(d.Field), orNone(d.Declared), orNone(d.Actual), d.Resource})
	}
	return rows
}

type inspectFlags struct {
	namespace, cluster, instance string
	skipObjects                  bool
}

func (f *inspectFlags) register(cmd *cobra.Command) {
	fl := cmd.Flags()
	fl.StringVarP(&f.namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	fl.StringVarP(&f.cluster, "cluster", "c", "", "CNPG cluster to read (required)")
	fl.StringVar(&f.instance, "instance", "", "instance pod to read databases and roles from (default: the primary)")
	fl.BoolVar(&f.skipObjects, "skip-objects", false, "do not read extensions and schemas inside databases (one exec per database with a Database resource that declares some)")
	_ = cmd.MarkFlagRequired("cluster")
}

func (f *inspectFlags) run(cmd *cobra.Command, g *globalOptions, each func(*kube.Clients, inspect.Runner, inspect.Options) error) error {
	kc, err := singleContext(g, cmd.CommandPath())
	if err != nil {
		return err
	}
	clients, ns, err := connectNamespace(g.loader(), kc, f.namespace)
	if err != nil {
		return err
	}
	run := inspect.NewExec(clients.REST, clients.Kubernetes)
	return each(clients, run, inspect.Options{Namespace: ns, Cluster: f.cluster, Instance: f.instance, SkipObjects: f.skipObjects})
}

const inspectHow = `It reads PostgreSQL directly but never changes it: a fixed set of SELECT
queries runs with psql inside an instance pod (as "kubectl cnpg psql" does),
in a session opened read-only with a statement timeout. It needs "create" on
pods/exec in the cluster's namespace; Kubernetes RBAC decides who may.`

func newDatabaseInspectCommand(g *globalOptions) *cobra.Command {
	var fl inspectFlags
	var unmanaged bool
	cmd := &cobra.Command{
		Use:     "inspect --cluster CLUSTER",
		Aliases: []string{"live"},
		Short:   "List every database in PostgreSQL with size, connections and drift",
		Long: `List every database that exists in a cluster's PostgreSQL, including ones no
Database resource declares, with its size, connections (counted on every
instance) and transaction ID age, and where it differs from what the
Database, DatabaseRole and Cluster resources declare.

` + inspectHow,
		Example: `  cnpg-admin database inspect --cluster pg-main -n db
  cnpg-admin database inspect -c pg-main --unmanaged
  cnpg-admin database inspect -c pg-main -o json | jq '.databases[] | select(.managedBy == "")'`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			return fl.run(cmd, g, func(c *kube.Clients, run inspect.Runner, o inspect.Options) error {
				rep, err := inspect.Inventory(cmd.Context(), c.Client, run, o)
				if err != nil {
					return err
				}
				rep.Context = c.Context
				out := cmd.OutOrStdout()
				if unmanaged {
					rep.Databases = rep.Unmanaged()
				}
				if f != output.Table {
					return output.Render(out, f, rep)
				}
				role := "primary"
				if !rep.Primary {
					role = "replica"
				}
				fmt.Fprintf(out, "Cluster %s/%s, PostgreSQL %s, read from %s (%s), context %s\n\n", rep.Namespace, rep.Cluster, rep.Version, rep.Instance, role, c.Context)
				if len(rep.Databases) == 0 {
					fmt.Fprintln(out, "No databases to show.")
				} else if err := output.Render(out, f, liveDatabaseTable{rep.Databases}); err != nil {
					return err
				}
				var conns []string
				for _, in := range rep.Instances {
					s := fmt.Sprintf("%s %d", in.Pod, in.Connections)
					if in.Error != "" {
						s = in.Pod + " unreadable"
					}
					conns = append(conns, s)
				}
				fmt.Fprintf(out, "\nConnections by instance: %s (max_connections %d)\n", strings.Join(conns, ", "), rep.MaxConnections)
				if n := len(rep.Unmanaged()); n > 0 && !unmanaged {
					fmt.Fprintf(out, "%d database(s) have no Database resource (UNMANAGED).\n", n)
				}
				if len(rep.Drift) > 0 {
					fmt.Fprintf(out, "\nDrift (%d):\n", len(rep.Drift))
					if err := output.Render(out, f, driftTable{rep.Drift}); err != nil {
						return err
					}
				} else {
					fmt.Fprintln(out, "No drift: PostgreSQL matches the resources.")
				}
				for _, w := range rep.Warnings {
					fmt.Fprintln(cmd.ErrOrStderr(), "warning:", w)
				}
				return nil
			})
		},
	}
	fl.register(cmd)
	cmd.Flags().BoolVar(&unmanaged, "unmanaged", false, "only databases no resource, bootstrap or PostgreSQL itself declares")
	return cmd
}

func newDatabaseDriftCommand(g *globalOptions) *cobra.Command {
	var fl inspectFlags
	var roles bool
	cmd := &cobra.Command{
		Use:   "drift --cluster CLUSTER",
		Short: "Compare Database and role resources with PostgreSQL; exit 3 on drift",
		Long: `Compare what the Database, DatabaseRole and Cluster (spec.managed.roles)
resources declare with what PostgreSQL has: databases, their owner, limits
and locale, their extensions and schemas, and roles with their attributes and
memberships. Exits with status 3 when anything differs, for CI and cron.

` + inspectHow,
		Example: `  cnpg-admin database drift --cluster pg-main -n db
  cnpg-admin database drift -c pg-main -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			return fl.run(cmd, g, func(c *kube.Clients, run inspect.Runner, o inspect.Options) error {
				rep, err := inspect.Inventory(cmd.Context(), c.Client, run, o)
				if err != nil {
					return err
				}
				drift := rep.Drift
				if !roles {
					drift = drift[:0:0]
					for _, d := range rep.Drift {
						if d.Kind != "role" {
							drift = append(drift, d)
						}
					}
				}
				out := cmd.OutOrStdout()
				switch {
				case f != output.Table:
					if err := output.Render(out, f, map[string]any{"context": c.Context, "namespace": rep.Namespace, "cluster": rep.Cluster, "drift": drift, "warnings": rep.Warnings}); err != nil {
						return err
					}
				case len(drift) == 0:
					fmt.Fprintf(out, "No drift on %s/%s: PostgreSQL matches the resources.\n", rep.Namespace, rep.Cluster)
				default:
					if err := output.Render(out, f, driftTable{drift}); err != nil {
						return err
					}
				}
				for _, w := range rep.Warnings {
					fmt.Fprintln(cmd.ErrOrStderr(), "warning:", w)
				}
				if len(drift) > 0 {
					return fmt.Errorf("%w: %d difference(s) on %s/%s", ErrDrift, len(drift), rep.Namespace, rep.Cluster)
				}
				return nil
			})
		},
	}
	fl.register(cmd)
	cmd.Flags().BoolVar(&roles, "roles", true, "also compare roles (--roles=false for databases only)")
	return cmd
}

func newDatabaseShowCommand(g *globalOptions) *cobra.Command {
	var fl inspectFlags
	cmd := &cobra.Command{
		Use:     "show NAME --cluster CLUSTER",
		Aliases: []string{"describe"},
		Short:   "Show one database: size, connections, extensions, largest tables, drift",
		Long: `Show one database as PostgreSQL has it: size, owner, locale, limits,
transaction ID age, who is connected on each instance, its extensions and
schemas, its ten largest tables, cache hit ratio, and any drift from its
Database resource. Works for databases without a resource too.

` + inspectHow,
		Example: `  cnpg-admin database show orders --cluster pg-main -n db`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			return fl.run(cmd, g, func(c *kube.Clients, run inspect.Runner, o inspect.Options) error {
				d, err := inspect.DatabaseDetail(cmd.Context(), c.Client, run, o, args[0])
				if err != nil {
					return err
				}
				d.Context = c.Context
				if f != output.Table {
					return output.Render(cmd.OutOrStdout(), f, d)
				}
				writeDetail(cmd.OutOrStdout(), d)
				for _, w := range d.Warnings {
					fmt.Fprintln(cmd.ErrOrStderr(), "warning:", w)
				}
				return nil
			})
		},
	}
	fl.register(cmd)
	return cmd
}

func writeDetail(w io.Writer, d *inspect.Detail) {
	db := d.Database
	line := func(label, value string) { fmt.Fprintf(w, "%-15s %s\n", label+":", value) }
	line("Database", fmt.Sprintf("%s on %s/%s (read from %s)", db.Name, d.Namespace, d.Cluster, d.Instance))
	line("Managed by", managedWords(db.ManagedBy, db.Resource))
	if db.ResourceStatus != "" {
		line("Resource", db.ResourceStatus)
	}
	if !db.Exists {
		line("State", "MISSING: declared but not in PostgreSQL")
	} else {
		line("Owner", db.Owner)
		if db.SizeBytes != nil {
			line("Size", output.HumanBytes(*db.SizeBytes))
		}
		line("Encoding", db.Encoding)
		loc := db.Collate
		if db.Ctype != db.Collate {
			loc += " / ctype " + db.Ctype
		}
		if db.LocaleProvider != "" && db.LocaleProvider != "libc" {
			loc = db.LocaleProvider + " " + db.Locale
		}
		line("Locale", loc)
		line("Tablespace", db.Tablespace)
		limit := "none"
		if db.ConnectionLimit >= 0 {
			limit = strconv.Itoa(db.ConnectionLimit)
		}
		line("Conn. limit", limit)
		line("Connections", fmt.Sprintf("%d (%d active, %d idle, %d idle in transaction, %d waiting on a lock)", db.Connections.Total, db.Connections.Active, db.Connections.Idle, db.Connections.IdleInTransaction, db.Connections.WaitingOnLock))
		if db.Connections.OldestXactSeconds > 0 {
			line("Oldest xact", output.HumanDuration(time.Duration(db.Connections.OldestXactSeconds*float64(time.Second))))
		}
		line("XID age", strconv.FormatInt(db.XIDAge, 10))
		if d.Stats != nil {
			if r := d.Stats.CacheHitRatio(); r >= 0 {
				line("Cache hits", fmt.Sprintf("%.1f%%", r*100))
			}
			line("Transactions", fmt.Sprintf("%d committed, %d rolled back, %d deadlocks", d.Stats.Commits, d.Stats.Rollbacks, d.Stats.Deadlocks))
		}
		var ext []string
		for _, e := range d.Extensions {
			ext = append(ext, e.Name+" "+e.Version)
		}
		line("Extensions", orNone(strings.Join(ext, ", ")))
		var sch []string
		for _, s := range d.Schemas {
			sch = append(sch, s.Name+" ("+s.Owner+")")
		}
		line("Schemas", orNone(strings.Join(sch, ", ")))
	}
	if len(d.Sessions) > 0 {
		fmt.Fprintln(w, "\nConnections:")
		_ = output.Render(w, output.Table, sessionsTable{d.Sessions})
	}
	if len(d.Tables) > 0 {
		fmt.Fprintln(w, "\nLargest tables:")
		_ = output.Render(w, output.Table, tablesTable{d.Tables})
	}
	if len(d.Drift) > 0 {
		fmt.Fprintln(w, "\nDrift:")
		_ = output.Render(w, output.Table, driftTable{d.Drift})
	}
}

type sessionsTable struct{ items []inspect.Sessions }

func (t sessionsTable) Headers() []string {
	return []string{"INSTANCE", "USER", "APPLICATION", "STATE", "COUNT", "OLDEST XACT"}
}

func (t sessionsTable) Rows() [][]string {
	var rows [][]string
	for _, s := range t.items {
		x := "-"
		if s.OldestXactSeconds > 0 {
			x = output.HumanDuration(time.Duration(s.OldestXactSeconds * float64(time.Second)))
		}
		rows = append(rows, []string{s.Instance, orNone(s.User), orNone(s.Application), orNone(s.State), strconv.Itoa(s.Count), x})
	}
	return rows
}

type tablesTable struct{ items []inspect.Table }

func (t tablesTable) Headers() []string { return []string{"TABLE", "TOTAL", "DATA", "ROWS (EST.)"} }

func (t tablesTable) Rows() [][]string {
	var rows [][]string
	for _, x := range t.items {
		rows = append(rows, []string{x.Schema + "." + x.Name, output.HumanBytes(x.TotalBytes), output.HumanBytes(x.TableBytes), strconv.FormatInt(x.EstimatedRows, 10)})
	}
	return rows
}

func newDatabaseQueryCommand(g *globalOptions) *cobra.Command {
	var (
		req       console.Request
		namespace string
		file      string
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "query [SQL] --cluster CLUSTER --db DATABASE",
		Short: "Run one read-only SQL statement (the query console)",
		Long: `Run one SQL statement against a database and print the rows. The console
only reads:

  - it logs in as ` + console.DefaultRole + `, a role that is not a superuser
    and only has pg_read_all_data and pg_read_all_stats;
  - the session is read-only and the statement runs in BEGIN READ ONLY,
    then the transaction is rolled back;
  - exactly one statement is accepted;
  - it runs on a replica when the cluster has one.

Set the role up once per cluster with "cnpg-admin database console-setup".
The connection goes through the API server's pods/portforward and the
password comes from the role's Secret, so it needs "create" on
pods/portforward and "get" on that Secret. Every statement is written to the
audit log, with the SQL.`,
		Example: `  cnpg-admin database query -c pg-main --db orders "SELECT status, count(*) FROM orders GROUP BY 1"
  cnpg-admin database query -c pg-main --db orders -f report.sql -o json
  echo "SELECT now()" | cnpg-admin database query -c pg-main --db app -f -`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			switch {
			case len(args) == 1 && file != "":
				return errors.New("pass the SQL as an argument or with --file, not both")
			case len(args) == 1:
				req.SQL = args[0]
			case file == "-":
				b, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 1<<20))
				if err != nil {
					return err
				}
				req.SQL = string(b)
			case file != "":
				b, err := os.ReadFile(file)
				if err != nil {
					return err
				}
				req.SQL = string(b)
			default:
				return errors.New("no SQL: pass it as an argument or with --file")
			}
			req.Timeout = timeout
			kc, err := singleContext(g, cmd.CommandPath())
			if err != nil {
				return err
			}
			clients, ns, err := connectNamespace(g.loader(), kc, namespace)
			if err != nil {
				return err
			}
			req.Namespace = ns
			rec, err := g.recorder(audit.CLI, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			tun := &console.PortForward{Config: clients.REST, Clientset: clients.Kubernetes}
			res, err := console.Run(cmd.Context(), clients.Client, tun, rec, clients, audit.Actor{}, req)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f != output.Table {
				return output.Render(out, f, res)
			}
			if len(res.Columns) > 0 {
				if err := output.Render(out, f, resultTable{res}); err != nil {
					return err
				}
			}
			more := ""
			if res.Truncated {
				more = fmt.Sprintf(" (stopped at %d; raise --max-rows)", len(res.Rows))
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "%s, %d row(s)%s, %d ms on %s as %s\n", res.Command, len(res.Rows), more, res.DurationMS, res.Instance, res.Role)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	fl.StringVarP(&req.Cluster, "cluster", "c", "", "CNPG cluster (required)")
	fl.StringVarP(&req.Database, "db", "d", "", "database to query (required)")
	fl.StringVarP(&file, "file", "f", "", "read the statement from a file, or - for stdin")
	fl.StringVar(&req.Instance, "instance", "", "instance pod to run on (default: a replica, else the primary)")
	fl.IntVar(&req.MaxRows, "max-rows", console.DefaultMaxRows, fmt.Sprintf("stop after this many rows (at most %d)", console.MaxRows))
	fl.DurationVar(&timeout, "timeout", console.DefaultTimeout, "statement timeout (at most "+console.MaxTimeout.String()+")")
	_ = cmd.MarkFlagRequired("cluster")
	_ = cmd.MarkFlagRequired("db")
	return cmd
}

type resultTable struct{ r *console.Result }

func (t resultTable) Headers() []string {
	h := make([]string, len(t.r.Columns))
	for i, c := range t.r.Columns {
		h[i] = c.Name
	}
	return h
}

func (t resultTable) Rows() [][]string {
	rows := make([][]string, len(t.r.Rows))
	for i, r := range t.r.Rows {
		row := make([]string, len(r))
		for j, v := range r {
			if v == nil {
				row[j] = "NULL"
			} else {
				// One line per row in a table.
				row[j] = strings.NewReplacer("\n", `\n`, "\t", `\t`, "\r", `\r`).Replace(*v)
			}
		}
		rows[i] = row
	}
	return rows
}

func newDatabaseConsoleSetupCommand(g *globalOptions) *cobra.Command {
	var (
		namespace, cluster string
		fl                 changeFlags
	)
	cmd := &cobra.Command{
		Use:   "console-setup --cluster CLUSTER",
		Short: "Declare the read-only role the query console logs in as",
		Long: `Declare ` + console.DefaultRole + ` on a cluster, the role "database query" and the
web Console log in as: a login role in the Cluster's spec.managed.roles that
is a member of pg_read_all_data and pg_read_all_stats and nothing else, with
a generated password in Secret CLUSTER-cnpg-admin-readonly. The operator
creates the role. This is a change to the Cluster and is checked by the API
server first.

CNPG 1.31 and later let only granted roles connect to the databases they
create. There, setup also grants the role CONNECT in every Database resource,
and declares one for the application database if it has none (the database
itself does not change). Databases created with cnpg-admin afterwards include
the grant; for others, run this again. The postgres database cannot be
granted this way, so the console cannot query it there.`,
		Example: `  cnpg-admin database console-setup --cluster pg-main -n db`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				return console.SetupPlan(ctx, c.Client, ns, cluster)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVarP(&cluster, "cluster", "c", "", "CNPG cluster (required)")
	fl.register(cmd, "setting up")
	_ = cmd.MarkFlagRequired("cluster")
	return cmd
}
