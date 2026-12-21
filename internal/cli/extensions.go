package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

func newExtensionCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "extension",
		Aliases: []string{"extensions", "ext"},
		Short:   "Mount PostgreSQL extensions from their own images (PostgreSQL 18+)",
		Long: `Show, add, change or remove image volume extensions (spec.postgresql.extensions).

Each extension's files come from its own container image, mounted read-only
at /extensions/NAME, so you do not need a custom PostgreSQL image. It needs
CloudNativePG 1.27+, PostgreSQL 18+, and image volumes on the nodes
(Kubernetes 1.35+, or 1.33/1.34 with the ImageVolume feature gate; containerd
2.1+ or CRI-O 1.31+). Adding, changing or removing an image is a rolling
update.`,
	}
	cmd.AddCommand(newExtensionListCommand(g), newExtensionAddCommand(g), newExtensionRemoveCommand(g))
	return cmd
}

func newExtensionListCommand(g *globalOptions) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "list CLUSTER",
		Aliases: []string{"ls", "show"},
		Short:   "List the extension images, the catalog's offers and what each database creates",
		Example: `  cnpg-admin cluster extension list pg-main -n db`,
		Args:    cobra.ExactArgs(1),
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
			x, err := cluster.GetExtensions(cmd.Context(), clients.Client, ns, args[0])
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, x)
			}
			writeExtensions(cmd.OutOrStdout(), x)
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	return cmd
}

func writeExtensions(w io.Writer, x *cluster.Extensions) {
	fmt.Fprintf(w, "Extensions of %s/%s", x.Namespace, x.Cluster)
	if x.Major > 0 {
		fmt.Fprintf(w, " (PostgreSQL %d)", x.Major)
	}
	fmt.Fprintln(w)
	if x.Catalog != "" {
		fmt.Fprintf(w, "Image catalog: %s\n", x.Catalog)
	}
	if len(x.Items) == 0 {
		fmt.Fprintln(w, "No extension images mounted.")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tIMAGE\tSOURCE\tMOUNTED AT")
		for _, e := range x.Items {
			img := e.Image
			if e.Resolved != "" && e.Resolved != e.Image {
				img = strings.TrimSpace(img + " → " + e.Resolved)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", e.Name, orDash(img), e.Source, e.MountPath)
		}
		tw.Flush()
	}
	for _, e := range x.Offered {
		fmt.Fprintf(w, "Catalog offers %s (%s): add it with cnpg-admin cluster extension add %s %s\n", e.Name, e.Image, x.Cluster, e.Name)
	}
	if len(x.Preload) > 0 {
		fmt.Fprintf(w, "shared_preload_libraries: %s\n", strings.Join(x.Preload, ", "))
	}
	for _, d := range x.Databases {
		fmt.Fprintf(w, "Database %s (%s) creates: %s\n", d.Database, d.Object, orDash(strings.Join(d.Extensions, ", ")))
	}
	for _, s := range x.Warnings {
		fmt.Fprintf(w, "Warning: %s\n", s)
	}
}

func newExtensionAddCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		req       cluster.ExtensionRequest
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:     "add CLUSTER NAME",
		Aliases: []string{"set"},
		Short:   "Mount an extension image, or change one already mounted",
		Long: `Add an extension image to spec.postgresql.extensions, or change the one with
the same name. Leave out --image to take it from the cluster's image catalog.

--preload adds libraries that must load at server start to
shared_preload_libraries. --database also adds the extension to that
database's Database object, so the operator runs CREATE EXTENSION; --create
names it when the SQL name differs from the image name (pgvector creates
"vector"). The image must match the cluster's PostgreSQL major version, OS
distribution and CPU architecture.`,
		Example: `  cnpg-admin cluster extension add pg-main pgvector --image ghcr.io/cloudnative-pg/pgvector:0.8.1-18-trixie --database app --create vector
  cnpg-admin cluster extension add pg-main postgis            # from the image catalog
  cnpg-admin cluster extension add pg-main pg_ivm --image example.com/pg_ivm:1.13-18 --preload pg_ivm`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Cluster, req.Name = args[0], args[1]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return cluster.PlanExtension(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVar(&req.Image, "image", "", "extension image reference (default: from the image catalog)")
	f.StringVar(&req.PullPolicy, "pull-policy", "", "Always, IfNotPresent or Never")
	f.StringSliceVar(&req.ControlPath, "control-path", nil, "directories in the image for extension_control_path (default /share)")
	f.StringSliceVar(&req.LibraryPath, "library-path", nil, "directories in the image for dynamic_library_path (default /lib)")
	f.StringSliceVar(&req.LdLibraryPath, "ld-library-path", nil, "directories in the image for LD_LIBRARY_PATH (needs a manual restart)")
	f.StringSliceVar(&req.BinPath, "bin-path", nil, "directories in the image to add to PATH (needs a manual restart)")
	f.StringSliceVar(&req.Preload, "preload", nil, "libraries to add to shared_preload_libraries")
	f.StringVar(&req.Database, "database", "", "also CREATE EXTENSION in this database, through its Database object")
	f.StringVar(&req.Create, "create", "", "SQL extension name for --database (default: NAME)")
	fl.register(cmd, "changing")
	return cmd
}

func newExtensionRemoveCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		keep      bool
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:     "remove CLUSTER NAME",
		Aliases: []string{"rm", "delete"},
		Short:   "Unmount an extension image",
		Long: `Remove an extension image from spec.postgresql.extensions. A library of the
same name in shared_preload_libraries goes too (--keep-preload leaves it).
Drop the extension from every database first (Database object, ensure:
absent), or queries that use it fail with "library not found".`,
		Example: `  cnpg-admin cluster extension remove pg-main pg_ivm -n db`,
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				return cluster.PlanRemoveExtension(ctx, c.Client, cluster.RemoveExtensionRequest{Namespace: ns, Cluster: args[0], Name: args[1], KeepPreload: keep})
			})
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	cmd.Flags().BoolVar(&keep, "keep-preload", false, "leave shared_preload_libraries as it is")
	fl.register(cmd, "removing")
	return cmd
}
