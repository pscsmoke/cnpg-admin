package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/database"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

type databaseTable struct {
	items []database.Summary
	now   time.Time
	multi bool
}

func (t databaseTable) Headers() []string {
	h := []string{"NAMESPACE", "CLUSTER", "DATABASE", "OWNER", "STATUS", "EXTENSIONS", "ON DELETE", "RESOURCE", "AGE"}
	if t.multi {
		h = append([]string{"CONTEXT"}, h...)
	}
	return h
}

func (t databaseTable) Rows() [][]string {
	rows := make([][]string, 0, len(t.items))
	for _, s := range t.items {
		st := s.Status
		if s.Ensure == "absent" {
			st = "absent/" + st
		}
		r := []string{s.Namespace, s.Cluster, s.Name, s.Owner, st, orNone(strings.Join(s.Extensions, ",")), s.Reclaim, s.Resource, output.HumanDuration(t.now.Sub(s.Created))}
		if t.multi {
			r = append([]string{s.Context}, r...)
		}
		rows = append(rows, r)
	}
	return rows
}

func orNone(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func newDatabaseCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "database",
		Aliases: []string{"databases", "db"},
		Short:   "Manage PostgreSQL databases through CNPG Database resources, and inspect them",
		Long: `Manage PostgreSQL databases declaratively, through CloudNativePG Database
resources. cnpg-admin writes the resources; the operator creates, changes and
drops the databases. cnpg-admin never writes to PostgreSQL itself.

inspect, show, drift and query read PostgreSQL directly, read-only: they list
databases no resource declares, show sizes and connections, compare the
resources with what PostgreSQL has, and run read-only SQL.`,
	}
	cmd.AddCommand(newDatabaseListCommand(g), newDatabaseCreateCommand(g), newDatabaseDropCommand(g),
		newDatabaseInspectCommand(g), newDatabaseShowCommand(g), newDatabaseDriftCommand(g),
		newDatabaseQueryCommand(g), newDatabaseConsoleSetupCommand(g))
	return cmd
}

func newDatabaseListCommand(g *globalOptions) *cobra.Command {
	var namespace, cluster string
	var all bool
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List databases declared as Database resources",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			if cluster != "" && all {
				return fmt.Errorf("--cluster needs a namespace; drop -A")
			}
			items, multi, partial := listAcross(cmd, g, func(ctx context.Context, c *kube.Clients) ([]database.Summary, error) {
				ns, err := scopeNamespace(g, c.Context, namespace, all)
				if err != nil {
					return nil, err
				}
				out, err := database.List(ctx, c.Client, database.ListOptions{Namespace: ns, Cluster: cluster})
				for i := range out {
					out[i].Context = c.Context
				}
				return out, err
			})
			if items == nil && partial != nil && !multi {
				return partial
			}
			if f == output.Table && len(items) == 0 {
				fmt.Fprintln(cmd.ErrOrStderr(), "No Database resources found.")
			} else {
				var v any = databaseTable{items: items, now: time.Now(), multi: multi}
				if f != output.Table {
					v = nonNil(items)
				}
				if err := output.Render(cmd.OutOrStdout(), f, v); err != nil {
					return err
				}
			}
			return partial
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace (default: the context's namespace)")
	cmd.Flags().BoolVarP(&all, "all-namespaces", "A", false, "list in every namespace")
	cmd.Flags().StringVarP(&cluster, "cluster", "c", "", "only this cluster's databases")
	return cmd
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func newDatabaseCreateCommand(g *globalOptions) *cobra.Command {
	var (
		req       database.CreateRequest
		connLimit int
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "create NAME --cluster CLUSTER --owner ROLE",
		Short: "Create a database by declaring a Database resource",
		Long: `Create a PostgreSQL database by declaring a CNPG Database resource. The
operator creates the database, owned by --owner, plus any extensions and
schemas you list. The API server checks the resource (dry run) first.

By default deleting the resource later leaves the database in place
(--reclaim retain); "cnpg-admin database drop" sets it to delete when you
really mean to drop.`,
		Example: `  cnpg-admin database create orders --cluster pg-main --owner orders_app -n db
  cnpg-admin database create analytics -c pg-main --owner analyst --extension pg_stat_statements,postgis --schema staging
  cnpg-admin database create orders -c pg-main --owner orders_app --dry-run -o yaml > orders-db.yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Name = args[0]
			if cmd.Flags().Changed("connection-limit") {
				req.ConnectionLimit = &connLimit
			}
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return database.PlanCreate(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVarP(&req.Cluster, "cluster", "c", "", "CNPG cluster to create the database on (required)")
	f.StringVar(&req.Owner, "owner", "", "role that owns the database (required)")
	f.StringVar(&req.ResourceName, "resource-name", "", "name of the Database resource (default: CLUSTER-NAME)")
	f.StringVar(&req.Template, "template", "", "template database (default: template1)")
	f.StringVar(&req.Encoding, "encoding", "", "character encoding, such as UTF8")
	f.StringVar(&req.Locale, "locale", "", "locale for collation and character classes")
	f.StringVar(&req.LocaleProvider, "locale-provider", "", "locale provider: libc, icu or builtin")
	f.StringVar(&req.Tablespace, "tablespace", "", "default tablespace")
	f.IntVar(&connLimit, "connection-limit", -1, "maximum concurrent connections (-1 means no limit)")
	f.StringSliceVar(&req.Extensions, "extension", nil, "extension(s) to create; repeat or comma-separate")
	f.StringSliceVar(&req.Schemas, "schema", nil, "schema(s) to create, owned by --owner; repeat or comma-separate")
	f.StringVar(&req.Reclaim, "reclaim", "retain", "what deleting the resource does: retain (keep the database) or delete (drop it)")
	fl.register(cmd, "creating")
	_ = cmd.MarkFlagRequired("cluster")
	_ = cmd.MarkFlagRequired("owner")
	return cmd
}

func newDatabaseDropCommand(g *globalOptions) *cobra.Command {
	var (
		req       database.DropRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "drop NAME --cluster CLUSTER",
		Short: "Drop a database, or stop managing it with --keep-data",
		Long: `Drop a PostgreSQL database declared by a CNPG Database resource. NAME is
the database name in PostgreSQL (the resource name works too).

The resource's databaseReclaimPolicy is set to delete and the resource is
deleted, so the operator runs DROP DATABASE. With --keep-data only the
resource goes and the database stays, unmanaged.

The change is checked by the API server first, and you are asked to type
the database name; --yes skips the question. Use --dry-run to see it only.`,
		Example: `  cnpg-admin database drop orders_old --cluster pg-main -n db --dry-run
  cnpg-admin database drop orders_old --cluster pg-main -n db
  cnpg-admin database drop legacy --cluster pg-main --keep-data`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Name = args[0]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return database.PlanDrop(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVarP(&req.Cluster, "cluster", "c", "", "CNPG cluster the database is on (required)")
	f.BoolVar(&req.KeepData, "keep-data", false, "delete the resource only; leave the database in PostgreSQL")
	fl.register(cmd, "dropping")
	_ = cmd.MarkFlagRequired("cluster")
	return cmd
}
