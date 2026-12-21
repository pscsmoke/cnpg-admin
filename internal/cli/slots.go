package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

func newSlotsCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "slots",
		Aliases: []string{"replication-slots"},
		Short:   "Show or change replication slots: standby slots and logical slot sync for failover",
		Long: `Show or change spec.replicationSlots: the physical slot the operator keeps for
each standby, the copying of logical decoding slots to standbys (so logical
replication from this cluster carries on after a failover or switchover),
and the copying of user-defined physical slots.`,
	}
	cmd.AddCommand(newSlotsShowCommand(g), newSlotsSetCommand(g))
	return cmd
}

func newSlotsShowCommand(g *globalOptions) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "show CLUSTER",
		Short:   "Show the slot settings and whether logical replication survives a failover",
		Example: `  cnpg-admin cluster slots show pg-main -n db`,
		Args:    cobra.ExactArgs(1),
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
			s, err := cluster.GetSlots(cmd.Context(), clients.Client, ns, args[0])
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, s)
			}
			writeSlots(cmd.OutOrStdout(), s)
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	return cmd
}

func writeSlots(w io.Writer, s *cluster.Slots) {
	fmt.Fprintf(w, "Replication slots of %s/%s\n", s.Namespace, s.Cluster)
	line := func(label, v string) { fmt.Fprintf(w, "  %-30s %s\n", label, v) }
	if s.Major > 0 {
		line("PostgreSQL", fmt.Sprint(s.Major))
	}
	line("Summary", s.Summary)
	line("Standby slots (HA)", fmt.Sprintf("%v (prefix %s)", s.HighAvailability, s.SlotPrefix))
	line("Logical slot sync", fmt.Sprint(s.SynchronizeLogicalDecoding))
	line("User slot sync", fmt.Sprint(s.SynchronizeReplicas))
	if len(s.ExcludePatterns) > 0 {
		line("  excluded", strings.Join(s.ExcludePatterns, ", "))
	}
	line("Update interval", fmt.Sprintf("%ds", s.UpdateInterval))
	line("hot_standby_feedback", orDash(s.HotStandbyFeedback))
	if s.Major > 0 && s.Major < 17 {
		line("pg_failover_slots preloaded", fmt.Sprint(s.FailoverSlots))
	}
	for _, x := range s.Warnings {
		fmt.Fprintf(w, "Warning: %s\n", x)
	}
}

func newSlotsSetCommand(g *globalOptions) *cobra.Command {
	var (
		namespace                   string
		ha, logical, replicas, nofb bool
		exclude                     []string
		interval                    int
		fl                          changeFlags
	)
	cmd := &cobra.Command{
		Use:   "set CLUSTER",
		Short: "Change the slot settings",
		Long: `Change spec.replicationSlots.

--logical-sync copies logical decoding slots to the standbys, so subscribers
keep receiving changes after a failover or switchover. It needs PostgreSQL
17 (or pg_failover_slots before it); on 17 it also sets hot_standby_feedback
= on in the same patch (--no-feedback leaves it), and only slots created with
failover = true are copied.

--sync-replicas copies user-defined physical slots to the standbys, minus
those matching --exclude. --ha=false stops the operator keeping a slot for
each standby (not recommended). Changes take effect by reload.`,
		Example: `  cnpg-admin cluster slots set pg-main --logical-sync -n db
  cnpg-admin cluster slots set pg-main --sync-replicas --exclude '^tmp_'
  cnpg-admin cluster slots set pg-main --logical-sync=false`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req := cluster.SlotsRequest{Cluster: args[0]}
			fs := cmd.Flags()
			if fs.Changed("ha") {
				req.HighAvailability = &ha
			}
			if fs.Changed("logical-sync") {
				req.SynchronizeLogicalDecoding = &logical
			}
			if fs.Changed("sync-replicas") {
				req.SynchronizeReplicas = &replicas
			}
			if fs.Changed("exclude") {
				if len(exclude) == 1 && exclude[0] == "none" {
					exclude = []string{}
				}
				req.ExcludePatterns = &exclude
			}
			if fs.Changed("update-interval") {
				req.UpdateInterval = &interval
			}
			if nofb {
				f := false
				req.SetFeedback = &f
			}
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return cluster.PlanSlots(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.BoolVar(&ha, "ha", true, "keep a physical slot for each standby (--ha=false drops them)")
	f.BoolVar(&logical, "logical-sync", false, "copy logical decoding slots to the standbys (--logical-sync=false stops)")
	f.BoolVar(&replicas, "sync-replicas", false, "copy user-defined physical slots to the standbys")
	f.StringArrayVar(&exclude, "exclude", nil, "regular expression of user slots not to copy (repeatable; none clears)")
	f.IntVar(&interval, "update-interval", 0, "seconds between standby slot status updates")
	f.BoolVar(&nofb, "no-feedback", false, "with --logical-sync on PostgreSQL 17, do not set hot_standby_feedback = on")
	fl.register(cmd, "changing")
	return cmd
}
