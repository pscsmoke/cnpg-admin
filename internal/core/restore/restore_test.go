package restore

import (
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

var now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func newClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&cnpgv1.Backup{}).Build()
}

func pluginCluster(name string) *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name},
		Spec: cnpgv1.ClusterSpec{
			Instances:            3,
			ImageName:            "ghcr.io/cloudnative-pg/postgresql:18.1",
			StorageConfiguration: cnpgv1.StorageConfiguration{Size: "10Gi"},
			Bootstrap:            &cnpgv1.BootstrapConfiguration{InitDB: &cnpgv1.BootstrapInitDB{Database: "orders", Owner: "orders"}},
			Plugins: []cnpgv1.PluginConfiguration{{
				Name:          BarmanCloudPlugin,
				IsWALArchiver: ptr(true),
				Parameters:    map[string]string{"barmanObjectName": "s3-store"},
			}, {Name: "other.example.com"}},
		},
	}
}

func backup(name, cluster string, method cnpgv1.BackupMethod, stopped time.Time) *cnpgv1.Backup {
	return &cnpgv1.Backup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name},
		Spec:       cnpgv1.BackupSpec{Cluster: cnpgv1.LocalObjectReference{Name: cluster}, Method: method},
		Status: cnpgv1.BackupStatus{
			Phase:     cnpgv1.BackupPhaseCompleted,
			Method:    method,
			BackupID:  "20261220T100000",
			StartedAt: &metav1.Time{Time: stopped.Add(-10 * time.Minute)},
			StoppedAt: &metav1.Time{Time: stopped},
		},
	}
}

func build(t *testing.T, c client.Client, req Request) *Plan {
	t.Helper()
	if req.Namespace == "" {
		req.Namespace = "db"
	}
	p, err := Build(context.Background(), c, req, now)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func buildErr(t *testing.T, c client.Client, req Request, want string) {
	t.Helper()
	if req.Namespace == "" {
		req.Namespace = "db"
	}
	_, err := Build(context.Background(), c, req, now)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to contain %q", err, want)
	}
}

func TestRestoreFromPluginArchiveToLatest(t *testing.T) {
	c := newClient(t, pluginCluster("orders"))
	p := build(t, c, Request{Name: "orders-restore", SourceCluster: "orders"})
	cl := p.Cluster
	rec := cl.Spec.Bootstrap.Recovery
	if rec.Source != SourceName || rec.RecoveryTarget != nil || rec.Backup != nil {
		t.Fatalf("recovery = %+v", rec)
	}
	if rec.Database != "orders" || rec.Owner != "orders" {
		t.Errorf("app database/owner = %q/%q, want orders/orders", rec.Database, rec.Owner)
	}
	if len(cl.Spec.ExternalClusters) != 1 {
		t.Fatalf("external clusters = %+v", cl.Spec.ExternalClusters)
	}
	pc := cl.Spec.ExternalClusters[0].PluginConfiguration
	if pc == nil || pc.Name != BarmanCloudPlugin || pc.Parameters["barmanObjectName"] != "s3-store" || pc.Parameters["serverName"] != "orders" {
		t.Fatalf("plugin source = %+v", pc)
	}
	// The source's archiver must not be copied, other plugins are kept.
	if len(cl.Spec.Plugins) != 1 || cl.Spec.Plugins[0].Name != "other.example.com" {
		t.Errorf("plugins = %+v", cl.Spec.Plugins)
	}
	if cl.Spec.Instances != 3 || cl.Spec.StorageConfiguration.Size != "10Gi" || cl.Spec.Bootstrap.InitDB != nil {
		t.Errorf("spec not copied cleanly: %+v", cl.Spec)
	}
	if cl.Annotations[AnnotationSource] == "" || cl.Labels[LabelRestored] != "true" {
		t.Errorf("metadata = %+v", cl.ObjectMeta)
	}
	if !strings.Contains(p.Target, "latest") {
		t.Errorf("target = %q", p.Target)
	}
	// The source must be untouched.
	var src cnpgv1.Cluster
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: "orders"}, &src)
	if len(src.Spec.Plugins) != 2 || src.Spec.Bootstrap.InitDB == nil {
		t.Errorf("source changed: %+v", src.Spec)
	}
}

func TestPointInTimeTargets(t *testing.T) {
	c := newClient(t, pluginCluster("orders"))
	p := build(t, c, Request{Name: "r", SourceCluster: "orders", Target: Target{Time: "2026-12-20 09:30:00"}})
	rt := p.Cluster.Spec.Bootstrap.Recovery.RecoveryTarget
	if rt.TargetTime != "2026-12-20T09:30:00Z" {
		t.Errorf("target time = %q", rt.TargetTime)
	}
	if !strings.Contains(strings.Join(p.Warnings, "\n"), "read as UTC") {
		t.Errorf("warnings = %v", p.Warnings)
	}

	p = build(t, c, Request{Name: "r", SourceCluster: "orders", Target: Target{Time: "2026-12-20T10:30:00+01:00", Exclusive: true}})
	rt = p.Cluster.Spec.Bootstrap.Recovery.RecoveryTarget
	if rt.TargetTime != "2026-12-20T09:30:00Z" || rt.Exclusive == nil || !*rt.Exclusive {
		t.Errorf("target = %+v", rt)
	}

	p = build(t, c, Request{Name: "r", SourceCluster: "orders", Target: Target{LSN: "0/3000060"}})
	if p.Cluster.Spec.Bootstrap.Recovery.RecoveryTarget.TargetLSN != "0/3000060" {
		t.Error("LSN not set")
	}

	p = build(t, c, Request{Name: "r", SourceCluster: "orders", Target: Target{XID: "1234", BackupID: "20261220T100000"}})
	if rt := p.Cluster.Spec.Bootstrap.Recovery.RecoveryTarget; rt.TargetXID != "1234" || rt.BackupID != "20261220T100000" {
		t.Errorf("target = %+v", rt)
	}

	buildErr(t, c, Request{Name: "r", SourceCluster: "orders", Target: Target{XID: "1234"}}, "needs a backup ID")
	buildErr(t, c, Request{Name: "r", SourceCluster: "orders", Target: Target{Name: "before-migration"}}, "needs a backup ID")
	buildErr(t, c, Request{Name: "r", SourceCluster: "orders", Target: Target{Time: "2026-12-20T09:00:00Z", LSN: "0/1"}}, "pick one recovery target")
	buildErr(t, c, Request{Name: "r", SourceCluster: "orders", Target: Target{Time: "2027-01-01T00:00:00Z"}}, "in the future")
	buildErr(t, c, Request{Name: "r", SourceCluster: "orders", Target: Target{Time: "yesterday"}}, "RFC 3339")
	buildErr(t, c, Request{Name: "r", SourceCluster: "orders", Target: Target{LSN: "3000060"}}, "target LSN")
	buildErr(t, c, Request{Name: "r", SourceCluster: "orders", Target: Target{Exclusive: true}}, "exclusive needs")
}

func TestRestoreNeverOverwrites(t *testing.T) {
	c := newClient(t, pluginCluster("orders"), pluginCluster("taken"))
	buildErr(t, c, Request{Name: "taken", SourceCluster: "orders"}, "already exists")
	buildErr(t, c, Request{Name: "orders", SourceCluster: "orders"}, "already exists")
	buildErr(t, c, Request{Name: "Bad_Name", SourceCluster: "orders"}, "new cluster name")

	p := build(t, c, Request{Name: "fresh", SourceCluster: "orders"})
	if err := Create(context.Background(), c, p, true); err != nil {
		t.Fatal(err)
	}
	var got cnpgv1.Cluster
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: "fresh"}, &got); err == nil {
		t.Fatal("dry run created the cluster")
	}
	if err := Create(context.Background(), c, p, false); err != nil {
		t.Fatal(err)
	}
	if err := Create(context.Background(), c, p, false); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("second create: %v", err)
	}
}

func TestRestorePluginBackupPinsBackupID(t *testing.T) {
	bk := backup("orders-20261220", "orders", cnpgv1.BackupMethodPlugin, now.Add(-2*time.Hour))
	bk.Spec.PluginConfiguration = &cnpgv1.BackupPluginConfiguration{Name: BarmanCloudPlugin}
	c := newClient(t, pluginCluster("orders"), bk)

	p := build(t, c, Request{Name: "r", Backup: bk.Name, Target: Target{Time: now.Add(-time.Hour).Format(time.RFC3339)}})
	rec := p.Cluster.Spec.Bootstrap.Recovery
	if rec.Source != SourceName || rec.RecoveryTarget.BackupID != "20261220T100000" || rec.RecoveryTarget.TargetTime == "" {
		t.Fatalf("recovery = %+v / %+v", rec, rec.RecoveryTarget)
	}
	buildErr(t, c, Request{Name: "r", Backup: bk.Name, Target: Target{Time: now.Add(-3 * time.Hour).Format(time.RFC3339)}}, "before backup")
	buildErr(t, c, Request{Name: "r", Backup: bk.Name, SourceCluster: "billing"}, "belongs to cluster orders")
	buildErr(t, c, Request{Name: "r", Backup: bk.Name, Target: Target{BackupID: "x"}}, "not both")
}

func TestRestoreFailedBackupRefused(t *testing.T) {
	bk := backup("b", "orders", cnpgv1.BackupMethodPlugin, now)
	bk.Status.Phase = cnpgv1.BackupPhaseFailed
	c := newClient(t, pluginCluster("orders"), bk)
	buildErr(t, c, Request{Name: "r", Backup: "b"}, "not completed")
}

func TestRestoreSnapshotBackup(t *testing.T) {
	bk := backup("snap", "plain", cnpgv1.BackupMethodVolumeSnapshot, now.Add(-time.Hour))
	bk.Status.BackupSnapshotStatus.Elements = []cnpgv1.BackupSnapshotElementStatus{
		{Name: "snap-data", Type: "PG_DATA"}, {Name: "snap-wal", Type: "PG_WAL"},
	}
	plain := pluginCluster("plain")
	plain.Spec.Plugins = nil
	c := newClient(t, plain, bk)

	p := build(t, c, Request{Name: "r", Backup: "snap"})
	vs := p.Cluster.Spec.Bootstrap.Recovery.VolumeSnapshots
	if vs == nil || vs.Storage.Name != "snap-data" || vs.Storage.Kind != "VolumeSnapshot" || vs.WalStorage == nil || vs.WalStorage.Name != "snap-wal" {
		t.Fatalf("volume snapshots = %+v", vs)
	}
	if p.Cluster.Spec.Bootstrap.Recovery.Source != "" || len(p.Cluster.Spec.ExternalClusters) != 0 {
		t.Errorf("no archive expected: %+v", p.Cluster.Spec.ExternalClusters)
	}
	buildErr(t, c, Request{Name: "r", Backup: "snap", Target: Target{LSN: "0/1"}}, "needs a WAL archive")

	// With an object store for WAL, snapshot PITR works.
	p = build(t, c, Request{Name: "r", Backup: "snap", ObjectStore: "s3-store", Target: Target{LSN: "0/1"}})
	if p.Cluster.Spec.Bootstrap.Recovery.Source != SourceName || p.Cluster.Spec.Bootstrap.Recovery.VolumeSnapshots == nil {
		t.Fatalf("recovery = %+v", p.Cluster.Spec.Bootstrap.Recovery)
	}
}

func TestRestoreInCoreBackup(t *testing.T) {
	bk := backup("legacy", "orders", cnpgv1.BackupMethodBarmanObjectStore, now.Add(-time.Hour))
	c := newClient(t, pluginCluster("orders"), bk)
	p := build(t, c, Request{Name: "r", Backup: "legacy"})
	rec := p.Cluster.Spec.Bootstrap.Recovery
	if rec.Backup == nil || rec.Backup.Name != "legacy" || rec.Source != "" {
		t.Fatalf("recovery = %+v", rec)
	}
	if !strings.Contains(strings.Join(p.Warnings, "\n"), "1.32") {
		t.Errorf("want a deprecation warning: %v", p.Warnings)
	}
}

func TestRestoreFromObjectStoreWhenSourceIsGone(t *testing.T) {
	c := newClient(t)
	buildErr(t, c, Request{Name: "r", ObjectStore: "s3-store"}, "server name")
	buildErr(t, c, Request{Name: "r", ObjectStore: "s3-store", ServerName: "orders"}, "storage size")
	p := build(t, c, Request{Name: "r", ObjectStore: "s3-store", ServerName: "orders", StorageSize: "20Gi", ImageName: "ghcr.io/cloudnative-pg/postgresql:18.1", Plugin: "custom.example.com"})
	pc := p.Cluster.Spec.ExternalClusters[0].PluginConfiguration
	if pc.Name != "custom.example.com" || pc.Parameters["barmanObjectName"] != "s3-store" {
		t.Errorf("plugin = %+v", pc)
	}
	if p.Cluster.Spec.Instances != 1 || p.Cluster.Spec.StorageConfiguration.Size != "20Gi" {
		t.Errorf("spec = %+v", p.Cluster.Spec)
	}
}

func TestRestoreFromInCoreArchive(t *testing.T) {
	cl := pluginCluster("legacy")
	cl.Spec.Plugins = nil
	cl.Spec.Backup = &cnpgv1.BackupConfiguration{BarmanObjectStore: &cnpgv1.BarmanObjectStoreConfiguration{DestinationPath: "s3://bucket/"}}
	c := newClient(t, cl)
	p := build(t, c, Request{Name: "r", SourceCluster: "legacy", Target: Target{Time: "2026-12-20T09:00:00Z"}})
	ext := p.Cluster.Spec.ExternalClusters[0]
	if ext.BarmanObjectStore == nil || ext.BarmanObjectStore.ServerName != "legacy" || ext.BarmanObjectStore.DestinationPath != "s3://bucket/" {
		t.Fatalf("external = %+v", ext)
	}
	if p.Cluster.Spec.Backup != nil {
		t.Error("the new cluster must not inherit the source's backup target")
	}
}

func TestArchiveTo(t *testing.T) {
	c := newClient(t, pluginCluster("orders"))
	p := build(t, c, Request{Name: "r", SourceCluster: "orders", ArchiveTo: "s3-store"})
	var arch *cnpgv1.PluginConfiguration
	for i, pl := range p.Cluster.Spec.Plugins {
		if pl.IsWALArchiver != nil && *pl.IsWALArchiver {
			arch = &p.Cluster.Spec.Plugins[i]
		}
	}
	if arch == nil || arch.Parameters["barmanObjectName"] != "s3-store" || arch.Parameters["serverName"] != "" {
		t.Fatalf("archiver = %+v", arch)
	}
	// Restoring a server into a cluster with the same name, archiving to the
	// same store, would write into the backups being read.
	buildErr(t, c, Request{Name: "orders2", ObjectStore: "s3-store", ServerName: "orders2", StorageSize: "1Gi", ArchiveTo: "s3-store"}, "write into the backups")
}

func TestNoArchiveNoBackup(t *testing.T) {
	cl := pluginCluster("plain")
	cl.Spec.Plugins = nil
	c := newClient(t, cl)
	buildErr(t, c, Request{Name: "r", SourceCluster: "plain"}, "no WAL archive")
	buildErr(t, c, Request{Name: "r"}, "say what to restore")
}

func TestParseTime(t *testing.T) {
	for in, want := range map[string]string{
		"2026-12-20T10:30:00Z":          "2026-12-20T10:30:00Z",
		"2026-12-20T10:30:00.5+01:00":   "2026-12-20T09:30:00.5Z",
		"2026-12-20 10:30:00+01":        "2026-12-20T09:30:00Z",
		"2026-12-20 10:30:00 UTC":       "2026-12-20T10:30:00Z",
		"2026-12-20 10:30:00.123456-05": "2026-12-20T15:30:00.123456Z",
		"2026-12-20 10:30:00":           "2026-12-20T10:30:00Z",
		"2026-12-20T10:30:00":           "2026-12-20T10:30:00Z",
	} {
		ts, _, err := ParseTime(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if got := ts.UTC().Format(time.RFC3339Nano); got != want {
			t.Errorf("%q = %s, want %s", in, got, want)
		}
	}
}
