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

func newConfigCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "config",
		Aliases: []string{"configure", "params"},
		Short:   "Show or change PostgreSQL parameters, CPU and memory, and volume sizes",
	}
	cmd.AddCommand(newConfigShowCommand(g), newConfigSetCommand(g))
	return cmd
}

func newConfigShowCommand(g *globalOptions) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "show CLUSTER",
		Aliases: []string{"get"},
		Short:   "Show the PostgreSQL parameters, resources and volume sizes a cluster sets",
		Long: `Show spec.postgresql.parameters (the values set on top of the operator's
defaults), CPU and memory requests and limits, volume sizes, and what the
operator does to the primary when a change needs a restart. Parameters
that need a restart to change are marked.`,
		Example: `  cnpg-admin cluster config show pg-main -n db
  cnpg-admin cluster config show pg-main -o yaml`,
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
			cfg, err := cluster.GetConfig(cmd.Context(), clients.Client, ns, args[0])
			if err != nil {
				return err
			}
			cfg.Catalog = nil
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, cfg)
			}
			writeConfig(cmd.OutOrStdout(), clients.Context, cfg)
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	return cmd
}

func writeConfig(w io.Writer, kubeContext string, cfg *cluster.Config) {
	or := func(s, def string) string {
		if s == "" {
			return def
		}
		return s
	}
	fmt.Fprintf(w, "Cluster %s/%s (context %s)\n", cfg.Namespace, cfg.Cluster, kubeContext)
	if cfg.MajorVersion > 0 {
		fmt.Fprintf(w, "  %-16s %d\n", "PostgreSQL", cfg.MajorVersion)
	}
	fmt.Fprintf(w, "  %-16s %d\n", "Instances", cfg.Instances)
	fmt.Fprintf(w, "  %-16s cpu %s, memory %s\n", "Requests", or(cfg.Requests.CPU, "-"), or(cfg.Requests.Memory, "-"))
	fmt.Fprintf(w, "  %-16s cpu %s, memory %s\n", "Limits", or(cfg.Limits.CPU, "-"), or(cfg.Limits.Memory, "-"))
	storage := or(cfg.StorageSize, "set by pvcTemplate")
	if cfg.StorageClass != "" {
		storage += " (" + cfg.StorageClass + ")"
	}
	fmt.Fprintf(w, "  %-16s %s\n", "Storage", storage)
	fmt.Fprintf(w, "  %-16s %s\n", "WAL storage", or(cfg.WALStorageSize, "on the data volume"))
	fmt.Fprintf(w, "  %-16s %s, %s\n", "Primary update", cfg.PrimaryUpdateStrategy, cfg.PrimaryUpdateMethod)
	if len(cfg.Parameters) == 0 {
		fmt.Fprintln(w, "Parameters: none set; the operator's defaults apply.")
		return
	}
	fmt.Fprintln(w, "Parameters (spec.postgresql.parameters):")
	names := make([]string, 0, len(cfg.Parameters))
	width := 0
	for k := range cfg.Parameters {
		names = append(names, k)
		width = max(width, len(k))
	}
	sort.Strings(names)
	for _, k := range names {
		tag := ""
		if cluster.RestartNeeded(k, cfg.MajorVersion) {
			tag = "  [restart to change]"
		}
		fmt.Fprintf(w, "  %-*s %s%s\n", width, k, cfg.Parameters[k], tag)
	}
}

func newConfigSetCommand(g *globalOptions) *cobra.Command {
	var (
		req                            cluster.ConfigRequest
		namespace                      string
		unset                          []string
		cpuReq, memReq, cpuLim, memLim string
		fl                             changeFlags
	)
	cmd := &cobra.Command{
		Use:   "set CLUSTER [NAME=VALUE ...]",
		Short: "Change PostgreSQL parameters, CPU and memory, or volume sizes",
		Long: `Change spec.postgresql.parameters, spec.resources, spec.storage.size or
spec.walStorage.size in one patch. The change is shown as a diff, each line
marked with what it takes to apply: reload (no restart), restart (the
parameter is only read at start, so every instance restarts, replicas
first), rolling update (CPU and memory: pods are recreated one by one),
in-place resize (CPU and memory with --resources-update-strategy inPlace:
running pods are resized, CNPG 1.31+ on Kubernetes 1.33+) or volume resize
(volumes grow online).

Parameters the operator manages (archive_command, port, ssl_*, ...) and
names PostgreSQL does not know are refused, because an unknown parameter
stops PostgreSQL from starting; --allow-unknown accepts a name anyway.
Volumes only grow.

The API server and CloudNativePG's webhook check the change first (dry
run); then you type the cluster name to apply it (--yes skips that). The
patch is refused if the fields it changes were edited since they were read.
Needs "patch" on clusters.postgresql.cnpg.io.`,
		Example: `  cnpg-admin cluster config set pg-main work_mem=16MB log_min_duration_statement=250ms -n db
  cnpg-admin cluster config set pg-main shared_buffers=2GB --memory-request 8Gi --memory-limit 8Gi
  cnpg-admin cluster config set pg-main --unset max_wal_size --dry-run
  cnpg-admin cluster config set pg-main --storage-size 50Gi --wal-storage-size 20Gi
  cnpg-admin cluster config set pg-main --cpu-limit none   # remove the CPU limit
  cnpg-admin cluster config set pg-main --resources-update-strategy inPlace --cpu-request 4`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Cluster = args[0]
			req.Set = map[string]string{}
			for _, a := range args[1:] {
				k, v, ok := strings.Cut(a, "=")
				k = strings.TrimSpace(k)
				if !ok || k == "" {
					return fmt.Errorf("%q: give parameters as NAME=VALUE", a)
				}
				if _, dup := req.Set[k]; dup {
					return fmt.Errorf("%s is given twice", k)
				}
				req.Set[k] = v
			}
			req.Unset = unset
			set := func(name, v string) *string {
				if !cmd.Flags().Changed(name) {
					return nil
				}
				if v == "none" {
					v = ""
				}
				return &v
			}
			req.Requests = cluster.ResourceEdit{CPU: set("cpu-request", cpuReq), Memory: set("memory-request", memReq)}
			req.Limits = cluster.ResourceEdit{CPU: set("cpu-limit", cpuLim), Memory: set("memory-limit", memLim)}
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return cluster.PlanConfig(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringSliceVar(&unset, "unset", nil, "parameter to remove, so the default applies again (repeatable)")
	f.BoolVar(&req.AllowUnknown, "allow-unknown", false, "accept parameter names this PostgreSQL version does not know")
	f.StringVar(&cpuReq, "cpu-request", "", "CPU request, such as 500m or 2 (none removes it)")
	f.StringVar(&memReq, "memory-request", "", "memory request, such as 4Gi (none removes it)")
	f.StringVar(&cpuLim, "cpu-limit", "", "CPU limit (none removes it)")
	f.StringVar(&memLim, "memory-limit", "", "memory limit (none removes it)")
	f.StringVar(&req.StorageSize, "storage-size", "", "grow the data volumes to this size, such as 50Gi")
	f.StringVar(&req.WALStorageSize, "wal-storage-size", "", "grow the WAL volumes to this size")
	f.StringVar(&req.ResourcesUpdateStrategy, "resources-update-strategy", "", "how CPU and memory changes reach the pods: recreate (rolling update) or inPlace (resize running pods; CNPG 1.31+, Kubernetes 1.33+)")
	fl.register(cmd, "changing")
	return cmd
}
