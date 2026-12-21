package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
	"github.com/pscsmoke/cnpg-admin/internal/core/replication"
)

type publicationTable struct {
	items []replication.Publication
	now   time.Time
	multi bool
}

func (t publicationTable) Headers() []string {
	h := []string{"NAMESPACE", "CLUSTER", "PUBLICATION", "DATABASE", "PUBLISHES", "STATUS", "ON DELETE", "RESOURCE", "AGE"}
	if t.multi {
		h = append([]string{"CONTEXT"}, h...)
	}
	return h
}

func (t publicationTable) Rows() [][]string {
	rows := make([][]string, 0, len(t.items))
	for _, p := range t.items {
		r := []string{p.Namespace, p.Cluster, p.Name, p.Database, p.Target(), p.Status, p.Reclaim, p.Resource, output.HumanDuration(t.now.Sub(p.Created))}
		if t.multi {
			r = append([]string{p.Context}, r...)
		}
		rows = append(rows, r)
	}
	return rows
}

type subscriptionTable struct {
	items []replication.Subscription
	now   time.Time
	multi bool
}

func (t subscriptionTable) Headers() []string {
	h := []string{"NAMESPACE", "CLUSTER", "SUBSCRIPTION", "DATABASE", "PUBLICATION", "SOURCE", "STATUS", "ON DELETE", "AGE"}
	if t.multi {
		h = append([]string{"CONTEXT"}, h...)
	}
	return h
}

func (t subscriptionTable) Rows() [][]string {
	rows := make([][]string, 0, len(t.items))
	for _, s := range t.items {
		src := s.Source
		if s.SourceHost != "" {
			src += " (" + s.SourceHost + ")"
		}
		pub := s.Publication
		if s.PublicationDB != "" {
			pub += " in " + s.PublicationDB
		}
		r := []string{s.Namespace, s.Cluster, s.Name, s.Database, pub, src, s.Status, s.Reclaim, output.HumanDuration(t.now.Sub(s.Created))}
		if t.multi {
			r = append([]string{s.Context}, r...)
		}
		rows = append(rows, r)
	}
	return rows
}

// listCommand builds a "list" subcommand over every context.
func listCommand[T any](g *globalOptions, short, none string, list func(ctx context.Context, c *kube.Clients, opts listScope) ([]T, error), table func(items []T, multi bool) output.Tabular) *cobra.Command {
	var namespace, cluster string
	var all bool
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   short,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			if cluster != "" && all {
				return fmt.Errorf("--cluster needs a namespace; drop -A")
			}
			items, multi, partial := listAcross(cmd, g, func(ctx context.Context, c *kube.Clients) ([]T, error) {
				ns, err := scopeNamespace(g, c.Context, namespace, all)
				if err != nil {
					return nil, err
				}
				return list(ctx, c, listScope{Namespace: ns, Cluster: cluster})
			})
			if items == nil && partial != nil && !multi {
				return partial
			}
			if f == output.Table && len(items) == 0 {
				fmt.Fprintln(cmd.ErrOrStderr(), none)
			} else {
				var v any = table(items, multi)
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
	cmd.Flags().StringVarP(&cluster, "cluster", "c", "", "only this cluster's")
	return cmd
}

type listScope struct{ Namespace, Cluster string }

func newPublicationCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "publication",
		Aliases: []string{"publications", "pub"},
		Short:   "Manage logical replication publications (CNPG Publication resources)",
		Long: `A publication says which tables of a database other PostgreSQL servers can
subscribe to. cnpg-admin declares it as a CNPG Publication resource and the
operator runs CREATE PUBLICATION. Subscribe to it with "cnpg-admin
subscription create" on another cluster.`,
	}
	list := listCommand(g, "List publications", "No Publication resources found.",
		func(ctx context.Context, c *kube.Clients, o listScope) ([]replication.Publication, error) {
			return replication.ListPublications(ctx, c.Client, c.Context, replication.ListOptions{Namespace: o.Namespace, Cluster: o.Cluster})
		},
		func(items []replication.Publication, multi bool) output.Tabular {
			return publicationTable{items: items, now: time.Now(), multi: multi}
		})
	cmd.AddCommand(list, newPublicationCreateCommand(g), newReplicationDropCommand(g, true))
	return cmd
}

func newPublicationCreateCommand(g *globalOptions) *cobra.Command {
	var (
		req       replication.PublicationRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "create NAME --cluster CLUSTER (--all-tables | --table T | --schema S)",
		Short: "Publish tables of a database for logical replication",
		Long: `Declare a publication with a CNPG Publication resource. Publish every
table (--all-tables, which takes in tables created later), or name tables
and schemas. A table is "schema.table", "table" or "only schema.table" to
leave out partitions and children; add "(col, ...)" to publish some columns
(PostgreSQL 15+). --schema publishes every table in a schema (PostgreSQL 15+).

--param sets WITH parameters, such as publish=insert,update or
publish_via_partition_root=true.`,
		Example: `  cnpg-admin publication create orders_pub -c pg-main --table sales.orders --table sales.items
  cnpg-admin publication create everything -c pg-main --database shop --all-tables
  cnpg-admin publication create inserts -c pg-main --schema sales --param publish=insert`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Name = args[0]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return replication.PlanPublication(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVarP(&req.Cluster, "cluster", "c", "", "CNPG cluster that publishes (required)")
	f.StringVarP(&req.Database, "database", "d", "", "database holding the tables (default: the cluster's bootstrap database)")
	f.BoolVar(&req.AllTables, "all-tables", false, "publish every table, including ones created later")
	f.StringArrayVar(&req.Tables, "table", nil, "table to publish: [only ]schema.table[(col, ...)]; repeat for more")
	f.StringSliceVar(&req.Schemas, "schema", nil, "publish every table in the schema; repeat or comma-separate")
	f.StringToStringVar(&req.Parameters, "param", nil, "publication parameter NAME=VALUE; repeat for more")
	f.StringVar(&req.ResourceName, "resource-name", "", "name of the Publication resource (default: CLUSTER-NAME)")
	f.StringVar(&req.Reclaim, "reclaim", "retain", "what deleting the resource does: retain (keep the publication) or delete (drop it)")
	fl.register(cmd, "creating")
	_ = cmd.MarkFlagRequired("cluster")
	return cmd
}

func newSubscriptionCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "subscription",
		Aliases: []string{"subscriptions", "sub"},
		Short:   "Manage logical replication subscriptions (CNPG Subscription resources)",
		Long: `A subscription copies the rows of a publication on another PostgreSQL server
into a database of this cluster, then keeps them up to date. cnpg-admin
declares it as a CNPG Subscription resource; the operator runs CREATE
SUBSCRIPTION through one of the cluster's externalClusters entries (a
"source"). "subscription sources" lists them.

Logical replication copies rows only: create the tables on the subscriber
first. Sequence values are not copied either; before moving writers to the
subscriber, copy them (the kubectl cnpg plugin's "subscription
sync-sequences" does this with SQL).`,
	}
	list := listCommand(g, "List subscriptions", "No Subscription resources found.",
		func(ctx context.Context, c *kube.Clients, o listScope) ([]replication.Subscription, error) {
			return replication.ListSubscriptions(ctx, c.Client, c.Context, replication.ListOptions{Namespace: o.Namespace, Cluster: o.Cluster})
		},
		func(items []replication.Subscription, multi bool) output.Tabular {
			return subscriptionTable{items: items, now: time.Now(), multi: multi}
		})
	cmd.AddCommand(list, newSubscriptionCreateCommand(g), newReplicationDropCommand(g, false), newSubscriptionSourcesCommand(g))
	return cmd
}

func newSubscriptionCreateCommand(g *globalOptions) *cobra.Command {
	var (
		req       replication.SubscriptionRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "create NAME --cluster CLUSTER --publication PUB (--source S | --from-cluster C)",
		Short: "Subscribe a cluster's database to a publication",
		Long: `Declare a subscription with a CNPG Subscription resource. --cluster is the
subscriber. --source names an existing externalClusters entry of the
subscriber. --from-cluster names a CNPG cluster (NAME, or NAMESPACE/NAME) to
subscribe from: if the subscriber has no source of that name, one is added
in the same change, connecting to the publisher's rw service.

The added source connects as postgres with the password in Secret
PUBLISHER-superuser (which exists only with enableSuperuserAccess). To use a
role with the REPLICATION attribute instead, pass --source-user and
--source-secret (a Secret in the subscriber's namespace, key "password").`,
		Example: `  cnpg-admin subscription create orders_sub -c pg-new --publication orders_pub --from-cluster pg-main
  cnpg-admin subscription create orders_sub -c pg-new --publication orders_pub --source legacy-db --database shop
  cnpg-admin subscription create s -c pg-new --publication p --from-cluster pg-main --source-user replicator --source-secret pg-main-replicator`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Name = args[0]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return replication.PlanSubscription(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the subscriber cluster (default: the context's namespace)")
	f.StringVarP(&req.Cluster, "cluster", "c", "", "CNPG cluster that subscribes (required)")
	f.StringVarP(&req.Database, "database", "d", "", "database receiving the rows (default: the cluster's bootstrap database)")
	f.StringVar(&req.Publication, "publication", "", "publication name on the publisher (required)")
	f.StringVar(&req.PublicationDB, "publication-database", "", "publisher's database (default: the one the source connects to)")
	f.StringVar(&req.Source, "source", "", "the subscriber's externalClusters entry to connect through")
	f.StringVar(&req.FromCluster, "from-cluster", "", "CNPG cluster to subscribe from, NAME or NAMESPACE/NAME; adds it as a source when needed")
	f.StringVar(&req.SourceUser, "source-user", "", "with --from-cluster: role to connect as (default: postgres)")
	f.StringVar(&req.SourceSecret, "source-secret", "", "with --from-cluster: Secret with that role's password (default: PUBLISHER-superuser)")
	f.StringToStringVar(&req.Parameters, "param", nil, "subscription parameter NAME=VALUE, such as copy_data=false; repeat for more")
	f.StringVar(&req.ResourceName, "resource-name", "", "name of the Subscription resource (default: CLUSTER-NAME)")
	f.StringVar(&req.Reclaim, "reclaim", "retain", "what deleting the resource does: retain (keep the subscription) or delete (drop it)")
	fl.register(cmd, "creating")
	_ = cmd.MarkFlagRequired("cluster")
	_ = cmd.MarkFlagRequired("publication")
	return cmd
}

type sourceTable struct{ items []replication.Source }

func (t sourceTable) Headers() []string {
	return []string{"SOURCE", "HOST", "PORT", "DATABASE", "USER", "PASSWORD", "TLS"}
}

func (t sourceTable) Rows() [][]string {
	var rows [][]string
	for _, s := range t.items {
		tls := "no"
		if s.TLS {
			tls = "client cert"
		}
		rows = append(rows, []string{s.Name, orNone(s.Host), orNone(s.Port), orNone(s.Database), orNone(s.User), orNone(s.PasswordSecret), tls})
	}
	return rows
}

func newSubscriptionSourcesCommand(g *globalOptions) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:   "sources CLUSTER",
		Short: "List the servers a cluster can subscribe from (its externalClusters entries)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := g.format()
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
			o, err := replication.Get(cmd.Context(), clients.Client, clients.Context, ns, args[0])
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, o)
			}
			if len(o.Sources) == 0 {
				fmt.Fprintln(cmd.ErrOrStderr(), "No sources with connection parameters. \"subscription create --from-cluster\" adds one for a CNPG cluster.")
			} else if err := output.Render(cmd.OutOrStdout(), f, sourceTable{o.Sources}); err != nil {
				return err
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "wal_level: %s", o.WALLevel)
			if o.SlotSync {
				fmt.Fprint(cmd.ErrOrStderr(), " · logical slots synced to replicas (survive failover)")
			}
			if o.Replica {
				fmt.Fprint(cmd.ErrOrStderr(), " · replica cluster (read-only)")
			}
			fmt.Fprintln(cmd.ErrOrStderr())
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	return cmd
}

func newReplicationDropCommand(g *globalOptions, publication bool) *cobra.Command {
	var (
		req       replication.DropRequest
		namespace string
		fl        changeFlags
	)
	kind, effect := "subscription", "the operator runs DROP SUBSCRIPTION, which stops replication and drops its slot on the publisher; rows already copied stay"
	if publication {
		kind, effect = "publication", "the operator runs DROP PUBLICATION; subscribers stop receiving changes and no table data is touched"
	}
	cmd := &cobra.Command{
		Use:   "drop NAME --cluster CLUSTER",
		Short: "Drop a " + kind + ", or stop managing it with --keep",
		Long: fmt.Sprintf(`Drop a %[1]s declared by a CNPG resource. NAME is the %[1]s name in
PostgreSQL (the resource name works too). The resource's reclaim policy is
set to delete and the resource deleted, so %[2]s.

With --keep only the resource goes; the %[1]s stays, unmanaged. You are
asked to type the name; --yes skips the question.`, kind, effect),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Name = args[0]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				if publication {
					return replication.PlanDropPublication(ctx, c.Client, r)
				}
				return replication.PlanDropSubscription(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVarP(&req.Cluster, "cluster", "c", "", "CNPG cluster the "+kind+" is on (required)")
	f.BoolVar(&req.KeepData, "keep", false, "delete the resource only; leave the "+kind+" in PostgreSQL")
	fl.register(cmd, "dropping")
	_ = cmd.MarkFlagRequired("cluster")
	return cmd
}
