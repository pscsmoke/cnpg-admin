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

func newServiceCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "service",
		Aliases: []string{"services", "svc"},
		Short:   "List a cluster's Services, add a LoadBalancer or NodePort, turn default ones off",
		Long: `Manage how clients reach a cluster (spec.managed.services).

The operator always creates CLUSTER-rw (the primary), CLUSTER-r (any
instance) and CLUSTER-ro (replicas). "add" declares more Services, such as
a LoadBalancer for clients outside Kubernetes; "disable" turns off the
default r or ro Service. The operator creates, updates and deletes the
Service objects; cnpg-admin only edits the Cluster.`,
	}
	cmd.AddCommand(newServiceListCommand(g), newServiceAddCommand(g),
		newServiceSimpleCommand(g, "remove", "Remove an additional Service (asks you to type its name)"),
		newServiceSimpleCommand(g, "disable", "Turn off the default r or ro Service (asks you to type its name)"),
		newServiceSimpleCommand(g, "enable", "Turn the default r or ro Service back on"))
	return cmd
}

func newServiceListCommand(g *globalOptions) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "list CLUSTER",
		Aliases: []string{"ls"},
		Short:   "List the default and additional Services, with their addresses",
		Example: `  cnpg-admin cluster service list pg-main -n db`,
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
			s, err := cluster.GetServices(cmd.Context(), clients.Client, ns, args[0])
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, s)
			}
			writeServices(cmd.OutOrStdout(), s)
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	return cmd
}

func writeServices(w io.Writer, s *cluster.ServiceSet) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tKIND\tSELECTOR\tTYPE\tSTATE\tADDRESSES")
	for _, v := range s.Services {
		kind := "additional"
		if v.Default {
			kind = "default"
		}
		state := "ok"
		switch {
		case !v.Enabled:
			state = "turned off"
		case v.Pending:
			state = "waiting for address"
		case !v.Exists:
			state = "not created yet"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", v.Name, kind, v.Selector, orDash(v.Type), state, orDash(strings.Join(v.Addresses, ", ")))
	}
	tw.Flush()
	for _, x := range s.Warnings {
		fmt.Fprintf(w, "Warning: %s\n", x)
	}
}

func newServiceAddCommand(g *globalOptions) *cobra.Command {
	var (
		req         cluster.ServiceRequest
		namespace   string
		annotations []string
		fl          changeFlags
	)
	cmd := &cobra.Command{
		Use:   "add CLUSTER NAME",
		Short: "Add a Service (LoadBalancer by default), or change one added before",
		Long: `Declare an additional Service in spec.managed.services.additional. It
sends clients to the primary (--selector rw, the default), any instance (r)
or replicas only (ro), as a LoadBalancer (default), NodePort or ClusterIP.

Limit a LoadBalancer to client networks with --source-range, or keep it
private with your cloud's internal load balancer annotation, for example
--annotation service.beta.kubernetes.io/azure-load-balancer-internal=true.
Running add again with the same NAME replaces that Service's settings.

The API server and CloudNativePG's webhook check the change first.`,
		Example: `  cnpg-admin cluster service add pg-main pg-main-ext --source-range 203.0.113.0/24 -n db
  cnpg-admin cluster service add pg-main pg-main-reports --selector ro --type NodePort
  cnpg-admin cluster service add pg-main pg-main-int \
    --annotation service.beta.kubernetes.io/aws-load-balancer-scheme=internal`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Cluster, req.Name, req.Action = args[0], args[1], "add"
			if len(annotations) > 0 {
				req.Annotations = map[string]string{}
				for _, a := range annotations {
					k, v, ok := strings.Cut(a, "=")
					if !ok {
						return fmt.Errorf("annotation %q: write it as key=value", a)
					}
					req.Annotations[k] = v
				}
			}
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return cluster.PlanService(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVar(&req.Selector, "selector", "rw", "where clients go: rw (primary), r (any instance) or ro (replicas)")
	f.StringVar(&req.Type, "type", "LoadBalancer", "LoadBalancer, NodePort or ClusterIP")
	f.StringSliceVar(&req.SourceRanges, "source-range", nil, "client networks a LoadBalancer accepts, as CIDRs (repeatable)")
	f.StringArrayVar(&annotations, "annotation", nil, "annotation on the Service, key=value (repeatable)")
	f.StringVar(&req.ExternalTrafficPolicy, "external-traffic-policy", "", "Cluster or Local (Local keeps client source IPs)")
	f.StringVar(&req.UpdateStrategy, "update-strategy", "", "patch (default) or replace (recreates the Service on changes)")
	fl.register(cmd, "changing")
	return cmd
}

func newServiceSimpleCommand(g *globalOptions, action, short string) *cobra.Command {
	var (
		namespace string
		fl        changeFlags
	)
	use, example := action+" CLUSTER NAME", "  cnpg-admin cluster service "+action+" pg-main pg-main-ext -n db"
	if action != "remove" {
		use, example = action+" CLUSTER r|ro", "  cnpg-admin cluster service "+action+" pg-main ro -n db"
	}
	cmd := &cobra.Command{Use: use, Short: short, Example: example, Args: cobra.ExactArgs(2)}
	return clusterChange(g, cmd, &namespace, &fl, "changing", func(ctx context.Context, c *kube.Clients, ns, name string, rest []string) (*change.Plan, error) {
		return cluster.PlanService(ctx, c.Client, cluster.ServiceRequest{Namespace: ns, Cluster: name, Action: action, Name: rest[0]})
	})
}
