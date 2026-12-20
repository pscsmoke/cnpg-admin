package backup

import (
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func TestPlanCreate(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 9, 30, 5, 0, time.UTC)
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	plugin := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{
			Plugins: []cnpgv1.PluginConfiguration{{Name: "barman-cloud.cloudnative-pg.io", IsWALArchiver: ptr.To(true)}},
			Backup:  &cnpgv1.BackupConfiguration{VolumeSnapshot: &cnpgv1.VolumeSnapshotConfiguration{}},
		},
		Status: cnpgv1.ClusterStatus{Phase: cnpgv1.PhaseHealthy},
	}
	bare := &cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "bare"}}
	running := &cnpgv1.Backup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-old"},
		Spec:       cnpgv1.BackupSpec{Cluster: cnpgv1.LocalObjectReference{Name: "pg"}},
		Status:     cnpgv1.BackupStatus{Phase: cnpgv1.BackupPhaseRunning},
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(plugin, bare, running).Build()

	p, err := PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg"}, now)
	if err != nil {
		t.Fatal(err)
	}
	b := p.Steps[0].Object.(*cnpgv1.Backup)
	if b.Name != "pg-20261220093005" || b.Spec.Method != cnpgv1.BackupMethodPlugin || b.Spec.PluginConfiguration.Name != "barman-cloud.cloudnative-pg.io" || b.Labels["cnpg.io/cluster"] != "pg" {
		t.Fatalf("backup = %+v", b)
	}
	if w := strings.Join(p.Warnings, "\n"); !strings.Contains(w, "pg-old is still running") || !strings.Contains(w, "volumeSnapshot") {
		t.Fatalf("warnings = %q", w)
	}

	p, err = PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg", Method: "volumeSnapshot", Online: ptr.To(false), Target: "primary", Name: "before-upgrade"}, now)
	if err != nil {
		t.Fatal(err)
	}
	b = p.Steps[0].Object.(*cnpgv1.Backup)
	if b.Name != "before-upgrade" || b.Spec.Method != cnpgv1.BackupMethodVolumeSnapshot || *b.Spec.Online || b.Spec.Target != cnpgv1.BackupTargetPrimary || b.Spec.PluginConfiguration != nil {
		t.Fatalf("backup = %+v", b)
	}

	for _, tc := range []struct {
		req  CreateRequest
		want string
	}{
		{CreateRequest{Cluster: "bare"}, "no backup method"},
		{CreateRequest{Cluster: "pg", Method: "barmanObjectStore"}, "not configured for barmanObjectStore"},
		{CreateRequest{Cluster: "pg", Method: "tape"}, "method must be"},
		{CreateRequest{Cluster: "pg", Target: "replica"}, "target must be"},
		{CreateRequest{Cluster: "pg", Online: ptr.To(true)}, "volume snapshot backups only"},
		{CreateRequest{Cluster: "pg", Name: "Bad_Name"}, "backup name"},
	} {
		tc.req.Namespace = "db"
		if _, err := PlanCreate(ctx, c, tc.req, now); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: err = %v, want %q", tc.req, err, tc.want)
		}
	}
}
