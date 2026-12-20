package backup

import (
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func TestParseSchedule(t *testing.T) {
	for spec, ok := range map[string]bool{
		"0 0 2 * * *":   true,
		"@daily":        true,
		"@every 6h":     true,
		"0 2 * * *":     false, // five fields: CNPG reads 0 as seconds
		"":              false,
		"0 0 25 * * *":  false,
		"* * * * * * *": false,
	} {
		_, err := ParseSchedule(spec)
		if (err == nil) != ok {
			t.Errorf("ParseSchedule(%q) err = %v, want ok=%v", spec, err, ok)
		}
	}
	if _, err := ParseSchedule("0 2 * * *"); err == nil || !strings.Contains(err.Error(), `"0 0 2 * * *"`) {
		t.Fatalf("five-field hint missing: %v", err)
	}
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	runs, err := NextRuns("0 0 2 * * *", now, 2)
	if err != nil || len(runs) != 2 || !runs[0].Equal(time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC)) {
		t.Fatalf("runs = %v, %v", runs, err)
	}
}

func scheduleFixture(t *testing.T) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	plugin := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{
			Plugins: []cnpgv1.PluginConfiguration{{Name: BarmanPlugin, IsWALArchiver: ptr.To(true), Parameters: map[string]string{"barmanObjectName": "store"}}},
			Backup:  &cnpgv1.BackupConfiguration{VolumeSnapshot: &cnpgv1.VolumeSnapshotConfiguration{}},
		},
		Status: cnpgv1.ClusterStatus{Phase: cnpgv1.PhaseHealthy},
	}
	bare := &cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "bare"}}
	nightly := &cnpgv1.ScheduledBackup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-nightly", UID: "sched-uid"},
		Spec: cnpgv1.ScheduledBackupSpec{
			Schedule: "0 0 2 * * *", Cluster: cnpgv1.LocalObjectReference{Name: "pg"},
			Method: cnpgv1.BackupMethodPlugin, PluginConfiguration: &cnpgv1.BackupPluginConfiguration{Name: BarmanPlugin},
			BackupOwnerReference: "self",
		},
	}
	owned := &cnpgv1.Backup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-nightly-1", OwnerReferences: []metav1.OwnerReference{{APIVersion: "postgresql.cnpg.io/v1", Kind: "ScheduledBackup", Name: "pg-nightly", UID: "sched-uid"}}},
		Spec:       cnpgv1.BackupSpec{Cluster: cnpgv1.LocalObjectReference{Name: "pg"}},
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(plugin, bare, nightly, owned).Build()
}

func TestPlanCreateSchedule(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	c := scheduleFixture(t)

	p, err := PlanCreateSchedule(ctx, c, ScheduleRequest{Namespace: "db", Cluster: "pg", Schedule: "0 30 3 * * *", Immediate: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	sb := p.Steps[0].Object.(*cnpgv1.ScheduledBackup)
	if sb.Name != "pg-backup" || sb.Spec.Method != cnpgv1.BackupMethodPlugin || sb.Spec.PluginConfiguration.Name != BarmanPlugin || !*sb.Spec.Immediate || sb.Labels["cnpg.io/cluster"] != "pg" {
		t.Fatalf("schedule = %+v", sb.Spec)
	}
	if w := strings.Join(p.Warnings, "\n"); !strings.Contains(w, "pg-nightly already backs up") {
		t.Fatalf("warnings = %q", w)
	}
	if err := p.Apply(ctx, c, true); err != nil {
		t.Fatal(err)
	}

	p, err = PlanCreateSchedule(ctx, c, ScheduleRequest{Namespace: "db", Cluster: "pg", Name: "pg-snap", Schedule: "@every 30m", Method: "volumeSnapshot", Online: ptr.To(true), Owner: "cluster"}, now)
	if err != nil {
		t.Fatal(err)
	}
	sb = p.Steps[0].Object.(*cnpgv1.ScheduledBackup)
	if sb.Spec.Method != cnpgv1.BackupMethodVolumeSnapshot || sb.Spec.PluginConfiguration != nil || !*sb.Spec.Online || sb.Spec.BackupOwnerReference != "cluster" {
		t.Fatalf("schedule = %+v", sb.Spec)
	}
	if w := strings.Join(p.Warnings, "\n"); !strings.Contains(w, "every 30m") || !strings.Contains(w, "does not prune volume snapshots") {
		t.Fatalf("warnings = %q", w)
	}

	for _, bad := range []ScheduleRequest{
		{Namespace: "db", Cluster: "bare", Schedule: "@daily"},
		{Namespace: "db", Cluster: "pg", Schedule: "0 2 * * *"},
		{Namespace: "db", Cluster: "pg", Schedule: "@daily", Method: "barmanObjectStore"},
		{Namespace: "db", Cluster: "pg", Schedule: "@daily", Owner: "everyone"},
		{Namespace: "db", Cluster: "pg", Schedule: "@daily", Online: ptr.To(true)},
	} {
		if _, err := PlanCreateSchedule(ctx, c, bad, now); err == nil {
			t.Errorf("PlanCreateSchedule(%+v) succeeded", bad)
		}
	}
}

func TestPlanEditSuspendDeleteSchedule(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	c := scheduleFixture(t)

	p, err := PlanSuspendSchedule(ctx, c, "db", "pg-nightly", true, now)
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "Suspend backup schedule pg-nightly" || p.Confirm != "pg-nightly" {
		t.Fatalf("plan = %+v", p)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var sb cnpgv1.ScheduledBackup
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-nightly"}, &sb); err != nil || !*sb.Spec.Suspend {
		t.Fatalf("suspend not applied: %+v %v", sb.Spec, err)
	}
	if _, err := PlanSuspendSchedule(ctx, c, "db", "pg-nightly", true, now); err == nil {
		t.Fatal("suspending twice succeeded")
	}

	cron, method := "0 0 4 * * 0", "volumeSnapshot"
	p, err = PlanEditSchedule(ctx, c, ScheduleEdit{Namespace: "db", Name: "pg-nightly", Schedule: &cron, Method: &method, Suspend: ptr.To(false)}, now)
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "Edit backup schedule pg-nightly" || p.Confirm != "" {
		t.Fatalf("plan = %+v", p)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-nightly"}, &sb); err != nil {
		t.Fatal(err)
	}
	if sb.Spec.Schedule != cron || sb.Spec.Method != cnpgv1.BackupMethodVolumeSnapshot || sb.Spec.PluginConfiguration != nil || *sb.Spec.Suspend {
		t.Fatalf("edit not applied: %+v", sb.Spec)
	}
	if _, err := PlanEditSchedule(ctx, c, ScheduleEdit{Namespace: "db", Name: "pg-nightly", Schedule: &cron}, now); err == nil {
		t.Fatal("no-op edit succeeded")
	}

	p, err = PlanDeleteSchedule(ctx, c, "db", "pg-nightly")
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || p.Confirm != "pg-nightly" {
		t.Fatalf("delete of a self-owning schedule should be destructive: %+v", p)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	items, err := ListSchedules(ctx, c, ListOptions{Namespace: "db"}, now)
	if err != nil || len(items) != 0 {
		t.Fatalf("schedules = %+v, %v", items, err)
	}
}
