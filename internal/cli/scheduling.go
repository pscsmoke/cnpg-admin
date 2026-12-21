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

func newSchedulingCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "scheduling",
		Aliases: []string{"placement", "topology"},
		Short:   "Show or change where instances run: anti-affinity, node selector, tolerations, zone spread, PDB",
	}
	cmd.AddCommand(newSchedulingShowCommand(g), newSchedulingSetCommand(g))
	return cmd
}

func newSchedulingShowCommand(g *globalOptions) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "show CLUSTER",
		Short:   "Show the scheduling settings and which node and zone each instance is on",
		Example: `  cnpg-admin cluster scheduling show pg-main -n db`,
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
			s, err := cluster.GetScheduling(cmd.Context(), clients.Client, ns, args[0])
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, s)
			}
			writeScheduling(cmd.OutOrStdout(), s)
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	return cmd
}

func writeScheduling(w io.Writer, s *cluster.Scheduling) {
	fmt.Fprintf(w, "Scheduling of %s/%s (%d instances)\n", s.Namespace, s.Cluster, s.Instances)
	line := func(label, v string) { fmt.Fprintf(w, "  %-24s %s\n", label, v) }
	line("Pod anti-affinity", fmt.Sprintf("%s (topology key %s)", s.AntiAffinity, s.TopologyKey))
	line("Node selector", orDash(mapLine(s.NodeSelector)))
	line("Tolerations", orDash(strings.Join(s.Tolerations, ", ")))
	spread := s.ZoneSpread
	if s.OtherSpread > 0 {
		spread += fmt.Sprintf(" (+%d other constraint(s))", s.OtherSpread)
	}
	line("Zone spread", spread)
	line("Priority class", orDash(s.PriorityClassName))
	line("PodDisruptionBudget", map[bool]string{true: "on", false: "off"}[s.PDB])
	line("Primary update", s.PrimaryUpdateStrategy+", by "+s.PrimaryUpdateMethod)
	if s.MatchingNodes >= 0 {
		line("Nodes that fit", fmt.Sprint(s.MatchingNodes))
	}
	if s.HasCustomAffinity {
		line("Custom affinity", "nodeAffinity or additional pod (anti-)affinity set (edit in YAML)")
	}
	if len(s.Placement) > 0 {
		fmt.Fprintln(w, "Placement:")
		for _, p := range s.Placement {
			role := ""
			if p.Primary {
				role = " (primary)"
			}
			fmt.Fprintf(w, "  %s%s on %s, zone %s\n", p.Instance, role, orDash(p.Node), orDash(p.Zone))
		}
	}
	for _, x := range s.Warnings {
		fmt.Fprintf(w, "Warning: %s\n", x)
	}
}

func mapLine(m map[string]string) string {
	var out []string
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return strings.Join(sortedStrings(out), ", ")
}

func sortedStrings(s []string) []string {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return s
}

func newSchedulingSetCommand(g *globalOptions) *cobra.Command {
	var (
		namespace                                     string
		anti, topoKey, spread, prio, strategy, method string
		selector, tolerations                         []string
		pdb                                           bool
		fl                                            changeFlags
	)
	cmd := &cobra.Command{
		Use:   "set CLUSTER",
		Short: "Change where instances run and how updates reach the primary",
		Long: `Change a cluster's scheduling after it is created:

  --anti-affinity off|preferred|required   keep instances on different nodes (or --topology-key domains)
  --node-selector key=value                 only nodes with these labels (repeatable; none clears)
  --toleration key=value:Effect             tolerate a taint (repeatable; none clears)
  --zone-spread off|preferred|required      spread instances evenly across zones
  --priority-class NAME                     pod priority ("" clears)
  --pdb=false                               turn off the PodDisruptionBudget
  --primary-update-strategy unsupervised|supervised
  --primary-update-method restart|switchover

Pod placement changes make the operator recreate the instances one at a
time (replicas first). The plan says how many nodes fit, and you type the
cluster name to apply.`,
		Example: `  cnpg-admin cluster scheduling set pg-main --anti-affinity required --zone-spread preferred -n db
  cnpg-admin cluster scheduling set pg-main --node-selector pool=db --toleration dedicated=postgres:NoSchedule
  cnpg-admin cluster scheduling set pg-main --primary-update-method switchover`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req := cluster.SchedulingRequest{Cluster: args[0]}
			fs := cmd.Flags()
			str := func(name string, v *string) *string {
				if fs.Changed(name) {
					return v
				}
				return nil
			}
			req.AntiAffinity = str("anti-affinity", &anti)
			req.TopologyKey = str("topology-key", &topoKey)
			req.ZoneSpread = str("zone-spread", &spread)
			req.PriorityClassName = str("priority-class", &prio)
			req.PrimaryUpdateStrategy = str("primary-update-strategy", &strategy)
			req.PrimaryUpdateMethod = str("primary-update-method", &method)
			if fs.Changed("pdb") {
				req.PDB = &pdb
			}
			if fs.Changed("node-selector") {
				m := map[string]string{}
				if !(len(selector) == 1 && selector[0] == "none") {
					for _, kv := range selector {
						k, v, ok := strings.Cut(kv, "=")
						if !ok {
							return fmt.Errorf("--node-selector %q: write it as key=value", kv)
						}
						m[k] = v
					}
				}
				req.NodeSelector = &m
			}
			if fs.Changed("toleration") {
				t := tolerations
				if len(t) == 1 && t[0] == "none" {
					t = []string{}
				}
				req.Tolerations = &t
			}
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return cluster.PlanScheduling(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVar(&anti, "anti-affinity", "", "off, preferred or required")
	f.StringVar(&topoKey, "topology-key", "", "node label that anti-affinity spreads over (default kubernetes.io/hostname)")
	f.StringArrayVar(&selector, "node-selector", nil, "key=value node label (repeatable; none clears)")
	f.StringArrayVar(&tolerations, "toleration", nil, "key=value:Effect, key:Effect or key (repeatable; none clears)")
	f.StringVar(&spread, "zone-spread", "", "off, preferred or required: spread instances across "+cluster.ZoneKey)
	f.StringVar(&prio, "priority-class", "", "PriorityClass of the instance pods (\"\" clears)")
	f.BoolVar(&pdb, "pdb", true, "keep the PodDisruptionBudget (--pdb=false turns it off)")
	f.StringVar(&strategy, "primary-update-strategy", "", "unsupervised (operator updates the primary itself) or supervised (waits for you)")
	f.StringVar(&method, "primary-update-method", "", "restart (in place) or switchover (to an updated replica)")
	fl.register(cmd, "changing")
	return cmd
}
