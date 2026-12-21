package provision

import (
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

var now = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

func fixture(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	taken := &cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "taken"}}
	store := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"namespace": "db", "name": "s3"},
		"spec":     map[string]any{"configuration": map[string]any{"destinationPath": "s3://bucket/pg"}},
	}}
	store.SetGroupVersionKind(backup.ObjectStoreGVK)
	return fake.NewClientBuilder().WithScheme(s).WithObjects(append(objs, taken, store)...).Build()
}

func clusterOf(t *testing.T, p *change.Plan) *cnpgv1.Cluster {
	t.Helper()
	if len(p.Steps) == 0 || p.Steps[0].Kind != "Cluster" || p.Steps[0].Verb != change.Create {
		t.Fatalf("first step is not a Cluster create: %+v", p.Steps)
	}
	return p.Steps[0].Object.(*cnpgv1.Cluster)
}

func detail(p *change.Plan, label string) string {
	for _, d := range p.Details {
		if d.Label == label {
			return d.Value
		}
	}
	return ""
}

func TestDevPreset(t *testing.T) {
	c := fixture(t)
	p, err := Build(context.Background(), c, Request{Namespace: "db", Name: "scratch"}, now)
	if err != nil {
		t.Fatal(err)
	}
	cl := clusterOf(t, p)
	if cl.Spec.Instances != 1 || cl.Spec.StorageConfiguration.Size != "1Gi" || cl.Spec.WalStorage != nil {
		t.Fatalf("dev spec = %+v", cl.Spec)
	}
	if cl.Spec.Bootstrap != nil || cl.Spec.ImageName != "" || cl.Spec.Backup != nil || len(cl.Spec.Plugins) != 0 {
		t.Fatalf("dev should leave bootstrap, image and backups to defaults: %+v", cl.Spec)
	}
	if cl.Annotations[AnnotationPreset] != "dev" || p.Confirm != "scratch" || len(p.Steps) != 1 || len(p.Manifests) != 1 {
		t.Fatalf("plan = %+v", p)
	}
	if !hasWarning(p, "no failover") || !hasWarning(p, "No backups") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
	// Apply against the fake: the dry run stores nothing, the real one does.
	if err := p.Apply(context.Background(), c, true); err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(context.Background(), c, false); err != nil {
		t.Fatal(err)
	}
	var got cnpgv1.Cluster
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "db", Name: "scratch"}, &got); err != nil || got.Spec.Instances != 1 {
		t.Fatalf("created = %+v, %v", got.Spec, err)
	}
}

func TestHASyncWithPluginBackups(t *testing.T) {
	c := fixture(t)
	p, err := Build(context.Background(), c, Request{
		Namespace: "db", Name: "orders", Preset: "ha-sync",
		PostgresMajor: 18, StorageClass: "fast", CPU: "2", Memory: "4Gi",
		Database: "orders",
		Backup:   BackupRequest{Method: MethodPlugin, ObjectStore: "s3", Schedule: "@daily", Immediate: true},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	cl := clusterOf(t, p)
	sp := cl.Spec
	if sp.Instances != 3 || sp.ImageName != ImageRepository+":18" || sp.Affinity.PodAntiAffinityType != "required" {
		t.Fatalf("spec = %+v", sp)
	}
	if sp.WalStorage == nil || sp.WalStorage.Size != "5Gi" || *sp.WalStorage.StorageClass != "fast" || *sp.StorageConfiguration.StorageClass != "fast" {
		t.Fatalf("storage = %+v / %+v", sp.StorageConfiguration, sp.WalStorage)
	}
	if s := sp.PostgresConfiguration.Synchronous; s == nil || s.Method != "any" || s.Number != 1 || s.DataDurability != cnpgv1.DataDurabilityLevelRequired {
		t.Fatalf("synchronous = %+v", s)
	}
	if sp.PrimaryUpdateMethod != cnpgv1.PrimaryUpdateMethodSwitchover {
		t.Fatalf("update method = %q", sp.PrimaryUpdateMethod)
	}
	if sp.Bootstrap == nil || sp.Bootstrap.InitDB.Database != "orders" || sp.Bootstrap.InitDB.Owner != "orders" {
		t.Fatalf("bootstrap = %+v", sp.Bootstrap)
	}
	if q := sp.Resources.Limits[corev1.ResourceMemory]; q.String() != "4Gi" {
		t.Fatalf("resources = %+v", sp.Resources)
	}
	if len(sp.Plugins) != 1 || sp.Plugins[0].Name != BarmanCloudPlugin || sp.Plugins[0].Parameters["barmanObjectName"] != "s3" || !*sp.Plugins[0].IsWALArchiver {
		t.Fatalf("plugins = %+v", sp.Plugins)
	}
	if len(p.Steps) != 2 || p.Steps[1].Kind != "ScheduledBackup" {
		t.Fatalf("steps = %+v", p.Steps)
	}
	sb := p.Steps[1].Object.(*cnpgv1.ScheduledBackup)
	if sb.Name != "orders-backup" || sb.Spec.Cluster.Name != "orders" || sb.Spec.Method != cnpgv1.BackupMethodPlugin ||
		sb.Spec.PluginConfiguration.Name != BarmanCloudPlugin || !*sb.Spec.Immediate || sb.Spec.Schedule != "@daily" {
		t.Fatalf("schedule = %+v", sb.Spec)
	}
	if !strings.Contains(detail(p, "Schedule"), "2026-12-21 00:00 UTC") {
		t.Fatalf("schedule detail = %q", detail(p, "Schedule"))
	}
	if !hasWarning(p, "at least 3 schedulable nodes") || !hasWarning(p, "Retention") || hasWarning(p, "best-effort") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
}

func TestSnapshotBackups(t *testing.T) {
	p, err := Build(context.Background(), fixture(t), Request{
		Namespace: "db", Name: "snap", Preset: "ha", Instances: 2, WALSize: "none",
		Backup: BackupRequest{Method: MethodSnapshot, SnapshotClass: "csi-snap", Schedule: "0 0 */6 * * *", ScheduleName: "snap-6h"},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	cl := clusterOf(t, p)
	if cl.Spec.Instances != 2 || cl.Spec.WalStorage != nil || cl.Spec.Backup.VolumeSnapshot.ClassName != "csi-snap" || cl.Spec.Backup.VolumeSnapshot.WalClassName != "" {
		t.Fatalf("spec = %+v", cl.Spec)
	}
	sb := p.Steps[1].Object.(*cnpgv1.ScheduledBackup)
	if sb.Name != "snap-6h" || sb.Spec.Method != cnpgv1.BackupMethodVolumeSnapshot || sb.Spec.PluginConfiguration != nil {
		t.Fatalf("schedule = %+v", sb.Spec)
	}
	if !hasWarning(p, "not to a point in time") || !hasWarning(p, "best-effort") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
}

func TestRefusals(t *testing.T) {
	c := fixture(t)
	for name, tc := range map[string]struct {
		req  Request
		want string
	}{
		"taken":            {Request{Namespace: "db", Name: "taken"}, "already exists"},
		"bad name":         {Request{Namespace: "db", Name: "Orders"}, "cluster name"},
		"long name":        {Request{Namespace: "db", Name: strings.Repeat("a", 51)}, "longer than 50"},
		"no namespace":     {Request{Name: "x"}, "namespace is required"},
		"preset":           {Request{Namespace: "db", Name: "x", Preset: "huge"}, "unknown preset"},
		"image and major":  {Request{Namespace: "db", Name: "x", ImageName: "img", PostgresMajor: 17}, "not both"},
		"old major":        {Request{Namespace: "db", Name: "x", PostgresMajor: 9}, "major version 9"},
		"size":             {Request{Namespace: "db", Name: "x", StorageSize: "lots"}, "storage size"},
		"memory":           {Request{Namespace: "db", Name: "x", Memory: "-1Gi"}, "memory"},
		"reserved db":      {Request{Namespace: "db", Name: "x", Database: "postgres"}, "reserved"},
		"sync one":         {Request{Namespace: "db", Name: "x", Preset: "ha-sync", Instances: 1}, "synchronous replication needs"},
		"store missing":    {Request{Namespace: "db", Name: "x", Backup: BackupRequest{Method: MethodPlugin, ObjectStore: "gcs"}}, "this namespace has s3"},
		"store not given":  {Request{Namespace: "db", Name: "x", Backup: BackupRequest{Method: MethodPlugin}}, "--object-store"},
		"schedule no meth": {Request{Namespace: "db", Name: "x", Backup: BackupRequest{Schedule: "@daily"}}, "pick a backup method"},
		"five fields":      {Request{Namespace: "db", Name: "x", Backup: BackupRequest{Method: MethodSnapshot, Schedule: "0 2 * * *"}}, "5 fields"},
		"immediate alone":  {Request{Namespace: "db", Name: "x", Backup: BackupRequest{Method: MethodSnapshot, Immediate: true}}, "needs a schedule"},
		"method":           {Request{Namespace: "db", Name: "x", Backup: BackupRequest{Method: "pgdump"}}, "backup method must be"},
	} {
		if _, err := Build(context.Background(), c, tc.req, now); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

func TestReadOptions(t *testing.T) {
	o := ReadOptions(context.Background(), fixture(t), "db")
	if len(o.Presets) != 3 || len(o.ObjectStores) != 1 || o.ObjectStores[0].Name != "s3" || o.ObjectStores[0].Detail != "s3://bucket/pg" {
		t.Fatalf("options = %+v", o)
	}
	if o.Majors[0] != maxMajor || o.Access["createCluster"].Allowed {
		// The fake client cannot answer access reviews, so they read as not allowed.
		t.Fatalf("majors/access = %v %+v", o.Majors, o.Access)
	}
}

func hasWarning(p *change.Plan, s string) bool {
	for _, w := range p.Warnings {
		if strings.Contains(w, s) {
			return true
		}
	}
	return false
}
