package cli

import (
	"context"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func newRetentionCommand(g *globalOptions) *cobra.Command {
	var (
		req       backup.RetentionRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "retention CLUSTER [POLICY]",
		Short: "Set or remove how long object store backups are kept",
		Long: `Set the retention policy, a recovery window such as 30d, 4w or 6m: every
base backup and WAL file needed to restore to any point in that window is
kept, and older ones are deleted from the object store at the next
retention run.

For a cluster on the Barman Cloud plugin this patches spec.retentionPolicy
on its ObjectStore (every cluster sharing that store is affected; the plan
names them). For a cluster on deprecated in-core Barman Cloud it patches
the cluster's spec.backup.retentionPolicy. Volume snapshots have no
retention policy; delete old ones with "backup delete --older-than".

The plan says roughly how many base backups expire. Type the store (or
cluster) name to apply (--yes skips that).`,
		Example: `  cnpg-admin backup retention pg-main 30d -n db
  cnpg-admin backup retention --object-store shared-store 4w
  cnpg-admin backup retention pg-main --remove`,
		Args: cobra.RangeArgs(0, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			r := req
			switch {
			case r.ObjectStore != "" && len(args) == 1:
				r.Policy = args[0]
			case r.ObjectStore != "" && len(args) > 1:
				return cmd.Usage()
			case len(args) >= 1:
				r.Cluster = args[0]
				if len(args) == 2 {
					r.Policy = args[1]
				}
			}
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r.Namespace = ns
				return backup.PlanRetention(ctx, c.Client, r, time.Now())
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace (default: the context's namespace)")
	f.StringVar(&req.ObjectStore, "object-store", "", "change this Barman Cloud plugin ObjectStore instead of naming a cluster")
	f.BoolVar(&req.Remove, "remove", false, "remove the policy, so backups are kept until deleted by hand")
	fl.register(cmd, "changing")
	return cmd
}

func newBackupDeleteCommand(g *globalOptions) *cobra.Command {
	var (
		req       backup.DeleteRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:     "delete [BACKUP ...]",
		Aliases: []string{"rm"},
		Short:   "Delete Backup resources, by name or by cluster with --failed or --older-than",
		Long: `Delete Backup resources. The plan says, for each one, what goes with it:

  - Barman Cloud (plugin or in-core): only the record in Kubernetes. The
    base backup stays in the object store until retention removes it.
  - Volume snapshots: the VolumeSnapshots go too when the Backup owns them
    (snapshotOwnerReference: backup); otherwise they stay.

With --cluster, --failed picks failed backups and --older-than picks
backups older than a duration (such as 720h). Picking by filter never
selects the cluster's newest completed backup, nor one still running.
Type the backup name (or "delete N backups") to apply (--yes skips that).`,
		Example: `  cnpg-admin backup delete pg-main-20261201020000 -n db
  cnpg-admin backup delete --cluster pg-main --failed
  cnpg-admin backup delete --cluster pg-main --older-than 2160h --dry-run`,
		RunE: func(cmd *cobra.Command, args []string) error {
			r := req
			r.Names = args
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r.Namespace = ns
				return backup.PlanDelete(ctx, c.Client, r, time.Now())
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace (default: the context's namespace)")
	f.StringVar(&req.Cluster, "cluster", "", "pick backups of this cluster (with --failed or --older-than)")
	f.BoolVar(&req.Failed, "failed", false, "pick failed backups")
	f.DurationVar(&req.OlderThan, "older-than", 0, "pick backups older than this, such as 720h")
	fl.register(cmd, "deleting")
	return cmd
}
