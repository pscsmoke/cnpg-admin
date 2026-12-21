package cli

import (
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
	"github.com/pscsmoke/cnpg-admin/internal/core/pooler"
)

func newPoolerStatsCommand(g *globalOptions) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "stats POOLER",
		Aliases: []string{"top"},
		Short:   "Show PgBouncer pools and traffic: clients active and waiting, server connections, queries per second",
		Long: `Read each PgBouncer pod's exporter (port 9127, SHOW POOLS, STATS and LISTS)
through the Kubernetes API server's pod proxy, and sum it over the pods. It
needs "get" on pods/proxy, and nothing installed in the cluster.

Waiting clients mean the pool is full: every server connection is busy.
Raise default_pool_size ("cnpg-admin pooler edit --param") or find what holds
the connections.`,
		Example: `  cnpg-admin pooler stats pg-main-rw -n db
  cnpg-admin pooler stats pg-main-rw -n db -o json`,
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
			src := metrics.ProxySource{Kubernetes: clients.Kubernetes}
			s, err := pooler.ReadStats(cmd.Context(), clients.Client, src, ns, args[0], time.Now())
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, s)
			}
			writePoolerStats(cmd.OutOrStdout(), clients.Context, s)
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the pooler (default: the context's namespace)")
	return cmd
}

func writePoolerStats(w io.Writer, kubeContext string, s *pooler.Stats) {
	fmt.Fprintf(w, "Pooler %s/%s in front of %s (context %s), %s pooling\n", s.Namespace, s.Name, s.Cluster, kubeContext, s.PoolMode)
	t := s.Total
	fmt.Fprintf(w, "  Clients   %d connected (max %d per pod): %d active, %d waiting", s.Clients, s.MaxClients, t.ClientsActive, t.ClientsWaiting)
	if t.ClientsWaiting > 0 {
		fmt.Fprintf(w, " (oldest %.1fs)", t.MaxWait)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "  Servers   %d: %d active, %d idle, %d used (pool size %d per pod and database/user)\n", t.Servers(), t.ServersActive, t.ServersIdle, t.ServersUsed, s.PoolSize)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "\nPOD\tREADY\tCLIENTS\tWAITING\tERROR")
	for _, p := range s.Pods {
		fmt.Fprintf(tw, "%s\t%v\t%d\t%d\t%s\n", p.Pod, p.Ready, p.Clients, p.Waiting, orDash(p.Error))
	}
	if len(s.Pools) > 0 {
		fmt.Fprintln(tw, "\nDATABASE\tUSER\tCL ACTIVE\tCL WAITING\tSV ACTIVE\tSV IDLE\tSV USED\tMAX WAIT")
		for _, p := range s.Pools {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%d\t%d\t%.1fs\n", p.Database, p.User, p.ClientsActive, p.ClientsWaiting, p.ServersActive, p.ServersIdle, p.ServersUsed, p.MaxWait)
		}
	}
	if len(s.Databases) > 0 {
		fmt.Fprintln(tw, "\nDATABASE\tQUERIES/S\tXACTS/S\tAVG QUERY\tAVG XACT\tAVG WAIT\tIN\tOUT")
		for _, d := range s.Databases {
			fmt.Fprintf(tw, "%s\t%.1f\t%.1f\t%.1fms\t%.1fms\t%.1fms\t%s/s\t%s/s\n", d.Database, d.QPS, d.TPS, d.AvgQuery, d.AvgXact, d.AvgWait, bytesWord(d.RecvBps), bytesWord(d.SentBps))
		}
	}
	tw.Flush()
	for _, warn := range s.Warnings {
		fmt.Fprintln(w, "  ! "+warn)
	}
}

func bytesWord(b float64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1fGiB", b/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1fMiB", b/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1fKiB", b/(1<<10))
	}
	return fmt.Sprintf("%.0fB", b)
}
