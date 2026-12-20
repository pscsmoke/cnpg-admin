package tui

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func withRead(m Model, c client.Client) Model {
	m.cfg.Operate.Read = func(ctx context.Context, _ string, read func(context.Context, client.Reader) error) error {
		return read(ctx, c)
	}
	return m
}

func TestPoolersScreen(t *testing.T) {
	m, c, _ := newOperateModel(t)
	m = withRead(m, c)
	sel, _ := m.Selected()
	if !strings.Contains(screen(m), "P poolers") {
		t.Fatalf("footer should offer P:\n%s", screen(m))
	}
	m = pressExec(m, "P")
	if !m.os.active || m.os.stage != oPoolers || !strings.Contains(screen(m), "none · n to create one") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	ctx := context.Background()
	name := sel.Name + "-pooler-ro"
	get := func() *cnpgv1.Pooler {
		t.Helper()
		var p cnpgv1.Pooler
		if err := c.Get(ctx, types.NamespacedName{Namespace: sel.Namespace, Name: name}, &p); err != nil {
			t.Fatal(err)
		}
		return &p
	}

	// Create an ro pooler in transaction mode with 3 instances.
	m = pressExec(m, "n")
	m = press(m, "tab", "m", "backspace")
	m = typeText(m, "3")
	if !strings.Contains(screen(m), "transaction") || !strings.Contains(screen(m), name) {
		t.Fatalf("form:\n%s", screen(m))
	}
	m = pressExec(m, "enter")
	if m.os.stage != oReview || !strings.Contains(screen(m), "Create pooler "+name) || !strings.Contains(screen(m), "Transaction mode breaks") {
		t.Fatalf("plan:\n%s", screen(m))
	}
	m = pressExec(m, "y")
	if m.os.stage != oPoolers || !strings.Contains(screen(m), name) {
		t.Fatalf("after create:\n%s", screen(m))
	}
	if p := get(); *p.Spec.Instances != 3 || p.Spec.Type != "ro" || p.Spec.PgBouncer.PoolMode != "transaction" {
		t.Fatalf("pooler = %+v", p.Spec)
	}

	// Scale down asks for the name; pause too; resume does not.
	m = pressExec(m, "-")
	if m.os.plan == nil || m.os.plan.Confirm != name {
		t.Fatalf("plan:\n%s", screen(m))
	}
	m = typeText(m, name)
	m = pressExec(m, "enter")
	if *get().Spec.Instances != 2 {
		t.Fatal("not scaled")
	}
	m = pressExec(m, "p")
	m = typeText(m, name)
	m = pressExec(m, "enter")
	if !*get().Spec.PgBouncer.Paused || !strings.Contains(screen(m), "paused") {
		t.Fatalf("not paused:\n%s", screen(m))
	}
	m = pressExec(m, "p")
	m = pressExec(m, "y")
	if *get().Spec.PgBouncer.Paused {
		t.Fatal("still paused")
	}
	m = pressExec(m, "t")
	m = pressExec(m, "y")
	if get().Spec.PgBouncer.PoolMode != "session" {
		t.Fatal("mode not switched")
	}

	m = pressExec(m, "x")
	m = typeText(m, name)
	m = pressExec(m, "enter")
	var list cnpgv1.PoolerList
	if err := c.List(ctx, &list); err != nil || len(list.Items) != 0 {
		t.Fatalf("left %d, %v", len(list.Items), err)
	}
	m = press(m, "esc")
	if m.os.stage != oMain {
		t.Fatalf("esc should go back: %v", m.os.stage)
	}
}

func TestUpgradeScreen(t *testing.T) {
	m, c, _ := newOperateModel(t)
	m = withRead(m, c)
	sel, _ := m.Selected()
	ctx := context.Background()
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name}, &cl); err != nil {
		t.Fatal(err)
	}
	cl.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:17.6-standard-trixie"
	if err := c.Update(ctx, &cl); err != nil {
		t.Fatal(err)
	}

	m = pressExec(m, "U")
	if m.os.stage != oUpgrade || !strings.Contains(screen(m), "17.6") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "enter")
	if !strings.Contains(screen(m), "type the new version") {
		t.Fatalf("empty target:\n%s", screen(m))
	}
	m = typeText(m, "18")
	m = pressExec(m, "enter")
	out := screen(m)
	if m.os.stage != oReview || !strings.Contains(out, "from PostgreSQL 17 to 18 (in place)") || !strings.Contains(out, "pg_upgrade") {
		t.Fatalf("plan:\n%s", out)
	}
	m = typeText(m, sel.Name)
	m = pressExec(m, "enter")
	if err := c.Get(ctx, types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name}, &cl); err != nil || cl.Spec.ImageName != "ghcr.io/cloudnative-pg/postgresql:18-standard-trixie" {
		t.Fatalf("image = %s, %v", cl.Spec.ImageName, err)
	}

	// The import method plans a new cluster instead.
	m = pressExec(m, "u")
	m = typeText(m, "18")
	m = press(m, "tab", "right")
	if !strings.Contains(screen(m), "import into a new cluster") {
		t.Fatalf("method:\n%s", screen(m))
	}
	m = pressExec(m, "enter")
	if !strings.Contains(screen(m), "Create cluster "+sel.Name+"-pg18 on PostgreSQL 18 by importing "+sel.Name) {
		t.Fatalf("plan:\n%s", screen(m))
	}
}
