// Package bench plans benchmark Jobs, as "kubectl cnpg pgbench" and
// "kubectl cnpg fio" do: pgbench against a cluster's -rw service with the
// application user, and fio against a fresh volume of a storage class, to
// size storage before a cluster uses it. Results are in the Job's logs.
//
// Everything a benchmark creates carries the label LabelBench, so Cleanup
// can remove it.
package bench

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

const (
	// LabelBench names the benchmark an object belongs to.
	LabelBench = "cnpg-admin.io/bench"
	// LabelKind is pgbench or fio.
	LabelKind = "cnpg-admin.io/bench-kind"

	// FioImage is the image kubectl cnpg fio uses; it ships fio.
	FioImage = "docker.io/wallnerryan/fiotools-aio:v2"

	// DefaultTTL removes a finished Job (not the fio volume) after a day.
	DefaultTTL = 24 * time.Hour
)

// PgbenchRequest runs pgbench against a cluster.
type PgbenchRequest struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	// Name of the Job; empty means CLUSTER-pgbench-<time>.
	Name string `json:"name,omitempty"`
	// Database defaults to the cluster's application database.
	Database string `json:"database,omitempty"`
	// Init runs "pgbench -i -s Scale" first, which creates and fills the
	// pgbench_* tables (dropping them if they exist).
	Init  bool `json:"init,omitempty"`
	Scale int  `json:"scale,omitempty"`
	// Clients, Jobs and Duration set -c, -j and -T.
	Clients  int           `json:"clients,omitempty"`
	Threads  int           `json:"threads,omitempty"`
	Duration time.Duration `json:"duration,omitempty"`
	// Args are extra pgbench arguments, passed as they are.
	Args []string `json:"args,omitempty"`
	// ReadOnly runs the select-only script against the -ro service.
	ReadOnly bool `json:"readOnly,omitempty"`
	// NodeSelector places the Job's pod.
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
	TTL          time.Duration     `json:"ttl,omitempty"`
}

func labels(name, kind string) map[string]string {
	return map[string]string{LabelBench: name, LabelKind: kind}
}

func jobName(req, base string, now time.Time) (string, error) {
	n := req
	if n == "" {
		suffix := "-" + now.UTC().Format("0102-1504")
		if len(base)+len(suffix) > 52 {
			base = strings.TrimRight(base[:52-len(suffix)], "-")
		}
		n = base + suffix
	}
	if msgs := validation.IsDNS1123Label(n); len(msgs) > 0 || len(n) > 52 {
		if len(msgs) == 0 {
			msgs = []string{"must be at most 52 characters"}
		}
		return "", fmt.Errorf("job name %q: %s", n, msgs[0])
	}
	return n, nil
}

func ttlSeconds(d time.Duration) *int32 {
	if d < 0 {
		return nil
	}
	if d == 0 {
		d = DefaultTTL
	}
	return ptr.To(int32(d / time.Second))
}

func freeName(ctx context.Context, c client.Reader, namespace, name string, obj client.Object) error {
	err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, obj)
	switch {
	case err == nil:
		return fmt.Errorf("%s %s/%s already exists; pick another name", obj.GetObjectKind().GroupVersionKind().Kind, namespace, name)
	case apierrors.IsNotFound(err):
		return nil
	}
	return err
}

// PlanPgbench plans a pgbench Job.
func PlanPgbench(ctx context.Context, c client.Reader, req PgbenchRequest, now time.Time) (*change.Plan, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Cluster}, &cl); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("cluster %s/%s not found", req.Namespace, req.Cluster)
		}
		return nil, err
	}
	name, err := jobName(req.Name, req.Cluster+"-pgbench", now)
	if err != nil {
		return nil, err
	}
	if err := freeName(ctx, c, req.Namespace, name, &batchv1.Job{TypeMeta: metav1.TypeMeta{Kind: "Job"}}); err != nil {
		return nil, err
	}
	image := cl.Status.Image
	if image == "" {
		image = cl.Spec.ImageName
	}
	if image == "" {
		return nil, fmt.Errorf("cluster %s reports no image yet; wait until it runs", cl.Name)
	}
	if refusesWrites(req, &cl) {
		return nil, fmt.Errorf("cluster %s is a replica cluster and takes no writes; benchmark its source, or use the read-only test", cl.Name)
	}
	db := req.Database
	if db == "" {
		db = "app"
		if bs := cl.Spec.Bootstrap; bs != nil {
			switch {
			case bs.InitDB != nil && bs.InitDB.Database != "":
				db = bs.InitDB.Database
			case bs.Recovery != nil && bs.Recovery.Database != "":
				db = bs.Recovery.Database
			case bs.PgBaseBackup != nil && bs.PgBaseBackup.Database != "":
				db = bs.PgBaseBackup.Database
			}
		}
	}
	if err := pgname.Check("database", db); err != nil {
		return nil, err
	}

	// The pgbench command lines.
	clients := max(req.Clients, 1)
	threads := max(req.Threads, 1)
	if threads > clients {
		return nil, errors.New("threads must not exceed clients")
	}
	dur := req.Duration
	if dur == 0 {
		dur = time.Minute
	}
	if dur < time.Second || dur > 24*time.Hour {
		return nil, errors.New("duration must be between 1s and 24h")
	}
	scale := req.Scale
	if scale == 0 {
		scale = 10
	}
	if scale < 1 || scale > 100000 {
		return nil, errors.New("scale must be between 1 and 100000")
	}
	for _, a := range req.Args {
		if strings.ContainsAny(a, "\n\x00") {
			return nil, errors.New("pgbench arguments must not hold newlines")
		}
	}
	host := cl.Name + "-rw"
	run := []string{"pgbench", "--progress=10", "-c", strconv.Itoa(clients), "-j", strconv.Itoa(threads), "-T", strconv.Itoa(int(dur / time.Second))}
	if req.ReadOnly {
		host = cl.Name + "-ro"
		run = append(run, "--select-only")
	}
	run = append(run, req.Args...)

	env := []corev1.EnvVar{
		{Name: "PGHOST", Value: host},
		{Name: "PGDATABASE", Value: db},
		{Name: "PGPORT", Value: "5432"},
		{Name: "PGUSER", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: cl.Name + "-app"}, Key: "username"}}},
		{Name: "PGPASSWORD", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: cl.Name + "-app"}, Key: "password"}}},
		{Name: "PGSSLMODE", Value: "require"},
	}
	lb := labels(name, "pgbench")
	lb["cnpg.io/cluster-benchmarked"] = cl.Name
	pod := corev1.PodSpec{
		RestartPolicy:    corev1.RestartPolicyNever,
		NodeSelector:     req.NodeSelector,
		SchedulerName:    cl.Spec.SchedulerName,
		ImagePullSecrets: pullSecrets(&cl),
		SecurityContext:  &corev1.PodSecurityContext{RunAsNonRoot: ptr.To(true), SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
		Containers: []corev1.Container{{
			Name: "pgbench", Image: image, Env: env, Command: run,
			SecurityContext: restricted(),
		}},
	}
	if req.Init {
		pod.InitContainers = []corev1.Container{{
			Name: "pgbench-init", Image: image, Env: env,
			Command:         []string{"pgbench", "-i", "-s", strconv.Itoa(scale), "--quiet"},
			SecurityContext: restricted(),
		}}
	}
	job := &batchv1.Job{
		TypeMeta:   metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"},
		ObjectMeta: metav1.ObjectMeta{Namespace: req.Namespace, Name: name, Labels: lb},
		Spec: batchv1.JobSpec{
			BackoffLimit:            ptr.To[int32](0),
			TTLSecondsAfterFinished: ttlSeconds(req.TTL),
			Template:                corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: lb}, Spec: pod},
		},
	}

	p := &change.Plan{
		Action:    "bench.pgbench",
		Target:    change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:     fmt.Sprintf("Run pgbench against cluster %s", cl.Name),
		Confirm:   cl.Name,
		Steps:     []change.Step{{Verb: change.Create, Kind: "Job", Object: job, Why: "run pgbench once in a pod; the result is in its log"}},
		Manifests: []any{job},
	}
	p.Add("Job", req.Namespace+"/"+name)
	p.Add("Target", host+", database "+db+", as the application user")
	if req.Init {
		p.Add("Initialise", fmt.Sprintf("pgbench -i -s %d (about %s of data)", scale, sizeWords(scale)))
		p.Warnings = append(p.Warnings, fmt.Sprintf("Initialising drops and recreates the pgbench_accounts, pgbench_branches, pgbench_history and pgbench_tellers tables in database %s.", db))
	}
	p.Add("Run", strings.Join(run, " "))
	p.Add("Image", image)
	if !req.ReadOnly {
		p.Warnings = append(p.Warnings, "pgbench writes as hard as it can for the whole run: run it on a cluster that serves no production traffic, or expect slower queries, more WAL and replica lag meanwhile.")
	}
	if !req.Init {
		p.Warnings = append(p.Warnings, "Without initialising, the pgbench tables must already exist in "+db+".")
	}
	p.Warnings = append(p.Warnings, "Read the result with: kubectl logs -n "+req.Namespace+" job/"+name+" (also -c pgbench-init for the load). The Job is removed a day after it finishes; cnpg-admin bench cleanup "+name+" removes it now.")
	return p, nil
}

// refusesWrites reports whether a write benchmark would be refused: the
// cluster is a replica cluster.
func refusesWrites(r PgbenchRequest, cl *cnpgv1.Cluster) bool {
	if r.ReadOnly || cl.Spec.ReplicaCluster == nil {
		return false
	}
	rc := cl.Spec.ReplicaCluster
	if rc.Enabled != nil {
		return *rc.Enabled
	}
	self := rc.Self
	if self == "" {
		self = cl.Name
	}
	return rc.Primary != "" && rc.Primary != self
}

func sizeWords(scale int) string {
	mb := scale * 15 // pgbench: about 15 MB per scale unit
	if mb >= 1024 {
		return fmt.Sprintf("%.1f GB", float64(mb)/1024)
	}
	return fmt.Sprintf("%d MB", mb)
}

func pullSecrets(cl *cnpgv1.Cluster) []corev1.LocalObjectReference {
	var out []corev1.LocalObjectReference
	for _, s := range cl.Spec.ImagePullSecrets {
		out = append(out, corev1.LocalObjectReference{Name: s.Name})
	}
	return out
}

func restricted() *corev1.SecurityContext {
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: ptr.To(false),
		RunAsNonRoot:             ptr.To(true),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}
}

// FioRequest measures a storage class with fio.
type FioRequest struct {
	Namespace string `json:"namespace"`
	// Name of the Job, PVC and ConfigMap; empty means fio-<time>.
	Name         string `json:"name,omitempty"`
	StorageClass string `json:"storageClass,omitempty"`
	// Size of the volume; the test file is a quarter of it, at most 4Gi.
	Size     string        `json:"size,omitempty"`
	Duration time.Duration `json:"duration,omitempty"`
	Image    string        `json:"image,omitempty"`
	// NodeSelector places the Job's pod.
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
	TTL          time.Duration     `json:"ttl,omitempty"`
}

// fioJob is the fio job file: the access patterns of PostgreSQL. 8 KiB
// random reads and writes (data pages), and sequential 8 KiB writes with
// fdatasync (WAL).
const fioJob = `[global]
directory=/data
size=%s
runtime=%d
time_based=1
direct=1
ioengine=libaio
group_reporting=1

[random-read-8k]
rw=randread
bs=8k
iodepth=32
numjobs=1

[random-write-8k]
stonewall
rw=randwrite
bs=8k
iodepth=32
numjobs=1

[wal-write-fdatasync]
stonewall
rw=write
bs=8k
iodepth=1
fdatasync=1
numjobs=1
`

// PlanFio plans a PVC, a ConfigMap with the fio job and a Job that runs it.
func PlanFio(ctx context.Context, c client.Reader, req FioRequest, now time.Time) (*change.Plan, error) {
	if req.Namespace == "" {
		return nil, errors.New("namespace is required")
	}
	name, err := jobName(req.Name, "fio", now)
	if err != nil {
		return nil, err
	}
	for _, o := range []client.Object{
		&batchv1.Job{TypeMeta: metav1.TypeMeta{Kind: "Job"}},
		&corev1.PersistentVolumeClaim{TypeMeta: metav1.TypeMeta{Kind: "PersistentVolumeClaim"}},
		&corev1.ConfigMap{TypeMeta: metav1.TypeMeta{Kind: "ConfigMap"}},
	} {
		if err := freeName(ctx, c, req.Namespace, name, o); err != nil {
			return nil, err
		}
	}
	size := req.Size
	if size == "" {
		size = "10Gi"
	}
	q, err := resource.ParseQuantity(size)
	if err != nil || q.Sign() <= 0 {
		return nil, fmt.Errorf("size %q is not a size such as 10Gi", size)
	}
	fileMiB := min(q.Value()/4/(1<<20), 4096)
	if fileMiB < 64 {
		return nil, errors.New("size must be at least 256Mi")
	}
	dur := req.Duration
	if dur == 0 {
		dur = time.Minute
	}
	if dur < 5*time.Second || dur > 2*time.Hour {
		return nil, errors.New("duration must be between 5s and 2h per test")
	}
	if req.StorageClass != "" {
		if msgs := validation.IsDNS1123Subdomain(req.StorageClass); len(msgs) > 0 {
			return nil, fmt.Errorf("storage class %q: %s", req.StorageClass, msgs[0])
		}
	}
	image := req.Image
	if image == "" {
		image = FioImage
	}
	lb := labels(name, "fio")
	pvc := &corev1.PersistentVolumeClaim{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "PersistentVolumeClaim"},
		ObjectMeta: metav1.ObjectMeta{Namespace: req.Namespace, Name: name, Labels: lb},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: q}},
		},
	}
	if req.StorageClass != "" {
		pvc.Spec.StorageClassName = ptr.To(req.StorageClass)
	}
	cm := &corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Namespace: req.Namespace, Name: name, Labels: lb},
		Data:       map[string]string{"job.fio": fmt.Sprintf(fioJob, fmt.Sprintf("%dm", fileMiB), int(dur/time.Second))},
	}
	sc := restricted()
	sc.RunAsUser, sc.RunAsGroup = ptr.To[int64](10001), ptr.To[int64](10001)
	job := &batchv1.Job{
		TypeMeta:   metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"},
		ObjectMeta: metav1.ObjectMeta{Namespace: req.Namespace, Name: name, Labels: lb},
		Spec: batchv1.JobSpec{
			BackoffLimit:            ptr.To[int32](0),
			TTLSecondsAfterFinished: ttlSeconds(req.TTL),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lb},
				Spec: corev1.PodSpec{
					RestartPolicy:   corev1.RestartPolicyNever,
					NodeSelector:    req.NodeSelector,
					SecurityContext: &corev1.PodSecurityContext{FSGroup: ptr.To[int64](10001), SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
					Containers: []corev1.Container{{
						Name: "fio", Image: image,
						Command:         []string{"fio", "/job/job.fio", "--output-format=normal"},
						SecurityContext: sc,
						VolumeMounts: []corev1.VolumeMount{
							{Name: "data", MountPath: "/data"},
							{Name: "job", MountPath: "/job", ReadOnly: true},
						},
					}},
					Volumes: []corev1.Volume{
						{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: name}}},
						{Name: "job", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}},
					},
				},
			},
		},
	}
	p := &change.Plan{
		Action: "bench.fio",
		Target: change.Target{Namespace: req.Namespace},
		Title:  "Measure storage with fio in " + req.Namespace,
		Steps: []change.Step{
			{Verb: change.Create, Kind: "PersistentVolumeClaim", Object: pvc, Why: "a fresh volume of the storage class to test"},
			{Verb: change.Create, Kind: "ConfigMap", Object: cm, Why: "the fio job file"},
			{Verb: change.Create, Kind: "Job", Object: job, Why: "run fio once on the volume; the result is in its log"},
		},
		Manifests: []any{pvc, cm, job},
	}
	class := req.StorageClass
	if class == "" {
		class = "the default storage class"
	}
	p.Add("Volume", fmt.Sprintf("%s of %s (test file %d MiB)", size, class, fileMiB))
	p.Add("Tests", fmt.Sprintf("8k random read, 8k random write, 8k sequential write with fdatasync (WAL-like); %s each", dur))
	p.Add("Image", image)
	p.Warnings = append(p.Warnings,
		"fio drives the volume as hard as it can; on shared storage other workloads slow down meanwhile.",
		"Read the result with: kubectl logs -n "+req.Namespace+" job/"+name+". The volume stays until you run: cnpg-admin bench cleanup "+name+" -n "+req.Namespace+".")
	if req.Image == "" {
		p.Warnings = append(p.Warnings, "The image "+FioImage+" is the one kubectl cnpg fio uses; pass another image with fio on its PATH if your registry policy requires.")
	}
	return p, nil
}

// PlanCleanup deletes everything a benchmark created.
func PlanCleanup(ctx context.Context, c client.Reader, namespace, name string) (*change.Plan, error) {
	sel := client.MatchingLabels{LabelBench: name}
	in := client.InNamespace(namespace)
	p := &change.Plan{
		Action: "bench.cleanup",
		Target: change.Target{Namespace: namespace},
		Title:  "Remove benchmark " + name,
	}
	var jobs batchv1.JobList
	if err := c.List(ctx, &jobs, in, sel); err != nil {
		return nil, err
	}
	for i := range jobs.Items {
		j := &jobs.Items[i]
		j.TypeMeta = metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"}
		p.Steps = append(p.Steps, change.Step{Verb: change.Delete, Kind: "Job", Object: j, Why: "the benchmark Job (its pods go with it)"})
	}
	var pvcs corev1.PersistentVolumeClaimList
	if err := c.List(ctx, &pvcs, in, sel); err != nil {
		return nil, err
	}
	for i := range pvcs.Items {
		p.Steps = append(p.Steps, change.Step{Verb: change.Delete, Kind: "PersistentVolumeClaim", Object: &pvcs.Items[i], Why: "the test volume"})
	}
	var cms corev1.ConfigMapList
	if err := c.List(ctx, &cms, in, sel); err != nil {
		return nil, err
	}
	for i := range cms.Items {
		p.Steps = append(p.Steps, change.Step{Verb: change.Delete, Kind: "ConfigMap", Object: &cms.Items[i], Why: "the fio job file"})
	}
	if len(p.Steps) == 0 {
		return nil, fmt.Errorf("nothing labelled %s=%s in %s", LabelBench, name, namespace)
	}
	p.Add("Benchmark", namespace+"/"+name)
	p.Add("Objects", strconv.Itoa(len(p.Steps)))
	return p, nil
}
