package cli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/catalog"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

func newCatalogCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "catalog",
		Aliases: []string{"catalogs", "image-catalog"},
		Short:   "Manage image catalogs: which image each PostgreSQL major uses, for every cluster on the catalog",
		Long: `Manage CloudNativePG image catalogs. An ImageCatalog (one namespace) or
ClusterImageCatalog (--cluster-wide) maps each PostgreSQL major version to an
image, plus component images such as PgBouncer's. Clusters that reference a
catalog follow it, so changing an entry rolls every cluster on that major to
the new image: one change moves a fleet to a new minor release.

"use" moves a cluster from spec.imageName onto a catalog, keeping its major.
To change a cluster's major, use "cluster upgrade".`,
	}
	cmd.AddCommand(newCatalogListCommand(g), newCatalogShowCommand(g), newCatalogCreateCommand(g),
		newCatalogEntryCommand(g, "set", "set CATALOG MAJOR IMAGE", "Add or change the image of one major (rolls every cluster on it)", 3),
		newCatalogEntryCommand(g, "remove", "remove CATALOG MAJOR", "Remove one major's entry (refused while a cluster uses it)", 2),
		newCatalogEntryCommand(g, "set-component", "set-component CATALOG KEY IMAGE", "Add or change a component image, such as pgbouncer (rolls poolers on it)", 3),
		newCatalogEntryCommand(g, "remove-component", "remove-component CATALOG KEY", "Remove a component image (refused while a pooler uses it)", 2),
		newCatalogEntryCommand(g, "delete", "delete CATALOG", "Delete a catalog nothing uses (asks you to type its name)", 1),
		newCatalogUseCommand(g))
	return cmd
}

func catalogKind(clusterWide bool) string {
	if clusterWide {
		return catalog.KindCluster
	}
	return catalog.KindNamespaced
}

func newCatalogListCommand(g *globalOptions) *cobra.Command {
	var (
		namespace     string
		allNamespaces bool
	)
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List image catalogs with their majors, images and the clusters and poolers using them",
		Example: `  cnpg-admin catalog list -n db
  cnpg-admin catalog list -A -o json`,
		Args: cobra.NoArgs,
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
			if allNamespaces {
				ns = ""
			}
			cats, notes, err := catalog.List(cmd.Context(), clients.Client, ns)
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, cats)
			}
			w := cmd.OutOrStdout()
			if len(cats) == 0 {
				fmt.Fprintln(w, "No image catalogs.")
			}
			for i := range cats {
				writeCatalog(w, &cats[i])
			}
			for _, n := range notes {
				fmt.Fprintf(w, "Could not read %s\n", n)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the ImageCatalogs (default: the context's namespace)")
	cmd.Flags().BoolVarP(&allNamespaces, "all-namespaces", "A", false, "ImageCatalogs in every namespace")
	return cmd
}

func writeCatalog(w io.Writer, cat *catalog.Catalog) {
	name := cat.Name
	if cat.Namespace != "" {
		name = cat.Namespace + "/" + cat.Name
	}
	fmt.Fprintf(w, "%s %s\n", cat.Kind, name)
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  MAJOR\tVERSION\tPINNED\tIMAGE\tUSED BY")
	for _, im := range cat.Images {
		var users []string
		for _, u := range cat.Users {
			if u.Kind == "Cluster" && u.Major == im.Major {
				users = append(users, u.Namespace+"/"+u.Name)
			}
		}
		pinned := "no"
		if im.Pinned {
			pinned = "yes"
		}
		fmt.Fprintf(tw, "  %d\t%s\t%s\t%s\t%s\n", im.Major, orDash(im.Version), pinned, im.Image, orDash(strings.Join(users, ", ")))
	}
	for _, ci := range cat.Components {
		var users []string
		for _, u := range cat.Users {
			if u.Kind == "Pooler" && u.Key == ci.Key {
				users = append(users, u.Namespace+"/"+u.Name)
			}
		}
		fmt.Fprintf(tw, "  %s\t-\t-\t%s\t%s\n", ci.Key, ci.Image, orDash(strings.Join(users, ", ")))
	}
	tw.Flush()
}

func newCatalogShowCommand(g *globalOptions) *cobra.Command {
	var (
		namespace   string
		clusterWide bool
	)
	cmd := &cobra.Command{
		Use:   "show CATALOG",
		Short: "Show one catalog and who uses it",
		Example: `  cnpg-admin catalog show postgresql -n db
  cnpg-admin catalog show postgresql --cluster-wide`,
		Args: cobra.ExactArgs(1),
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
			cat, err := catalog.Get(cmd.Context(), clients.Client, catalog.Ref{Kind: catalogKind(clusterWide), Namespace: ns, Name: args[0]})
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, cat)
			}
			writeCatalog(cmd.OutOrStdout(), cat)
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the ImageCatalog (default: the context's namespace)")
	cmd.Flags().BoolVar(&clusterWide, "cluster-wide", false, "a ClusterImageCatalog instead of an ImageCatalog")
	return cmd
}

func newCatalogCreateCommand(g *globalOptions) *cobra.Command {
	var (
		namespace          string
		clusterWide        bool
		images, components []string
		fl                 changeFlags
	)
	cmd := &cobra.Command{
		Use:   "create CATALOG --image MAJOR=IMAGE...",
		Short: "Create an image catalog",
		Long: `Create an ImageCatalog (or, with --cluster-wide, a ClusterImageCatalog) with
one image per PostgreSQL major (at most 8) and optional component images.
Pin images by digest (image:tag@sha256:...) so the catalog rolls out exactly
what you tested; a tag alone gets a warning.`,
		Example: `  cnpg-admin catalog create postgresql -n db \
    --image 18=ghcr.io/cloudnative-pg/postgresql:18.1-system-trixie \
    --image 17=ghcr.io/cloudnative-pg/postgresql:17.7-system-trixie \
    --component pgbouncer=ghcr.io/cloudnative-pg/pgbouncer:1.25.1`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req := catalog.Request{Ref: catalog.Ref{Kind: catalogKind(clusterWide), Name: args[0]}, Action: "create",
				Images: map[int]string{}, Components: map[string]string{}}
			for _, v := range images {
				m, img, ok := strings.Cut(v, "=")
				major, err := strconv.Atoi(strings.TrimSpace(m))
				if !ok || err != nil {
					return fmt.Errorf("--image %q: write it as MAJOR=IMAGE, such as 18=ghcr.io/cloudnative-pg/postgresql:18.1", v)
				}
				if _, dup := req.Images[major]; dup {
					return fmt.Errorf("--image: major %d given twice", major)
				}
				req.Images[major] = img
			}
			for _, v := range components {
				k, img, ok := strings.Cut(v, "=")
				if !ok {
					return fmt.Errorf("--component %q: write it as KEY=IMAGE, such as pgbouncer=ghcr.io/cloudnative-pg/pgbouncer:1.25.1", v)
				}
				req.Components[k] = img
			}
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return catalog.Plan(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the ImageCatalog (default: the context's namespace)")
	f.BoolVar(&clusterWide, "cluster-wide", false, "create a ClusterImageCatalog, usable from every namespace")
	f.StringArrayVar(&images, "image", nil, "MAJOR=IMAGE (repeatable)")
	f.StringArrayVar(&components, "component", nil, "KEY=IMAGE, such as pgbouncer=... (repeatable)")
	fl.register(cmd, "creating")
	return cmd
}

func newCatalogEntryCommand(g *globalOptions, action, use, short string, nargs int) *cobra.Command {
	var (
		namespace   string
		clusterWide bool
		fl          changeFlags
	)
	cmd := &cobra.Command{
		Use: use, Short: short, Args: cobra.ExactArgs(nargs),
		Example: map[string]string{
			"set":              "  cnpg-admin catalog set postgresql 18 ghcr.io/cloudnative-pg/postgresql:18.2-system-trixie -n db",
			"remove":           "  cnpg-admin catalog remove postgresql 16 -n db",
			"set-component":    "  cnpg-admin catalog set-component postgresql pgbouncer ghcr.io/cloudnative-pg/pgbouncer:1.25.2 --cluster-wide",
			"remove-component": "  cnpg-admin catalog remove-component postgresql pgbouncer -n db",
			"delete":           "  cnpg-admin catalog delete postgresql -n db",
		}[action],
		RunE: func(cmd *cobra.Command, args []string) error {
			req := catalog.Request{Ref: catalog.Ref{Kind: catalogKind(clusterWide), Name: args[0]}, Action: action}
			switch action {
			case "set", "remove":
				m, err := strconv.Atoi(args[1])
				if err != nil {
					return fmt.Errorf("major %q: give a whole number such as 18", args[1])
				}
				req.Major = m
			case "set-component", "remove-component":
				req.Key = args[1]
			}
			if nargs == 3 {
				req.Image = args[2]
			}
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return catalog.Plan(ctx, c.Client, r)
			})
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the ImageCatalog (default: the context's namespace)")
	cmd.Flags().BoolVar(&clusterWide, "cluster-wide", false, "a ClusterImageCatalog instead of an ImageCatalog")
	fl.register(cmd, "changing")
	return cmd
}

func newCatalogUseCommand(g *globalOptions) *cobra.Command {
	var (
		namespace   string
		clusterWide bool
		fl          changeFlags
	)
	cmd := &cobra.Command{
		Use:   "use CATALOG --cluster CLUSTER",
		Short: "Take a cluster's image from a catalog instead of spec.imageName, keeping its major",
		Long: `Replace a cluster's spec.imageName with spec.imageCatalogRef pointing at the
catalog's entry for the major the cluster runs. If the catalog's image
differs from the running one, every instance restarts on it, one at a
time. You are asked to type the cluster name.`,
		Example: `  cnpg-admin catalog use postgresql --cluster pg-main -n db
  cnpg-admin catalog use fleet --cluster pg-main --cluster-wide`,
		Args: cobra.ExactArgs(1),
	}
	var clusterName string
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if clusterName == "" {
			return fmt.Errorf("--cluster is required")
		}
		return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
			return catalog.PlanUse(ctx, c.Client, catalog.UseRequest{Namespace: ns, Cluster: clusterName,
				Catalog: catalog.Ref{Kind: catalogKind(clusterWide), Name: args[0]}})
		})
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	cmd.Flags().StringVarP(&clusterName, "cluster", "c", "", "the cluster to move onto the catalog")
	cmd.Flags().BoolVar(&clusterWide, "cluster-wide", false, "a ClusterImageCatalog instead of an ImageCatalog")
	fl.register(cmd, "changing")
	return cmd
}
