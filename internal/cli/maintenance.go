package cli

import (
	"context"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/maintenance"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

func newDBMaintenanceCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "maintenance",
		Aliases: []string{"maint"},
		Short:   "Run VACUUM, ANALYZE or REINDEX on a cluster as a Job, now or on a schedule",
		Long: `Maintenance runs vacuumdb or reindexdb from the cluster's own image in a
Kubernetes Job against its -rw service, or in a CronJob with --schedule.
cnpg-admin itself sends no SQL; the Job's log has the output.

It runs as the superuser over every database when superuser access is on,
otherwise as the application user on the application database. Every run
asks you to type the cluster's name; --yes skips the question.

  vacuum       VACUUM ANALYZE (--no-analyze for VACUUM only); skips locked tables
  analyze      ANALYZE only, to refresh planner statistics
  reindex      REINDEX CONCURRENTLY (--blocking without CONCURRENTLY)
  freeze       VACUUM FREEZE, ahead of transaction ID wraparound
  vacuum-full  VACUUM FULL: rewrites tables under an exclusive lock

For the node maintenance window (draining Kubernetes nodes), see
"cnpg-admin cluster maintenance".`,
	}
	for _, t := range []struct{ task, short string }{
		{maintenance.Vacuum, "Run VACUUM ANALYZE"},
		{maintenance.Analyze, "Run ANALYZE to refresh planner statistics"},
		{maintenance.Reindex, "Rebuild indexes with REINDEX CONCURRENTLY"},
		{maintenance.Freeze, "Run VACUUM FREEZE"},
		{maintenance.VacuumFull, "Run VACUUM FULL (exclusive lock; asks you to type the cluster name)"},
	} {
		cmd.AddCommand(newMaintenanceTaskCommand(g, t.task, t.short))
	}
	cmd.AddCommand(newMaintenanceListCommand(g), newMaintenanceDeleteCommand(g))
	return cmd
}

func newMaintenanceTaskCommand(g *globalOptions, task, short string) *cobra.Command {
	var (
		namespace string
		req       maintenance.Request
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   task + " CLUSTER",
		Short: short,
		Args:  cobra.ExactArgs(1),
		Example: fmt.Sprintf(`  cnpg-admin maintenance %[1]s pg-main -n db
  cnpg-admin maintenance %[1]s pg-main --database shop --table public.orders
  cnpg-admin maintenance %[1]s pg-main --schedule "0 3 * * 0" --time-zone Europe/Berlin`, task),
	}
	cmd = clusterChange(g, cmd, &namespace, &fl, "creating", func(ctx context.Context, c *kube.Clients, ns, name string, _ []string) (*change.Plan, error) {
		r := req
		r.Namespace, r.Cluster, r.Task = ns, name, task
		return maintenance.Plan(ctx, c.Client, r, time.Now())
	})
	f := cmd.Flags()
	f.StringVar(&req.Name, "name", "", "name of the Job or CronJob (default: CLUSTER-"+task+"[-time])")
	f.StringSliceVarP(&req.Databases, "database", "d", nil, "database(s) to work on (default: all as the superuser, or the application database)")
	f.StringSliceVarP(&req.Tables, "table", "t", nil, "only these tables (schema.table), in one --database")
	f.IntVarP(&req.Jobs, "jobs", "j", 0, "parallel connections")
	f.BoolVar(&req.AsApp, "as-app", false, "run as the application user instead of the superuser")
	f.StringVar(&req.Schedule, "schedule", "", `create a CronJob on this schedule: five cron fields ("0 3 * * 0") or @daily`)
	f.StringVar(&req.TimeZone, "time-zone", "", "IANA time zone of the schedule (default: the controller manager's)")
	f.DurationVar(&req.TTL, "ttl", 0, "remove each finished Job after this long (default 24h)")
	switch task {
	case maintenance.Vacuum, maintenance.VacuumFull:
		f.BoolVar(&req.NoAnalyze, "no-analyze", false, "skip the ANALYZE")
	case maintenance.Reindex:
		f.BoolVar(&req.Blocking, "blocking", false, "reindex without CONCURRENTLY, blocking writes to each table meanwhile")
	}
	return cmd
}

func newMaintenanceListCommand(g *globalOptions) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "list CLUSTER",
		Aliases: []string{"ls"},
		Short:   "List a cluster's maintenance schedules and runs",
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
			runs, err := maintenance.List(cmd.Context(), clients.Client, ns, args[0])
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, runs)
			}
			writeMaintenance(cmd.OutOrStdout(), runs)
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	return cmd
}

func when(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04")
}

func writeMaintenance(w io.Writer, runs []maintenance.Run) {
	if len(runs) == 0 {
		fmt.Fprintln(w, "No maintenance schedules or runs.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tKIND\tTASK\tSTATE\tSCHEDULE\tSTARTED / LAST RUN\tFINISHED / LAST SUCCESS")
	for _, r := range runs {
		sched, a, b := r.Schedule, r.Started, r.Finished
		if r.Kind == "CronJob" {
			a, b = r.LastRun, r.LastSuccess
			if r.TimeZone != "" {
				sched += " " + r.TimeZone
			}
			if r.Suspended {
				sched += " (suspended)"
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Name, r.Kind, r.Task, r.State, orDash(sched), when(a), when(b))
	}
	_ = tw.Flush()
}

func newMaintenanceDeleteCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:     "delete CLUSTER NAME",
		Short:   "Delete a maintenance schedule, or stop and remove a run",
		Args:    cobra.ExactArgs(2),
		Example: `  cnpg-admin maintenance delete pg-main pg-main-vacuum`,
	}
	return clusterChange(g, cmd, &namespace, &fl, "deleting", func(ctx context.Context, c *kube.Clients, ns, name string, rest []string) (*change.Plan, error) {
		return maintenance.PlanDelete(ctx, c.Client, ns, name, rest[0])
	})
}
