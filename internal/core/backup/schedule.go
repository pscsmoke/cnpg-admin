package backup

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"github.com/robfig/cron"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

// Schedule is one ScheduledBackup resource.
type Schedule struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Cluster   string `json:"cluster"`
	// Spec is the cron expression, six fields with seconds first, as CNPG
	// reads it.
	Spec      string `json:"schedule"`
	Method    string `json:"method"`
	Plugin    string `json:"plugin,omitempty"`
	Target    string `json:"target,omitempty"`
	Online    *bool  `json:"online,omitempty"`
	Immediate bool   `json:"immediate"`
	Suspended bool   `json:"suspended"`
	// Owner is backupOwnerReference: none, self or cluster.
	Owner        string     `json:"backupOwnerReference"`
	LastSchedule *time.Time `json:"lastSchedule,omitempty"`
	NextSchedule *time.Time `json:"nextSchedule,omitempty"`
	Error        string     `json:"error,omitempty"`
	// Interval is the gap between the next two runs, 0 if unknown.
	Interval        time.Duration `json:"-"`
	IntervalSeconds int64         `json:"intervalSeconds"`
}

// ListSchedules returns ScheduledBackups by namespace, cluster and name.
func ListSchedules(ctx context.Context, c client.Reader, opts ListOptions, now time.Time) ([]Schedule, error) {
	var list cnpgv1.ScheduledBackupList
	var lo []client.ListOption
	if opts.Namespace != "" {
		lo = append(lo, client.InNamespace(opts.Namespace))
	}
	if err := c.List(ctx, &list, lo...); err != nil {
		return nil, err
	}
	out := make([]Schedule, 0, len(list.Items))
	for i := range list.Items {
		sb := &list.Items[i]
		if opts.Cluster != "" && sb.Spec.Cluster.Name != opts.Cluster {
			continue
		}
		out = append(out, SummarizeSchedule(sb, now))
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.Cluster != b.Cluster {
			return a.Cluster < b.Cluster
		}
		return a.Name < b.Name
	})
	return out, nil
}

// SummarizeSchedule turns one ScheduledBackup into a Schedule.
func SummarizeSchedule(sb *cnpgv1.ScheduledBackup, now time.Time) Schedule {
	s := Schedule{
		Namespace: sb.Namespace,
		Name:      sb.Name,
		Cluster:   sb.Spec.Cluster.Name,
		Spec:      sb.Spec.Schedule,
		Method:    string(sb.Spec.Method),
		Target:    string(sb.Spec.Target),
		Online:    sb.Spec.Online,
		Immediate: ptr.Deref(sb.Spec.Immediate, false),
		Suspended: ptr.Deref(sb.Spec.Suspend, false),
		Owner:     sb.Spec.BackupOwnerReference,
		Error:     sb.Status.Error,
	}
	if s.Method == "" {
		s.Method = string(cnpgv1.BackupMethodBarmanObjectStore)
	}
	if s.Owner == "" {
		s.Owner = "none"
	}
	if sb.Spec.PluginConfiguration != nil {
		s.Plugin = sb.Spec.PluginConfiguration.Name
	}
	if t := sb.Status.LastScheduleTime; t != nil {
		v := t.Time
		s.LastSchedule = &v
	}
	if t := sb.Status.NextScheduleTime; t != nil {
		v := t.Time
		s.NextSchedule = &v
	}
	if sched, err := ParseSchedule(sb.Spec.Schedule); err == nil {
		a := sched.Next(now)
		s.Interval = sched.Next(a).Sub(a)
		s.IntervalSeconds = int64(s.Interval.Seconds())
		if s.NextSchedule == nil && !s.Suspended {
			s.NextSchedule = &a
		}
	}
	return s
}

// ParseSchedule checks a cron expression the way the CNPG webhook does:
// six fields, seconds first, or a descriptor such as @daily or @every 6h.
// A five-field crontab is refused, because CNPG would read its first field
// as seconds and run the backup far more often than meant.
func ParseSchedule(spec string) (cron.Schedule, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, fmt.Errorf("a schedule is required, such as \"0 0 2 * * *\" (02:00 every day)")
	}
	if !strings.HasPrefix(spec, "@") {
		switch n := len(strings.Fields(spec)); {
		case n == 5:
			return nil, fmt.Errorf("schedule %q has 5 fields; CNPG wants 6 with seconds first, such as %q", spec, "0 "+spec)
		case n != 6:
			return nil, fmt.Errorf("schedule %q must have 6 fields (second minute hour day-of-month month day-of-week)", spec)
		}
	}
	s, err := cron.Parse(spec)
	if err != nil {
		return nil, fmt.Errorf("schedule %q: %w", spec, err)
	}
	return s, nil
}

// NextRuns returns the next n run times after now, in UTC.
func NextRuns(spec string, now time.Time, n int) ([]time.Time, error) {
	s, err := ParseSchedule(spec)
	if err != nil {
		return nil, err
	}
	out := make([]time.Time, 0, n)
	t := now
	for range n {
		t = s.Next(t)
		if t.IsZero() {
			break
		}
		out = append(out, t.UTC())
	}
	return out, nil
}

// ScheduleRequest asks for a new ScheduledBackup.
type ScheduleRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Name of the ScheduledBackup; empty means CLUSTER-backup.
	Name     string `json:"name,omitempty"`
	Schedule string `json:"schedule"`
	// Method, Plugin, Target and Online work as for CreateRequest.
	Method string `json:"method,omitempty"`
	Plugin string `json:"plugin,omitempty"`
	Target string `json:"target,omitempty"`
	Online *bool  `json:"online,omitempty"`
	// Immediate also takes a backup as soon as the schedule is created.
	Immediate bool `json:"immediate,omitempty"`
	// Suspend creates the schedule paused.
	Suspend bool `json:"suspend,omitempty"`
	// Owner is backupOwnerReference: none (default), self or cluster.
	Owner string `json:"backupOwnerReference,omitempty"`
}

func checkOwner(o string) error {
	switch o {
	case "", "none", "self", "cluster":
		return nil
	}
	return fmt.Errorf("backup owner reference must be none, self or cluster, not %q", o)
}

func checkTarget(t string) error {
	switch t {
	case "", string(cnpgv1.BackupTargetPrimary), string(cnpgv1.BackupTargetStandby):
		return nil
	}
	return fmt.Errorf("target must be primary or prefer-standby, not %q", t)
}

func ownerWords(o string) string {
	switch o {
	case "self":
		return "self: deleting the schedule deletes the Backup resources it made"
	case "cluster":
		return "cluster: deleting the cluster deletes the Backup resources"
	}
	return "none: Backup resources stay until deleted"
}

func runWords(spec string, now time.Time) string {
	runs, err := NextRuns(spec, now, 3)
	if err != nil || len(runs) == 0 {
		return "-"
	}
	var s []string
	for _, r := range runs {
		s = append(s, r.Format("2006-01-02 15:04:05")+" UTC")
	}
	return strings.Join(s, ", ")
}

// PlanCreateSchedule plans a new ScheduledBackup.
func PlanCreateSchedule(ctx context.Context, c client.Reader, req ScheduleRequest, now time.Time) (*change.Plan, error) {
	if req.Cluster == "" {
		return nil, fmt.Errorf("a cluster name is required")
	}
	sched, err := ParseSchedule(req.Schedule)
	if err != nil {
		return nil, err
	}
	if err := checkTarget(req.Target); err != nil {
		return nil, err
	}
	if err := checkOwner(req.Owner); err != nil {
		return nil, err
	}
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Cluster}, &cl); err != nil {
		return nil, fmt.Errorf("reading cluster %s/%s: %w", req.Namespace, req.Cluster, err)
	}
	methods := Methods(&cl)
	if len(methods) == 0 {
		return nil, fmt.Errorf("cluster %s has no backup method configured (no Barman Cloud plugin, spec.backup.barmanObjectStore or spec.backup.volumeSnapshot); configure one before scheduling backups", cl.Name)
	}
	m, err := pickMethod(methods, req.Method, req.Plugin)
	if err != nil {
		return nil, err
	}
	if req.Online != nil && m.Method != string(cnpgv1.BackupMethodVolumeSnapshot) {
		return nil, fmt.Errorf("online/offline applies to volume snapshot backups only")
	}
	name := req.Name
	if name == "" {
		name = cl.Name + "-backup"
	}
	if err := pgname.CheckResourceName(name); err != nil {
		return nil, fmt.Errorf("schedule name: %w", err)
	}
	sb := &cnpgv1.ScheduledBackup{
		TypeMeta: metav1.TypeMeta{APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "ScheduledBackup"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: cl.Namespace, Name: name,
			Labels: map[string]string{"cnpg.io/cluster": cl.Name},
		},
		Spec: cnpgv1.ScheduledBackupSpec{
			Schedule: strings.TrimSpace(req.Schedule),
			Cluster:  cnpgv1.LocalObjectReference{Name: cl.Name},
			Method:   cnpgv1.BackupMethod(m.Method),
			Target:   cnpgv1.BackupTarget(req.Target),
			Online:   req.Online,
		},
	}
	if req.Immediate {
		sb.Spec.Immediate = ptr.To(true)
	}
	if req.Suspend {
		sb.Spec.Suspend = ptr.To(true)
	}
	if req.Owner != "" {
		sb.Spec.BackupOwnerReference = req.Owner
	}
	if m.Plugin != "" {
		sb.Spec.PluginConfiguration = &cnpgv1.BackupPluginConfiguration{Name: m.Plugin}
	}
	p := &change.Plan{
		Action:    "schedule.create",
		Target:    change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:     fmt.Sprintf("Schedule backups of cluster %s", cl.Name),
		Steps:     []change.Step{{Verb: change.Create, Kind: "ScheduledBackup", Object: sb, Why: "the operator creates a Backup at each scheduled time"}},
		Manifests: []any{sb},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Schedule", name)
	p.Add("Cron", sb.Spec.Schedule)
	if req.Suspend {
		p.Add("Next runs", "none: created suspended")
	} else {
		p.Add("Next runs", runWords(sb.Spec.Schedule, now))
	}
	p.Add("Method", m.String())
	if req.Target != "" {
		p.Add("Runs on", req.Target)
	}
	if req.Online != nil {
		p.Add("Snapshot", map[bool]string{true: "online (hot)", false: "offline (cold): the instance is stopped while each snapshot is taken"}[*req.Online])
	}
	p.Add("Immediate", map[bool]string{true: "yes, a backup starts as soon as it is created", false: "no, the first backup waits for the schedule"}[req.Immediate])
	p.Add("Owner", ownerWords(req.Owner))
	p.Warnings = append(p.Warnings, scheduleWarnings(&cl, m, sched, now)...)
	if others, err := ListSchedules(ctx, c, ListOptions{Namespace: cl.Namespace, Cluster: cl.Name}, now); err == nil {
		for _, o := range others {
			if o.Method == m.Method && !o.Suspended {
				p.Warnings = append(p.Warnings, fmt.Sprintf("Schedule %s already backs up this cluster with %s (%s); two schedules double the backups.", o.Name, o.Method, o.Spec))
				break
			}
		}
	}
	return p, nil
}

func scheduleWarnings(cl *cnpgv1.Cluster, m Method, sched cron.Schedule, now time.Time) []string {
	var w []string
	a := sched.Next(now)
	if gap := sched.Next(a).Sub(a); gap > 0 && gap < time.Hour {
		w = append(w, fmt.Sprintf("This runs every %s. Base backups that often load the cluster and the object store; WAL archiving already gives point-in-time recovery between them.", gap))
	}
	if m.Method == string(cnpgv1.BackupMethodVolumeSnapshot) {
		w = append(w, "CNPG does not prune volume snapshots: old VolumeSnapshots stay until you delete them (or their Backup, depending on the snapshot class).")
	}
	if m.Method == string(cnpgv1.BackupMethodBarmanObjectStore) {
		w = append(w, "In-core Barman Cloud (spec.backup.barmanObjectStore) is deprecated and removed in CNPG 1.32; move to the Barman Cloud plugin.")
	}
	if cl.Status.Phase != "" && cl.Status.Phase != cnpgv1.PhaseHealthy {
		w = append(w, fmt.Sprintf("The cluster is not healthy right now (%q); scheduled backups may fail until it is.", cl.Status.Phase))
	}
	return w
}

// ScheduleEdit changes a ScheduledBackup. Nil fields stay as they are.
type ScheduleEdit struct {
	Namespace string  `json:"-"`
	Name      string  `json:"-"`
	Schedule  *string `json:"schedule,omitempty"`
	Method    *string `json:"method,omitempty"`
	Plugin    *string `json:"plugin,omitempty"`
	Target    *string `json:"target,omitempty"`
	Online    *bool   `json:"online,omitempty"`
	Immediate *bool   `json:"immediate,omitempty"`
	Suspend   *bool   `json:"suspend,omitempty"`
	Owner     *string `json:"backupOwnerReference,omitempty"`
}

func getSchedule(ctx context.Context, c client.Reader, namespace, name string) (*cnpgv1.ScheduledBackup, error) {
	if name == "" {
		return nil, fmt.Errorf("a schedule name is required")
	}
	var sb cnpgv1.ScheduledBackup
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &sb); err != nil {
		return nil, fmt.Errorf("reading ScheduledBackup %s/%s: %w", namespace, name, err)
	}
	return &sb, nil
}

// PlanEditSchedule plans a patch to a ScheduledBackup. The patch carries
// the resourceVersion, so it fails if someone changed the schedule since.
func PlanEditSchedule(ctx context.Context, c client.Reader, req ScheduleEdit, now time.Time) (*change.Plan, error) {
	sb, err := getSchedule(ctx, c, req.Namespace, req.Name)
	if err != nil {
		return nil, err
	}
	after := sb.DeepCopy()
	after.Status = cnpgv1.ScheduledBackupStatus{}
	after.ManagedFields = nil
	var changes []change.Detail
	add := func(label, from, to string) {
		if from != to {
			changes = append(changes, change.Detail{Label: label, Value: orNone(from) + " → " + orNone(to)})
		}
	}
	if req.Schedule != nil {
		if _, err := ParseSchedule(*req.Schedule); err != nil {
			return nil, err
		}
		after.Spec.Schedule = strings.TrimSpace(*req.Schedule)
		add("Cron", sb.Spec.Schedule, after.Spec.Schedule)
	}
	if req.Method != nil || req.Plugin != nil {
		var cl cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: sb.Namespace, Name: sb.Spec.Cluster.Name}, &cl); err != nil {
			return nil, fmt.Errorf("reading cluster %s/%s: %w", sb.Namespace, sb.Spec.Cluster.Name, err)
		}
		method, plugin := ptr.Deref(req.Method, ""), ptr.Deref(req.Plugin, "")
		if req.Method == nil {
			method = string(cnpgv1.BackupMethodPlugin)
		}
		m, err := pickMethod(Methods(&cl), method, plugin)
		if err != nil {
			return nil, err
		}
		before := SummarizeSchedule(sb, now)
		after.Spec.Method = cnpgv1.BackupMethod(m.Method)
		after.Spec.PluginConfiguration = nil
		if m.Plugin != "" {
			after.Spec.PluginConfiguration = &cnpgv1.BackupPluginConfiguration{Name: m.Plugin}
		}
		if m.Method != string(cnpgv1.BackupMethodVolumeSnapshot) {
			after.Spec.Online, after.Spec.OnlineConfiguration = nil, nil
		}
		add("Method", Method{before.Method, before.Plugin}.String(), m.String())
	}
	if req.Target != nil {
		if err := checkTarget(*req.Target); err != nil {
			return nil, err
		}
		after.Spec.Target = cnpgv1.BackupTarget(*req.Target)
		add("Runs on", string(sb.Spec.Target), *req.Target)
	}
	if req.Online != nil {
		if after.Spec.Method != cnpgv1.BackupMethodVolumeSnapshot {
			return nil, fmt.Errorf("online/offline applies to volume snapshot backups only")
		}
		after.Spec.Online = ptr.To(*req.Online)
		add("Online", boolWords(sb.Spec.Online), boolWords(req.Online))
	}
	if req.Immediate != nil {
		after.Spec.Immediate = ptr.To(*req.Immediate)
		add("Immediate", boolWords(ptr.To(ptr.Deref(sb.Spec.Immediate, false))), boolWords(req.Immediate))
	}
	if req.Suspend != nil {
		after.Spec.Suspend = ptr.To(*req.Suspend)
		add("Suspended", boolWords(ptr.To(ptr.Deref(sb.Spec.Suspend, false))), boolWords(req.Suspend))
	}
	if req.Owner != nil {
		if err := checkOwner(*req.Owner); err != nil {
			return nil, err
		}
		after.Spec.BackupOwnerReference = *req.Owner
		add("Owner", sb.Spec.BackupOwnerReference, *req.Owner)
	}
	if len(changes) == 0 {
		return nil, fmt.Errorf("nothing to change in schedule %s", sb.Name)
	}
	title := "Edit backup schedule " + sb.Name
	if len(changes) == 1 && req.Suspend != nil {
		title = map[bool]string{true: "Suspend", false: "Resume"}[*req.Suspend] + " backup schedule " + sb.Name
	}
	var fields []string
	for _, ch := range changes {
		fields = append(fields, strings.ToLower(ch.Label))
	}
	p := &change.Plan{
		Action: "schedule.edit",
		Target: change.Target{Namespace: sb.Namespace, Cluster: sb.Spec.Cluster.Name},
		Title:  title,
		Steps: []change.Step{{
			Verb: change.Patch, Kind: "ScheduledBackup", Object: after,
			Patch: client.MergeFromWithOptions(sb, client.MergeFromWithOptimisticLock{}),
			Why:   "change " + strings.Join(fields, ", "),
		}},
		Manifests: []any{after},
	}
	p.Add("Cluster", sb.Namespace+"/"+sb.Spec.Cluster.Name)
	p.Add("Schedule", sb.Name)
	p.Details = append(p.Details, changes...)
	if ptr.Deref(after.Spec.Suspend, false) {
		p.Add("Next runs", "none while suspended")
	} else {
		p.Add("Next runs", runWords(after.Spec.Schedule, now))
	}
	if req.Suspend != nil && *req.Suspend {
		p.Confirm = sb.Name
		p.Warnings = append(p.Warnings, "No scheduled backups are taken while it is suspended; WAL archiving goes on, but the restore window stops moving forward from new base backups.")
	}
	if req.Owner != nil && *req.Owner != sb.Spec.BackupOwnerReference {
		p.Warnings = append(p.Warnings, "The owner reference applies to Backups created from now on; existing Backups keep theirs.")
	}
	if req.Immediate != nil && *req.Immediate {
		p.Warnings = append(p.Warnings, "immediate only acts when a schedule is created, so changing it on an existing schedule does not start a backup; use backup create for that.")
	}
	return p, nil
}

// PlanSuspendSchedule plans suspending (suspend true) or resuming a schedule.
func PlanSuspendSchedule(ctx context.Context, c client.Reader, namespace, name string, suspend bool, now time.Time) (*change.Plan, error) {
	sb, err := getSchedule(ctx, c, namespace, name)
	if err != nil {
		return nil, err
	}
	if ptr.Deref(sb.Spec.Suspend, false) == suspend {
		return nil, fmt.Errorf("schedule %s is already %s", name, map[bool]string{true: "suspended", false: "running"}[suspend])
	}
	return PlanEditSchedule(ctx, c, ScheduleEdit{Namespace: namespace, Name: name, Suspend: &suspend}, now)
}

// PlanDeleteSchedule plans deleting a ScheduledBackup. Its Backups stay
// unless their owner reference is the schedule itself.
func PlanDeleteSchedule(ctx context.Context, c client.Reader, namespace, name string) (*change.Plan, error) {
	sb, err := getSchedule(ctx, c, namespace, name)
	if err != nil {
		return nil, err
	}
	del := sb.DeepCopy()
	p := &change.Plan{
		Action:  "schedule.delete",
		Target:  change.Target{Namespace: sb.Namespace, Cluster: sb.Spec.Cluster.Name},
		Title:   "Delete backup schedule " + sb.Name,
		Confirm: sb.Name,
		Steps:   []change.Step{{Verb: change.Delete, Kind: "ScheduledBackup", Object: del, Why: "stop taking scheduled backups"}},
	}
	p.Add("Cluster", sb.Namespace+"/"+sb.Spec.Cluster.Name)
	p.Add("Schedule", sb.Name+" ("+sb.Spec.Schedule+")")
	owned := 0
	var list cnpgv1.BackupList
	if err := c.List(ctx, &list, client.InNamespace(sb.Namespace)); err == nil {
		for _, b := range list.Items {
			for _, o := range b.OwnerReferences {
				if o.UID == sb.UID && o.Kind == "ScheduledBackup" {
					owned++
				}
			}
		}
	}
	p.Add("Owner", ownerWords(sb.Spec.BackupOwnerReference))
	if owned > 0 {
		p.Destructive = true
		p.Add("Also deleted", fmt.Sprintf("%d Backup resource(s) owned by the schedule (Kubernetes garbage collection)", owned))
		p.Warnings = append(p.Warnings, "Deleting a Backup resource does not delete Barman Cloud data in the object store (retention does that), but those backups no longer show as Backups. For volume snapshot backups, check whether the VolumeSnapshots go with them.")
	} else {
		p.Add("Backups", "existing Backup resources stay")
	}
	p.Warnings = append(p.Warnings, fmt.Sprintf("Cluster %s gets no more scheduled backups from this schedule. To pause instead, suspend it.", sb.Spec.Cluster.Name))
	return p, nil
}

func orNone(s string) string {
	if s == "" {
		return "(default)"
	}
	return s
}

func boolWords(b *bool) string {
	if b == nil {
		return ""
	}
	if *b {
		return "yes"
	}
	return "no"
}
