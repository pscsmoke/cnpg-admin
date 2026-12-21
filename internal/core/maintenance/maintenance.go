// Package maintenance plans VACUUM, ANALYZE and REINDEX runs against a
// cluster as Kubernetes Jobs, or as CronJobs on a schedule. Each run uses the
// cluster's own PostgreSQL image and the client tools in it (vacuumdb and
// reindexdb) against the -rw service.
//
// This is the one place cnpg-admin writes inside PostgreSQL other than
// through CNPG resources: the Job runs the maintenance command, cnpg-admin
// itself sends no SQL. Every plan asks for the cluster's name.
package maintenance

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"github.com/robfig/cron"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

// Labels on every Job and CronJob this package creates.
const (
	LabelName    = "cnpg-admin.io/maintenance"
	LabelCluster = "cnpg-admin.io/maintenance-cluster"
	LabelTask    = "cnpg-admin.io/maintenance-task"

	DefaultTTL = 24 * time.Hour
)

// Tasks.
const (
	Vacuum     = "vacuum"      // VACUUM (ANALYZE)
	Analyze    = "analyze"     // ANALYZE only
	Reindex    = "reindex"     // REINDEX, CONCURRENTLY by default
	VacuumFull = "vacuum-full" // VACUUM FULL: rewrites tables under an exclusive lock
	Freeze     = "freeze"      // VACUUM (FREEZE), against transaction ID wraparound
)

// Tasks lists the tasks in the order interfaces offer them.
var Tasks = []string{Vacuum, Analyze, Reindex, Freeze, VacuumFull}

// Request is one maintenance run, or a schedule of them.
type Request struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	Task      string `json:"task"`
	// Name of the Job or CronJob; empty means CLUSTER-TASK-<time> (or
	// CLUSTER-TASK for a schedule).
	Name string `json:"name,omitempty"`
	// Databases to work on; empty means every database (as the
	// superuser) or the application database (as the application user).
	Databases []string `json:"databases,omitempty"`
	// Tables limits the run to these tables (schema.table), in one database.
	Tables []string `json:"tables,omitempty"`
	// Jobs runs this many connections in parallel (vacuumdb/reindexdb -j).
	Jobs int `json:"jobs,omitempty"`
	// NoAnalyze skips the ANALYZE that a vacuum does by default.
	NoAnalyze bool `json:"noAnalyze,omitempty"`
	// Blocking reindexes without CONCURRENTLY (locks writes for each index).
	Blocking bool `json:"blocking,omitempty"`
	// AsApp runs as the application user instead of the superuser.
	AsApp bool `json:"asApp,omitempty"`
	// Schedule, when set, creates a CronJob (five cron fields, the
	// Kubernetes CronJob format) instead of a Job.
	Schedule string `json:"schedule,omitempty"`
	// TimeZone of the schedule, such as Europe/Berlin; empty means the
	// controller manager's.
	TimeZone string        `json:"timeZone,omitempty"`
	TTL      time.Duration `json:"ttl,omitempty"`
}

var tableRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]*(\.[A-Za-z_][A-Za-z0-9_$]*)?$`)

func defaultDB(cl *cnpgv1.Cluster) string {
	if bs := cl.Spec.Bootstrap; bs != nil {
		switch {
		case bs.InitDB != nil && bs.InitDB.Database != "":
			return bs.InitDB.Database
		case bs.Recovery != nil && bs.Recovery.Database != "":
			return bs.Recovery.Database
		case bs.PgBaseBackup != nil && bs.PgBaseBackup.Database != "":
			return bs.PgBaseBackup.Database
		}
	}
	return "app"
}

func isReplicaCluster(cl *cnpgv1.Cluster) bool {
	rc := cl.Spec.ReplicaCluster
	if rc == nil {
		return false
	}
	if rc.Enabled != nil {
		return *rc.Enabled
	}
	self := rc.Self
	if self == "" {
		self = cl.Name
	}
	return rc.Primary != "" && rc.Primary != self
}

func superuserSecret(cl *cnpgv1.Cluster) (string, bool) {
	if cl.Spec.EnableSuperuserAccess == nil || !*cl.Spec.EnableSuperuserAccess {
		return "", false
	}
	if cl.Spec.SuperuserSecret != nil && cl.Spec.SuperuserSecret.Name != "" {
		return cl.Spec.SuperuserSecret.Name, true
	}
	return cl.Name + "-superuser", true
}

// command builds the client tool command line.
func command(task string, dbs, tables []string, jobs int, noAnalyze, blocking bool) []string {
	var cmd []string
	if task == Reindex {
		cmd = []string{"reindexdb", "--verbose"}
		if !blocking {
			cmd = append(cmd, "--concurrently")
		}
	} else {
		cmd = []string{"vacuumdb", "--verbose"}
		switch task {
		case Vacuum:
			if !noAnalyze {
				cmd = append(cmd, "--analyze")
			}
			cmd = append(cmd, "--skip-locked")
		case Analyze:
			cmd = append(cmd, "--analyze-only", "--skip-locked")
		case Freeze:
			cmd = append(cmd, "--freeze", "--skip-locked")
		case VacuumFull:
			cmd = append(cmd, "--full")
			if !noAnalyze {
				cmd = append(cmd, "--analyze")
			}
		}
	}
	if jobs > 1 {
		cmd = append(cmd, "--jobs", strconv.Itoa(jobs))
	}
	if len(dbs) == 0 {
		cmd = append(cmd, "--all")
	}
	for _, t := range tables {
		cmd = append(cmd, "--table", t)
	}
	return cmd
}

// Plan checks the request and plans the Job or CronJob.
func Plan(ctx context.Context, c client.Reader, req Request, now time.Time) (*change.Plan, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Cluster}, &cl); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("cluster %s/%s not found", req.Namespace, req.Cluster)
		}
		return nil, err
	}
	task := strings.ToLower(strings.TrimSpace(req.Task))
	if task == "" {
		task = Vacuum
	}
	if !slices.Contains(Tasks, task) {
		return nil, fmt.Errorf("task %q: use one of %s", req.Task, strings.Join(Tasks, ", "))
	}
	if isReplicaCluster(&cl) {
		return nil, fmt.Errorf("cluster %s is a replica cluster: its databases are read-only, and maintenance on its source reaches it through WAL", cl.Name)
	}
	if cl.Annotations["cnpg.io/hibernation"] == "on" {
		return nil, fmt.Errorf("cluster %s is hibernated; wake it first", cl.Name)
	}
	image := cl.Status.Image
	if image == "" {
		image = cl.Spec.ImageName
	}
	if image == "" {
		return nil, fmt.Errorf("cluster %s reports no image yet; wait until it runs", cl.Name)
	}
	if req.Jobs < 0 || req.Jobs > 32 {
		return nil, errors.New("jobs must be between 1 and 32")
	}
	if req.NoAnalyze && (task == Analyze || task == Reindex || task == Freeze) {
		return nil, fmt.Errorf("--no-analyze applies to vacuum and vacuum-full only")
	}
	if req.Blocking && task != Reindex {
		return nil, fmt.Errorf("--blocking applies to reindex only")
	}

	// Who runs it.
	secret, super := superuserSecret(&cl)
	asApp := req.AsApp || !super
	if asApp {
		secret = cl.Name + "-app"
	}
	var dbs []string
	for _, d := range req.Databases {
		if d = strings.TrimSpace(d); d != "" {
			if err := pgname.Check("database", d); err != nil {
				return nil, err
			}
			dbs = append(dbs, d)
		}
	}
	if asApp && len(dbs) == 0 {
		dbs = []string{defaultDB(&cl)}
	}
	var tables []string
	for _, t := range req.Tables {
		if t = strings.TrimSpace(t); t != "" {
			if !tableRe.MatchString(t) {
				return nil, fmt.Errorf("table %q: use table or schema.table, plain identifiers only", t)
			}
			tables = append(tables, t)
		}
	}
	if len(tables) > 0 && len(dbs) != 1 {
		return nil, errors.New("--table needs exactly one database (--database)")
	}

	// Name.
	base := cl.Name + "-" + task
	name := strings.TrimSpace(req.Name)
	scheduled := strings.TrimSpace(req.Schedule) != ""
	if name == "" {
		name = base
		if !scheduled {
			name = base + "-" + now.UTC().Format("0102-1504")
		}
		if len(name) > 52 {
			name = strings.TrimRight(name[:52], "-")
		}
	}
	if msgs := validation.IsDNS1123Label(name); len(msgs) > 0 || len(name) > 52 {
		if len(msgs) == 0 {
			msgs = []string{"must be at most 52 characters"}
		}
		return nil, fmt.Errorf("name %q: %s", name, msgs[0])
	}

	// Pod.
	env := []corev1.EnvVar{
		{Name: "PGHOST", Value: cl.Name + "-rw"},
		{Name: "PGPORT", Value: "5432"},
		{Name: "PGSSLMODE", Value: "require"},
		{Name: "PGUSER", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: "username"}}},
		{Name: "PGPASSWORD", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: "password"}}},
		{Name: "PGAPPNAME", Value: "cnpg-admin-maintenance"},
	}
	run := command(task, dbs, tables, req.Jobs, req.NoAnalyze, req.Blocking)
	var containers []corev1.Container
	if len(dbs) == 0 {
		env = append(env, corev1.EnvVar{Name: "PGDATABASE", Value: "postgres"})
		containers = append(containers, container(task, image, env, run))
	} else {
		// One container per database, run in order as init containers, so a
		// failure stops the rest and each has its own log.
		for i, d := range dbs {
			cmd := append(slices.Clone(run), "--dbname", d)
			ct := container(fmt.Sprintf("%s-%d", task, i+1), image, env, cmd)
			containers = append(containers, ct)
		}
	}
	lb := map[string]string{LabelName: name, LabelCluster: cl.Name, LabelTask: task}
	pod := corev1.PodSpec{
		RestartPolicy:    corev1.RestartPolicyNever,
		SchedulerName:    cl.Spec.SchedulerName,
		ImagePullSecrets: pullSecrets(&cl),
		SecurityContext:  &corev1.PodSecurityContext{RunAsNonRoot: ptr.To(true), SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
	}
	last := len(containers) - 1
	pod.InitContainers = containers[:last]
	pod.Containers = containers[last:]
	jobSpec := batchv1.JobSpec{
		BackoffLimit: ptr.To[int32](0),
		Template:     corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: lb}, Spec: pod},
	}

	p := &change.Plan{
		Action:  "maintenance." + task,
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Confirm: cl.Name,
	}
	who := "the superuser (" + secret + ")"
	if asApp {
		who = "the application user (" + secret + ")"
	}
	where := "every database"
	if len(dbs) > 0 {
		where = "database " + strings.Join(dbs, ", ")
	}
	if len(tables) > 0 {
		where += ", tables " + strings.Join(tables, ", ")
	}
	var obj client.Object
	if scheduled {
		sched := strings.TrimSpace(req.Schedule)
		if len(strings.Fields(sched)) == 6 {
			return nil, fmt.Errorf("schedule %q has six fields; CronJobs take five (no seconds)", sched)
		}
		if _, err := cron.ParseStandard(sched); err != nil || strings.HasPrefix(sched, "TZ=") || strings.HasPrefix(sched, "CRON_TZ=") {
			return nil, fmt.Errorf("schedule %q: use five cron fields (minute hour day month weekday), such as \"0 3 * * 0\", or @daily; set the zone with --time-zone", sched)
		}
		var existing batchv1.CronJob
		if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: name}, &existing); err == nil {
			return nil, fmt.Errorf("CronJob %s/%s already exists; delete it first or pick another --name", req.Namespace, name)
		}
		jobSpec.TTLSecondsAfterFinished = ttl(req.TTL)
		cj := &batchv1.CronJob{
			TypeMeta:   metav1.TypeMeta{APIVersion: "batch/v1", Kind: "CronJob"},
			ObjectMeta: metav1.ObjectMeta{Namespace: req.Namespace, Name: name, Labels: lb},
			Spec: batchv1.CronJobSpec{
				Schedule:                   sched,
				ConcurrencyPolicy:          batchv1.ForbidConcurrent,
				SuccessfulJobsHistoryLimit: ptr.To[int32](3),
				FailedJobsHistoryLimit:     ptr.To[int32](3),
				JobTemplate:                batchv1.JobTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: lb}, Spec: jobSpec},
			},
		}
		if tz := strings.TrimSpace(req.TimeZone); tz != "" {
			if _, err := time.LoadLocation(tz); err != nil {
				return nil, fmt.Errorf("time zone %q is not a known IANA zone", tz)
			}
			cj.Spec.TimeZone = ptr.To(tz)
		}
		obj = cj
		p.Title = fmt.Sprintf("Schedule %s on cluster %s", words(task), cl.Name)
		p.Steps = []change.Step{{Verb: change.Create, Kind: "CronJob", Object: cj, Why: "Kubernetes starts a Job at each scheduled time; a run is skipped while the previous one is still going"}}
		p.Add("CronJob", req.Namespace+"/"+name)
		s := sched
		if cj.Spec.TimeZone != nil {
			s += " (" + *cj.Spec.TimeZone + ")"
		}
		p.Add("Schedule", s)
	} else {
		if req.TimeZone != "" {
			return nil, errors.New("--time-zone needs --schedule")
		}
		var existing batchv1.Job
		if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: name}, &existing); err == nil {
			return nil, fmt.Errorf("Job %s/%s already exists; pick another --name", req.Namespace, name)
		}
		jobSpec.TTLSecondsAfterFinished = ttl(req.TTL)
		job := &batchv1.Job{
			TypeMeta:   metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"},
			ObjectMeta: metav1.ObjectMeta{Namespace: req.Namespace, Name: name, Labels: lb},
			Spec:       jobSpec,
		}
		obj = job
		p.Title = fmt.Sprintf("Run %s on cluster %s", words(task), cl.Name)
		p.Steps = []change.Step{{Verb: change.Create, Kind: "Job", Object: job, Why: "run it once in a pod; the output is in its log"}}
		p.Add("Job", req.Namespace+"/"+name)
	}
	p.Manifests = []any{obj}
	p.Add("Runs", strings.Join(run, " ")+dbWords(dbs))
	p.Add("On", where+", through "+cl.Name+"-rw as "+who)
	p.Add("Image", image)

	switch task {
	case VacuumFull:
		p.Destructive = true
		p.Warnings = append(p.Warnings, "VACUUM FULL rewrites each table under an ACCESS EXCLUSIVE lock: reads and writes on it wait until it finishes, and it needs free disk for a full copy of the largest table. Run it in a maintenance window, on named tables where possible.")
	case Reindex:
		if req.Blocking {
			p.Warnings = append(p.Warnings, "Without CONCURRENTLY, REINDEX blocks writes to each table while its indexes are rebuilt.")
		} else {
			p.Warnings = append(p.Warnings, "REINDEX CONCURRENTLY builds each index again next to the old one: it needs that much free disk and more WAL, and system catalogs are skipped.")
		}
	case Freeze:
		p.Warnings = append(p.Warnings, "VACUUM FREEZE reads and writes every table page that is not frozen yet, which can be a lot of I/O and WAL on a large database.")
	case Vacuum, Analyze:
		p.Warnings = append(p.Warnings, "Autovacuum already does this on its own; a manual run helps after a bulk load or delete, or before a busy period. Tables that are locked are skipped.")
	}
	if req.Jobs > 1 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("--jobs %d opens %d connections at once and works on several tables in parallel; check max_connections and the I/O headroom.", req.Jobs, req.Jobs))
	}
	if !super && !req.AsApp {
		p.Warnings = append(p.Warnings, fmt.Sprintf("Superuser access is off for cluster %s, so this runs as the application user on %s and skips tables it does not own. Turn on spec.enableSuperuserAccess to cover every database.", cl.Name, strings.Join(dbs, ", ")))
	}
	p.Warnings = append(p.Warnings, "The replicas get the result through WAL; a large run adds replication lag and WAL archive volume while it goes.")
	if scheduled {
		p.Warnings = append(p.Warnings, "Each run's output is in its Job's log: cnpg-admin maintenance list "+cl.Name+" shows the last runs.")
	} else {
		p.Warnings = append(p.Warnings, "Read the output with: kubectl logs -n "+req.Namespace+" job/"+name+" --all-containers. The Job is removed a day after it finishes.")
	}
	return p, nil
}

func container(name, image string, env []corev1.EnvVar, cmd []string) corev1.Container {
	return corev1.Container{
		Name: name, Image: image, Env: env, Command: cmd,
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: ptr.To(false),
			RunAsNonRoot:             ptr.To(true),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
	}
}

func pullSecrets(cl *cnpgv1.Cluster) []corev1.LocalObjectReference {
	var out []corev1.LocalObjectReference
	for _, s := range cl.Spec.ImagePullSecrets {
		out = append(out, corev1.LocalObjectReference{Name: s.Name})
	}
	return out
}

func ttl(d time.Duration) *int32 {
	if d < 0 {
		return nil
	}
	if d == 0 {
		d = DefaultTTL
	}
	return ptr.To(int32(d / time.Second))
}

func words(task string) string {
	switch task {
	case Vacuum:
		return "VACUUM ANALYZE"
	case Analyze:
		return "ANALYZE"
	case Reindex:
		return "REINDEX"
	case Freeze:
		return "VACUUM FREEZE"
	case VacuumFull:
		return "VACUUM FULL"
	}
	return task
}

func dbWords(dbs []string) string {
	switch len(dbs) {
	case 0:
		return ""
	case 1:
		return " --dbname " + dbs[0]
	}
	return " --dbname DB, for each of " + strings.Join(dbs, ", ")
}

// Run is one maintenance Job or schedule.
type Run struct {
	Name      string     `json:"name"`
	Kind      string     `json:"kind"` // Job or CronJob
	Task      string     `json:"task"`
	Schedule  string     `json:"schedule,omitempty"`
	TimeZone  string     `json:"timeZone,omitempty"`
	Suspended bool       `json:"suspended,omitempty"`
	State     string     `json:"state"` // running, succeeded, failed, scheduled
	Started   *time.Time `json:"started,omitempty"`
	Finished  *time.Time `json:"finished,omitempty"`
	// LastRun and LastSuccess are for schedules.
	LastRun     *time.Time `json:"lastRun,omitempty"`
	LastSuccess *time.Time `json:"lastSuccess,omitempty"`
	// Owner is the CronJob a Job was started by.
	Owner string `json:"owner,omitempty"`
}

// List returns the maintenance Jobs and CronJobs for a cluster, schedules
// first, then Jobs newest first.
func List(ctx context.Context, c client.Reader, namespace, cluster string) ([]Run, error) {
	sel := client.MatchingLabels{LabelCluster: cluster}
	var cjs batchv1.CronJobList
	if err := c.List(ctx, &cjs, client.InNamespace(namespace), sel); err != nil {
		return nil, fmt.Errorf("listing CronJobs: %w", err)
	}
	var jobs batchv1.JobList
	if err := c.List(ctx, &jobs, client.InNamespace(namespace), sel); err != nil {
		return nil, fmt.Errorf("listing Jobs: %w", err)
	}
	var out []Run
	for _, cj := range cjs.Items {
		r := Run{Name: cj.Name, Kind: "CronJob", Task: cj.Labels[LabelTask], Schedule: cj.Spec.Schedule, State: "scheduled",
			Suspended: cj.Spec.Suspend != nil && *cj.Spec.Suspend}
		if cj.Spec.TimeZone != nil {
			r.TimeZone = *cj.Spec.TimeZone
		}
		if t := cj.Status.LastScheduleTime; t != nil {
			r.LastRun = &t.Time
		}
		if t := cj.Status.LastSuccessfulTime; t != nil {
			r.LastSuccess = &t.Time
		}
		if len(cj.Status.Active) > 0 {
			r.State = "running"
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	var runs []Run
	for _, j := range jobs.Items {
		r := Run{Name: j.Name, Kind: "Job", Task: j.Labels[LabelTask], State: jobState(&j)}
		for _, o := range j.OwnerReferences {
			if o.Kind == "CronJob" {
				r.Owner = o.Name
			}
		}
		if t := j.Status.StartTime; t != nil {
			r.Started = &t.Time
		}
		if t := j.Status.CompletionTime; t != nil {
			r.Finished = &t.Time
		}
		runs = append(runs, r)
	}
	sort.Slice(runs, func(i, j int) bool {
		a, b := runs[i].Started, runs[j].Started
		switch {
		case a == nil:
			return b != nil
		case b == nil:
			return false
		}
		return a.After(*b)
	})
	return append(out, runs...), nil
}

func jobState(j *batchv1.Job) string {
	for _, c := range j.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			return "succeeded"
		case batchv1.JobFailed:
			return "failed"
		}
	}
	if j.Status.Succeeded > 0 {
		return "succeeded"
	}
	if j.Status.Failed > 0 {
		return "failed"
	}
	return "running"
}

// PlanDelete plans removing a maintenance Job (stopping it if it runs) or
// schedule. It refuses objects this package did not create.
func PlanDelete(ctx context.Context, c client.Reader, namespace, cluster, name string) (*change.Plan, error) {
	var obj client.Object
	kind := "CronJob"
	cj := &batchv1.CronJob{}
	err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, cj)
	switch {
	case err == nil:
		obj = cj
	case apierrors.IsNotFound(err):
		job := &batchv1.Job{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, job); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("no maintenance Job or CronJob %s/%s", namespace, name)
			}
			return nil, err
		}
		obj, kind = job, "Job"
	default:
		return nil, err
	}
	if obj.GetLabels()[LabelCluster] != cluster || obj.GetLabels()[LabelName] == "" {
		return nil, fmt.Errorf("%s %s/%s is not a cnpg-admin maintenance run for cluster %s; leaving it alone", kind, namespace, name, cluster)
	}
	p := &change.Plan{
		Action: "maintenance.delete",
		Target: change.Target{Namespace: namespace, Cluster: cluster},
		Steps:  []change.Step{{Verb: change.Delete, Kind: kind, Object: obj, Propagation: metav1.DeletePropagationBackground, Why: "remove it and its pods"}},
	}
	if kind == "CronJob" {
		p.Title = fmt.Sprintf("Delete maintenance schedule %s on cluster %s", name, cluster)
		p.Add("Schedule", cj.Spec.Schedule+" ("+cj.Labels[LabelTask]+")")
		p.Warnings = append(p.Warnings, "Jobs it already started are removed with it; a run in progress is stopped.")
	} else {
		p.Title = fmt.Sprintf("Delete maintenance Job %s on cluster %s", name, cluster)
		if s := jobState(obj.(*batchv1.Job)); s == "running" {
			p.Warnings = append(p.Warnings, "The Job is still running: deleting it stops the command. A VACUUM or REINDEX that is stopped part way leaves nothing broken; work already done is kept, and a stopped REINDEX CONCURRENTLY can leave an invalid index named *_ccnew to drop.")
		}
	}
	return p, nil
}
