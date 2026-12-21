package tui

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

func TestConfigScreenEditsSyncReplication(t *testing.T) {
	m, c, _ := newOperateModel(t)
	sel, _ := m.Selected()
	ctx := context.Background()
	m.cfg.Operate.Config = func(ctx context.Context, kc, ns, name string) (*cluster.Config, error) {
		return cluster.GetConfig(ctx, c, ns, name)
	}
	m = pressExec(m, "O")
	m = pressExec(m, "e")
	if out := screen(m); !strings.Contains(out, "Replication") || !strings.Contains(out, "asynchronous") {
		t.Fatalf("screen:\n%s", out)
	}
	m = typeText(m, "sync.number=1 work_mem=4MB")
	m = pressExec(m, "enter")
	if !strings.Contains(screen(m), "separate change") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m.os.editIn.SetValue("sync.number=1 sync.podKeys=topology.kubernetes.io/zone")
	m = pressExec(m, "enter")
	if out := screen(m); m.os.stage != oReview || !strings.Contains(out, "Turn on synchronous replication") || !strings.Contains(out, "postgresql.synchronous.podFailureDomainKeys") {
		t.Fatalf("screen:\n%s", out)
	}
	m = typeText(m, sel.Name)
	m = pressExec(m, "enter")
	var got cnpgv1.Cluster
	_ = c.Get(ctx, types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name}, &got)
	if sy := got.Spec.PostgresConfiguration.Synchronous; sy == nil || sy.Number != 1 || len(sy.PodFailureDomainKeys) != 1 {
		t.Fatalf("synchronous = %+v", sy)
	}
}

func TestBackupsScreenRetentionAndDeleteFailed(t *testing.T) {
	m, _, _ := newOperateModel(t)
	m = pressExec(m, "B")
	// The fixture uses the plugin without an ObjectStore name: no store to set.
	m = pressExec(m, "t")
	if m.os.stage != oBackups || !strings.Contains(screen(m), "retention applies to object store backups") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "X")
	if !strings.Contains(screen(m), "nothing to delete") {
		t.Fatalf("screen:\n%s", screen(m))
	}
}
