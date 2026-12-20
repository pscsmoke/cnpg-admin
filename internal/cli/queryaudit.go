package cli

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
	"github.com/pscsmoke/cnpg-admin/internal/core/podlog"
)

func newQueryAuditCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "query-audit",
		Aliases: []string{"pgaudit"},
		Short:   "Audit SQL statements inside PostgreSQL with pgaudit",
		Long: `Statement auditing inside PostgreSQL, with the pgaudit extension.

"set" writes the pgaudit.* parameters into the Cluster spec. CNPG then adds
pgaudit to shared_preload_libraries and runs CREATE EXTENSION in every
database; turning it on or off restarts PostgreSQL, which the plan says.
The PostgreSQL image must include pgaudit (CNPG's standard images do).

pgaudit writes one line per audited statement to the instance log, where
CNPG tags it "pgaudit". "logs" reads them back from every instance, with
filters. Pod logs are short-lived: ship them to a log store to keep them.

Classes: read, write, function, role, ddl, misc, misc_set, all (with -x to
exclude one from all). The default is ddl,role: schema and privilege
changes.`,
	}
	cmd.AddCommand(newQueryAuditShowCommand(g), newQueryAuditSetCommand(g, false), newQueryAuditSetCommand(g, true), newQueryAuditLogsCommand(g))
	return cmd
}

type queryAuditTable struct {
	cluster string
	q       *cluster.QueryAudit
}

func (t queryAuditTable) Headers() []string { return []string{"SETTING", "VALUE"} }

func (t queryAuditTable) Rows() [][]string {
	q := t.q
	state := "off"
	if q.Enabled {
		state = "on (pgaudit loaded)"
	}
	classes := strings.Join(q.Classes, ", ")
	if classes == "" {
		classes = "none"
	}
	rows := [][]string{{"cluster", t.cluster}, {"query audit", state}}
	if q.Enabled {
		rows = append(rows, []string{"classes", classes},
			[]string{"log_parameter", onOffStr(q.LogParameter)},
			[]string{"log_relation", onOffStr(q.LogRelation)},
			[]string{"log_catalog", onOffStr(q.LogCatalog)})
		var keys []string
		for k := range q.Parameters {
			switch k {
			case cluster.PGAuditLog, cluster.PGAuditLogParameter, cluster.PGAuditLogRelation, cluster.PGAuditLogCatalog:
			default:
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			rows = append(rows, []string{k, q.Parameters[k]})
		}
	}
	rows = append(rows, []string{"log_statement", orDash(q.LogStatement)})
	return rows
}

func onOffStr(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func newQueryAuditShowCommand(g *globalOptions) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "show CLUSTER",
		Aliases: []string{"get", "status"},
		Short:   "Show a cluster's statement audit settings",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fm, err := g.format()
			if err != nil {
				return err
			}
			kc, err := singleContext(g, cmd.CommandPath())
			if err != nil {
				return err
			}
			clients, ns, err := connectNamespace(g.loader(), kc, namespace)
			if err != nil {
				return err
			}
			q, err := cluster.GetQueryAudit(cmd.Context(), clients.Client, ns, args[0])
			if err != nil {
				return err
			}
			if fm != output.Table {
				return output.Render(cmd.OutOrStdout(), fm, q)
			}
			return output.Render(cmd.OutOrStdout(), fm, queryAuditTable{ns + "/" + args[0], q})
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	return cmd
}

func newQueryAuditSetCommand(g *globalOptions, off bool) *cobra.Command {
	var (
		namespace string
		fl        changeFlags
		req       cluster.QueryAuditRequest
	)
	cmd := &cobra.Command{
		Use:   "set CLUSTER",
		Short: "Turn on statement auditing, or change what it audits",
		Long: `Set the cluster's pgaudit parameters. Turning auditing on for the first
time restarts PostgreSQL (CNPG loads pgaudit); changing classes later does
not. The API server checks the change first (dry run); when it restarts
PostgreSQL you are asked to type the cluster name.`,
		Example: `  cnpg-admin cluster query-audit set pg-main -n db
  cnpg-admin cluster query-audit set pg-main --log ddl,role,write --log-relation
  cnpg-admin cluster query-audit set pg-main --log all,-misc --dry-run`,
		Args: cobra.ExactArgs(1),
	}
	if off {
		cmd.Use = "off CLUSTER"
		cmd.Short = "Turn statement auditing off (removes every pgaudit parameter)"
		cmd.Long = `Remove every pgaudit.* parameter. CNPG drops the extension and takes it out
of shared_preload_libraries, which restarts PostgreSQL. To stop logging
without a restart, use "set --log none" instead.`
		cmd.Example = `  cnpg-admin cluster query-audit off pg-main -n db`
	}
	clusterChange(g, cmd, &namespace, &fl, "changing", func(ctx context.Context, c *kube.Clients, ns, name string, _ []string) (*change.Plan, error) {
		req.Namespace, req.Cluster, req.Off = ns, name, off
		return cluster.PlanQueryAudit(ctx, c.Client, req)
	})
	if !off {
		f := cmd.Flags()
		f.StringSliceVar(&req.Classes, "log", nil, "statement classes to audit (default ddl,role)")
		f.BoolVar(&req.LogParameter, "log-parameter", false, "also log bind parameter values")
		f.BoolVar(&req.LogRelation, "log-relation", false, "one line per table a READ or WRITE statement touches")
		f.BoolVar(&req.LogCatalog, "log-catalog", false, "also audit statements that only touch pg_catalog (noisy)")
	}
	return cmd
}

type queryAuditLogTable []podlog.AuditEntry

func (t queryAuditLogTable) Headers() []string {
	return []string{"TIME", "INSTANCE", "USER", "DATABASE", "CLASS", "COMMAND", "OBJECT", "STATEMENT"}
}

func (t queryAuditLogTable) Rows() [][]string {
	rows := make([][]string, 0, len(t))
	for _, e := range t {
		rows = append(rows, []string{e.Time, e.Pod, e.User, e.Database, e.Class, e.Command, orDash(e.ObjectName), oneLine(e.Statement, 120)})
	}
	return rows
}

func newQueryAuditLogsCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		req       podlog.AuditRequest
		wide      bool
	)
	cmd := &cobra.Command{
		Use:   "logs CLUSTER",
		Short: "Show audited statements from the instance logs, newest first",
		Long: `Read pgaudit lines from every instance's log (or one, with --instance),
newest first. --tail is how many log lines to scan per instance, not how
many statements to show. Needs "get" on pods/log in the namespace.`,
		Example: `  cnpg-admin cluster query-audit logs pg-main --since 1h
  cnpg-admin cluster query-audit logs pg-main --class ddl --user app
  cnpg-admin cluster query-audit logs pg-main --grep "drop table" -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fm, err := g.format()
			if err != nil {
				return err
			}
			kc, err := singleContext(g, cmd.CommandPath())
			if err != nil {
				return err
			}
			clients, ns, err := connectNamespace(g.loader(), kc, namespace)
			if err != nil {
				return err
			}
			req.Namespace, req.Cluster = ns, args[0]
			res, err := podlog.ReadAudit(cmd.Context(), clients.Kubernetes, clients.Client, req, time.Now())
			if err != nil {
				return err
			}
			errOut := cmd.ErrOrStderr()
			for _, e := range res.Errors {
				fmt.Fprintf(errOut, "warning: %s\n", e)
			}
			if fm != output.Table {
				return output.Render(cmd.OutOrStdout(), fm, res)
			}
			if len(res.Entries) == 0 {
				fmt.Fprintf(errOut, "No audited statements in %d log line(s). Is query audit on? Check with: cnpg-admin cluster query-audit show %s -n %s\n", res.Scanned, args[0], ns)
				return nil
			}
			if wide {
				for _, e := range res.Entries {
					fmt.Fprintln(cmd.OutOrStdout(), e.String())
				}
				return nil
			}
			return output.Render(cmd.OutOrStdout(), fm, queryAuditLogTable(res.Entries))
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVarP(&req.Instance, "instance", "i", "", "read one instance (default: every instance)")
	f.Int64Var(&req.Tail, "tail", podlog.DefaultAuditTail, "log lines to scan per instance")
	f.DurationVar(&req.Since, "since", 0, "only lines newer than this, such as 10m or 2h")
	f.StringVar(&req.Filter.User, "user", "", "database user")
	f.StringVar(&req.Filter.Database, "database", "", "database")
	f.StringVar(&req.Filter.Class, "class", "", "pgaudit class, such as DDL, ROLE, READ or WRITE")
	f.StringVar(&req.Filter.Command, "command", "", "command, such as \"DROP TABLE\"")
	f.StringVar(&req.Filter.Contains, "grep", "", "text in the statement or object name")
	f.IntVar(&req.Limit, "limit", 200, "at most this many statements; 0 for all")
	f.BoolVar(&wide, "wide", false, "one line per statement with the full text")
	return cmd
}
