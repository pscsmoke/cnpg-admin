package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/otel"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
	"github.com/pscsmoke/cnpg-admin/internal/core/pooler"
)

type poolerTable struct {
	items []pooler.Pooler
	multi bool
}

func (t poolerTable) Headers() []string {
	h := []string{"NAMESPACE", "NAME", "CLUSTER", "TYPE", "MODE", "READY", "STATE", "AGE"}
	if t.multi {
		h = append([]string{"CONTEXT"}, h...)
	}
	return h
}

func (t poolerTable) Rows() [][]string {
	rows := make([][]string, 0, len(t.items))
	for _, p := range t.items {
		r := []string{p.Namespace, p.Name, p.Cluster, p.Type, p.PoolMode, fmt.Sprintf("%d/%d", p.Ready, p.Instances), p.State(), output.HumanDuration(p.Age)}
		if t.multi {
			r = append([]string{p.Context}, r...)
		}
		rows = append(rows, r)
	}
	return rows
}

func newPoolerCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "pooler",
		Aliases: []string{"poolers", "pgbouncer"},
		Short:   "Manage PgBouncer connection poolers (list, create, edit, pause, resume, delete)",
		Long: `A Pooler is a PgBouncer Deployment the CNPG operator runs in front of a
cluster's rw, ro or r service. Clients connect to the Service named after the
pooler. The operator wires up authentication with the cluster on its own.

Every change is checked by the API server first (dry run); pause, scaling
down and delete ask you to type the pooler's name (--yes skips the question).`,
	}
	cmd.AddCommand(newPoolerListCommand(g), newPoolerCreateCommand(g), newPoolerEditCommand(g),
		newPoolerPauseCommand(g, true), newPoolerPauseCommand(g, false), newPoolerDeleteCommand(g), newOTelCommand(g, otel.KindPooler))
	return cmd
}

func newPoolerListCommand(g *globalOptions) *cobra.Command {
	var namespace, clusterName string
	var all bool
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List poolers with their type, pool mode and state",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			now := time.Now()
			items, multi, err := listAcross(cmd, g, func(ctx context.Context, c *kube.Clients) ([]pooler.Pooler, error) {
				ns, err := scopeNamespace(g, c.Context, namespace, all)
				if err != nil {
					return nil, err
				}
				return pooler.List(ctx, c.Client, c.Context, pooler.ListOptions{Namespace: ns, Cluster: clusterName}, now)
			})
			if items == nil && err != nil {
				return err
			}
			if f != output.Table {
				if items == nil {
					items = []pooler.Pooler{}
				}
				if rerr := output.Render(cmd.OutOrStdout(), f, items); rerr != nil {
					return rerr
				}
				return err
			}
			if len(items) == 0 {
				cmd.PrintErrln("No poolers found.")
				return err
			}
			if rerr := output.Render(cmd.OutOrStdout(), f, poolerTable{items: items, multi: multi}); rerr != nil {
				return rerr
			}
			return err
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace to list (default: the context's namespace)")
	cmd.Flags().BoolVarP(&all, "all-namespaces", "A", false, "list poolers in every namespace")
	cmd.Flags().StringVar(&clusterName, "cluster", "", "only poolers of this cluster")
	return cmd
}

func newPoolerCreateCommand(g *globalOptions) *cobra.Command {
	var (
		req       pooler.CreateRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "create CLUSTER",
		Short: "Create a PgBouncer pooler for a cluster",
		Long: `Create a Pooler. It is named CLUSTER-pooler-TYPE unless you pass --name, and
clients connect to the Service of that name on port 5432.

--type picks the cluster service behind it: rw (the primary, default), ro
(replicas only) or r (any instance). --mode is session (default) or
transaction. --param sets PgBouncer settings such as max_client_conn and
default_pool_size; CNPG accepts only the settings it knows.`,
		Example: `  cnpg-admin pooler create pg-main -n db
  cnpg-admin pooler create pg-main --type ro --instances 2 --mode transaction
  cnpg-admin pooler create pg-main --param max_client_conn=1000 --param default_pool_size=20 --dry-run`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Cluster = args[0]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return pooler.PlanCreate(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVar(&req.Name, "name", "", "name of the Pooler and its Service (default: CLUSTER-pooler-TYPE)")
	f.StringVarP(&req.Type, "type", "t", "", "rw, ro or r (default: rw)")
	f.Int32Var(&req.Instances, "instances", 0, "number of PgBouncer pods (default: 1)")
	f.StringVarP(&req.PoolMode, "mode", "m", "", "pool mode: session or transaction (default: session)")
	f.StringToStringVar(&req.Parameters, "param", nil, "PgBouncer parameter NAME=VALUE; repeat for more")
	f.BoolVar(&req.Paused, "paused", false, "create it paused: new client connections wait until resumed")
	fl.register(cmd, "creating")
	return cmd
}

func newPoolerEditCommand(g *globalOptions) *cobra.Command {
	var (
		namespace, mode string
		instances       int32
		set             map[string]string
		unset           []string
		fl              changeFlags
	)
	cmd := &cobra.Command{
		Use:   "edit POOLER",
		Short: "Change a pooler's instances, pool mode or PgBouncer parameters",
		Long: `Patch a Pooler. Only the flags you pass change. The patch carries the
resource version, so it fails if someone changed the pooler since it was read.
To hold client connections for maintenance use pause and resume.`,
		Example: `  cnpg-admin pooler edit pg-main-pooler-rw --instances 3 -n db
  cnpg-admin pooler edit pg-main-pooler-rw --set default_pool_size=40 --unset max_client_conn`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req := pooler.EditRequest{Name: args[0], Set: set, Unset: unset}
			if cmd.Flags().Changed("instances") {
				req.Instances = &instances
			}
			if cmd.Flags().Changed("mode") {
				req.PoolMode = &mode
			}
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return pooler.PlanEdit(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the pooler (default: the context's namespace)")
	f.Int32Var(&instances, "instances", 0, "number of PgBouncer pods")
	f.StringVarP(&mode, "mode", "m", "", "pool mode: session or transaction")
	f.StringToStringVar(&set, "set", nil, "set PgBouncer parameter NAME=VALUE; repeat for more")
	f.StringSliceVar(&unset, "unset", nil, "remove a PgBouncer parameter (back to its default); repeat for more")
	fl.register(cmd, "changing")
	return cmd
}

func newPoolerPauseCommand(g *globalOptions, pause bool) *cobra.Command {
	var namespace string
	var fl changeFlags
	cmd := &cobra.Command{
		Use:   "pause POOLER",
		Short: "Pause PgBouncer: finish running queries and hold new ones",
		Long: `Pause a pooler: set spec.pgbouncer.paused. The operator runs PgBouncer's
PAUSE: it waits for running queries, closes its server connections and holds
every new client query until you resume. Clients give up after
query_wait_timeout (120s by default). Useful for a short switchover or
restart without clients seeing errors.`,
		Example: `  cnpg-admin pooler pause pg-main-pooler-rw -n db
  cnpg-admin pooler resume pg-main-pooler-rw -n db`,
		Args: cobra.ExactArgs(1),
	}
	if !pause {
		cmd.Use, cmd.Short = "resume POOLER", "Resume a paused pooler"
		cmd.Long = "Resume a paused pooler: the operator runs PgBouncer's RESUME and held clients go on."
		cmd.Example = `  cnpg-admin pooler resume pg-main-pooler-rw -n db`
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
			return pooler.PlanPause(ctx, c.Client, ns, args[0], pause)
		})
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the pooler (default: the context's namespace)")
	fl.register(cmd, "changing")
	return cmd
}

func newPoolerDeleteCommand(g *globalOptions) *cobra.Command {
	var namespace string
	var fl changeFlags
	cmd := &cobra.Command{
		Use:     "delete POOLER",
		Aliases: []string{"rm"},
		Short:   "Delete a pooler and its PgBouncer Deployment and Service",
		Long: `Delete a Pooler. The operator removes its Deployment and Service, so
clients connected through it lose their connection. The database is not
touched. You are asked to type the pooler's name; --yes skips the question.`,
		Example: `  cnpg-admin pooler delete pg-main-pooler-ro -n db`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				return pooler.PlanDelete(ctx, c.Client, ns, args[0])
			})
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the pooler (default: the context's namespace)")
	fl.register(cmd, "deleting")
	return cmd
}
