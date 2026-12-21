package cli

import (
	"fmt"
	"io"
	"maps"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/operator"
	"github.com/pscsmoke/cnpg-admin/internal/core/otel"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

func newOperatorCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "operator",
		Short: "Show the installed CloudNativePG operator and write its install or upgrade manifest",
	}
	cmd.AddCommand(newOperatorStatusCommand(g), newOperatorManifestCommand(g))
	return cmd
}

func newOperatorStatusCommand(g *globalOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the installed operator: version, support, settings, and the clusters it manages",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			kc, err := singleContext(g, cmd.CommandPath())
			if err != nil {
				return err
			}
			clients, err := g.loader().Connect(kc)
			if err != nil {
				return err
			}
			in := operator.Inspect(cmd.Context(), clients.Client, time.Now())
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, in)
			}
			writeInstalled(cmd.OutOrStdout(), clients.Context, in)
			return nil
		},
	}
}

func writeInstalled(w io.Writer, kubeContext string, in *operator.Installed) {
	fmt.Fprintf(w, "CloudNativePG operator (context %s)\n", kubeContext)
	if !in.Found {
		fmt.Fprintf(w, "  Not found: %s\n", in.Error)
		return
	}
	row := func(k, v string) { fmt.Fprintf(w, "  %-14s %s\n", k, v) }
	row("Version", in.Version+"  ("+in.Status.Text+")")
	if in.Namespace != "" {
		row("Deployment", in.Namespace+"/"+in.Name)
		row("Replicas", strconv.Itoa(int(in.Replicas)))
		row("Image", in.Image)
	}
	if in.ManagedBy != "" {
		row("Installed by", in.ManagedBy)
	}
	watch := in.Config[operator.KeyWatchNamespace]
	if watch == "" {
		watch = "all namespaces"
	}
	row("Watches", watch)
	inPlace := "off (an upgrade rolls every cluster)"
	if strings.EqualFold(in.Config[operator.KeyInPlaceUpdates], "true") {
		inPlace = "on"
	}
	row("In-place upd.", inPlace)
	if in.OTel != nil {
		row("Log export", in.OTel.Endpoint+" ("+orDash(in.OTel.Protocol)+")")
	} else {
		row("Log export", "off")
	}
	if in.Clusters.Error != "" {
		row("Clusters", "could not list: "+in.Clusters.Error)
	} else {
		row("Clusters", fmt.Sprintf("%d (%d supervised, %d single-instance)", in.Clusters.Total, len(in.Clusters.Supervised), len(in.Clusters.SingleInstance)))
	}
	for _, n := range in.Notes {
		fmt.Fprintln(w, "  Note: "+n)
	}
}

func newOperatorManifestCommand(g *globalOptions) *cobra.Command {
	var (
		version, namespace, fromFile, outFile string
		replicas                              int32
		watch                                 []string
		controlPlane, offline, noOTel         bool
		inPlace                               string
		o                                     otel.Settings
	)
	cmd := &cobra.Command{
		Use:     "manifest",
		Aliases: []string{"install", "upgrade", "generate"},
		Short:   "Write the manifest that installs or upgrades the operator (like kubectl cnpg install generate)",
		Long: `Write the CloudNativePG release manifest (cnpg-X.Y.Z.yaml from the GitHub
release), changed as asked, and say what applying it does. Nothing is
applied: review it, then run the kubectl command shown.

Upgrade: when the context already runs the operator, its namespace,
replicas, control-plane placement, operator ConfigMap and log export
settings are kept unless a flag changes them, and the summary lists the
clusters that roll, wait for a supervised switchover or restart their only
instance, and the release notes of every minor version crossed. --offline
skips reading the cluster.

The operator ConfigMap (` + operator.ConfigName + `) is written when any
setting is passed or found: --watch-namespace and --in-place-updates. With
in-place updates on, an upgrade replaces the instance manager without
restarting PostgreSQL.

--otel-endpoint sends the operator's own logs to an OpenTelemetry Collector
(CloudNativePG 1.31+). For the clusters and poolers, see
"cnpg-admin cluster otel set" and "cnpg-admin pooler otel set".

The YAML goes to standard output (or --file); the summary to standard error.`,
		Example: `  # Upgrade the installed operator to the newest 1.31 release
  cnpg-admin operator manifest --version 1.31 > cnpg.yaml

  # A fresh install that watches two namespaces, with 2 replicas
  cnpg-admin operator manifest --offline --watch-namespace db,dr --replicas 2 -f cnpg.yaml

  # Upgrade without rolling the clusters, and export the operator's logs
  cnpg-admin operator manifest --in-place-updates=true --otel-endpoint https://otel.observability.svc:4318 > cnpg.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			errOut := cmd.ErrOrStderr()
			opts := operator.Options{Namespace: namespace, Replicas: replicas, ControlPlane: controlPlane}

			var in *operator.Installed
			kubeContext := ""
			if !offline {
				kc, err := singleContext(g, cmd.CommandPath())
				if err != nil {
					return err
				}
				clients, err := g.loader().Connect(kc)
				if err != nil {
					fmt.Fprintf(errOut, "Not reading the installed operator (%v); writing a fresh install. Pass --offline to skip this.\n", err)
				} else {
					kubeContext = clients.Context
					in = operator.Inspect(ctx, clients.Client, time.Now())
				}
			}
			if in != nil && in.Found {
				if opts.Namespace == "" {
					opts.Namespace = in.Namespace
				}
				if opts.Replicas == 0 && in.Replicas > 1 {
					opts.Replicas = in.Replicas
				}
				if !cmd.Flags().Changed("control-plane") {
					opts.ControlPlane = in.ControlPlane
				}
				if len(in.Config) > 0 {
					opts.Config = maps.Clone(in.Config)
				}
				if in.OTel != nil && o.Endpoint == "" && !noOTel {
					opts.OTel = in.OTel
				}
			}
			if cmd.Flags().Changed("watch-namespace") {
				if opts.Config == nil {
					opts.Config = map[string]string{}
				}
				if len(watch) == 0 {
					delete(opts.Config, operator.KeyWatchNamespace)
				} else {
					opts.Config[operator.KeyWatchNamespace] = strings.Join(watch, ",")
				}
			}
			if inPlace != "" {
				b, err := strconv.ParseBool(inPlace)
				if err != nil {
					return fmt.Errorf("--in-place-updates takes true or false")
				}
				if opts.Config == nil {
					opts.Config = map[string]string{}
				}
				opts.Config[operator.KeyInPlaceUpdates] = strconv.FormatBool(b)
			}
			if o.Endpoint != "" {
				opts.OTel = &o
			}
			if noOTel {
				if o.Endpoint != "" {
					return fmt.Errorf("pass --otel-endpoint or --no-otel, not both")
				}
				opts.OTel = nil
			}
			if opts.OTel != nil {
				warns, err := opts.OTel.Check()
				if err != nil {
					return err
				}
				defer func() {
					for _, w := range warns {
						fmt.Fprintln(errOut, "  ! "+w)
					}
				}()
			}

			var raw []byte
			var note string
			var err error
			if fromFile != "" {
				if raw, err = os.ReadFile(fromFile); err != nil {
					return err
				}
				if version == "" {
					version = "the file's version"
				}
			} else {
				if version, note, err = operator.ResolveVersion(ctx, nil, version); err != nil {
					return err
				}
				if raw, err = operator.Fetch(ctx, nil, version); err != nil {
					return err
				}
			}
			res, err := operator.Generate(raw, opts)
			if err != nil {
				return err
			}
			if fromFile != "" {
				version = strings.TrimPrefix(res.Image[strings.LastIndex(res.Image, ":")+1:], "v")
			}
			u := operator.PlanUpgrade(in, version, opts, time.Now())
			if outFile != "" {
				if err := os.WriteFile(outFile, res.YAML, 0o644); err != nil {
					return err
				}
				u.Apply[0] = "kubectl apply --server-side --force-conflicts -f " + outFile
			} else if _, err := cmd.OutOrStdout().Write(res.YAML); err != nil {
				return err
			}
			writeUpgrade(errOut, kubeContext, u, res, note)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&version, "version", "", "release (1.31.0) or minor line (1.31, newest patch); default: the newest release")
	f.StringVarP(&namespace, "namespace", "n", "", "namespace to install into (default: the installed operator's, or "+operator.DefaultNamespace+")")
	f.Int32Var(&replicas, "replicas", 0, "operator replicas (default: the installed operator's, or 1)")
	f.StringSliceVar(&watch, "watch-namespace", nil, "namespaces the operator watches, comma-separated (empty: all)")
	f.BoolVar(&controlPlane, "control-plane", false, "run the operator on control-plane nodes")
	f.StringVar(&inPlace, "in-place-updates", "", "true: upgrade the instance manager without restarting PostgreSQL; false: roll the clusters")
	f.StringVar(&o.Endpoint, "otel-endpoint", "", "send the operator's logs to this OTLP collector URL")
	f.StringVar(&o.Protocol, "otel-protocol", "", "grpc or http/protobuf (default http/protobuf)")
	f.StringVar(&o.HeadersSecret, "otel-headers-secret", "", "Secret in the operator namespace with OTEL_EXPORTER_OTLP_HEADERS")
	f.StringVar(&o.CASecret, "otel-ca-secret", "", "Secret in the operator namespace with the collector's ca.crt")
	f.BoolVar(&noOTel, "no-otel", false, "drop the installed operator's log export settings")
	f.StringVar(&fromFile, "from-file", "", "customise this release manifest instead of downloading one (air-gapped)")
	f.StringVarP(&outFile, "file", "f", "", "write the manifest to this file instead of standard output")
	f.BoolVar(&offline, "offline", false, "do not read the installed operator; write a fresh install")
	return cmd
}

func writeUpgrade(w io.Writer, kubeContext string, u operator.Upgrade, res *operator.Result, note string) {
	where := ""
	if kubeContext != "" {
		where = " in context " + kubeContext
	}
	switch u.Kind {
	case "install":
		fmt.Fprintf(w, "Install CloudNativePG %s%s\n", u.To, where)
	case "reapply":
		fmt.Fprintf(w, "Reapply CloudNativePG %s%s (already installed)\n", u.To, where)
	default:
		fmt.Fprintf(w, "%s CloudNativePG %s to %s%s\n", strings.ToUpper(u.Kind[:1])+u.Kind[1:], u.From, u.To, where)
	}
	fmt.Fprintf(w, "  Image: %s; %d objects (%d CRDs)\n", res.Image, total(res.Kinds), res.Kinds["CustomResourceDefinition"])
	if note != "" {
		fmt.Fprintln(w, "  Note: "+note)
	}
	for _, n := range u.Notes {
		fmt.Fprintln(w, "  - "+n)
	}
	for _, n := range u.Warnings {
		fmt.Fprintln(w, "  ! "+n)
	}
	if len(u.ReleaseNotes) > 0 {
		fmt.Fprintln(w, "  Read the release notes first:")
		for _, r := range u.ReleaseNotes {
			fmt.Fprintln(w, "    "+r)
		}
	}
	fmt.Fprintln(w, "  Apply with:")
	for _, a := range u.Apply {
		fmt.Fprintln(w, "    "+a)
	}
}

func total(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}
