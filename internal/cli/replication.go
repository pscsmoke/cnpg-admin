package cli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
	"github.com/pscsmoke/cnpg-admin/internal/core/support"
)

type replicationTable struct {
	items []cluster.Summary
	multi bool
}

func (t replicationTable) Headers() []string {
	h := []string{"NAMESPACE", "NAME", "LEVEL", "SYNC", "FAILOVER QUORUM", "DIVERGED", "FINDING"}
	if t.multi {
		h = append([]string{"CONTEXT"}, h...)
	}
	return h
}

func (t replicationTable) Rows() [][]string {
	rows := make([][]string, 0, len(t.items))
	for _, s := range t.items {
		r := s.Replication
		if r == nil {
			continue
		}
		div := "-"
		if len(r.Diverged) > 0 {
			names := make([]string, len(r.Diverged))
			for i, d := range r.Diverged {
				names[i] = d.Instance
			}
			div = strings.Join(names, ",")
		}
		finding := "-"
		if len(r.Problems) > 0 {
			finding = r.Problems[0]
		}
		row := []string{s.Namespace, s.Name, replLevelWord(r.Level), syncWords(r.Sync), r.Quorum.Headline(), div, finding}
		if t.multi {
			row = append([]string{s.Context}, row...)
		}
		rows = append(rows, row)
	}
	return rows
}

func replLevelWord(l string) string {
	if l == cluster.ReplCritical {
		return "CRITICAL"
	}
	return l
}

func syncWords(s *cluster.SyncSetting) string {
	if s == nil {
		return "async"
	}
	m := "quorum"
	if s.Method == "first" {
		m = "priority"
	}
	return m + " " + strconv.Itoa(s.Number)
}

func newReplicationCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		all       bool
		failOn    string
	)
	cmd := &cobra.Command{
		Use:     "replication [CLUSTER]",
		Aliases: []string{"quorum", "diverged"},
		Short:   "Show diverged replicas and whether the failover quorum allows a failover",
		Long: `Show what decides whether a standby can take over from the primary:

  - Diverged instances (CloudNativePG 1.31+): standbys that replayed WAL past
    the point where the primary's timeline forked from theirs. They can never
    follow the primary again, are fenced and are never promoted.
  - The failover quorum, when spec.postgresql.synchronous.failoverQuorum is
    on: the operator promotes a standby only when R + W > N, with N the
    potentially synchronous standbys, W the standbys each commit waits for
    and R those of the N that could be promoted now. R is worked out here
    from the instance states the operator reports.

Graded ok, warning (diverged instances, quorum unreadable) or critical
(failover blocked, or no instance can be promoted). Nothing is changed.
--fail-on warning|critical exits 3, for monitoring scripts.`,
		Example: `  cnpg-admin cluster replication -A
  cnpg-admin cluster replication pg-main -n db
  cnpg-admin cluster replication -A --fail-on critical -o json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			var threshold support.Level
			if failOn != "" {
				var ok bool
				if threshold, ok = support.ParseLevel(failOn); !ok {
					return fmt.Errorf("--fail-on must be warning or critical, not %q", failOn)
				}
			}
			now := time.Now()
			if len(args) == 1 {
				kc, err := singleContext(g, cmd.CommandPath())
				if err != nil {
					return err
				}
				clients, ns, err := connectNamespace(g.loader(), kc, namespace)
				if err != nil {
					return err
				}
				d, err := cluster.Get(cmd.Context(), clients.Client, clients.Context, ns, args[0], now)
				if err != nil {
					return err
				}
				if f != output.Table {
					err = output.Render(cmd.OutOrStdout(), f, d.Replication)
				} else {
					writeReplication(cmd.OutOrStdout(), d)
				}
				if err != nil {
					return err
				}
				return checkFail(threshold, replSupportLevel(d.Replication))
			}
			items, multi, err := listAcross(cmd, g, func(ctx context.Context, c *kube.Clients) ([]cluster.Summary, error) {
				ns, err := scopeNamespace(g, c.Context, namespace, all)
				if err != nil {
					return nil, err
				}
				return cluster.List(ctx, c.Client, c.Context, cluster.ListOptions{Namespace: ns}, now)
			})
			if items == nil && err != nil {
				return err
			}
			if f != output.Table {
				type row struct {
					Context     string               `json:"context"`
					Namespace   string               `json:"namespace"`
					Cluster     string               `json:"cluster"`
					Replication *cluster.Replication `json:"replication"`
				}
				rows := []row{}
				for _, s := range items {
					rows = append(rows, row{s.Context, s.Namespace, s.Name, s.Replication})
				}
				if rerr := output.Render(cmd.OutOrStdout(), f, rows); rerr != nil {
					return rerr
				}
			} else if len(items) == 0 {
				cmd.PrintErrln("No CNPG clusters found.")
			} else if rerr := output.Render(cmd.OutOrStdout(), f, replicationTable{items: items, multi: multi}); rerr != nil {
				return rerr
			}
			if err != nil {
				return err
			}
			worst := support.OK
			for _, s := range items {
				worst = support.Worse(worst, replSupportLevel(s.Replication))
			}
			return checkFail(threshold, worst)
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&namespace, "namespace", "n", "", "namespace (default: the context's namespace)")
	fl.BoolVarP(&all, "all-namespaces", "A", false, "check clusters in every namespace")
	fl.StringVar(&failOn, "fail-on", "", "exit with status 3 if any cluster is at this level or worse: warning or critical")
	return cmd
}

// replSupportLevel maps a replication level onto the shared check levels.
func replSupportLevel(r *cluster.Replication) support.Level {
	if r == nil {
		return support.OK
	}
	switch r.Level {
	case cluster.ReplCritical:
		return support.Critical
	case cluster.ReplWarning:
		return support.Warning
	}
	return support.OK
}

func writeReplication(w io.Writer, d *cluster.Detail) {
	r := d.Replication
	fmt.Fprintf(w, "Replication of %s/%s: %s\n", d.Namespace, d.Name, strings.ToUpper(r.Level))
	line := func(label, v string) { fmt.Fprintf(w, "  %-16s %s\n", label, v) }
	line("Context", d.Context)
	line("Primary", fmt.Sprintf("%s (timeline %d)", d.Primary, d.Timeline))
	sync := syncWords(r.Sync)
	if r.Sync != nil && r.Sync.DataDurability != "" {
		sync += ", data durability " + r.Sync.DataDurability
	}
	line("Synchronous", sync)
	for _, p := range r.Problems {
		line("Problem", p)
	}

	fmt.Fprintln(w, "\nDiverged instances")
	if len(r.Diverged) == 0 {
		fmt.Fprintln(w, "  none reported by the operator")
	}
	for _, dv := range r.Diverged {
		fmt.Fprintf(w, "  %s: %s\n", dv.Instance, dv.Text())
	}
	if len(r.Diverged) > 0 {
		fmt.Fprintf(w, "\n  What to do: %s\n", cluster.DivergedRemedy)
		for _, dv := range r.Diverged {
			fmt.Fprintf(w, "    %s\n", cluster.DestroyCommand(d.Namespace, d.Name, dv.Instance))
		}
	}
	if r.NoPromotable {
		fmt.Fprintln(w, "  No instance can replace the primary: every active standby diverged.")
	}

	fmt.Fprintln(w, "\nFailover quorum")
	q := r.Quorum
	if q == nil {
		fmt.Fprintln(w, "  off: the operator fails over to the most advanced standby without a quorum check.")
		fmt.Fprintln(w, "  Turn it on with spec.postgresql.synchronous.failoverQuorum: true (needs synchronous replication).")
		return
	}
	if q.Error != "" {
		line("Error", q.Error)
		return
	}
	line("Verdict", q.Verdict)
	if q.Found && !q.Empty {
		line("Written by", q.Primary)
		if q.Stale {
			line("Note", "written by "+q.Primary+", not the current primary "+d.Primary+"; the operator refreshes it")
		}
		line("Method", q.Method)
		line("N standbys", strconv.Itoa(q.N))
		line("W per commit", strconv.Itoa(q.W))
		line("R promotable", strconv.Itoa(q.R))
		if q.FailoverAllowed {
			line("Margin", q.SpareText())
		}
		fmt.Fprintln(w)
		for _, s := range q.Standbys {
			mark := "yes"
			if !s.Promotable {
				mark = "no, " + s.Reason
			}
			fmt.Fprintf(w, "  %-24s promotable: %s\n", s.Name, mark)
		}
	}
}
