package backup

import (
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func pluginCluster(now time.Time) *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg", CreationTimestamp: metav1.NewTime(now.Add(-30 * 24 * time.Hour))},
		Spec: cnpgv1.ClusterSpec{
			Plugins: []cnpgv1.PluginConfiguration{{Name: BarmanPlugin, IsWALArchiver: ptr.To(true), Parameters: map[string]string{"barmanObjectName": "store"}}},
		},
		Status: cnpgv1.ClusterStatus{
			Phase: cnpgv1.PhaseHealthy,
			Conditions: []metav1.Condition{{
				Type: string(cnpgv1.ConditionContinuousArchiving), Status: metav1.ConditionTrue,
				LastTransitionTime: metav1.NewTime(now.Add(-time.Hour)),
			}},
		},
	}
}

func texts(h *Health) string {
	var s []string
	for _, i := range h.Issues {
		s = append(s, string(i.Level)+": "+i.Text)
	}
	return strings.Join(s, "\n")
}

func TestAssess(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	daily := Schedule{Name: "pg-daily", Spec: "0 0 2 * * *", Interval: 24 * time.Hour}

	// Healthy: recent backup, archiving on, a schedule, retention set.
	h := Assess(Inputs{
		Cluster:   pluginCluster(now),
		Backups:   []Summary{{Name: "pg-1", Phase: "completed", Stopped: ago(7 * time.Hour)}},
		Schedules: []Schedule{daily},
		Store:     &ObjectStoreStatus{Ref: ObjectStoreRef{Name: "store", Retention: "30d"}, FirstRecoverability: ago(29 * 24 * time.Hour)},
	}, now, HealthOptions{})
	if h.Level != OK || h.WAL.State != "ok" || h.LastSuccessfulName != "pg-1" || h.Retention != "30d (ObjectStore store)" || h.MaxAge != 36*time.Hour || h.FirstRecoverability == nil {
		t.Fatalf("healthy = %+v\n%s", h, texts(h))
	}
	if h.Headline() != "Backups look healthy" {
		t.Fatalf("headline = %q", h.Headline())
	}

	// Stale and the latest one failed; the ObjectStore has a newer success
	// than the Backup resources.
	h = Assess(Inputs{
		Cluster: pluginCluster(now),
		Backups: []Summary{
			{Name: "pg-3", Phase: "failed", Started: ago(2 * time.Hour), Error: "upload: access denied"},
			{Name: "pg-1", Phase: "completed", Stopped: ago(5 * 24 * time.Hour)},
		},
		Schedules: []Schedule{daily},
		Store:     &ObjectStoreStatus{Ref: ObjectStoreRef{Name: "store"}, LastSuccessful: ago(48 * time.Hour)},
	}, now, HealthOptions{})
	if h.Level != Warning || !h.LastSuccessful.Equal(*ago(48 * time.Hour)) || h.LastFailedName != "pg-3" {
		t.Fatalf("stale = %+v\n%s", h, texts(h))
	}
	if s := texts(h); !strings.Contains(s, "warning: Last successful backup was 2d ago (expected within 36h)") || !strings.Contains(s, "access denied") || !strings.Contains(s, "No retention policy") {
		t.Fatalf("issues:\n%s", s)
	}

	// WAL archiving failing is critical, and comes first.
	cl := pluginCluster(now)
	cl.Status.Conditions[0].Status = metav1.ConditionFalse
	cl.Status.Conditions[0].Message = "unexpected failure invoking barman-cloud-wal-archive"
	h = Assess(Inputs{Cluster: cl, Schedules: []Schedule{{Name: "s", Suspended: true}}}, now, HealthOptions{})
	if h.Level != Critical || h.WAL.State != "failing" || !strings.HasPrefix(h.Headline(), "WAL archiving is failing") {
		t.Fatalf("failing = %+v\n%s", h, texts(h))
	}
	if s := texts(h); !strings.Contains(s, "critical: No successful backup found") || !strings.Contains(s, "Every backup schedule is suspended") {
		t.Fatalf("issues:\n%s", s)
	}

	// Volume snapshots only: no WAL archiving, no schedule.
	snap := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "snap", CreationTimestamp: metav1.NewTime(now.Add(-time.Hour))},
		Spec:       cnpgv1.ClusterSpec{Backup: &cnpgv1.BackupConfiguration{VolumeSnapshot: &cnpgv1.VolumeSnapshotConfiguration{}}},
		Status: cnpgv1.ClusterStatus{LastSuccessfulBackupByMethod: map[cnpgv1.BackupMethod]metav1.Time{
			cnpgv1.BackupMethodVolumeSnapshot: metav1.NewTime(now.Add(-10 * time.Minute)),
		}},
	}
	h = Assess(Inputs{Cluster: snap}, now, HealthOptions{MaxAge: time.Hour})
	if h.Level != Warning || h.WAL.State != "off" || h.MaxAge != time.Hour {
		t.Fatalf("snapshots = %+v\n%s", h, texts(h))
	}
	if s := texts(h); !strings.Contains(s, "No WAL archiving") || !strings.Contains(s, "No ScheduledBackup") || strings.Contains(s, "Last successful") {
		t.Fatalf("issues:\n%s", s)
	}

	// Nothing configured, and a young cluster with no backup yet.
	h = Assess(Inputs{Cluster: &cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "bare"}}}, now, HealthOptions{})
	if h.Level != Warning || len(h.Issues) != 1 || !strings.HasPrefix(h.Headline(), "No backups configured") {
		t.Fatalf("bare = %+v\n%s", h, texts(h))
	}
	young := pluginCluster(now)
	young.CreationTimestamp = metav1.NewTime(now.Add(-time.Hour))
	h = Assess(Inputs{Cluster: young, Schedules: []Schedule{daily}, Backups: []Summary{{Name: "pg-0", Phase: "running"}}}, now, HealthOptions{})
	if h.Level != OK || h.Running != "pg-0" {
		t.Fatalf("young = %+v\n%s", h, texts(h))
	}
}

func TestCheckClusterReadsObjectStore(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	store := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"namespace": "db", "name": "store"},
		"spec":     map[string]any{"retentionPolicy": "14d"},
		"status": map[string]any{"serverRecoveryWindow": map[string]any{"pg": map[string]any{
			"firstRecoverabilityPoint": "2026-12-06T02:00:00Z",
			"lastSuccessfulBackupTime": "2026-12-20T02:00:00Z",
		}}},
	}}
	store.SetGroupVersionKind(ObjectStoreGVK)
	sched := &cnpgv1.ScheduledBackup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-daily"},
		Spec:       cnpgv1.ScheduledBackupSpec{Schedule: "0 0 2 * * *", Cluster: cnpgv1.LocalObjectReference{Name: "pg"}},
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(pluginCluster(now), sched, store).Build()
	h, err := CheckCluster(ctx, c, "db", "pg", now, HealthOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if h.Level != OK || h.Retention != "14d (ObjectStore store)" || h.LastSuccessful == nil || h.LastSuccessful.Hour() != 2 || h.ActiveCount != 1 || h.NextRun == nil {
		t.Fatalf("health = %+v\n%s", h, texts(h))
	}

	stores, err := ListObjectStores(ctx, c, "db")
	if err != nil || len(stores) != 1 {
		t.Fatalf("stores = %v, %v", stores, err)
	}
	if st := StoreFromList(pluginCluster(now), stores, nil); st == nil || st.Ref.Retention != "14d" || st.FirstRecoverability == nil {
		t.Fatalf("store = %+v", st)
	}
}
