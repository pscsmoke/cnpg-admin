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

func newTuneCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		workload  string
		apply     bool
		only      []string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "tune CLUSTER",
		Short: "Suggest PostgreSQL parameters for the cluster's CPU, memory, storage and workload",
		Long: `Suggest memory, planner, parallel query and WAL parameters from the
instance's memory and CPU (limits, or requests), its volumes and the workload
you name, in the style of PGTune. It does not read your queries.

--apply plans the suggestions as a config change (the same as "cluster config
set"), with a diff that says which need a restart; --only applies some of them.`,
		Example: `  cnpg-admin cluster tune pg-main -n db
  cnpg-admin cluster tune pg-main --workload olap
  cnpg-admin cluster tune pg-main --apply --only shared_buffers,work_mem`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if apply {
				return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
					a, err := cluster.GetTuningAdvice(ctx, c.Client, ns, args[0], workload)
					if err != nil {
						return nil, err
					}
					for _, n := range only {
						if !hasSuggestion(a, n) {
							return nil, fmt.Errorf("there is no suggestion for %s; suggested: %s", n, suggestedNames(a))
						}
					}
					if len(a.Suggestions) == 0 {
						return nil, fmt.Errorf("nothing to change: every parameter is within the suggested range")
					}
					return cluster.PlanConfig(ctx, c.Client, a.Request(only))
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
			a, err := cluster.GetTuningAdvice(cmd.Context(), clients.Client, ns, args[0], workload)
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, a)
			}
			writeAdvice(cmd.OutOrStdout(), a)
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	cmd.Flags().StringVarP(&workload, "workload", "w", "oltp", "workload: "+strings.Join(cluster.Workloads, ", "))
	cmd.Flags().BoolVar(&apply, "apply", false, "plan the suggestions as a config change")
	cmd.Flags().StringSliceVar(&only, "only", nil, "with --apply, only these parameters")
	_ = cmd.RegisterFlagCompletionFunc("workload", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return cluster.Workloads, cobra.ShellCompDirectiveNoFileComp
	})
	fl.register(cmd, "changing")
	return cmd
}

func hasSuggestion(a *cluster.Advice, name string) bool {
	for _, s := range a.Suggestions {
		if s.Name == name {
			return true
		}
	}
	return false
}

func suggestedNames(a *cluster.Advice) string {
	var n []string
	for _, s := range a.Suggestions {
		n = append(n, s.Name)
	}
	return orDash(strings.Join(n, ", "))
}

func writeAdvice(w io.Writer, a *cluster.Advice) {
	fmt.Fprintf(w, "Tuning %s/%s for %s: %s memory", a.Namespace, a.Cluster, a.Workload, a.Memory)
	if a.CPU != "" {
		fmt.Fprintf(w, ", %s CPU", a.CPU)
	}
	fmt.Fprintf(w, ", max_connections %d\n\n", a.MaxConnections)
	if len(a.Suggestions) == 0 {
		fmt.Fprintln(w, "Every parameter is within the suggested range.")
	} else {
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "PARAMETER\tNOW\tSUGGESTED\tAPPLIES\tWHY")
		for _, s := range a.Suggestions {
			now := s.Current
			if s.Default {
				now += " (default)"
			}
			eff := "reload"
			if s.Restart {
				eff = "restart"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.Name, now, s.Suggested, eff, s.Reason)
		}
		_ = tw.Flush()
	}
	if len(a.Fine) > 0 {
		fmt.Fprintf(w, "\nAlready fine: %s\n", strings.Join(a.Fine, ", "))
	}
	for _, n := range a.Notes {
		fmt.Fprintf(w, "Note: %s\n", n)
	}
	if len(a.Suggestions) > 0 {
		fmt.Fprintf(w, "\nApply with: cnpg-admin cluster tune %s -n %s --workload %s --apply\n", a.Cluster, a.Namespace, a.Workload)
	}
}
