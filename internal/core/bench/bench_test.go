package bench

import (
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func fakeClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
}

var now = time.Date(2026, 12, 21, 4, 30, 0, 0, time.UTC)

func cluster() *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{Instances: 3,
			Bootstrap: &cnpgv1.BootstrapConfiguration{InitDB: &cnpgv1.BootstrapInitDB{Database: "orders", Owner: "orders"}}},
		Status: cnpgv1.ClusterStatus{Image: "ghcr.io/cloudnative-pg/postgresql:17.6"},
	}
}

func TestPgbench(t *testing.T) {
	ctx := context.Background()
	c := fakeClient(t, cluster())
	p, err := PlanPgbench(ctx, c, PgbenchRequest{Namespace: "db", Cluster: "pg", Init: true, Scale: 100, Clients: 8, Threads: 2, Duration: 5 * time.Minute, Args: []string{"-N"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	job := p.Steps[0].Object.(*batchv1.Job)
	ctr := job.Spec.Template.Spec.Containers[0]
	if job.Name != "pg-pgbench-1221-0430" || ctr.Image != "ghcr.io/cloudnative-pg/postgresql:17.6" {
		t.Fatalf("job %s image %s", job.Name, ctr.Image)
	}
	if got := strings.Join(ctr.Command, " "); got != "pgbench --progress=10 -c 8 -j 2 -T 300 -N" {
		t.Fatalf("command = %s", got)
	}
	if got := strings.Join(job.Spec.Template.Spec.InitContainers[0].Command, " "); got != "pgbench -i -s 100 --quiet" {
		t.Fatalf("init = %s", got)
	}
	env := map[string]string{}
	for _, e := range ctr.Env {
		env[e.Name] = e.Value
		if e.ValueFrom != nil {
			env[e.Name] = e.ValueFrom.SecretKeyRef.Name + "/" + e.ValueFrom.SecretKeyRef.Key
		}
	}
	if env["PGHOST"] != "pg-rw" || env["PGDATABASE"] != "orders" || env["PGPASSWORD"] != "pg-app/password" {
		t.Fatalf("env = %v", env)
	}
	if *job.Spec.TTLSecondsAfterFinished != 86400 || job.Labels[LabelBench] != job.Name {
		t.Fatalf("ttl/labels: %v %v", *job.Spec.TTLSecondsAfterFinished, job.Labels)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	_, err = PlanPgbench(ctx, c, PgbenchRequest{Namespace: "db", Cluster: "pg"}, now)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v", err)
	}

	rep := cluster()
	rep.Name = "pg-west"
	rep.Spec.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Primary: "pg", Source: "pg"}
	c = fakeClient(t, rep)
	if _, err := PlanPgbench(ctx, c, PgbenchRequest{Namespace: "db", Cluster: "pg-west"}, now); err == nil || !strings.Contains(err.Error(), "replica cluster") {
		t.Fatalf("err = %v", err)
	}
	p, err = PlanPgbench(ctx, c, PgbenchRequest{Namespace: "db", Cluster: "pg-west", ReadOnly: true}, now)
	if err != nil || !strings.Contains(strings.Join(p.Steps[0].Object.(*batchv1.Job).Spec.Template.Spec.Containers[0].Command, " "), "--select-only") {
		t.Fatalf("read-only: %v", err)
	}
	for _, r := range []PgbenchRequest{
		{Namespace: "db", Cluster: "nope"},
		{Namespace: "db", Cluster: "pg-west", ReadOnly: true, Clients: 1, Threads: 4},
		{Namespace: "db", Cluster: "pg-west", ReadOnly: true, Name: "Bad_Name"},
	} {
		if _, err := PlanPgbench(ctx, c, r, now); err == nil {
			t.Errorf("%+v accepted", r)
		}
	}
}

func TestFioAndCleanup(t *testing.T) {
	ctx := context.Background()
	c := fakeClient(t)
	p, err := PlanFio(ctx, c, FioRequest{Namespace: "db", StorageClass: "fast", Size: "20Gi", Duration: 30 * time.Second}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 3 {
		t.Fatalf("steps = %d", len(p.Steps))
	}
	pvc := p.Steps[0].Object.(*corev1.PersistentVolumeClaim)
	cm := p.Steps[1].Object.(*corev1.ConfigMap)
	if ptr.Deref(pvc.Spec.StorageClassName, "") != "fast" || !strings.Contains(cm.Data["job.fio"], "size=4096m") || !strings.Contains(cm.Data["job.fio"], "runtime=30") {
		t.Fatalf("pvc %+v job %s", pvc.Spec, cm.Data["job.fio"])
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanFio(ctx, c, FioRequest{Namespace: "db"}, now); err == nil {
		t.Fatal("same name twice")
	}
	cp, err := PlanCleanup(ctx, c, "db", "fio-1221-0430")
	if err != nil || len(cp.Steps) != 3 {
		t.Fatalf("cleanup: %v %+v", err, cp)
	}
	if err := cp.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanCleanup(ctx, c, "db", "fio-1221-0430"); err == nil {
		t.Fatal("cleanup of nothing")
	}
	for _, r := range []FioRequest{{Namespace: "db", Name: "x", Size: "100Mi"}, {Namespace: "db", Name: "y", Duration: time.Second}, {Namespace: "db", Name: "z", Size: "lots"}} {
		if _, err := PlanFio(ctx, c, r, now); err == nil {
			t.Errorf("%+v accepted", r)
		}
	}
}
