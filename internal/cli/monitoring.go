package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/monitoring"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

// ErrMonitoring is returned when monitoring check finds instances without
// metrics; main exits 3.
var ErrMonitoring = errors.New("monitoring check failed")

func newMonitoringCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "monitoring",
		Short: "Get CNPG metrics into Prometheus, Azure Monitor or Amazon Managed Prometheus, and check they arrive",
	}
	cmd.AddCommand(newMonitoringSetupCommand(g), newMonitoringCheckCommand(g))
	return cmd
}

func newMonitoringSetupCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		all       bool
		apply     bool
		fl        changeFlags
		labels    []string
		req       monitoring.Request
		target    string
		interval  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "setup [CLUSTER...]",
		Short: "Write the PodMonitor or OpenTelemetry Collector that sends CNPG metrics to a backend",
		Long: `Write the configuration that gets each instance's metrics (port 9187) into a
metrics backend, with the namespace and pod labels cnpg-admin reads them by.

Targets:
  podmonitor     A Prometheus Operator PodMonitor per cluster
                 (kube-prometheus-stack and the like).
  azure          An azmonitoring.coreos.com PodMonitor per cluster, for the
                 AKS Azure Monitor metrics add-on.
  otel           An OpenTelemetry Collector Deployment that scrapes the
                 clusters and remote-writes to Prometheus or Amazon Managed
                 Prometheus (SigV4), for EKS or anywhere. Needs --remote-write.
  scrape-config  A Prometheus scrape_configs block, for a Prometheus without
                 the operator or an AMP managed scraper.

The default target is azure when the AKS add-on's CRD is installed, else
podmonitor when the Prometheus Operator's is, else scrape-config. Exporter
TLS (.spec.monitoring.tls.enabled) is handled per cluster; the scrape
interval follows the clusters' metricsQueriesTTL (30s by default).

Without --apply it prints the YAML, to review or commit to Git; notes about
steps left to do go to stderr. With --apply it creates the objects after an
API server dry run, and updates ones an earlier run wrote; it never touches
objects of the same name that cnpg-admin did not write.

Then check that metrics arrive with: cnpg-admin monitoring check`,
		Example: `  cnpg-admin monitoring setup pg-main -n db
  cnpg-admin monitoring setup -n db --target podmonitor --label release=kube-prometheus-stack --apply
  cnpg-admin monitoring setup -A --target otel \
      --remote-write https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1234/api/v1/remote_write \
      --role-arn arn:aws:iam::123456789012:role/cnpg-otel --apply
  cnpg-admin monitoring setup -A --target azure > cnpg-podmonitors.yaml`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if all && (namespace != "" || len(args) > 0) {
				return errors.New("-A covers every cluster; leave out -n and cluster names")
			}
			req.Clusters = args
			req.Target = monitoring.Target(target)
			req.Interval = interval
			if interval != 0 && interval < 5*time.Second {
				return errors.New("--interval must be at least 5s")
			}
			var err error
			if req.Labels, err = parseLabels(labels); err != nil {
				return err
			}
			prepare := func(ctx context.Context, clients *kube.Clients, ns string) (*monitoring.Setup, error) {
				req.Namespace = ns
				if all {
					req.Namespace = ""
				}
				s, _, err := monitoring.Prepare(ctx, clients.Client, clients.Discovery, req)
				return s, err
			}
			if apply {
				return runChange(cmd, g, namespace, fl, func(ctx context.Context, clients *kube.Clients, ns string) (*change.Plan, error) {
					s, err := prepare(ctx, clients, ns)
					if err != nil {
						return nil, err
					}
					p, err := monitoring.PlanApply(ctx, clients.Client, s)
					if err != nil {
						return nil, err
					}
					if s.QueryURL != "" {
						p.Warnings = append(p.Warnings, "Read the metrics back with: cnpg-admin metrics --metrics-url "+s.QueryURL)
					}
					return p, nil
				})
			}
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
			s, err := prepare(cmd.Context(), clients, ns)
			if err != nil {
				return err
			}
			out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
			if f == output.JSON {
				return output.Render(out, f, map[string]any{"context": clients.Context, "setup": s})
			}
			// The first file is the manifests or the scrape config; the
			// Collector's config is already inside its ConfigMap.
			fmt.Fprint(out, s.Files[0].Content)
			writeSetupNotes(errOut, clients.Context, s)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the clusters (default: the context's)")
	f.BoolVarP(&all, "all-namespaces", "A", false, "every cluster in every namespace, including ones created later (otel, scrape-config)")
	f.StringVar(&target, "target", "", "podmonitor, azure, otel or scrape-config (default: from what the cluster runs)")
	f.DurationVar(&interval, "interval", 0, "scrape interval (default: the clusters' metricsQueriesTTL, at least 30s)")
	f.StringArrayVar(&labels, "label", nil, "KEY=VALUE label for every object, such as the one your Prometheus selects PodMonitors by; repeatable")
	f.StringVar(&req.RemoteWrite, "remote-write", "", "otel: remote-write URL (Prometheus /api/v1/write or AMP .../api/v1/remote_write)")
	f.StringVar(&req.Region, "region", "", "otel: AWS region for AMP (default: from the URL)")
	f.StringVar(&req.RoleARN, "role-arn", "", "otel: IAM role for the Collector's ServiceAccount (EKS IRSA)")
	f.StringVar(&req.TokenSecret, "token-secret", "", "otel: Secret (key token) in the Collector's namespace with a bearer token for Prometheus remote write")
	f.StringVar(&req.CollectorNamespace, "collector-namespace", monitoring.DefaultCollectorNamespace, "otel: namespace for the Collector")
	f.StringVar(&req.Image, "image", monitoring.DefaultCollectorImage, "otel: Collector image")
	f.BoolVar(&req.VolumeStats, "volume-stats", false, "otel: also scrape kubelet volume stats for volume usage (grants get on nodes/proxy)")
	f.BoolVar(&apply, "apply", false, "create the objects in the cluster instead of printing them")
	fl.register(cmd, "creating")
	return cmd
}

func parseLabels(in []string) (map[string]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	for _, l := range in {
		k, v, ok := strings.Cut(l, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("--label %q must be KEY=VALUE", l)
		}
		out[k] = v
	}
	return out, nil
}

func writeSetupNotes(w io.Writer, kubeContext string, s *monitoring.Setup) {
	names := make([]string, len(s.Clusters))
	for i, c := range s.Clusters {
		names[i] = c.Namespace + "/" + c.Name
	}
	fmt.Fprintf(w, "Monitoring setup (%s) for %s in context %s, scraping every %s.\n", s.Target, strings.Join(names, ", "), kubeContext, s.Interval)
	for _, n := range s.Notes {
		fmt.Fprintf(w, "Note: %s\n", n)
	}
	if len(s.Objects) > 0 {
		fmt.Fprintln(w, "Apply with --apply, or pipe this output to kubectl apply -f -.")
	}
	if s.QueryURL != "" {
		fmt.Fprintf(w, "Read the metrics back with: cnpg-admin metrics --metrics-url %s\n", s.QueryURL)
	}
}

func newMonitoringCheckCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		all       bool
	)
	cmd := &cobra.Command{
		Use:   "check [CLUSTER...]",
		Short: "Check that the metrics backend has every instance's metrics",
		Long: `Read every instance's metrics from where cnpg-admin reads them (the backend
from --metrics-url or the settings file, else each exporter through the API
server) and report instances with no metrics, PostgreSQL not answering the
exporter, and missing volume stats. Exits 3 when any instance has no metrics.`,
		Example: `  cnpg-admin monitoring check -n db
  cnpg-admin monitoring check -A --metrics-url http://prometheus.monitoring:9090`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if all && (namespace != "" || len(args) > 0) {
				return errors.New("-A covers every cluster; leave out -n and cluster names")
			}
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
			if all {
				ns = ""
			}
			ctx := cmd.Context()
			clusters, err := monitoring.ReadClusters(ctx, clients.Client, ns, args)
			if err != nil {
				return err
			}
			src, err := g.metricsSource(ctx, clients)
			if err != nil {
				return err
			}
			r := monitoring.Check(ctx, src, clusters)
			out := cmd.OutOrStdout()
			if f != output.Table {
				if err := output.Render(out, f, map[string]any{"context": clients.Context, "check": r}); err != nil {
					return err
				}
			} else {
				writeCheck(out, clients.Context, r)
			}
			if !r.OK {
				return fmt.Errorf("%w: some instances have no metrics", ErrMonitoring)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the clusters (default: the context's)")
	cmd.Flags().BoolVarP(&all, "all-namespaces", "A", false, "every cluster in every namespace")
	return cmd
}

func writeCheck(w io.Writer, kubeContext string, r monitoring.Report) {
	from := r.Source.Kind
	if r.Source.URL != "" {
		from += " " + r.Source.URL
	}
	fmt.Fprintf(w, "Metrics source: %s (context %s)\n", from, kubeContext)
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	backend := r.Source.Kind != "exporter"
	head := "NAMESPACE\tCLUSTER\tINSTANCE\tMETRICS\tPOSTGRES"
	if backend {
		head += "\tVOLUME STATS"
	}
	fmt.Fprintln(tw, head)
	for _, i := range r.Instances {
		metricsCol, pg := "found", "up"
		switch {
		case i.Error != "":
			metricsCol, pg = "error", "-"
		case !i.Found:
			metricsCol, pg = "missing", "-"
		case !i.Up:
			pg = "down"
		}
		line := fmt.Sprintf("%s\t%s\t%s\t%s\t%s", i.Namespace, i.Cluster, i.Pod, metricsCol, pg)
		if backend {
			line += "\t" + map[bool]string{true: "found", false: "missing"}[i.Volume]
		}
		fmt.Fprintln(tw, line)
	}
	tw.Flush()
	seen := map[string]bool{}
	for _, i := range r.Instances {
		if i.Error != "" && !seen[i.Error] {
			seen[i.Error] = true
			fmt.Fprintf(w, "Error: %s\n", i.Error)
		}
	}
	for _, h := range r.Hints {
		fmt.Fprintf(w, "Hint: %s\n", h)
	}
}
