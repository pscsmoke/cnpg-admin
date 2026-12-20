package backup

import (
	"context"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func TestListNewestFirstForOneCluster(t *testing.T) {
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	mk := func(name, cluster string, h int, phase cnpgv1.BackupPhase) *cnpgv1.Backup {
		return &cnpgv1.Backup{
			ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name},
			Spec:       cnpgv1.BackupSpec{Cluster: cnpgv1.LocalObjectReference{Name: cluster}, Method: cnpgv1.BackupMethodPlugin, PluginConfiguration: &cnpgv1.BackupPluginConfiguration{Name: "p"}},
			Status:     cnpgv1.BackupStatus{Phase: phase, StoppedAt: &metav1.Time{Time: at.Add(time.Duration(h) * time.Hour)}},
		}
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		mk("old", "orders", 1, cnpgv1.BackupPhaseCompleted),
		mk("new", "orders", 5, cnpgv1.BackupPhaseFailed),
		mk("other", "billing", 9, cnpgv1.BackupPhaseCompleted),
	).Build()
	got, err := List(context.Background(), c, ListOptions{Namespace: "db", Cluster: "orders"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "new" || got[1].Name != "old" {
		t.Fatalf("got %+v", got)
	}
	if got[0].Completed() || !got[1].Completed() || got[1].Method != "plugin" || got[1].Plugin != "p" {
		t.Errorf("summaries = %+v", got)
	}
}
