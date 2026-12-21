package backup

import (
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

var retentionNow = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func completedBackup(name, cluster string, method cnpgv1.BackupMethod, daysAgo int) *cnpgv1.Backup {
	at := metav1.NewTime(retentionNow.Add(-time.Duration(daysAgo) * 24 * time.Hour))
	return &cnpgv1.Backup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, UID: types.UID(name + "-uid")},
		Spec:       cnpgv1.BackupSpec{Cluster: cnpgv1.LocalObjectReference{Name: cluster}, Method: method},
		Status:     cnpgv1.BackupStatus{Phase: cnpgv1.BackupPhaseCompleted, Method: method, StartedAt: &at, StoppedAt: &at},
	}
}

func retentionFixture(t *testing.T, extra ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	plugin := func(name string) *cnpgv1.Cluster {
		return &cnpgv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name},
			Spec: cnpgv1.ClusterSpec{Instances: 3, Plugins: []cnpgv1.PluginConfiguration{{Name: BarmanPlugin, IsWALArchiver: ptr.To(true),
				Parameters: map[string]string{"barmanObjectName": "store"}}}},
		}
	}
	incore := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "old"},
		Spec: cnpgv1.ClusterSpec{Instances: 1, Backup: &cnpgv1.BackupConfiguration{
			BarmanObjectStore: &cnpgv1.BarmanObjectStoreConfiguration{DestinationPath: "s3://b/old"}, RetentionPolicy: "7d"}},
	}
	snap := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "snap"},
		Spec: cnpgv1.ClusterSpec{Instances: 1, Backup: &cnpgv1.BackupConfiguration{
			VolumeSnapshot: &cnpgv1.VolumeSnapshotConfiguration{SnapshotOwnerReference: cnpgv1.SnapshotOwnerReferenceBackup}}},
	}
	store := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"namespace": "db", "name": "store"},
		"spec":     map[string]any{"retentionPolicy": "30d", "configuration": map[string]any{"destinationPath": "s3://b"}},
	}}
	store.SetGroupVersionKind(ObjectStoreGVK)
	objs := []client.Object{plugin("pg"), plugin("pg2"), incore, snap, store,
		completedBackup("pg-1", "pg", cnpgv1.BackupMethodPlugin, 40),
		completedBackup("pg-2", "pg", cnpgv1.BackupMethodPlugin, 20),
		completedBackup("pg-3", "pg", cnpgv1.BackupMethodPlugin, 10),
		completedBackup("pg-4", "pg", cnpgv1.BackupMethodPlugin, 1),
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(append(objs, extra...)...).Build()
}

func detail(p *change.Plan, label string) string {
	for _, d := range p.Details {
		if d.Label == label {
			return d.Value
		}
	}
	return ""
}

func TestParseRetention(t *testing.T) {
	for in, want := range map[string]time.Duration{"30d": 30 * 24 * time.Hour, "2w": 14 * 24 * time.Hour, "1m": 30 * 24 * time.Hour} {
		if got, err := ParseRetention(in); err != nil || got != want {
			t.Errorf("ParseRetention(%s) = %v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "0d", "30", "30h", "d", "-3d"} {
		if _, err := ParseRetention(bad); err == nil {
			t.Errorf("ParseRetention(%q) accepted", bad)
		}
	}
}

func TestPlanRetentionObjectStore(t *testing.T) {
	ctx := context.Background()
	c := retentionFixture(t)
	p, err := PlanRetention(ctx, c, RetentionRequest{Namespace: "db", Cluster: "pg", Policy: "14d"}, retentionNow)
	if err != nil {
		t.Fatal(err)
	}
	if p.Steps[0].Kind != "ObjectStore" || p.Confirm != "store" || p.Diff[0].From != "30d" || p.Diff[0].To != "14d" {
		t.Fatalf("plan = %+v", p)
	}
	all := strings.Join(p.Warnings, "\n")
	if !strings.Contains(all, "shared by 2 clusters (pg, pg2)") || !strings.Contains(all, "shrinks from 30 days to 14 days") {
		t.Fatalf("warnings = %s", all)
	}
	// pg-1 (40d) and pg-2 (20d) are outside 14d; pg-2 is kept to reach the start.
	if got := detail(p, "Expires"); !strings.HasPrefix(got, "about 1 base backup") {
		t.Fatalf("expires = %q", got)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	st := ReadObjectStore(ctx, c, "db", "store", "pg")
	if st.Ref.Retention != "14d" {
		t.Fatalf("retention = %q", st.Ref.Retention)
	}
	// The test op refuses a plan made against the old value.
	if err := p.Apply(ctx, c, false); err == nil {
		t.Fatal("stale plan applied")
	}

	if _, err := PlanRetention(ctx, c, RetentionRequest{Namespace: "db", ObjectStore: "store", Policy: "14d"}, retentionNow); err == nil || !strings.Contains(err.Error(), "already keeps") {
		t.Fatalf("same value: %v", err)
	}
	rm, err := PlanRetention(ctx, c, RetentionRequest{Namespace: "db", ObjectStore: "store", Remove: true}, retentionNow)
	if err != nil || !rm.Diff[0].Removed {
		t.Fatalf("remove: %+v %v", rm, err)
	}
	if err := rm.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if st := ReadObjectStore(ctx, c, "db", "store", "pg"); st.Ref.Retention != "" {
		t.Fatalf("retention after remove = %q", st.Ref.Retention)
	}
}

func TestPlanRetentionInCoreAndRefusals(t *testing.T) {
	ctx := context.Background()
	c := retentionFixture(t)
	p, err := PlanRetention(ctx, c, RetentionRequest{Namespace: "db", Cluster: "old", Policy: "4w"}, retentionNow)
	if err != nil {
		t.Fatal(err)
	}
	if p.Steps[0].Kind != "Cluster" || !strings.Contains(strings.Join(p.Warnings, " "), "deprecated") {
		t.Fatalf("plan = %+v", p)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var cl cnpgv1.Cluster
	_ = c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "old"}, &cl)
	if cl.Spec.Backup.RetentionPolicy != "4w" || cl.Spec.Backup.BarmanObjectStore == nil {
		t.Fatalf("backup = %+v", cl.Spec.Backup)
	}
	for req, want := range map[RetentionRequest]string{
		{Namespace: "db", Cluster: "snap", Policy: "7d"}:                      "volume snapshots only",
		{Namespace: "db", Cluster: "pg", Policy: "30"}:                        "a number and a unit",
		{Namespace: "db", Cluster: "pg"}:                                      "give a retention policy",
		{Namespace: "db", Cluster: "pg", ObjectStore: "store", Policy: "7d"}:  "not both",
		{Namespace: "db", ObjectStore: "missing", Policy: "7d"}:               "missing",
		{Namespace: "db", Cluster: "pg", Policy: "7d", Remove: true}:          "give a retention policy",
		{Namespace: "db", ObjectStore: "store", Policy: "30d", Remove: false}: "already keeps",
	} {
		if _, err := PlanRetention(ctx, c, req, retentionNow); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: err = %v, want %q", req, err, want)
		}
	}
}

func TestPlanDelete(t *testing.T) {
	ctx := context.Background()
	failed := completedBackup("pg-f", "pg", cnpgv1.BackupMethodPlugin, 3)
	failed.Status.Phase = cnpgv1.BackupPhaseFailed
	running := completedBackup("pg-r", "pg", cnpgv1.BackupMethodPlugin, 0)
	running.Status.Phase = cnpgv1.BackupPhaseRunning
	running.Status.StoppedAt = nil
	snapBackup := completedBackup("snap-1", "snap", cnpgv1.BackupMethodVolumeSnapshot, 2)
	snapBackup.Status.BackupSnapshotStatus.Elements = []cnpgv1.BackupSnapshotElementStatus{{Name: "snap-1-data", Type: "PG_DATA"}}
	c := retentionFixture(t, failed, running, snapBackup)

	// By filter: failed ones only.
	p, err := PlanDelete(ctx, c, DeleteRequest{Namespace: "db", Cluster: "pg", Failed: true}, retentionNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 1 || p.Confirm != "pg-f" || p.Destructive || p.Target.Cluster != "pg" {
		t.Fatalf("failed plan = %+v", p)
	}
	// Older than 5 days: pg-1..pg-3 but never the newest (pg-4), the running one or the failed 3-day-old one.
	p, err = PlanDelete(ctx, c, DeleteRequest{Namespace: "db", Cluster: "pg", OlderThan: 5 * 24 * time.Hour}, retentionNow)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range p.Steps {
		names = append(names, s.Object.GetName())
	}
	if strings.Join(names, ",") != "pg-1,pg-2,pg-3" || p.Confirm != "delete 3 backups" {
		t.Fatalf("older-than picked %v (confirm %q)", names, p.Confirm)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "stays in the object store") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	left, _ := List(ctx, c, ListOptions{Namespace: "db", Cluster: "pg"})
	if len(left) != 3 {
		t.Fatalf("left = %+v", left)
	}

	// By name: the newest, the running one and the last completed one are warned about.
	p, err = PlanDelete(ctx, c, DeleteRequest{Namespace: "db", Names: []string{"pg-4", "pg-r"}}, retentionNow)
	if err != nil {
		t.Fatal(err)
	}
	w := strings.Join(p.Warnings, "\n")
	for _, want := range []string{"pg-r is running", "newest completed backup of cluster pg", "all the completed backups of cluster pg"} {
		if !strings.Contains(w, want) {
			t.Errorf("warnings miss %q:\n%s", want, w)
		}
	}

	// Snapshot owned by the backup (cluster setting, snapshot unreadable): destructive.
	p, err = PlanDelete(ctx, c, DeleteRequest{Namespace: "db", Names: []string{"snap-1"}}, retentionNow)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || !strings.Contains(detail(p, "snap-1"), "deletes VolumeSnapshot(s) snap-1-data") {
		t.Fatalf("snapshot plan = %+v", p)
	}

	for req, want := range map[string]DeleteRequest{
		"not found":         {Namespace: "db", Names: []string{"nope"}},
		"add --failed":      {Namespace: "db", Cluster: "pg"},
		"not both":          {Namespace: "db", Names: []string{"pg-4"}, Failed: true},
		"nothing to delete": {Namespace: "db", Cluster: "pg2", Failed: true},
	} {
		if _, err := PlanDelete(ctx, c, want, retentionNow); err == nil || !strings.Contains(err.Error(), req) {
			t.Errorf("%+v: err = %v, want %q", want, err, req)
		}
	}
}
