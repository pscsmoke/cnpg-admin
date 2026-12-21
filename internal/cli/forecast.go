package cli

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/forecast"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

// parseWindow reads a duration that may also be whole days, such as 7d.
func parseWindow(s string) (time.Duration, error) {
	if d, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(d)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("window %q: use days such as 7d, or a duration such as 72h", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("window %q: use days such as 7d, or a duration such as 72h", s)
	}
	return d, nil
}

func newForecastCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		window    string
		failOn    string
	)
	cmd := &cobra.Command{
		Use:   "forecast CLUSTER",
		Short: "Forecast disk use: growth per day and days until each volume is full",
		Long: `Draw a straight line through each instance's volume use, the database size
and WAL size over the window, and say when each volume reaches 100%.

History comes from the metrics backend (--metrics-source prometheus, azure or
aws); the live exporter keeps none. Under 14 days is critical, under 30 a
warning. --fail-on exits with status 3 at that level, for scheduled checks.`,
		Example: `  cnpg-admin cluster forecast pg-main -n db --metrics-source prometheus --prometheus-url http://prometheus:9090
  cnpg-admin cluster forecast pg-main --window 30d --fail-on warning`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			win, err := parseWindow(window)
			if err != nil {
				return err
			}
			threshold, err := parseMetricsLevel(failOn)
			if err != nil {
				return err
			}
			if win > 31*24*time.Hour {
				return errors.New("window is at most 31d")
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
			col, err := newCollector(cmd.Context(), g, clients, &metrics.Store{})
			if err != nil {
				return err
			}
			now := time.Now()
			step := max(time.Hour, win/240)
			hist, err := col.Range(cmd.Context(), ns, args[0], now.Add(-win), now, step)
			if errors.Is(err, metrics.ErrNoRanges) {
				return errors.New("forecasting needs history: pass a metrics backend, such as --metrics-source prometheus --prometheus-url URL")
			}
			if err != nil {
				return err
			}
			res, err := forecast.Compute(ns, args[0], hist, win, now)
			if err != nil {
				return err
			}
			if f != output.Table {
				if err := output.Render(cmd.OutOrStdout(), f, res); err != nil {
					return err
				}
			} else {
				writeForecast(cmd.OutOrStdout(), res)
			}
			return failMetrics(threshold, res.Level)
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	cmd.Flags().StringVar(&window, "window", "7d", "history to draw the trend through, such as 7d or 72h (at most 31d)")
	cmd.Flags().StringVar(&failOn, "fail-on", "", "exit with status 3 at this level or worse: warning or critical")
	return cmd
}

func bytesWords(v float64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	i := 0
	for (v >= 1024 || v <= -1024) && i < len(units)-1 {
		v /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

func writeForecast(w io.Writer, r *forecast.Result) {
	fmt.Fprintf(w, "Disk forecast for %s/%s over the last %s\n\n", r.Namespace, r.Cluster, r.Window)
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "INSTANCE\tUSED\tPER DAY\tIN 30 DAYS\tFULL IN\tLEVEL")
	for _, v := range r.Volumes {
		full := "not growing"
		if v.DaysUntilFull != nil {
			full = fmt.Sprintf("%.0f days (%s)", *v.DaysUntilFull, v.FullAt.Local().Format("2006-01-02"))
		}
		fmt.Fprintf(tw, "%s\t%.1f%%\t%+.2f%%\t%.1f%%\t%s\t%s\n", v.Pod, v.UsedPct.Now, v.UsedPct.PerDay, v.UsedPct.In30Days, full, v.Level)
	}
	_ = tw.Flush()
	if d := r.Database; d != nil {
		fmt.Fprintf(w, "\nDatabases: %s, %s/day, %s in 30 days, %s in 90 days\n", bytesWords(d.Now), bytesWords(d.PerDay), bytesWords(d.In30Days), bytesWords(d.In90Days))
	}
	if d := r.WAL; d != nil {
		fmt.Fprintf(w, "WAL on disk: %s, %s/day\n", bytesWords(d.Now), bytesWords(d.PerDay))
	}
	for _, n := range r.Notes {
		fmt.Fprintf(w, "Note: %s\n", n)
	}
}
