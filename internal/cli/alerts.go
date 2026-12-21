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
	"sigs.k8s.io/yaml"

	"github.com/pscsmoke/cnpg-admin/internal/core/alerts"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

// ErrAlerts is returned when alerts list --fail-on finds alerts at or above
// the level.
var ErrAlerts = errors.New("alerts are firing")

func newAlertsCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "alerts",
		Aliases: []string{"alert"},
		Short:   "Write Prometheus alert rules for the clusters, and list the alerts that fire",
		Long: `Alert rules for CloudNativePG: instance down, no standby streaming, replication
lag, WAL archiving stuck or failing, backup too old, volume almost full,
connections near max_connections, long transactions, inactive slots holding
WAL, and transaction ID wraparound. Each rule is scoped to the clusters it
was written for, and every alert carries namespace and cnpg_cluster labels
for Alertmanager routing.

"alerts rules" prints or applies them (PrometheusRule objects, or a plain
rules file); "alerts list" reads the firing ones back from the metrics
backend.`,
	}
	cmd.AddCommand(newAlertsRulesCommand(g), newAlertsListCommand(g))
	return cmd
}

func newAlertsRulesCommand(g *globalOptions) *cobra.Command {
	var (
		namespace, format         string
		all, apply                bool
		alertLabels, objectLabels []string
		only                      []string
		fl                        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "rules [CLUSTER...]",
		Short: "Print or apply the alert rules for clusters",
		Long: `Write alert rules for the clusters named, every cluster in the namespace, or
every cluster (-A).

--format prometheusrule (default) prints a PrometheusRule per namespace for
the Prometheus Operator; --apply creates or updates them in the cluster.
--format rules prints a plain Prometheus rules file, for a Prometheus without
the operator or Amazon Managed Prometheus (aws amp create-rule-groups-namespace).
Azure Monitor managed Prometheus takes rule groups as Azure resources: convert
the rules file with Azure's az-prom-rules-converter.

The rules match clusters by name, so write them again after creating
clusters or changing instance counts. --alert-label adds labels to every
alert, for Alertmanager routing (team=dba).`,
		Example: `  cnpg-admin alerts rules -n db
  cnpg-admin alerts rules -A --apply --alert-label team=dba
  cnpg-admin alerts rules pg-main -n db --format rules > cnpg-rules.yaml
  cnpg-admin alerts rules -n db --only CNPGVolumeFull,CNPGInstanceDown`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if all && (namespace != "" || len(args) > 0) {
				return errors.New("-A covers every cluster; leave out -n and cluster names")
			}
			if format != "prometheusrule" && format != "rules" {
				return fmt.Errorf("--format %q: use prometheusrule or rules", format)
			}
			if apply && format != "prometheusrule" {
				return errors.New("--apply writes PrometheusRule objects; leave out --format rules")
			}
			req := alerts.Request{Clusters: args, Only: splitCSV(only)}
			var err error
			if req.AlertLabels, err = parseLabels(alertLabels); err != nil {
				return err
			}
			if req.ObjectLabels, err = parseLabels(objectLabels); err != nil {
				return err
			}
			prepare := func(ctx context.Context, clients *kube.Clients, ns string) (*alerts.Setup, error) {
				r := req
				r.Namespace = ns
				if all {
					r.Namespace = ""
				}
				return alerts.Prepare(ctx, clients.Client, r)
			}
			if apply {
				return runChange(cmd, g, namespace, fl, func(ctx context.Context, clients *kube.Clients, ns string) (*change.Plan, error) {
					s, err := prepare(ctx, clients, ns)
					if err != nil {
						return nil, err
					}
					return alerts.PlanApply(ctx, clients.Client, s)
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
			out := cmd.OutOrStdout()
			if f == output.JSON {
				return output.Render(out, f, map[string]any{"context": clients.Context, "rules": s})
			}
			if format == "rules" {
				b, err := yaml.Marshal(map[string]any{"groups": s.Groups})
				if err != nil {
					return err
				}
				_, err = out.Write(b)
				writeNotes(cmd.ErrOrStderr(), s.Notes[len(s.Notes)-2:])
				return err
			}
			for i, o := range s.Objects {
				if i > 0 {
					fmt.Fprintln(out, "---")
				}
				b, err := yaml.Marshal(o.Object)
				if err != nil {
					return err
				}
				out.Write(b)
			}
			writeNotes(cmd.ErrOrStderr(), s.Notes)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the clusters (default: the context's)")
	f.BoolVarP(&all, "all-namespaces", "A", false, "every cluster in every namespace")
	f.StringVar(&format, "format", "prometheusrule", "prometheusrule (Prometheus Operator objects) or rules (plain rules file)")
	f.StringArrayVar(&alertLabels, "alert-label", nil, "KEY=VALUE label on every alert, for Alertmanager routing; repeatable")
	f.StringArrayVar(&objectLabels, "object-label", nil, "KEY=VALUE label on the PrometheusRule objects (default: what your Prometheus selects rules by); repeatable")
	f.StringSliceVar(&only, "only", nil, "write only these alerts (comma-separated names)")
	f.BoolVar(&apply, "apply", false, "create or update the PrometheusRule objects instead of printing them")
	fl.register(cmd, "creating")
	return cmd
}

func splitCSV(in []string) []string {
	var out []string
	for _, s := range in {
		for _, p := range strings.Split(s, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func writeNotes(w io.Writer, notes []string) {
	for _, n := range notes {
		fmt.Fprintf(w, "Note: %s\n", n)
	}
}

func newAlertsListCommand(g *globalOptions) *cobra.Command {
	var (
		namespace, failOn string
		all               bool
	)
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls", "firing"},
		Short:   "List the CloudNativePG alerts that fire or are pending",
		Long: `Read the alerts that fire or are pending from the metrics backend (--metrics-url
or the settings file): the ALERTS series of the rules cnpg-admin writes
(source=cnpg-admin) and of CloudNativePG's own sample rules (CNPG*). The live
exporters do not evaluate rules, so this needs a backend whose rule evaluator
writes ALERTS (Prometheus, or Amazon Managed Prometheus with its ruler).

--fail-on warning or critical exits 3 when a firing alert is at or above that
severity, for scripts and CI.`,
		Example: `  cnpg-admin alerts list -A --metrics-url http://prometheus.monitoring:9090
  cnpg-admin alerts list -n db --fail-on critical`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if all && namespace != "" {
				return errors.New("-A covers every namespace; leave out -n")
			}
			switch failOn {
			case "", "warning", "critical":
			default:
				return fmt.Errorf("--fail-on %q: use warning or critical", failOn)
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
			var nss []string
			if !all {
				nss = []string{ns}
			}
			ctx := cmd.Context()
			src, err := g.metricsSource(ctx, clients)
			if err != nil {
				return err
			}
			as, err := alerts.Read(ctx, src, nss)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if f != output.Table {
				if err := output.Render(out, f, map[string]any{"context": clients.Context, "alerts": as}); err != nil {
					return err
				}
			} else {
				writeAlerts(out, as, time.Now())
			}
			c := alerts.Tally(as)
			if (failOn == "critical" && c.Critical > 0) || (failOn == "warning" && c.Critical+c.Warning > 0) {
				return fmt.Errorf("%w: %d critical, %d warning", ErrAlerts, c.Critical, c.Warning)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace (default: the context's)")
	cmd.Flags().BoolVarP(&all, "all-namespaces", "A", false, "every namespace")
	cmd.Flags().StringVar(&failOn, "fail-on", "", "exit 3 when a firing alert is at least this severe: warning or critical")
	return cmd
}

func writeAlerts(w io.Writer, as []alerts.Alert, now time.Time) {
	if len(as) == 0 {
		fmt.Fprintln(w, "No CloudNativePG alerts fire.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAMESPACE\tCLUSTER\tALERT\tSEVERITY\tSTATE\tSINCE\tSUMMARY")
	for _, a := range as {
		since := "-"
		if a.Since != nil {
			since = shortAge(now.Sub(*a.Since))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", a.Namespace, orDash(a.Cluster), a.Name, orDash(a.Severity), a.State, since, orDash(a.Summary))
	}
	tw.Flush()
	seen := map[string]bool{}
	for _, a := range as {
		if a.Check != "" && !seen[a.Check] && a.State == "firing" {
			seen[a.Check] = true
			fmt.Fprintf(w, "Look into it: %s\n", a.Check)
		}
	}
}

func shortAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
