package cli

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

func newSyncCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "sync",
		Aliases: []string{"synchronous", "replication"},
		Short:   "Show or change synchronous replication (spec.postgresql.synchronous)",
	}
	cmd.AddCommand(newSyncShowCommand(g), newSyncSetCommand(g))
	return cmd
}

func newSyncShowCommand(g *globalOptions) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:   "show CLUSTER",
		Short: "Show what a commit waits for, and how failure-domain labels split the instances",
		Example: `  cnpg-admin cluster sync show pg-main -n db
  cnpg-admin cluster sync show pg-main -o json`,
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
			s, err := cluster.GetSync(cmd.Context(), clients.Client, ns, args[0])
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, s)
			}
			writeSync(cmd.OutOrStdout(), clients.Context, s)
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	return cmd
}

func writeSync(w io.Writer, kubeContext string, s *cluster.Sync) {
	fmt.Fprintf(w, "Synchronous replication of %s/%s\n", s.Namespace, s.Cluster)
	line := func(label, v string) { fmt.Fprintf(w, "  %-28s %s\n", label, v) }
	line("Context", kubeContext)
	line("Instances", fmt.Sprintf("%d (primary %s)", s.Instances, orDash(s.Primary)))
	line("Commits", s.Summary)
	if sy := s.Synchronous; sy != nil {
		line("method", string(sy.Method))
		line("number", fmt.Sprint(sy.Number))
		dur := string(sy.DataDurability)
		if dur == "" {
			dur = "required (default)"
		}
		line("dataDurability", dur)
		line("failoverQuorum", fmt.Sprint(sy.FailoverQuorum))
		if sy.MaxStandbyNamesFromCluster != nil {
			line("maxStandbyNamesFromCluster", fmt.Sprint(*sy.MaxStandbyNamesFromCluster))
		}
		for label, v := range map[string][]string{"standbyNamesPre": sy.StandbyNamesPre, "standbyNamesPost": sy.StandbyNamesPost} {
			if len(v) > 0 {
				line(label, strings.Join(v, ", "))
			}
		}
		line("podFailureDomainKeys", orDash(strings.Join(sy.PodFailureDomainKeys, ", ")))
		line("nodeFailureDomainKeys", orDash(strings.Join(sy.NodeFailureDomainKeys, ", ")))
	}
	if s.MinSyncReplicas > 0 || s.MaxSyncReplicas > 0 {
		line("minSyncReplicas (deprecated)", fmt.Sprint(s.MinSyncReplicas))
		line("maxSyncReplicas (deprecated)", fmt.Sprint(s.MaxSyncReplicas))
	}
	if len(s.Domains) > 0 {
		fmt.Fprintln(w, "Failure domains:")
		for _, d := range s.Domains {
			tag := ""
			if d.InUse {
				tag = " (in use)"
			}
			var parts []string
			names := make([]string, 0, len(d.Values))
			for n := range d.Values {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				parts = append(parts, n+"="+d.Values[n])
			}
			for _, n := range d.Missing {
				parts = append(parts, n+"=(missing)")
			}
			fmt.Fprintf(w, "  %s label %s%s: %s\n", d.Source, d.Key, tag, strings.Join(parts, " "))
		}
	}
	if len(s.Warnings) > 0 {
		fmt.Fprintln(w, "Warnings:")
		for _, x := range s.Warnings {
			fmt.Fprintf(w, "  - %s\n", x)
		}
	}
}

func newSyncSetCommand(g *globalOptions) *cobra.Command {
	var (
		req                         cluster.SyncRequest
		namespace                   string
		method, durability          string
		number, maxFromCluster      int
		failoverQuorum              bool
		pre, post, podKeys, nodeKey []string
		fl                          changeFlags
	)
	cmd := &cobra.Command{
		Use:   "set CLUSTER",
		Short: "Change synchronous replication after a cluster is created",
		Long: `Edit spec.postgresql.synchronous: how many standbys each commit waits for
(--number), quorum or priority (--method any|first), whether writes stop
or carry on when too few standbys answer (--durability required|preferred),
a quorum check before failover (--failover-quorum), and failure-domain
keys, so synchronous standbys are picked from other zones or nodes than
the primary's (--pod-failure-domain-keys reads pod labels,
--node-failure-domain-keys reads node labels; one or the other).

A cluster that still uses the deprecated minSyncReplicas/maxSyncReplicas
(removed in CloudNativePG 1.33) is moved to spec.postgresql.synchronous in
the same patch. --disable makes replication asynchronous.

Changes reach PostgreSQL by reload (synchronous_standby_names); nothing
restarts. The API server and CloudNativePG's webhook check the change
first; then you type the cluster name (--yes skips that). Lists take
"none" to clear them.`,
		Example: `  cnpg-admin cluster sync set pg-main --number 1 -n db
  cnpg-admin cluster sync set pg-main --pod-failure-domain-keys topology.kubernetes.io/zone
  cnpg-admin cluster sync set pg-main --number 2 --durability preferred --failover-quorum
  cnpg-admin cluster sync set pg-main --pod-failure-domain-keys none
  cnpg-admin cluster sync set pg-main --disable`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Cluster = args[0]
			fs := cmd.Flags()
			if fs.Changed("method") {
				req.Method = &method
			}
			if fs.Changed("number") {
				req.Number = &number
			}
			if fs.Changed("durability") {
				req.DataDurability = &durability
			}
			if fs.Changed("failover-quorum") {
				req.FailoverQuorum = &failoverQuorum
			}
			if fs.Changed("max-standby-names-from-cluster") {
				req.MaxStandbyNamesFromCluster = &maxFromCluster
			}
			list := func(name string, v []string) *[]string {
				if !fs.Changed(name) {
					return nil
				}
				if len(v) == 1 && v[0] == "none" {
					v = []string{}
				}
				return &v
			}
			req.StandbyNamesPre = list("standby-names-pre", pre)
			req.StandbyNamesPost = list("standby-names-post", post)
			req.PodFailureDomainKeys = list("pod-failure-domain-keys", podKeys)
			req.NodeFailureDomainKeys = list("node-failure-domain-keys", nodeKey)
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return cluster.PlanSync(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVar(&method, "method", "", "any (quorum) or first (priority)")
	f.IntVar(&number, "number", 0, "how many standbys each commit waits for")
	f.StringVar(&durability, "durability", "", "required (writes stop when too few standbys answer) or preferred (they carry on)")
	f.BoolVar(&failoverQuorum, "failover-quorum", false, "promote only a replica a quorum confirms has every commit (--failover-quorum=false turns it off)")
	f.IntVar(&maxFromCluster, "max-standby-names-from-cluster", 0, "most cluster pods to list in synchronous_standby_names (-1 removes the cap)")
	f.StringSliceVar(&pre, "standby-names-pre", nil, "application names listed before the cluster's pods (none clears)")
	f.StringSliceVar(&post, "standby-names-post", nil, "application names listed after the cluster's pods (none clears)")
	f.StringSliceVar(&podKeys, "pod-failure-domain-keys", nil, "pod label keys that define failure domains, such as topology.kubernetes.io/zone (none clears)")
	f.StringSliceVar(&nodeKey, "node-failure-domain-keys", nil, "node label keys that define failure domains (none clears)")
	f.BoolVar(&req.Disable, "disable", false, "turn synchronous replication off")
	fl.register(cmd, "changing")
	return cmd
}
