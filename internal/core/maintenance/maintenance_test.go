package maintenance

import (
	"context"
	"slices"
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

var now = time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC)

func pg(super bool) *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{Instances: 3, ImageName: "ghcr.io/cloudnative-pg/postgresql:17.5", EnableSuperuserAccess: ptr.To(super),
			Bootstrap: &cnpgv1.BootstrapConfiguration{InitDB: &cnpgv1.BootstrapInitDB{Database: "shop", Owner: "shop"}}},
	}
}

func fixture(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&batchv1.Job{}).Build()
}

func env(c corev1.Container, name string) string {
	for _, e := range c.Env {
		if e.Name == name {
			if e.ValueFrom != nil {
				return e.ValueFrom.SecretKeyRef.Name
			}
			return e.Value
		}
	}
	return ""
}

func TestVacuumAllAsSuperuser(t *testing.T) {
	c := fixture(t, pg(true))
	p, err := Plan(context.Background(), c, Request{Namespace: "db", Cluster: "pg", Jobs: 4}, now)
	if err != nil {
		t.Fatal(err)
	}
	job := p.Steps[0].Object.(*batchv1.Job)
	ct := job.Spec.Template.Spec.Containers[0]
	if job.Name != "pg-vacuum-1221-0300" || p.Confirm != "pg" || p.Destructive || len(job.Spec.Template.Spec.InitContainers) != 0 {
		t.Fatalf("job = %+v", job)
	}
	want := []string{"vacuumdb", "--verbose", "--analyze", "--skip-locked", "--jobs", "4", "--all"}
	if !slices.Equal(ct.Command, want) || env(ct, "PGUSER") != "pg-superuser" || env(ct, "PGHOST") != "pg-rw" || ct.Image != "ghcr.io/cloudnative-pg/postgresql:17.5" {
		t.Fatalf("container = %+v", ct)
	}
	if *job.Spec.TTLSecondsAfterFinished != 86400 || job.Labels[LabelCluster] != "pg" || job.Labels[LabelTask] != Vacuum {
		t.Fatalf("job meta = %+v %+v", job.Labels, job.Spec)
	}
}

func TestReindexScheduledAsApp(t *testing.T) {
	c := fixture(t, pg(false))
	p, err := Plan(context.Background(), c, Request{Namespace: "db", Cluster: "pg", Task: "reindex", Schedule: "0 3 * * 0", TimeZone: "Europe/Berlin"}, now)
	if err != nil {
		t.Fatal(err)
	}
	cj := p.Steps[0].Object.(*batchv1.CronJob)
	ct := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]
	if cj.Name != "pg-reindex" || *cj.Spec.TimeZone != "Europe/Berlin" || cj.Spec.ConcurrencyPolicy != batchv1.ForbidConcurrent {
		t.Fatalf("cronjob = %+v", cj.Spec)
	}
	want := []string{"reindexdb", "--verbose", "--concurrently", "--dbname", "shop"}
	if !slices.Equal(ct.Command, want) || env(ct, "PGUSER") != "pg-app" {
		t.Fatalf("container = %+v", ct)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "Superuser access is off") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
}

func TestSeveralDatabasesAndTables(t *testing.T) {
	c := fixture(t, pg(true))
	p, err := Plan(context.Background(), c, Request{Namespace: "db", Cluster: "pg", Task: "vacuum-full", Databases: []string{"a", "b"}, NoAnalyze: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	spec := p.Steps[0].Object.(*batchv1.Job).Spec.Template.Spec
	if len(spec.InitContainers) != 1 || spec.InitContainers[0].Command[len(spec.InitContainers[0].Command)-1] != "a" || spec.Containers[0].Command[len(spec.Containers[0].Command)-1] != "b" || !p.Destructive {
		t.Fatalf("spec = %+v", spec)
	}
	p, err = Plan(context.Background(), c, Request{Namespace: "db", Cluster: "pg", Task: "analyze", Databases: []string{"shop"}, Tables: []string{"public.orders"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	cmd := p.Steps[0].Object.(*batchv1.Job).Spec.Template.Spec.Containers[0].Command
	if !slices.Equal(cmd, []string{"vacuumdb", "--verbose", "--analyze-only", "--skip-locked", "--table", "public.orders", "--dbname", "shop"}) {
		t.Fatalf("cmd = %v", cmd)
	}
}

func TestRefusals(t *testing.T) {
	rep := pg(true)
	rep.Name = "rep"
	rep.Spec.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Enabled: ptr.To(true), Source: "x"}
	taken := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-vacuum"}}
	c := fixture(t, pg(true), rep, taken)
	for want, r := range map[string]Request{
		"not found":              {Cluster: "nope"},
		"use one of":             {Cluster: "pg", Task: "cluster"},
		"replica cluster":        {Cluster: "rep"},
		"exactly one database":   {Cluster: "pg", Tables: []string{"t"}},
		"plain identifiers":      {Cluster: "pg", Databases: []string{"d"}, Tables: []string{"t; drop"}},
		"six fields":             {Cluster: "pg", Name: "x", Schedule: "0 0 3 * * *"},
		"five cron fields":       {Cluster: "pg", Name: "x", Schedule: "nightly"},
		"already exists":         {Cluster: "pg", Schedule: "@daily"},
		"not a known IANA":       {Cluster: "pg", Name: "x", Schedule: "@daily", TimeZone: "Mars/Olympus"},
		"needs --schedule":       {Cluster: "pg", TimeZone: "UTC"},
		"reindex only":           {Cluster: "pg", Blocking: true},
		"vacuum and vacuum-full": {Cluster: "pg", Task: "analyze", NoAnalyze: true},
		"between 1 and 32":       {Cluster: "pg", Jobs: 64},
	} {
		r.Namespace = "db"
		if _, err := Plan(context.Background(), c, r, now); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", want, err)
		}
	}
}

func TestListAndDelete(t *testing.T) {
	ctx := context.Background()
	start := metav1.NewTime(now)
	lb := map[string]string{LabelName: "pg-vacuum", LabelCluster: "pg", LabelTask: Vacuum}
	cj := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-vacuum", Labels: lb}, Spec: batchv1.CronJobSpec{Schedule: "@daily"},
		Status: batchv1.CronJobStatus{LastSuccessfulTime: &start}}
	done := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-vacuum-1", Labels: lb,
		OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "pg-vacuum", APIVersion: "batch/v1", UID: "u"}}},
		Status: batchv1.JobStatus{StartTime: &start, Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}}}
	other := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "backup-job"}}
	c := fixture(t, pg(true), cj, done, other)
	runs, err := List(ctx, c, "db", "pg")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].Kind != "CronJob" || runs[0].LastSuccess == nil || runs[1].State != "succeeded" || runs[1].Owner != "pg-vacuum" {
		t.Fatalf("runs = %+v", runs)
	}
	p, err := PlanDelete(ctx, c, "db", "pg", "pg-vacuum")
	if err != nil || p.Steps[0].Kind != "CronJob" {
		t.Fatalf("delete = %+v, %v", p, err)
	}
	if _, err := PlanDelete(ctx, c, "db", "pg", "backup-job"); err == nil || !strings.Contains(err.Error(), "leaving it alone") {
		t.Fatalf("err = %v", err)
	}
	if _, err := PlanDelete(ctx, c, "db", "pg", "gone"); err == nil {
		t.Fatal("deleted a missing run")
	}
}
