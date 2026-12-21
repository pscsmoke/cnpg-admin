package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/bench"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func newBenchCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "bench",
		Aliases: []string{"benchmark"},
		Short:   "Run pgbench against a cluster or fio against a storage class, as Kubernetes Jobs",
		Long: `Benchmarks run as Jobs in the cluster, like "kubectl cnpg pgbench" and
"kubectl cnpg fio"; the result is in the Job's log. Everything a benchmark
creates is labelled ` + bench.LabelBench + `=NAME, and "bench cleanup NAME"
removes it.`,
	}
	cmd.AddCommand(newPgbenchCommand(g), newFioCommand(g), newBenchCleanupCommand(g))
	return cmd
}

func parseSelector(sel []string) (map[string]string, error) {
	if len(sel) == 0 {
		return nil, nil
	}
	m := map[string]string{}
	for _, s := range sel {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("node selector %q: use key=value", s)
		}
		m[k] = v
	}
	return m, nil
}

func newPgbenchCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		req       bench.PgbenchRequest
		selector  []string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "pgbench CLUSTER [-- PGBENCH ARGS]",
		Short: "Run pgbench against a cluster's -rw service as the application user",
		Long: `Run pgbench once in a Job, with the cluster's own PostgreSQL image, against
its -rw service (-ro with --read-only, which runs the select-only script) as
the application user. --init first creates and fills the pgbench tables
(pgbench -i -s SCALE), dropping them if they exist. Arguments after -- go to
pgbench as they are.

The API server checks the Job first (dry run), and you are asked to type
the cluster name; --yes skips the question.`,
		Example: `  cnpg-admin bench pgbench pg-main --init --scale 100 --clients 16 --threads 4 --duration 5m -n db
  cnpg-admin bench pgbench pg-main --read-only --clients 32 -n db
  cnpg-admin bench pgbench pg-main -n db -- --rate 500 -N`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sel, err := parseSelector(selector)
			if err != nil {
				return err
			}
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace, r.Cluster, r.Args, r.NodeSelector = ns, args[0], args[1:], sel
				return bench.PlanPgbench(ctx, c.Client, r, time.Now())
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVar(&req.Name, "job-name", "", "name of the Job (default: CLUSTER-pgbench-MMDD-HHMM)")
	f.StringVar(&req.Database, "database", "", "database (default: the cluster's application database)")
	f.BoolVar(&req.Init, "init", false, "create and fill the pgbench tables first")
	f.IntVar(&req.Scale, "scale", 10, "scale factor for --init (about 15 MB each)")
	f.IntVarP(&req.Clients, "clients", "c", 1, "concurrent clients")
	f.IntVarP(&req.Threads, "threads", "j", 1, "pgbench threads")
	f.DurationVarP(&req.Duration, "duration", "T", time.Minute, "how long to run")
	f.BoolVar(&req.ReadOnly, "read-only", false, "select-only script against the -ro service")
	f.StringSliceVar(&selector, "node-selector", nil, "key=value labels of the node to run on")
	f.DurationVar(&req.TTL, "ttl", bench.DefaultTTL, "remove the Job this long after it finishes")
	fl.register(cmd, "creating")
	return cmd
}

func newFioCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		req       bench.FioRequest
		selector  []string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "fio [NAME]",
		Short: "Measure a storage class with fio before putting PostgreSQL on it",
		Long: `Create a volume of the storage class and run fio on it in a Job: 8 KiB
random reads, 8 KiB random writes, and 8 KiB sequential writes with fdatasync
(how WAL is written), each for --duration. The volume stays until
"bench cleanup NAME".`,
		Example: `  cnpg-admin bench fio --storage-class premium-ssd --size 50Gi -n db
  cnpg-admin bench fio disk-test --storage-class gp3 --duration 2m -n db`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sel, err := parseSelector(selector)
			if err != nil {
				return err
			}
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace, r.NodeSelector = ns, sel
				if len(args) > 0 {
					r.Name = args[0]
				}
				return bench.PlanFio(ctx, c.Client, r, time.Now())
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace to run in (default: the context's namespace)")
	f.StringVar(&req.StorageClass, "storage-class", "", "storage class to test (default: the default class)")
	f.StringVar(&req.Size, "size", "10Gi", "volume size; the test file is a quarter of it, at most 4Gi")
	f.DurationVar(&req.Duration, "duration", time.Minute, "how long each of the three tests runs")
	f.StringVar(&req.Image, "image", "", "image with fio (default: "+bench.FioImage+")")
	f.StringSliceVar(&selector, "node-selector", nil, "key=value labels of the node to run on")
	f.DurationVar(&req.TTL, "ttl", bench.DefaultTTL, "remove the Job this long after it finishes (the volume stays)")
	fl.register(cmd, "creating")
	return cmd
}

func newBenchCleanupCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:     "cleanup NAME",
		Aliases: []string{"delete", "rm"},
		Short:   "Remove a benchmark's Job, volume and job file",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				return bench.PlanCleanup(ctx, c.Client, ns, args[0])
			})
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace (default: the context's namespace)")
	fl.register(cmd, "deleting")
	return cmd
}
