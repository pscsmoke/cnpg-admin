package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
	"github.com/pscsmoke/cnpg-admin/internal/core/restore"
)

func newRestoreCommand(g *globalOptions) *cobra.Command {
	var (
		req       restore.Request
		dryRun    bool
		yes       bool
		namespace string
	)
	cmd := &cobra.Command{
		Use:   "restore NEW_CLUSTER",
		Short: "Create a new cluster from a backup, optionally to a point in time",
		Long: `Create a new CNPG cluster from a backup, replaying WAL to the latest point
or to a recovery target (point-in-time recovery).

Restore never changes the source: it only creates a cluster that does not
exist yet, and the new cluster does not archive WAL unless you pass
--archive-to. It reads from one of:

  --from CLUSTER       the cluster's WAL archive (Barman Cloud plugin, any
                       CNPG-I archiver plugin, or in-core barmanObjectStore)
  --backup NAME        a Backup resource: volume snapshot, plugin or in-core
  --object-store NAME  a plugin object store, with --server-name, for when
                       the source cluster is gone

The new cluster copies the source's spec unless you override it. Before
anything is created the plan is checked by the API server (dry run) and you
are asked to type the new cluster's name; --yes skips the question.`,
		Example: `  # Latest point from the source's archive
  cnpg-admin cluster restore orders-restore --from orders -n db

  # Point in time, checked but not created; save the manifest
  cnpg-admin cluster restore orders-pitr --from orders --target-time "2026-12-20 14:30:00+01" --dry-run -o yaml > orders-pitr.yaml

  # From one Backup, stop at a restore point
  cnpg-admin cluster restore orders-pre-migration --backup orders-20261220 --target-name before-migration

  # The source is gone: read the object store directly
  cnpg-admin cluster restore orders --object-store s3-store --server-name orders --storage-size 50Gi --image ghcr.io/cloudnative-pg/postgresql:18.1`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			if len(g.contexts) > 1 {
				return errors.New("restore works in one context; pass a single --context")
			}
			kc := ""
			if len(g.contexts) == 1 {
				kc = g.contexts[0]
			}
			clients, ns, err := connectNamespace(g.loader(), kc, namespace)
			if err != nil {
				return err
			}
			req.Name, req.Namespace = args[0], ns
			ctx := cmd.Context()
			plan, err := restore.Build(ctx, clients.Client, req, time.Now())
			if err != nil {
				return err
			}
			// Let the API server, and CNPG's webhook if installed, check it.
			if err := restore.Create(ctx, clients.Client, plan, true); err != nil {
				return fmt.Errorf("the API server rejected the plan: %w", err)
			}
			out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
			switch f {
			case output.JSON:
				if err := output.Render(out, f, map[string]any{"context": clients.Context, "plan": plan, "manifest": plan.Manifest()}); err != nil {
					return err
				}
				writePlan(errOut, clients.Context, plan, dryRun)
			case output.YAML:
				if err := output.Render(out, f, plan.Manifest()); err != nil {
					return err
				}
				writePlan(errOut, clients.Context, plan, dryRun)
			default:
				writePlan(out, clients.Context, plan, dryRun)
			}
			if dryRun {
				fmt.Fprintln(errOut, "Dry run: the API server accepted the plan. Nothing was created.")
				return nil
			}
			if !yes {
				fmt.Fprintf(errOut, "Type %q to create it: ", plan.Cluster.Name)
				line, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
				if strings.TrimSpace(line) != plan.Cluster.Name {
					return errors.New("not confirmed; nothing was created (pass --yes to skip the question)")
				}
			}
			rec, err := g.recorder(audit.CLI, errOut)
			if err != nil {
				return err
			}
			err = rec.Do(ctx, clients, audit.Actor{}, plan.AuditEntry(req.SourceCluster), func(ctx context.Context) error {
				return restore.Create(ctx, clients.Client, plan, false)
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(errOut, "Created cluster %s/%s in context %s. Follow it with: cnpg-admin cluster list -n %s\n",
				plan.Cluster.Namespace, plan.Cluster.Name, clients.Context, plan.Cluster.Namespace)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&namespace, "namespace", "n", "", "namespace of the source and the new cluster (default: the context's namespace)")
	fl.StringVar(&req.SourceCluster, "from", "", "source cluster to restore from its WAL archive")
	fl.StringVar(&req.Backup, "backup", "", "Backup resource to restore")
	fl.StringVar(&req.ObjectStore, "object-store", "", "plugin object store to read base backups and WAL from")
	fl.StringVar(&req.ServerName, "server-name", "", "server name in the object store (default: the source cluster's name)")
	fl.StringVar(&req.Plugin, "plugin", restore.BarmanCloudPlugin, "CNPG-I plugin that reads --object-store")

	fl.StringVar(&req.Target.Time, "target-time", "", "stop at this time (RFC 3339; no zone means UTC)")
	fl.StringVar(&req.Target.LSN, "target-lsn", "", "stop at this WAL location, such as 0/3000060")
	fl.StringVar(&req.Target.XID, "target-xid", "", "stop at this transaction ID (needs --backup or --backup-id)")
	fl.StringVar(&req.Target.Name, "target-name", "", "stop at this restore point (needs --backup or --backup-id)")
	fl.BoolVar(&req.Target.Immediate, "target-immediate", false, "stop as soon as the base backup is consistent (needs --backup or --backup-id)")
	fl.BoolVar(&req.Target.Exclusive, "exclusive", false, "stop just before the target instead of just after it")
	fl.StringVar(&req.Target.TLI, "target-timeline", "", "timeline to follow: latest, current or a number")
	fl.StringVar(&req.Target.BackupID, "backup-id", "", "base backup ID in the object store (default: chosen by the operator)")

	fl.IntVar(&req.Instances, "instances", 0, "instances in the new cluster (default: the source's)")
	fl.StringVar(&req.StorageSize, "storage-size", "", "PGDATA volume size (default: the source's)")
	fl.StringVar(&req.StorageClass, "storage-class", "", "storage class (default: the source's)")
	fl.StringVar(&req.ImageName, "image", "", "PostgreSQL image; must match the backup's major version (default: the source's)")
	fl.StringVar(&req.ArchiveTo, "archive-to", "", "object store the new cluster archives WAL to (default: no archiving)")

	fl.BoolVar(&dryRun, "dry-run", false, "check the plan with the API server and print it without creating anything")
	fl.BoolVarP(&yes, "yes", "y", false, "create without asking for confirmation")
	return cmd
}

func writePlan(w io.Writer, kubeContext string, p *restore.Plan, dryRun bool) {
	cl := p.Cluster
	title := "Restore plan"
	if dryRun {
		title += " (dry run)"
	}
	fmt.Fprintf(w, "%s\n", title)
	tw := [][2]string{
		{"Context", kubeContext},
		{"New cluster", fmt.Sprintf("%s/%s, %d instance(s), %s storage", cl.Namespace, cl.Name, cl.Spec.Instances, orDefault(cl.Spec.StorageConfiguration.Size))},
		{"Image", imageOf(p)},
		{"From", p.From},
		{"Base backup", p.Base},
		{"WAL replay", orDefault(p.WAL)},
		{"Stop at", p.Target},
	}
	for _, r := range tw {
		fmt.Fprintf(w, "  %-12s %s\n", r[0], r[1])
	}
	if len(p.Warnings) > 0 {
		fmt.Fprintln(w, "Notes:")
		for _, n := range p.Warnings {
			fmt.Fprintf(w, "  - %s\n", n)
		}
	}
}

func imageOf(p *restore.Plan) string {
	s := p.Cluster.Spec
	switch {
	case s.ImageName != "":
		return s.ImageName
	case s.ImageCatalogRef != nil:
		return fmt.Sprintf("%s %s, major %d", s.ImageCatalogRef.Kind, s.ImageCatalogRef.Name, s.ImageCatalogRef.Major)
	}
	return "operator default"
}

func orDefault(s string) string {
	if s == "" {
		return "default"
	}
	return s
}

// connectNamespace connects to one context and resolves the namespace.
func connectNamespace(l kube.Loader, kubeContext, namespace string) (*kube.Clients, string, error) {
	clients, err := l.Connect(kubeContext)
	if err != nil {
		return nil, "", err
	}
	if namespace == "" {
		if namespace, err = l.DefaultNamespace(clients.Context); err != nil {
			return nil, "", err
		}
	}
	return clients, namespace, nil
}
