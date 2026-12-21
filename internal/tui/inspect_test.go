package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/pscsmoke/cnpg-admin/internal/core/inspect"
)

func TestOperateInspect(t *testing.T) {
	m, _, _ := newOperateModel(t)
	size := int64(3 << 30)
	m.cfg.Operate.Inspect = func(ctx context.Context, kc, ns, name string) (*inspect.Report, error) {
		return &inspect.Report{Namespace: ns, Cluster: name, Instance: "billing-2", Primary: true, Version: "17.6", MaxConnections: 100,
			Instances: []inspect.Instance{{Pod: "billing-2", Primary: true, Connections: 7}},
			Databases: []inspect.Database{
				{Name: "app", Owner: "app", SizeBytes: &size, Exists: true, ManagedBy: inspect.ManagedBootstrap},
				{Name: "scratch", Owner: "bob", SizeBytes: &size, Exists: true, ManagedBy: inspect.ManagedNone},
			},
			Drift: []inspect.Drift{{Kind: "database", Name: "orders", Resource: "Database billing-orders", Problem: inspect.DriftMissing}},
		}, nil
	}
	m = pressExec(m, "O")
	m = pressExec(m, "I")
	sc := screen(m)
	if m.os.stage != oInspect || !strings.Contains(sc, "UNMANAGED") || !strings.Contains(sc, "3.0 GiB") || !strings.Contains(sc, "database orders is declared but does not exist") {
		t.Fatalf("screen:\n%s", sc)
	}
	m = press(m, "u")
	if strings.Contains(screen(m), "bootstrap") {
		t.Fatalf("unmanaged only still shows app:\n%s", screen(m))
	}
	m = press(m, "esc")
	if m.os.stage != oMain {
		t.Fatal("esc did not go back")
	}
}
