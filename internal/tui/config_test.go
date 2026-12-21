package tui

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

func TestConfigEditShowsDiffAndNeedsTheName(t *testing.T) {
	m, c, _ := newOperateModel(t)
	sel, _ := m.Selected()
	ctx := context.Background()
	get := func() *cnpgv1.Cluster {
		var got cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name}, &got); err != nil {
			t.Fatal(err)
		}
		return &got
	}
	cl := get()
	cl.Spec.PostgresConfiguration.Parameters = map[string]string{"max_connections": "200", "work_mem": "4MB"}
	if err := c.Update(ctx, cl); err != nil {
		t.Fatal(err)
	}
	m.cfg.Operate.Config = func(ctx context.Context, kc, ns, name string) (*cluster.Config, error) {
		return cluster.GetConfig(ctx, c, ns, name)
	}
	m = pressExec(m, "O")
	if !strings.Contains(screen(m), "e config") {
		t.Fatalf("footer should offer e:\n%s", screen(m))
	}
	m = pressExec(m, "e")
	out := screen(m)
	if m.os.stage != oConfig || !strings.Contains(out, "max_connections") || !strings.Contains(out, "restart") || !strings.Contains(out, "work_mem") {
		t.Fatalf("screen:\n%s", out)
	}

	// A mistake stays on the screen with the error.
	m = typeText(m, "port=5433")
	m = pressExec(m, "enter")
	if m.os.stage != oConfig || !strings.Contains(screen(m), "managed by the operator") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m.os.editIn.SetValue("")

	// tab copies the selected parameter (work_mem, second) to the edit line.
	m = press(m, "down", "tab")
	if got := m.os.editIn.Value(); got != "work_mem=4MB" {
		t.Fatalf("edit line = %q", got)
	}
	m.os.editIn.SetValue("work_mem=16MB shared_buffers=256MB")
	m = pressExec(m, "enter")
	out = screen(m)
	if m.os.stage != oReview || !strings.Contains(out, "- postgresql.parameters.work_mem") || !strings.Contains(out, "+ postgresql.parameters.shared_buffers 256MB  [restart]") ||
		!strings.Contains(out, `Type "billing"`) {
		t.Fatalf("screen:\n%s", out)
	}
	m = typeText(m, sel.Name)
	m = pressExec(m, "enter")
	if m.os.stage != oConfig || !strings.Contains(screen(m), "✓ Change the configuration") || !strings.Contains(screen(m), "shared_buffers") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	if p := get().Spec.PostgresConfiguration.Parameters; p["work_mem"] != "16MB" || p["shared_buffers"] != "256MB" {
		t.Fatalf("parameters = %v", p)
	}
}
