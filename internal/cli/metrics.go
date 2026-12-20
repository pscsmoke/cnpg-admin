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

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

func newMetricsCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		all       bool
		watch     bool
		interval  time.Duration
		failOn    string
		window    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "metrics [CLUSTER]",
		Short: "Show live metrics: lag, connections, TPS, WAL archiving, slots, wraparound",
		Long: `Read each instance's metrics exporter (port 9187) through the Kubernetes
API server's pod proxy and grade the signals that matter: replication lag,
connections, transactions per second, WAL archiving, WAL waiting to archive,
WAL held by inactive slots, the longest transaction, transaction ID age,
cache hit ratio, deadlocks and temp file writes.

Nothing needs installing in the cluster; reading needs "get" on pods/proxy
in the cluster's namespace.

With a CLUSTER it prints every signal per instance; without, one line per
cluster. Rates (TPS, cache hit ratio, deadlocks, temp writes) need two
readings at least the exporter's cache TTL apart (30s by default), so they
appear from the second reading of --watch on.

--fail-on warning|critical exits 3 when any cluster is at that level or
worse, for use in monitoring scripts.`,
		Example: `  cnpg-admin metrics pg-main -n db
  cnpg-admin metrics pg-main -n db --watch
  cnpg-admin metrics -A --fail-on critical
  cnpg-admin metrics pg-main -n db -o json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			threshold, err := parseMetricsLevel(failOn)
			if err != nil {
				return err
			}
			if watch && interval < 5*time.Second {
				return fmt.Errorf("--interval must be at least 5s")
			}
			store := &metrics.Store{}
			w := cmd.OutOrStdout()
			if len(args) == 1 {
				kc, err := singleContext(g, cmd.CommandPath())
				if err != nil {
					return err
				}
				clients, ns, err := connectNamespace(g.loader(), kc, namespace)
				if err != nil {
					return err
				}
				col, err := newCollector(cmd.Context(), g, clients, store)
				if err != nil {
					return err
				}
				for {
					now := time.Now()
					snap, err := col.Collect(cmd.Context(), ns, args[0], now)
					if err != nil {
						return err
					}
					hist := col.Store.Since(metrics.Key(ns, args[0]), now.Add(-10*time.Minute))
					if window > 0 {
						if !col.Info().Ranges {
							return errors.New("--window needs a metrics backend (--metrics-url or the settings file); the live exporter keeps no history")
						}
						if hist, err = col.Range(cmd.Context(), ns, args[0], now.Add(-window), now, metrics.StepFor(window)); err != nil {
							return err
						}
					}
					if watch && f == output.Table {
						fmt.Fprint(w, "\033[H\033[2J")
					}
					if f != output.Table {
						err = output.Render(w, f, snap)
					} else {
						writeMetrics(w, clients.Context, snap, hist, !watch && window == 0)
					}
					if err != nil {
						return err
					}
					if !watch {
						return failMetrics(threshold, snap.Level)
					}
					if !sleep(cmd.Context(), interval) {
						return nil
					}
				}
			}
			for {
				rows, multi, err := listAcross(cmd, g, func(ctx context.Context, c *kube.Clients) ([]metricsRow, error) {
					ns, err := scopeNamespace(g, c.Context, namespace, all)
					if err != nil {
						return nil, err
					}
					list, err := cluster.List(ctx, c.Client, c.Context, cluster.ListOptions{Namespace: ns}, time.Now())
					if err != nil {
						return nil, err
					}
					col, err := newCollector(ctx, g, c, store)
					if err != nil {
						return nil, err
					}
					out := make([]metricsRow, 0, len(list))
					for _, s := range list {
						snap, err := col.Collect(ctx, s.Namespace, s.Name, time.Now())
						out = append(out, metricsRow{Context: c.Context, Namespace: s.Namespace, Name: s.Name, Snapshot: snap, Err: errString(err)})
					}
					return out, nil
				})
				if err != nil && len(rows) == 0 {
					return err
				}
				if watch && f == output.Table {
					fmt.Fprint(w, "\033[H\033[2J")
				}
				var view any = metricsTable{Items: rows, Multi: multi}
				if f != output.Table {
					view = append([]metricsRow{}, rows...)
				}
				if rerr := output.Render(w, f, view); rerr != nil {
					return rerr
				}
				if !watch {
					if err != nil {
						return err
					}
					worst := metrics.OK
					for _, r := range rows {
						worst = metrics.Worse(worst, r.level())
					}
					return failMetrics(threshold, worst)
				}
				if !sleep(cmd.Context(), interval) {
					return nil
				}
			}
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&namespace, "namespace", "n", "", "namespace (default: the context's)")
	fl.BoolVarP(&all, "all-namespaces", "A", false, "every namespace (without CLUSTER)")
	fl.BoolVarP(&watch, "watch", "w", false, "keep reading and redraw every --interval")
	fl.DurationVar(&interval, "interval", 15*time.Second, "time between readings with --watch")
	fl.DurationVar(&window, "window", 0, "with a CLUSTER and a metrics backend: show each signal's trend over this window, such as 24h")
	fl.StringVar(&failOn, "fail-on", "", "exit with status 3 if any cluster is at this level or worse: warning or critical")
	return cmd
}

func newCollector(ctx context.Context, g *globalOptions, c *kube.Clients, store *metrics.Store) (*metrics.Collector, error) {
	src, err := g.metricsSource(ctx, c)
	if err != nil {
		return nil, err
	}
	return &metrics.Collector{Source: src, Client: c.Client, Store: store, MinInterval: time.Second}, nil
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func parseMetricsLevel(s string) (metrics.Level, error) {
	switch s {
	case "":
		return metrics.Unknown, nil
	case "warning":
		return metrics.Warning, nil
	case "critical":
		return metrics.Critical, nil
	}
	return "", fmt.Errorf("--fail-on must be warning or critical, not %q", s)
}

// ErrMetrics is returned when metrics --fail-on trips; main exits 3.
var ErrMetrics = errors.New("metrics check failed")

func failMetrics(threshold, got metrics.Level) error {
	if threshold == metrics.Unknown || got.Rank() < threshold.Rank() {
		return nil
	}
	return fmt.Errorf("%w: at least one cluster is %s", ErrMetrics, got)
}

// metricsRow is one cluster in the fleet listing.
type metricsRow struct {
	Context   string            `json:"context"`
	Namespace string            `json:"namespace"`
	Name      string            `json:"name"`
	Snapshot  *metrics.Snapshot `json:"metrics,omitempty"`
	Err       string            `json:"error,omitempty"`
}

func (r metricsRow) level() metrics.Level {
	if r.Err != "" {
		return metrics.Critical
	}
	return r.Snapshot.Level
}

type metricsTable struct {
	Items []metricsRow
	Multi bool
}

func (t metricsTable) Headers() []string {
	h := []string{"NAMESPACE", "NAME", "STATUS", "LAG", "CONNECTIONS", "TPS", "ARCHIVING", "FINDINGS"}
	if t.Multi {
		h = append([]string{"CONTEXT"}, h...)
	}
	return h
}

func (t metricsTable) Rows() [][]string {
	out := make([][]string, 0, len(t.Items))
	for _, r := range t.Items {
		row := []string{r.Namespace, r.Name}
		if r.Err != "" {
			row = append(row, "UNREADABLE", "-", "-", "-", "-", r.Err)
		} else {
			s := r.Snapshot
			finding := "-"
			if len(s.Findings) > 0 {
				finding = s.Findings[0].Pod + ": " + s.Findings[0].Message
				if n := len(s.Findings) - 1; n > 0 {
					finding += fmt.Sprintf(" (+%d)", n)
				}
			}
			lag := value(s.Values, metrics.LagSeconds)
			if b, ok := s.Values[metrics.LagBytes]; ok {
				lag += " / " + metrics.Format(metrics.UnitBytes, b)
			}
			conns := value(s.Values, metrics.Connections)
			if pct, ok := s.Values[metrics.ConnectionsPct]; ok {
				conns += " (" + metrics.Format(metrics.UnitPercent, pct) + ")"
			}
			archiving := "-"
			if v, ok := s.Values[metrics.ArchiveFailing]; ok {
				archiving = map[bool]string{true: "FAILING", false: "ok"}[v >= 0.5]
			}
			row = append(row, strings.ToUpper(string(s.Level)), lag, conns, value(s.Values, metrics.TPS), archiving, finding)
		}
		if t.Multi {
			row = append([]string{r.Context}, row...)
		}
		out = append(out, row)
	}
	return out
}

func value(vals map[metrics.Signal]float64, s metrics.Signal) string {
	v, ok := vals[s]
	if !ok {
		return "-"
	}
	d, _ := metrics.Lookup(s)
	return metrics.Format(d.Unit, v)
}

// writeMetrics prints one cluster: a row per signal, a column per instance.
func writeMetrics(w io.Writer, kubeContext string, s *metrics.Snapshot, hist []*metrics.Snapshot, oneShot bool) {
	from := "pod exporters"
	if s.Source.Kind != "exporter" && s.Source.Kind != "" {
		from = s.Source.Kind + " " + s.Source.URL
	}
	fmt.Fprintf(w, "Metrics of %s/%s: %s  (context %s, %s, from %s)\n\n", s.Namespace, s.Cluster,
		strings.ToUpper(string(s.Level)), kubeContext, s.At.UTC().Format("15:04:05 UTC"), from)
	trend := len(hist) >= 2
	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	head := []string{"SIGNAL", "CLUSTER"}
	for _, in := range s.Instances {
		mark := ""
		if in.Role == "primary" {
			mark = " (primary)"
		}
		head = append(head, in.Pod+mark)
	}
	if trend {
		head = append(head, fmt.Sprintf("TREND (%s)", output.HumanDuration(hist[len(hist)-1].At.Sub(hist[0].At))))
	}
	fmt.Fprintln(tw, strings.Join(head, "\t"))
	for _, d := range metrics.Definitions {
		row := []string{d.Title, value(s.Values, d.Signal)}
		seen := false
		for _, in := range s.Instances {
			v, ok := in.Values[d.Signal]
			switch {
			case in.Error != "":
				row = append(row, "unreadable")
			case !ok:
				row = append(row, "-")
			default:
				seen = true
				cell := metrics.Format(d.Unit, v)
				if l := in.Levels[d.Signal]; l == metrics.Warning || l == metrics.Critical {
					cell += " !" + strings.ToUpper(string(l)[:1])
				}
				row = append(row, cell)
			}
		}
		if !seen && !d.Rate {
			continue // not exported by this cluster (custom or disabled queries)
		}
		if trend {
			row = append(row, metrics.Spark(hist, d.Signal, 40))
		}
		fmt.Fprintln(tw, strings.Join(row, "\t"))
	}
	_ = tw.Flush()
	if len(s.Findings) > 0 {
		fmt.Fprintln(w, "\nFindings:")
		for _, f := range s.Findings {
			fmt.Fprintf(w, "  %-8s %s: %s\n", f.Level, f.Pod, f.Message)
		}
	}
	if oneShot && !s.Source.Ranges {
		fmt.Fprintln(w, "\nRates need two readings at least 30s apart: use --watch for TPS, cache hit ratio, deadlocks and temp writes.")
	}
}
