package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/provision"
)

func presetHelp() string {
	var b strings.Builder
	for _, p := range provision.Presets {
		fmt.Fprintf(&b, "  %-8s %s\n", p.Name, p.Description)
	}
	return b.String()
}

func newCreateCommand(g *globalOptions) *cobra.Command {
	var (
		req       provision.Request
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "create NAME",
		Short: "Create a new cluster from a preset (dev, ha, ha-sync), optionally with scheduled backups",
		Long: `Create a new CNPG cluster. Start from a preset and override what you need:

` + presetHelp() + `
Backups are off unless you pick a method:

  --backup plugin          WAL archiving and base backups through the Barman
                           Cloud plugin to an existing ObjectStore
                           (--object-store); allows point-in-time recovery
  --backup volumeSnapshot  CSI volume snapshots (--snapshot-class, default:
                           the driver's default class); no point-in-time
                           recovery

--schedule adds a ScheduledBackup (six cron fields, seconds first, or
@daily). The plan is checked by the API server (dry run, so the CNPG webhook
validates it) and you are asked to type the cluster's name before anything
is created; --yes skips the question. -o yaml prints the manifests, so
--dry-run -o yaml > cluster.yaml gives you files to review or commit.`,
		Example: `  # A development cluster with defaults
  cnpg-admin cluster create scratch -n dev

  # HA on PostgreSQL 18 with nightly plugin backups, saved as YAML for GitOps
  cnpg-admin cluster create orders -n db --preset ha --pg-version 18 --cpu 2 --memory 8Gi \
    --backup plugin --object-store s3-store --schedule @daily --dry-run -o yaml > orders.yaml

  # Synchronous replication and volume snapshots every 6 hours
  cnpg-admin cluster create ledger --preset ha-sync --storage-class premium \
    --backup volumeSnapshot --schedule "0 0 */6 * * *" --immediate`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Name = args[0]
			now := time.Now()
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return provision.Build(ctx, c.Client, r, now)
			})
		},
	}
	createFlags(cmd, &req, &namespace)
	fl.register(cmd, "creating")
	return cmd
}

// createFlags registers the new-cluster flags shared by create and import.
func createFlags(cmd *cobra.Command, req *provision.Request, namespace *string) {
	f := cmd.Flags()
	f.StringVarP(namespace, "namespace", "n", "", "namespace for the cluster (default: the context's namespace)")
	f.StringVarP(&req.Preset, "preset", "p", "dev", "starting point: "+strings.Join(provision.PresetNames(), ", "))
	f.IntVar(&req.Instances, "instances", 0, "number of instances (default: the preset's)")
	f.StringVar(&req.StorageSize, "storage-size", "", "data volume size per instance, such as 50Gi (default: the preset's)")
	f.StringVar(&req.StorageClass, "storage-class", "", "storage class for the volumes (default: the cluster's default class)")
	f.StringVar(&req.WALSize, "wal-size", "", `separate WAL volume size, or "none" to keep WAL on the data volume (default: the preset's)`)
	f.IntVar(&req.PostgresMajor, "pg-version", 0, "PostgreSQL major version, using the community image (default: the operator's default image)")
	f.StringVar(&req.ImageName, "image", "", "PostgreSQL image to run, instead of --pg-version")
	f.StringVar(&req.Database, "database", "", "application database (default: app)")
	f.StringVar(&req.Owner, "owner", "", "owner of the application database (default: the database's name, or app)")
	f.StringVar(&req.CPU, "cpu", "", "CPU per instance, requests = limits, such as 2 or 500m")
	f.StringVar(&req.Memory, "memory", "", "memory per instance, requests = limits, such as 4Gi")
	f.StringVar(&req.Backup.Method, "backup", "", "backup method: plugin or volumeSnapshot (default: no backups)")
	f.StringVar(&req.Backup.ObjectStore, "object-store", "", "Barman Cloud ObjectStore to archive to, for --backup plugin")
	f.StringVar(&req.Backup.Plugin, "plugin", "", "CNPG-I backup plugin (default: "+provision.BarmanCloudPlugin+")")
	f.StringVar(&req.Backup.SnapshotClass, "snapshot-class", "", "VolumeSnapshotClass, for --backup volumeSnapshot (default: the driver's default)")
	f.StringVarP(&req.Backup.Schedule, "schedule", "s", "", `backup schedule, six cron fields with seconds first ("0 0 2 * * *") or @daily`)
	f.StringVar(&req.Backup.ScheduleName, "schedule-name", "", "name of the ScheduledBackup (default: NAME-backup)")
	f.BoolVar(&req.Backup.Immediate, "immediate", false, "take a first backup as soon as the cluster is ready")
	_ = cmd.RegisterFlagCompletionFunc("preset", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return provision.PresetNames(), cobra.ShellCompDirectiveNoFileComp
	})
	_ = cmd.RegisterFlagCompletionFunc("backup", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return []string{provision.MethodPlugin, provision.MethodSnapshot}, cobra.ShellCompDirectiveNoFileComp
	})
}
