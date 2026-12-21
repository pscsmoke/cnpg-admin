package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

// clusterChange is the shape every lifecycle command shares: a namespace
// flag, --dry-run and --yes, and a planner for one cluster.
func clusterChange(g *globalOptions, cmd *cobra.Command, namespace *string, fl *changeFlags, verb string,
	plan func(ctx context.Context, c *kube.Clients, ns, name string, args []string) (*change.Plan, error)) *cobra.Command {
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return runChange(cmd, g, *namespace, *fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
			return plan(ctx, c, ns, args[0], args[1:])
		})
	}
	cmd.Flags().StringVarP(namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	fl.register(cmd, verb)
	return cmd
}

func newHibernateCommand(g *globalOptions, on bool) *cobra.Command {
	var (
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "hibernate CLUSTER",
		Short: "Stop every instance and keep the volumes (declarative hibernation)",
		Long: `Hibernate a cluster: set the cnpg.io/hibernation=on annotation. The
operator deletes the primary pod and then the replicas, without a switchover,
and keeps every volume. The database is down until you wake it up with
"cnpg-admin cluster wake". WAL archiving and scheduled backups stop meanwhile.

The API server checks the change first (dry run), and you are asked to type
the cluster name; --yes skips the question.`,
		Example: `  cnpg-admin cluster hibernate pg-batch -n db
  cnpg-admin cluster wake pg-batch -n db`,
		Args: cobra.ExactArgs(1),
	}
	if !on {
		cmd.Use = "wake CLUSTER"
		cmd.Aliases = []string{"rehydrate", "unhibernate"}
		cmd.Short = "Bring a hibernated cluster back up"
		cmd.Long = `Wake a hibernated cluster up: set cnpg.io/hibernation=off. The operator
recreates the pods on the kept volumes and the former primary comes back as
primary. The API server checks the change first (dry run).`
		cmd.Example = `  cnpg-admin cluster wake pg-batch -n db`
	}
	return clusterChange(g, cmd, &namespace, &fl, "changing", func(ctx context.Context, c *kube.Clients, ns, name string, _ []string) (*change.Plan, error) {
		return cluster.PlanHibernate(ctx, c.Client, cluster.HibernateRequest{Namespace: ns, Cluster: name, On: on})
	})
}

func newFenceCommand(g *globalOptions, on bool) *cobra.Command {
	var (
		namespace string
		all       bool
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "fence CLUSTER INSTANCE | --all",
		Short: "Stop PostgreSQL in an instance but keep its pod, to investigate it",
		Long: `Fence an instance, the same change as "kubectl cnpg fencing on": add it to
the cnpg.io/fencedInstances annotation. The operator shuts PostgreSQL down in
the pod and keeps the pod running, so you can look inside it. Fencing the
primary stops writes and no failover happens; --all fences every instance.

The API server checks the change first (dry run), and you are asked to type
the instance name (the cluster name with --all); --yes skips the question.`,
		Example: `  cnpg-admin cluster fence pg-main pg-main-3 -n db
  cnpg-admin cluster fence pg-main --all -n db
  cnpg-admin cluster unfence pg-main pg-main-3 -n db`,
		Args: cobra.RangeArgs(1, 2),
	}
	if !on {
		cmd.Use = "unfence CLUSTER INSTANCE | --all"
		cmd.Short = "Start PostgreSQL again in a fenced instance"
		cmd.Long = `Unfence an instance, the same change as "kubectl cnpg fencing off": remove it
from the cnpg.io/fencedInstances annotation, or remove the annotation with
--all. The operator starts PostgreSQL in the pod again. The API server checks
the change first (dry run).`
		cmd.Example = `  cnpg-admin cluster unfence pg-main pg-main-3 -n db
  cnpg-admin cluster unfence pg-main --all -n db`
	}
	cmd.Flags().BoolVar(&all, "all", false, "every instance of the cluster")
	return clusterChange(g, cmd, &namespace, &fl, "changing", func(ctx context.Context, c *kube.Clients, ns, name string, rest []string) (*change.Plan, error) {
		instance := ""
		switch {
		case all && len(rest) > 0:
			return nil, fmt.Errorf("pass an instance or --all, not both")
		case all:
			instance = cluster.FenceAll
		case len(rest) > 0:
			instance = rest[0]
		}
		return cluster.PlanFence(ctx, c.Client, cluster.FenceRequest{Namespace: ns, Cluster: name, Instance: instance, On: on})
	})
}

func newRestartCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "restart CLUSTER [INSTANCE]",
		Short: "Restart every instance (rolling), or one instance",
		Long: `Restart PostgreSQL, as "kubectl cnpg restart" does.

Without INSTANCE: a rolling restart. The kubectl.kubernetes.io/restartedAt
annotation is set and the operator restarts the replicas one at a time, then
the primary in place or by switchover, as spec.primaryUpdateMethod says (with
primaryUpdateStrategy: supervised it waits for you to do the primary).

With a replica: its pod is deleted and the operator recreates it on the same
volume. With the primary: the operator restarts PostgreSQL in place, with no
switchover, so writes stop until it is back.

The API server checks the change first (dry run), and you are asked to type
the cluster or instance name; --yes skips the question.`,
		Example: `  cnpg-admin cluster restart pg-main -n db
  cnpg-admin cluster restart pg-main pg-main-2 -n db`,
		Args: cobra.RangeArgs(1, 2),
	}
	return clusterChange(g, cmd, &namespace, &fl, "changing", func(ctx context.Context, c *kube.Clients, ns, name string, rest []string) (*change.Plan, error) {
		req := cluster.RestartRequest{Namespace: ns, Cluster: name}
		if len(rest) > 0 {
			req.Instance = rest[0]
		}
		return cluster.PlanRestart(ctx, c.Client, req, time.Now())
	})
}

func newReloadCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "reload CLUSTER",
		Short: "Have the operator reconcile the cluster and reload its configuration",
		Long: `Reload a cluster, as "kubectl cnpg reload" does: set the cnpg.io/reloadedAt
annotation. The operator reconciles the cluster and each instance rereads
its configuration, Secrets and ConfigMaps (for example a rotated
certificate or a changed pg_hba or LDAP setting). Nothing restarts;
parameters that need a restart stay pending.

The API server checks the change first (dry run).`,
		Example: `  cnpg-admin cluster reload pg-main -n db`,
		Args:    cobra.ExactArgs(1),
	}
	return clusterChange(g, cmd, &namespace, &fl, "changing", func(ctx context.Context, c *kube.Clients, ns, name string, _ []string) (*change.Plan, error) {
		return cluster.PlanReload(ctx, c.Client, cluster.ReloadRequest{Namespace: ns, Cluster: name}, time.Now())
	})
}

func newReplicaCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "replica",
		Short: "Promote or demote replica clusters (disaster recovery, region moves)",
		Long: `Change which cluster is the primary in a replica cluster setup.

In the distributed topology (spec.replica.primary, CNPG 1.24+) a controlled
move is two steps: demote the current primary cluster, then promote the
replica cluster with the demotion token the first one writes to its status.
A standalone replica cluster (spec.replica.enabled) can only be promoted,
which detaches it from its source for good.`,
	}
	cmd.AddCommand(newPromoteReplicaCommand(g), newDemoteReplicaCommand(g))
	return cmd
}

func newPromoteReplicaCommand(g *globalOptions) *cobra.Command {
	var (
		namespace, token, tokenFile string
		withoutToken                bool
		fl                          changeFlags
	)
	cmd := &cobra.Command{
		Use:   "promote CLUSTER",
		Short: "Promote a replica cluster to the primary cluster",
		Long: `Promote a replica cluster.

Distributed topology: set spec.replica.primary to this cluster together with
spec.replica.promotionToken. The token is the former primary cluster's
status.demotionToken; when that cluster is in the same namespace it is read
from there, otherwise pass --token or --token-file. With a token the operator
waits until this cluster has replayed everything up to the demotion, so no
data is lost. --without-token promotes at once instead: a failover for when
the primary cluster is gone, after which it has to be rebuilt.

Standalone replica cluster: set spec.replica.enabled to false. The cluster
leaves continuous recovery and no longer follows its source.

The API server checks the change first (dry run), and you are asked to type
the cluster name; --yes skips the question.`,
		Example: `  cnpg-admin cluster replica promote pg-west -n db
  cnpg-admin cluster replica promote pg-west --token-file token.txt -n db
  cnpg-admin cluster replica promote pg-west --without-token -n db   # disaster recovery`,
		Args: cobra.ExactArgs(1),
	}
	cmd.Flags().StringVar(&token, "token", "", "promotion token: status.demotionToken of the former primary cluster")
	cmd.Flags().StringVar(&tokenFile, "token-file", "", "read the promotion token from this file")
	cmd.Flags().BoolVar(&withoutToken, "without-token", false, "promote now without a token (failover; the former primary must be rebuilt)")
	return clusterChange(g, cmd, &namespace, &fl, "changing", func(ctx context.Context, c *kube.Clients, ns, name string, _ []string) (*change.Plan, error) {
		t := token
		if tokenFile != "" {
			if t != "" {
				return nil, fmt.Errorf("pass --token or --token-file, not both")
			}
			b, err := os.ReadFile(tokenFile)
			if err != nil {
				return nil, err
			}
			t = strings.TrimSpace(string(b))
		}
		return cluster.PlanPromote(ctx, c.Client, cluster.PromoteRequest{Namespace: ns, Cluster: name, Token: t, WithoutToken: withoutToken})
	})
}

func newDemoteReplicaCommand(g *globalOptions) *cobra.Command {
	var (
		namespace, to string
		fl            changeFlags
	)
	cmd := &cobra.Command{
		Use:   "demote CLUSTER --to OTHER",
		Short: "Demote the primary cluster to a replica of another cluster",
		Long: `Demote a primary cluster of a distributed topology: set spec.replica.primary
and spec.replica.source to OTHER, which must be in spec.externalClusters. The
operator stops writes, archives the last WAL and writes status.demotionToken.
Then promote OTHER with that token ("cnpg-admin cluster replica promote").

The API server checks the change first (dry run), and you are asked to type
the cluster name; --yes skips the question.`,
		Example: `  cnpg-admin cluster replica demote pg-east --to pg-west -n db`,
		Args:    cobra.ExactArgs(1),
	}
	cmd.Flags().StringVar(&to, "to", "", "cluster that becomes the primary, as named in spec.externalClusters")
	return clusterChange(g, cmd, &namespace, &fl, "changing", func(ctx context.Context, c *kube.Clients, ns, name string, _ []string) (*change.Plan, error) {
		return cluster.PlanDemote(ctx, c.Client, cluster.DemoteRequest{Namespace: ns, Cluster: name, To: to})
	})
}
