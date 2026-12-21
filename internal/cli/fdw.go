package cli

import (
	"context"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/fdw"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

// fdwRow is one wrapper or server, flattened for the table.
type fdwRow struct {
	Context, Namespace, Cluster, Database, Kind, Name, Wrapper, Ensure, Status, Options, Usage, Message string
}

type fdwTable struct {
	rows  []fdwRow
	multi bool
}

func (t fdwTable) Headers() []string {
	h := []string{"NAMESPACE", "CLUSTER", "DATABASE", "KIND", "NAME", "FDW", "STATUS", "OPTIONS", "USAGE"}
	if t.multi {
		h = append([]string{"CONTEXT"}, h...)
	}
	return h
}

func (t fdwTable) Rows() [][]string {
	out := make([][]string, 0, len(t.rows))
	for _, r := range t.rows {
		st := r.Status
		if r.Ensure == "absent" {
			st = "absent/" + st
		}
		row := []string{r.Namespace, r.Cluster, r.Database, r.Kind, r.Name, orNone(r.Wrapper), st, orNone(r.Options), orNone(r.Usage)}
		if t.multi {
			row = append([]string{r.Context}, row...)
		}
		out = append(out, row)
	}
	return out
}

func optionWords(opts []fdw.Option) string {
	var parts []string
	for _, o := range opts {
		if o.Absent {
			parts = append(parts, "-"+o.Name)
		} else {
			parts = append(parts, o.Name+"="+o.Value)
		}
	}
	return strings.Join(parts, " ")
}

func usageWords(us []fdw.Usage) string {
	var parts []string
	for _, u := range us {
		if u.Type == "revoke" {
			parts = append(parts, "-"+u.Role)
		} else {
			parts = append(parts, "+"+u.Role)
		}
	}
	return strings.Join(parts, " ")
}

func flattenFDW(es []fdw.Entry, wrappers, servers bool) []fdwRow {
	var rows []fdwRow
	for _, e := range es {
		base := fdwRow{Context: e.Context, Namespace: e.Namespace, Cluster: e.Cluster, Database: e.Database}
		if wrappers {
			for _, w := range e.Wrappers {
				r := base
				r.Kind, r.Name, r.Ensure, r.Status, r.Message = "fdw", w.Name, w.Ensure, w.Status, w.Message
				r.Options, r.Usage = optionWords(w.Options), usageWords(w.Usage)
				rows = append(rows, r)
			}
		}
		if servers {
			for _, s := range e.Servers {
				r := base
				r.Kind, r.Name, r.Wrapper, r.Ensure, r.Status, r.Message = "server", s.Name, s.Wrapper, s.Ensure, s.Status, s.Message
				r.Options, r.Usage = optionWords(s.Options), usageWords(s.Usage)
				rows = append(rows, r)
			}
		}
	}
	return rows
}

func newFDWCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "fdw",
		Aliases: []string{"fdws", "foreign-data-wrapper"},
		Short:   "Manage foreign data wrappers declared on CNPG Database resources",
		Long: `Foreign data wrappers let a database query other servers (postgres_fdw for
PostgreSQL, file_fdw for files, and third-party ones such as mysql_fdw). They
are declared in the fdws list of a CNPG Database resource; the operator
creates, changes and drops them and grants USAGE.

Foreign servers built on a wrapper are managed with "cnpg-admin
foreign-server". User mappings, which hold the remote credentials, are not
part of the Database resource: create them with SQL.`,
	}
	list := listCommand(g, "List foreign data wrappers and foreign servers", "No foreign data wrappers or servers declared on Database resources.",
		func(ctx context.Context, c *kube.Clients, o listScope) ([]fdwRow, error) {
			es, err := fdw.List(ctx, c.Client, c.Context, fdw.ListOptions{Namespace: o.Namespace, Cluster: o.Cluster})
			return flattenFDW(es, true, true), err
		},
		func(items []fdwRow, multi bool) output.Tabular { return fdwTable{rows: items, multi: multi} })
	cmd.AddCommand(list, newFDWSetCommand(g), newFDWRemoveCommand(g, false))
	return cmd
}

// changeOpts registers the option and usage flags shared by wrappers and servers.
func changeOpts(cmd *cobra.Command, ch *fdw.Change) {
	f := cmd.Flags()
	f.StringToStringVar(&ch.SetOptions, "option", nil, "set OPTIONS entry NAME=VALUE; repeat for more")
	f.StringSliceVar(&ch.UnsetOptions, "remove-option", nil, "remove OPTIONS entry; repeat or comma-separate")
	f.StringSliceVar(&ch.Grant, "grant", nil, "grant USAGE to role(s), or public; repeat or comma-separate")
	f.StringSliceVar(&ch.Revoke, "revoke", nil, "revoke USAGE from role(s), or public; repeat or comma-separate")
}

func newFDWSetCommand(g *globalOptions) *cobra.Command {
	var (
		req                       fdw.WrapperRequest
		handler, validator, owner string
		namespace                 string
		fl                        changeFlags
	)
	cmd := &cobra.Command{
		Use:     "set NAME --cluster CLUSTER --database DB",
		Aliases: []string{"add", "create", "edit"},
		Short:   "Add a foreign data wrapper to a database, or change one",
		Long: `Add a foreign data wrapper to a database declared by a CNPG Database
resource, or change its handler, validator, owner, options or USAGE grants.
Only what you pass changes.

A new wrapper also declares the extension of the same name, which provides
it (postgres_fdw and file_fdw ship with PostgreSQL; others must be in the
cluster's image). --no-extension leaves the extensions alone.`,
		Example: `  cnpg-admin fdw set postgres_fdw -c pg-main -d shop --grant app
  cnpg-admin fdw set postgres_fdw -c pg-main -d shop --revoke public
  cnpg-admin fdw set mysql_fdw -c pg-main -d shop --dry-run -o yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Name = args[0]
			if cmd.Flags().Changed("handler") {
				req.Handler = &handler
			}
			if cmd.Flags().Changed("validator") {
				req.Validator = &validator
			}
			if cmd.Flags().Changed("owner") {
				req.Owner = &owner
			}
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return fdw.PlanWrapper(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVarP(&req.Cluster, "cluster", "c", "", "CNPG cluster (required)")
	f.StringVarP(&req.Database, "database", "d", "", "database, declared by a Database resource (required)")
	f.StringVar(&handler, "handler", "", "handler function (default: the extension's); empty to unset")
	f.StringVar(&validator, "validator", "", "validator function (default: the extension's); empty to unset")
	f.StringVar(&owner, "owner", "", "owner role; must be a superuser")
	f.BoolVar(&req.NoExtension, "no-extension", false, "do not declare the extension of the same name")
	changeOpts(cmd, &req.Change)
	fl.register(cmd, "changing")
	_ = cmd.MarkFlagRequired("cluster")
	_ = cmd.MarkFlagRequired("database")
	return cmd
}

func newFDWRemoveCommand(g *globalOptions, server bool) *cobra.Command {
	var (
		req       fdw.RemoveRequest
		namespace string
		fl        changeFlags
	)
	kind := "foreign data wrapper"
	if server {
		kind = "foreign server"
	}
	cmd := &cobra.Command{
		Use:     "remove NAME --cluster CLUSTER --database DB",
		Aliases: []string{"drop", "rm"},
		Short:   "Drop a " + kind + " (sets it absent on the Database)",
		Long: "Drop a " + kind + ` by setting it to ensure: absent on its Database resource;
the operator drops it. You are asked to type its name; --yes skips the
question.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Name = args[0]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				if server {
					return fdw.PlanRemoveServer(ctx, c.Client, r)
				}
				return fdw.PlanRemoveWrapper(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVarP(&req.Cluster, "cluster", "c", "", "CNPG cluster (required)")
	f.StringVarP(&req.Database, "database", "d", "", "database, declared by a Database resource (required)")
	fl.register(cmd, "dropping")
	_ = cmd.MarkFlagRequired("cluster")
	_ = cmd.MarkFlagRequired("database")
	return cmd
}

func newForeignServerCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "foreign-server",
		Aliases: []string{"foreign-servers", "fserver"},
		Short:   "Manage foreign servers declared on CNPG Database resources",
		Long: `A foreign server is a remote data source reached through a foreign data
wrapper, such as another PostgreSQL database through postgres_fdw. It is
declared in the servers list of a CNPG Database resource.

Credentials do not belong here: options such as password are refused, as
they would sit in the resource in plain text. Put them in a user mapping
(CREATE USER MAPPING ... SERVER ... OPTIONS (user ..., password ...)), which
CNPG does not manage.`,
	}
	list := listCommand(g, "List foreign servers", "No foreign servers declared on Database resources.",
		func(ctx context.Context, c *kube.Clients, o listScope) ([]fdwRow, error) {
			es, err := fdw.List(ctx, c.Client, c.Context, fdw.ListOptions{Namespace: o.Namespace, Cluster: o.Cluster})
			return flattenFDW(es, false, true), err
		},
		func(items []fdwRow, multi bool) output.Tabular { return fdwTable{rows: items, multi: multi} })
	cmd.AddCommand(list, newForeignServerSetCommand(g), newFDWRemoveCommand(g, true))
	return cmd
}

func newForeignServerSetCommand(g *globalOptions) *cobra.Command {
	var (
		req       fdw.ServerRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:     "set NAME --cluster CLUSTER --database DB [--fdw WRAPPER]",
		Aliases: []string{"add", "create", "edit"},
		Short:   "Add a foreign server to a database, or change one",
		Long: `Add a foreign server to a database declared by a CNPG Database resource,
or change its options or USAGE grants. --fdw is required for a new server.`,
		Example: `  cnpg-admin foreign-server set legacy -c pg-main -d shop --fdw postgres_fdw --option host=legacy-db.example.com --option dbname=shop --grant app
  cnpg-admin foreign-server set legacy -c pg-main -d shop --option port=5433 --remove-option fetch_size`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Name = args[0]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return fdw.PlanServer(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVarP(&req.Cluster, "cluster", "c", "", "CNPG cluster (required)")
	f.StringVarP(&req.Database, "database", "d", "", "database, declared by a Database resource (required)")
	f.StringVar(&req.Wrapper, "fdw", "", "foreign data wrapper the server uses (required for a new server)")
	changeOpts(cmd, &req.Change)
	fl.register(cmd, "changing")
	_ = cmd.MarkFlagRequired("cluster")
	_ = cmd.MarkFlagRequired("database")
	return cmd
}
