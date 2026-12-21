package cli

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/inspect"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

func insightsRun(cmd *cobra.Command, g *globalOptions, namespace, cluster, instance string, each func(*kube.Clients, inspect.Runner, inspect.Options) error) error {
	fl := inspectFlags{namespace: namespace, cluster: cluster, instance: instance, skipObjects: true}
	return fl.run(cmd, g, each)
}

func newSessionsCommand(g *globalOptions) *cobra.Command {
	var (
		namespace, instance string
		all, idle, full     bool
		min                 time.Duration
	)
	cmd := &cobra.Command{
		Use:     "sessions CLUSTER",
		Aliases: []string{"activity", "locks"},
		Short:   "Show sessions, lock waits and long transactions (pg_stat_activity)",
		Long: `Show the client sessions of a cluster: who is connected, what runs, how long
each transaction has been open, and which sessions wait on another's lock.
Sessions that block others come first, with how many wait on them.

By default only the primary is read, and idle sessions and those under
--min are left out; blockers and blocked sessions are always shown.

Read-only: cancelling or terminating a session is a write and cnpg-admin
leaves it to psql (pg_cancel_backend, pg_terminate_backend).

` + inspectHow,
		Example: `  cnpg-admin cluster sessions pg-main -n db
  cnpg-admin cluster sessions pg-main --all-instances --min 5m
  cnpg-admin cluster sessions pg-main --idle -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			return insightsRun(cmd, g, namespace, args[0], instance, func(c *kube.Clients, run inspect.Runner, o inspect.Options) error {
				rep, err := inspect.ReadSessions(cmd.Context(), c.Client, run, inspect.SessionOptions{Options: o, AllInstances: all, Idle: idle, MinSeconds: min.Seconds()})
				if err != nil {
					return err
				}
				if f != output.Table {
					return output.Render(cmd.OutOrStdout(), f, rep)
				}
				writeSessions(cmd.OutOrStdout(), rep, full)
				for _, w := range rep.Warnings {
					fmt.Fprintln(cmd.ErrOrStderr(), "warning:", w)
				}
				return nil
			})
		},
	}
	fs := cmd.Flags()
	fs.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	fs.StringVar(&instance, "instance", "", "instance pod to read (default: the primary)")
	fs.BoolVar(&all, "all-instances", false, "read every running instance")
	fs.BoolVar(&idle, "idle", false, "include idle sessions")
	fs.DurationVar(&min, "min", time.Second, "only sessions whose transaction or query has run at least this long")
	fs.BoolVar(&full, "full", false, "show whole statements instead of the first line")
	return cmd
}

func secs(p *float64) string {
	if p == nil {
		return "-"
	}
	return shortAge(time.Duration(*p * float64(time.Second)))
}

func clip(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if max > 0 && len(s) > max {
		return s[:max-1] + "…"
	}
	return s
}

func writeSessions(w io.Writer, r *inspect.SessionReport, full bool) {
	fmt.Fprintf(w, "Sessions of %s/%s on %s: %d client sessions, %d waiting on a lock, longest transaction %s\n",
		r.Namespace, r.Cluster, strings.Join(r.Instances, ", "), r.Total, r.Blocked, shortAge(time.Duration(r.LongestXactSeconds*float64(time.Second))))
	for _, b := range r.Blockers {
		fmt.Fprintf(w, "Blocking: %s\n", b)
	}
	if len(r.Sessions) == 0 {
		fmt.Fprintln(w, "No sessions match (try --idle or a lower --min).")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "INSTANCE\tPID\tUSER\tDATABASE\tAPP\tSTATE\tWAIT\tXACT\tQUERY AGE\tBLOCKED BY\tBLOCKS\tQUERY")
	max := 60
	if full {
		max = 0
	}
	for _, s := range r.Sessions {
		wait := "-"
		if s.WaitType != "" {
			wait = s.WaitType + ":" + s.Wait
		}
		blocked := "-"
		if len(s.BlockedBy) > 0 {
			blocked = strings.Trim(strings.Join(strings.Fields(fmt.Sprint(s.BlockedBy)), ","), "[]")
		}
		blocks := "-"
		if s.Blocking > 0 {
			blocks = fmt.Sprint(s.Blocking)
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.Instance, s.PID, orDash(s.User), orDash(s.Database), orDash(s.Application),
			s.State, wait, secs(s.XactSeconds), secs(s.QuerySeconds), blocked, blocks, clip(s.Query, max))
	}
	tw.Flush()
}

func newStatementsCommand(g *globalOptions) *cobra.Command {
	var (
		namespace, instance, database, order string
		limit                                int
		full                                 bool
	)
	cmd := &cobra.Command{
		Use:     "statements CLUSTER",
		Aliases: []string{"top-queries", "pg-stat-statements"},
		Short:   "Show the heaviest statements (pg_stat_statements)",
		Long: `Show the statements that cost the most, from pg_stat_statements: calls, total
and mean time, rows, buffer reads and temporary files, and each one's share
of the time of those listed. --order picks total (default), mean, calls, io
or rows.

pg_stat_statements must be preloaded and created; when it is not, the
command says how (CloudNativePG does both once a pg_stat_statements.*
parameter is set). The statistics cover every database; --database names
the one where the extension is created when it is not "postgres" or the
bootstrap database.

` + inspectHow,
		Example: `  cnpg-admin cluster statements pg-main -n db
  cnpg-admin cluster statements pg-main --order mean --limit 10
  cnpg-admin cluster statements pg-main --instance pg-main-2   # a replica's own statistics`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			return insightsRun(cmd, g, namespace, args[0], instance, func(c *kube.Clients, run inspect.Runner, o inspect.Options) error {
				rep, err := inspect.TopStatements(cmd.Context(), c.Client, run, inspect.StatementOptions{Options: o, Database: database, Order: order, Limit: limit})
				if err != nil {
					return err
				}
				if f != output.Table {
					return output.Render(cmd.OutOrStdout(), f, rep)
				}
				writeStatements(cmd.OutOrStdout(), rep, full)
				return nil
			})
		},
	}
	fs := cmd.Flags()
	fs.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	fs.StringVar(&instance, "instance", "", "instance pod to read (default: the primary)")
	fs.StringVar(&database, "database", "", "database where pg_stat_statements is created (default: postgres, then the bootstrap database)")
	fs.StringVar(&order, "order", "total", "total, mean, calls, io or rows")
	fs.IntVar(&limit, "limit", 20, "how many statements (at most 200)")
	fs.BoolVar(&full, "full", false, "show whole statements instead of the first 80 characters")
	return cmd
}

func writeStatements(w io.Writer, r *inspect.StatementReport, full bool) {
	if !r.Available {
		fmt.Fprintln(w, strings.ReplaceAll(r.Hint, "CLUSTER", r.Cluster))
		return
	}
	fmt.Fprintf(w, "Top statements of %s/%s on %s by %s (pg_stat_statements in %s)\n", r.Namespace, r.Cluster, r.Instance, r.Order, r.Database)
	if len(r.Statements) == 0 {
		fmt.Fprintln(w, "No statements recorded yet.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SHARE\tCALLS\tTOTAL\tMEAN\tROWS\tREAD\tUSER\tDATABASE\tQUERY")
	max := 80
	if full {
		max = 0
	}
	for _, s := range r.Statements {
		fmt.Fprintf(tw, "%.1f%%\t%d\t%s\t%s\t%d\t%d\t%s\t%s\t%s\n", s.SharePct, s.Calls, ms(s.TotalMs), ms(s.MeanMs), s.Rows, s.BlocksRead,
			orDash(s.User), orDash(s.Database), clip(s.Query, max))
	}
	tw.Flush()
}

func ms(v float64) string {
	switch {
	case v < 1:
		return fmt.Sprintf("%.2fms", v)
	case v < 1000:
		return fmt.Sprintf("%.0fms", v)
	case v < 60000:
		return fmt.Sprintf("%.1fs", v/1000)
	case v < 3600000:
		return fmt.Sprintf("%.1fm", v/60000)
	}
	return fmt.Sprintf("%.1fh", v/3600000)
}
