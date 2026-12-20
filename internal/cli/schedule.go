package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

type scheduleTable struct {
	items []backup.Schedule
	now   time.Time
}

func (t scheduleTable) Headers() []string {
	return []string{"NAMESPACE", "NAME", "CLUSTER", "SCHEDULE", "METHOD", "STATE", "LAST RUN", "NEXT RUN", "OWNER"}
}

func (t scheduleTable) Rows() [][]string {
	rows := make([][]string, 0, len(t.items))
	for _, s := range t.items {
		last, next := "-", "-"
		if s.LastSchedule != nil {
			last = output.HumanDuration(t.now.Sub(*s.LastSchedule)) + " ago"
		}
		if s.NextSchedule != nil && !s.Suspended {
			next = "in " + output.HumanDuration(s.NextSchedule.Sub(t.now))
		}
		state := "active"
		switch {
		case s.Suspended:
			state = "suspended"
		case s.Error != "":
			state = "error"
		}
		rows = append(rows, []string{s.Namespace, s.Name, s.Cluster, s.Spec, backup.Method{Method: s.Method, Plugin: s.Plugin}.String(), state, last, next, s.Owner})
	}
	return rows
}

func newScheduleCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "schedule",
		Aliases: []string{"schedules", "scheduled"},
		Short:   "Manage ScheduledBackup resources (list, create, edit, suspend, resume, delete)",
		Long: `Scheduled backups are ScheduledBackup resources: at each time in the cron
schedule the operator creates a Backup. Schedules use six cron fields with
seconds first ("0 0 2 * * *" is 02:00 every day) or descriptors such as
@daily and "@every 6h". Times are in the operator's time zone, usually UTC.

Every change is checked by the API server first (dry run); suspend and
delete ask you to type the schedule's name (--yes skips the question).`,
	}
	cmd.AddCommand(newScheduleListCommand(g), newScheduleCreateCommand(g), newScheduleEditCommand(g),
		newScheduleSuspendCommand(g, true), newScheduleSuspendCommand(g, false), newScheduleDeleteCommand(g))
	return cmd
}

func newScheduleListCommand(g *globalOptions) *cobra.Command {
	var namespace, clusterName string
	var all bool
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List backup schedules with their last and next run",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			now := time.Now()
			items, _, err := listAcross(cmd, g, func(ctx context.Context, c *kube.Clients) ([]backup.Schedule, error) {
				ns, err := scopeNamespace(g, c.Context, namespace, all)
				if err != nil {
					return nil, err
				}
				return backup.ListSchedules(ctx, c.Client, backup.ListOptions{Namespace: ns, Cluster: clusterName}, now)
			})
			if items == nil && err != nil {
				return err
			}
			if f != output.Table {
				if items == nil {
					items = []backup.Schedule{}
				}
				if rerr := output.Render(cmd.OutOrStdout(), f, items); rerr != nil {
					return rerr
				}
				return err
			}
			if len(items) == 0 {
				cmd.PrintErrln("No backup schedules found.")
				return err
			}
			if rerr := output.Render(cmd.OutOrStdout(), f, scheduleTable{items: items, now: now}); rerr != nil {
				return rerr
			}
			return err
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace to list (default: the context's namespace)")
	cmd.Flags().BoolVarP(&all, "all-namespaces", "A", false, "list schedules in every namespace")
	cmd.Flags().StringVar(&clusterName, "cluster", "", "only schedules of this cluster")
	return cmd
}

func newScheduleCreateCommand(g *globalOptions) *cobra.Command {
	var (
		req             backup.ScheduleRequest
		namespace       string
		online, offline bool
		fl              changeFlags
	)
	cmd := &cobra.Command{
		Use:   "create CLUSTER --schedule CRON",
		Short: "Create a ScheduledBackup for a cluster",
		Long: `Create a ScheduledBackup. The method defaults to what the cluster is set
up for: the Barman Cloud plugin, in-core Barman Cloud or volume snapshots,
in that order. The plan shows the next three run times.

--owner decides what happens to the Backups it creates: none (default)
keeps them, self deletes them with the schedule, cluster deletes them with
the cluster.`,
		Example: `  cnpg-admin backup schedule create pg-main --schedule "0 0 2 * * *" -n db
  cnpg-admin backup schedule create pg-main --schedule @daily --immediate --owner self
  cnpg-admin backup schedule create pg-main --name pg-main-snap --schedule "@every 6h" --method volumeSnapshot --online`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if online && offline {
				return fmt.Errorf("pass --online or --offline, not both")
			}
			if online || offline {
				req.Online = &online
			}
			req.Cluster = args[0]
			now := time.Now()
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return backup.PlanCreateSchedule(ctx, c.Client, r, now)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVar(&req.Name, "name", "", "name of the ScheduledBackup (default: CLUSTER-backup)")
	f.StringVarP(&req.Schedule, "schedule", "s", "", `cron schedule, six fields with seconds first ("0 0 2 * * *") or @daily, "@every 6h" (required)`)
	f.StringVarP(&req.Method, "method", "m", "", "plugin, barmanObjectStore or volumeSnapshot (default: what the cluster is set up for)")
	f.StringVar(&req.Plugin, "plugin", "", "backup plugin for --method plugin (default: the cluster's WAL archiver plugin)")
	f.StringVarP(&req.Target, "target", "t", "", "primary or prefer-standby (default: the cluster's setting)")
	f.BoolVar(&online, "online", false, "volume snapshots: take hot snapshots")
	f.BoolVar(&offline, "offline", false, "volume snapshots: stop the instance for cold snapshots")
	f.BoolVar(&req.Immediate, "immediate", false, "also take a backup as soon as the schedule is created")
	f.BoolVar(&req.Suspend, "suspended", false, "create the schedule paused")
	f.StringVar(&req.Owner, "owner", "", "backupOwnerReference: none, self or cluster (default: none)")
	_ = cmd.MarkFlagRequired("schedule")
	fl.register(cmd, "creating")
	return cmd
}

func newScheduleEditCommand(g *globalOptions) *cobra.Command {
	var (
		namespace                         string
		sched, method, plugin, target, ow string
		online, offline, immediate        bool
		fl                                changeFlags
	)
	cmd := &cobra.Command{
		Use:   "edit SCHEDULE",
		Short: "Change a ScheduledBackup's cron schedule, method, target or owner",
		Long: `Patch a ScheduledBackup. Only the flags you pass change. The patch carries
the resource version, so it fails if someone changed the schedule since it
was read. To pause or restart a schedule use suspend and resume.`,
		Example: `  cnpg-admin backup schedule edit pg-main-backup --schedule "0 30 1 * * *" -n db
  cnpg-admin backup schedule edit pg-main-backup --target primary --dry-run`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if online && offline {
				return fmt.Errorf("pass --online or --offline, not both")
			}
			fs := cmd.Flags()
			req := backup.ScheduleEdit{Name: args[0]}
			str := func(name, v string) *string {
				if fs.Changed(name) {
					return &v
				}
				return nil
			}
			req.Schedule, req.Method, req.Plugin, req.Target, req.Owner = str("schedule", sched), str("method", method), str("plugin", plugin), str("target", target), str("owner", ow)
			if online || offline {
				req.Online = &online
			}
			if fs.Changed("immediate") {
				req.Immediate = &immediate
			}
			now := time.Now()
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return backup.PlanEditSchedule(ctx, c.Client, r, now)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the schedule (default: the context's namespace)")
	f.StringVarP(&sched, "schedule", "s", "", "new cron schedule, six fields with seconds first")
	f.StringVarP(&method, "method", "m", "", "plugin, barmanObjectStore or volumeSnapshot")
	f.StringVar(&plugin, "plugin", "", "backup plugin for --method plugin")
	f.StringVarP(&target, "target", "t", "", `primary or prefer-standby ("" for the cluster's setting)`)
	f.BoolVar(&online, "online", false, "volume snapshots: take hot snapshots")
	f.BoolVar(&offline, "offline", false, "volume snapshots: take cold snapshots")
	f.BoolVar(&immediate, "immediate", false, "set the immediate flag (it only acts when a schedule is created)")
	f.StringVar(&ow, "owner", "", "backupOwnerReference: none, self or cluster")
	fl.register(cmd, "changing")
	return cmd
}

func newScheduleSuspendCommand(g *globalOptions, suspend bool) *cobra.Command {
	var namespace string
	var fl changeFlags
	use, short := "resume SCHEDULE", "Resume a suspended backup schedule"
	if suspend {
		use, short = "suspend SCHEDULE", "Pause a backup schedule without deleting it"
	}
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			now := time.Now()
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				return backup.PlanSuspendSchedule(ctx, c.Client, ns, args[0], suspend, now)
			})
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the schedule (default: the context's namespace)")
	fl.register(cmd, "changing")
	return cmd
}

func newScheduleDeleteCommand(g *globalOptions) *cobra.Command {
	var namespace string
	var fl changeFlags
	cmd := &cobra.Command{
		Use:     "delete SCHEDULE",
		Aliases: []string{"rm"},
		Short:   "Delete a backup schedule (its Backups stay unless it owns them)",
		Long: `Delete a ScheduledBackup. Backups it already took stay, unless the
schedule's backupOwnerReference is "self": then Kubernetes deletes those
Backup resources too, and the plan says how many. You are asked to type the
schedule's name; --yes skips the question.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				return backup.PlanDeleteSchedule(ctx, c.Client, ns, args[0])
			})
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the schedule (default: the context's namespace)")
	fl.register(cmd, "deleting")
	return cmd
}

type healthTable struct {
	items []cluster.Summary
	now   time.Time
	multi bool
}

func (t healthTable) Headers() []string {
	h := []string{"NAMESPACE", "CLUSTER", "BACKUPS", "LAST BACKUP", "WAL", "SCHEDULES", "RETENTION", "NOTE"}
	if t.multi {
		h = append([]string{"CONTEXT"}, h...)
	}
	return h
}

func (t healthTable) Rows() [][]string {
	rows := make([][]string, 0, len(t.items))
	for _, s := range t.items {
		h := s.BackupHealth
		r := []string{s.Namespace, s.Name, "-", "-", "-", "-", "-", "-"}
		if h != nil {
			r[2] = backupLevel(h)
			if h.LastSuccessful != nil {
				r[3] = output.HumanDuration(t.now.Sub(*h.LastSuccessful)) + " ago"
			} else {
				r[3] = "never"
			}
			r[4] = h.WAL.State
			r[5] = fmt.Sprintf("%d/%d", h.ActiveCount, len(h.Schedules))
			r[6] = orDash(h.Retention)
			note := ""
			if h.Level != backup.OK {
				note = h.Headline()
			}
			r[7] = orDash(note)
		}
		if t.multi {
			r = append([]string{s.Context}, r...)
		}
		rows = append(rows, r)
	}
	return rows
}

func newBackupHealthCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		all       bool
		maxAge    time.Duration
		failOn    string
	)
	cmd := &cobra.Command{
		Use:   "health [CLUSTER]",
		Short: "Check backup health: last good backup, WAL archiving, failures, schedules, retention",
		Long: `Grade each cluster's backups ok, warning or critical.

Critical: WAL archiving is failing, no successful backup exists, or the
newest is more than twice as old as expected. Warning: the newest backup
is older than expected, the latest backup failed, no schedule is active,
no WAL archiving, or no backup method at all.

"Expected" is 1.5 times the shortest active schedule's interval (at least
1h), or 26h without a schedule; --max-age sets it. The newest successful
backup comes from Backup resources, the cluster status and, with the
Barman Cloud plugin, the ObjectStore's recovery window.

With a CLUSTER it prints the full report; without, one line per cluster.
--fail-on warning|critical exits 3 when any cluster is at that level or
worse, for use in monitoring scripts.`,
		Example: `  cnpg-admin backup health -A
  cnpg-admin backup health pg-main -n db
  cnpg-admin backup health -A --context prod-eu,prod-us --fail-on critical`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			var threshold backup.Level
			switch failOn {
			case "":
			case "warning":
				threshold = backup.Warning
			case "critical":
				threshold = backup.Critical
			default:
				return fmt.Errorf("--fail-on must be warning or critical, not %q", failOn)
			}
			now := time.Now()
			opts := backup.HealthOptions{MaxAge: maxAge}
			if len(args) == 1 {
				kc, err := singleContext(g, cmd.CommandPath())
				if err != nil {
					return err
				}
				clients, ns, err := connectNamespace(g.loader(), kc, namespace)
				if err != nil {
					return err
				}
				h, err := backup.CheckCluster(cmd.Context(), clients.Client, ns, args[0], now, opts)
				if err != nil {
					return err
				}
				if f != output.Table {
					err = output.Render(cmd.OutOrStdout(), f, h)
				} else {
					writeHealth(cmd.OutOrStdout(), clients.Context, ns, args[0], h, now)
				}
				if err != nil {
					return err
				}
				return failIf(threshold, h.Level)
			}
			items, multi, err := listAcross(cmd, g, func(ctx context.Context, c *kube.Clients) ([]cluster.Summary, error) {
				ns, err := scopeNamespace(g, c.Context, namespace, all)
				if err != nil {
					return nil, err
				}
				list, err := cluster.List(ctx, c.Client, c.Context, cluster.ListOptions{Namespace: ns}, now)
				if err != nil || maxAge == 0 {
					return list, err
				}
				// Re-grade with the given age; the list read everything once.
				for i := range list {
					if list[i].BackupHealth != nil {
						list[i].BackupHealth, _ = backup.CheckCluster(ctx, c.Client, list[i].Namespace, list[i].Name, now, opts)
					}
				}
				return list, nil
			})
			if items == nil && err != nil {
				return err
			}
			if f != output.Table {
				type row struct {
					Context   string         `json:"context"`
					Namespace string         `json:"namespace"`
					Cluster   string         `json:"cluster"`
					Health    *backup.Health `json:"health"`
				}
				rows := []row{}
				for _, s := range items {
					rows = append(rows, row{s.Context, s.Namespace, s.Name, s.BackupHealth})
				}
				if rerr := output.Render(cmd.OutOrStdout(), f, rows); rerr != nil {
					return rerr
				}
			} else if len(items) == 0 {
				cmd.PrintErrln("No CNPG clusters found.")
			} else if rerr := output.Render(cmd.OutOrStdout(), f, healthTable{items: items, now: now, multi: multi}); rerr != nil {
				return rerr
			}
			if err != nil {
				return err
			}
			worst := backup.OK
			for _, s := range items {
				if h := s.BackupHealth; h != nil && (h.Level == backup.Critical || (h.Level == backup.Warning && worst == backup.OK)) {
					worst = h.Level
				}
			}
			return failIf(threshold, worst)
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace (default: the context's namespace)")
	f.BoolVarP(&all, "all-namespaces", "A", false, "check clusters in every namespace")
	f.DurationVar(&maxAge, "max-age", 0, "how old the newest backup may be before it is a warning (default: from the schedule, or 26h)")
	f.StringVar(&failOn, "fail-on", "", "exit with status 3 if any cluster is at this level or worse: warning or critical")
	return cmd
}

// ErrHealth is returned when --fail-on trips; main exits 3 for it.
var ErrHealth = errors.New("backup health check failed")

func failIf(threshold, got backup.Level) error {
	if threshold == "" {
		return nil
	}
	if got == backup.Critical || (threshold == backup.Warning && got == backup.Warning) {
		return fmt.Errorf("%w: at least one cluster is %s", ErrHealth, got)
	}
	return nil
}

func writeHealth(w io.Writer, kubeContext, ns, name string, h *backup.Health, now time.Time) {
	ago := func(t *time.Time) string {
		if t == nil {
			return "never"
		}
		return t.UTC().Format("2006-01-02 15:04 UTC") + " (" + output.HumanDuration(now.Sub(*t)) + " ago)"
	}
	fmt.Fprintf(w, "Backup health of %s/%s: %s\n", ns, name, strings.ToUpper(string(h.Level)))
	line := func(label, v string) { fmt.Fprintf(w, "  %-20s %s\n", label, v) }
	line("Context", kubeContext)
	var methods []string
	for _, m := range h.Methods {
		methods = append(methods, m.String())
	}
	if len(methods) == 0 {
		methods = []string{"none configured"}
	}
	line("Methods", strings.Join(methods, ", "))
	if h.ObjectStore != nil {
		line("Object store", h.ObjectStore.Name+" (server "+h.ObjectStore.ServerName+")")
	}
	wal := h.WAL.State
	if h.WAL.Message != "" {
		wal += ": " + h.WAL.Message
	}
	line("WAL archiving", wal)
	last := ago(h.LastSuccessful)
	if h.LastSuccessfulName != "" {
		last += ", " + h.LastSuccessfulName
	}
	line("Last successful", last)
	line("Expected within", output.HumanDuration(h.MaxAge))
	if h.LastFailed != nil {
		failed := ago(h.LastFailed)
		if h.LastFailedName != "" {
			failed += ", " + h.LastFailedName
		}
		line("Last failed", failed)
	}
	if h.Running != "" {
		line("Running", h.Running)
	}
	if h.FirstRecoverability != nil {
		line("Restorable from", h.FirstRecoverability.UTC().Format("2006-01-02 15:04 UTC"))
	}
	line("Retention", orDash(h.Retention))
	sched := fmt.Sprintf("%d active of %d", h.ActiveCount, len(h.Schedules))
	if h.NextRun != nil {
		sched += ", next in " + output.HumanDuration(h.NextRun.Sub(now))
	}
	line("Schedules", sched)
	for _, s := range h.Schedules {
		state := ""
		if s.Suspended {
			state = " (suspended)"
		}
		fmt.Fprintf(w, "  %-20s %s %s%s\n", "", s.Name, s.Spec, state)
	}
	if len(h.Issues) > 0 {
		fmt.Fprintln(w, "Findings:")
		for _, i := range h.Issues {
			tag := "info"
			if i.Level != backup.OK {
				tag = string(i.Level)
			}
			fmt.Fprintf(w, "  - [%s] %s\n", tag, i.Text)
		}
	}
}
