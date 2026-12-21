package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

func newVersionInfoCommand(g *globalOptions) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:   "version CLUSTER",
		Short: "Show the PostgreSQL version a cluster runs and where its image comes from",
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
			info, _, err := cluster.Versions(cmd.Context(), clients.Client, ns, args[0])
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, info)
			}
			writeVersionInfo(cmd, info)
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	return cmd
}

func writeVersionInfo(cmd *cobra.Command, v *cluster.VersionInfo) {
	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "  %-14s %s\n", "PostgreSQL", v.Image.Version())
	fmt.Fprintf(w, "  %-14s %s\n", "Image", v.Image.Image)
	if v.Catalog != "" {
		var majors []string
		for _, m := range v.CatalogMajors {
			majors = append(majors, strconv.Itoa(m))
		}
		fmt.Fprintf(w, "  %-14s %s %s (majors: %s)\n", "Catalog", v.CatalogKind, v.Catalog, strings.Join(majors, ", "))
	}
	if v.DataMajor != 0 {
		fmt.Fprintf(w, "  %-14s PostgreSQL %d\n", "Data directory", v.DataMajor)
	}
	if v.Upgrading {
		fmt.Fprintf(w, "  %-14s in progress, to %s\n", "Major upgrade", v.TargetImage)
	}
	if v.Note != "" {
		fmt.Fprintf(w, "  %-14s %s\n", "Note", v.Note)
	}
}

func newUpgradeCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		req       cluster.UpgradeRequest
		viaImport bool
		newName   string
		databases []string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "upgrade CLUSTER --version V | --image IMAGE | --major N",
		Short: "Move a cluster to another PostgreSQL minor or major version",
		Long: `Upgrade PostgreSQL.

Minor (17.6 to 17.7): the image changes and the operator does a rolling
update, replicas first, then the primary by restart or switchover as
spec.primaryUpdateMethod says.

Major, in place (17 to 18, CNPG 1.26+): CNPG stops every pod, runs pg_upgrade
--link on the primary's volumes in a job, starts the primary on the new
version and clones the replicas again. The cluster is down meanwhile. If it
fails, run the command again with the old version to roll back. Pre-checks
refuse a different OS in the image, PostgreSQL 17.0-17.5 with
max_slot_wal_keep_size set, hibernated, fenced and replica clusters, and an
upgrade already running; they warn about missing backups and extensions.
--server-name moves the WAL archive to a new server name so the old major's
backups stay usable (recommended with Barman Cloud).

Major, by import (--import): a new cluster on the new version is created and
loads every database and role from this one with pg_dump (CNPG's monolith
import). This cluster is not changed; you move applications over yourself.
It needs superuser access on the source.

--version keeps the image repository and tag suffix; --image takes the whole
reference; --major picks another entry of the cluster's image catalog.
The API server checks the change first (dry run), and you are asked to type
the cluster name; --yes skips the question.`,
		Example: `  cnpg-admin cluster upgrade pg-main --version 17.7 -n db
  cnpg-admin cluster upgrade pg-main --version 18 --server-name pg-main-pg18 --dry-run
  cnpg-admin cluster upgrade pg-main --major 18          # image catalog
  cnpg-admin cluster upgrade pg-main --version 18 --import --new-name pg-main-18`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if viaImport {
				if req.Major != 0 || req.ServerName != "" {
					return fmt.Errorf("--import takes --version or --image, not --major or --server-name")
				}
				ir := cluster.ImportUpgradeRequest{Cluster: args[0], NewName: newName, Image: req.Image, Version: req.Version, Databases: databases}
				return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
					r := ir
					r.Namespace = ns
					return cluster.PlanImportUpgrade(ctx, c.Client, r)
				})
			}
			if newName != "" || len(databases) > 0 {
				return fmt.Errorf("--new-name and --database go with --import")
			}
			req.Cluster = args[0]
			now := time.Now()
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return cluster.PlanUpgrade(ctx, c.Client, r, now)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVar(&req.Version, "version", "", "new PostgreSQL version, such as 17.7 or 18 (keeps the image repository and tag suffix)")
	f.StringVar(&req.Image, "image", "", "new image reference")
	f.IntVar(&req.Major, "major", 0, "new major version from the cluster's image catalog")
	f.StringVar(&req.ServerName, "server-name", "", "major upgrade: archive WAL and backups under this new server name")
	f.BoolVar(&viaImport, "import", false, "create a new cluster that imports this one instead of upgrading in place")
	f.StringVar(&newName, "new-name", "", "--import: name of the new cluster (default: CLUSTER-pgMAJOR)")
	f.StringSliceVar(&databases, "database", nil, "--import: databases to import (default: all)")
	fl.register(cmd, "changing")
	return cmd
}
