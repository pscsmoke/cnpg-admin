package cli

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/replica"
)

func newCreateReplicaCommand(g *globalOptions) *cobra.Command {
	var (
		namespace, sourceNS, sourceCtx string
		req                            replica.CreateRequest
		fl                             changeFlags
	)
	cmd := &cobra.Command{
		Use:   "create NAME --source CLUSTER",
		Short: "Create a replica cluster that follows another cluster (DR or read-only copy)",
		Long: `Create a replica cluster: a new cluster in continuous recovery from SOURCE.

It copies the source's spec (PostgreSQL image, parameters, instances, storage)
so the major version and settings match, then:

  bootstrap    archive: recover the latest base backup from the source's
               object store; streaming: pg_basebackup from the source.
  replication  archive (WAL archive), streaming, or both (the default when
               both are possible).
  topology     distributed (default): the clusters can switch roles later
               with "cluster replica demote" and "promote", no data lost.
               standalone: a read-only copy, promoted once and for good.

Same namespace: the source's ObjectStore, its -rw service and its
streaming_replica certificates are used as they are. In the distributed
topology the source also gets the new cluster in spec.externalClusters (and
spec.replica, keeping itself as the primary) so it can be demoted to follow
it later; --keep-source leaves the source alone.

Another namespace or Kubernetes cluster (--source-context): pass an
ObjectStore in the new namespace that points at the source's bucket
(--object-store), and for streaming the host and copies of the source's
SOURCE-replication and SOURCE-ca Secrets. The plan prints what to add to the
source's spec.

The API server checks the change first (dry run), and you are asked to type
the new cluster's name; --yes skips the question.`,
		Example: `  # DR copy in the same namespace, archiving its own WAL for the way back
  cnpg-admin cluster replica create pg-west --source pg-east --archive-to west-store -n db

  # In another Kubernetes cluster, through the object store only
  cnpg-admin cluster replica create pg-west --context west -n db \
    --source pg-east --source-context east --object-store east-store-ro --archive-to west-store

  # Read-only reporting copy over streaming
  cnpg-admin cluster replica create pg-report --source pg-east --topology standalone --replication streaming -n db`,
		Args: cobra.ExactArgs(1),
	}
	f := cmd.Flags()
	f.StringVar(&req.Source.Name, "source", "", "cluster to replicate from")
	f.StringVar(&sourceNS, "source-namespace", "", "namespace of the source (default: the new cluster's)")
	f.StringVar(&sourceCtx, "source-context", "", "kubeconfig context of the source, when it is in another Kubernetes cluster")
	f.StringVar(&req.Topology, "topology", "", "distributed (default) or standalone")
	f.StringVar(&req.Bootstrap, "bootstrap", "", "archive (object store) or streaming (pg_basebackup); default: archive when possible")
	f.StringVar(&req.Replication, "replication", "", "archive, streaming or both; default: all that is possible")
	f.StringVar(&req.ObjectStore, "object-store", "", "Barman Cloud ObjectStore in the new namespace that points at the source's backups")
	f.StringVar(&req.ServerName, "server-name", "", "folder the source archives under (default: the source's serverName or name)")
	f.StringVar(&req.Plugin, "plugin", "", "CNPG-I plugin that reads the object store (default: the source's, or Barman Cloud)")
	f.StringVar(&req.Host, "host", "", "host of the source's -rw service as the new cluster reaches it (default: SOURCE-rw)")
	f.StringVar(&req.ReplicationSecret, "replication-secret", "", "Secret with the source's streaming_replica tls.crt and tls.key (default: SOURCE-replication)")
	f.StringVar(&req.CASecret, "ca-secret", "", "Secret with the source's ca.crt (default: SOURCE-ca)")
	f.IntVar(&req.Instances, "instances", 0, "instances (default: the source's)")
	f.StringVar(&req.StorageSize, "storage-size", "", "data volume per instance (default: the source's)")
	f.StringVar(&req.StorageClass, "storage-class", "", "storage class (default: the source's)")
	f.StringVar(&req.ImageName, "image", "", "PostgreSQL image (default: the one the source runs)")
	f.StringVar(&req.ArchiveTo, "archive-to", "", "Barman Cloud ObjectStore the new cluster archives its own WAL to")
	f.BoolVar(&req.KeepSource, "keep-source", false, "do not add the new cluster to the source's spec.externalClusters")
	_ = cmd.MarkFlagRequired("source")
	return clusterChange(g, cmd, &namespace, &fl, "creating", func(ctx context.Context, c *kube.Clients, ns, name string, _ []string) (*change.Plan, error) {
		r := req
		r.Namespace, r.Name = ns, name
		r.Source.Namespace = sourceNS
		if r.Source.Namespace == "" {
			r.Source.Namespace = ns
		}
		if sourceCtx != "" && sourceCtx != c.Context {
			sc, sns, err := connectNamespace(g.loader(), sourceCtx, sourceNS)
			if err != nil {
				return nil, err
			}
			r.Source.Context, r.Source.Namespace = sc.Context, sns
			if r.Source.Cluster, err = replica.ReadSource(ctx, sc.Client, sns, r.Source.Name); err != nil {
				return nil, err
			}
		}
		return replica.PlanCreate(ctx, c.Client, r)
	})
}
