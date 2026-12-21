package tui

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestLogicalScreen(t *testing.T) {
	m, c, _ := newOperateModel(t)
	m = withRead(m, c)
	sel, _ := m.Selected()
	ctx := context.Background()
	db := &cnpgv1.Database{
		ObjectMeta: metav1.ObjectMeta{Namespace: sel.Namespace, Name: sel.Name + "-shop"},
		Spec:       cnpgv1.DatabaseSpec{ClusterRef: corev1.LocalObjectReference{Name: sel.Name}, Name: "shop", Owner: "app"},
	}
	if err := c.Create(ctx, db); err != nil {
		t.Fatal(err)
	}

	m = pressExec(m, "L")
	if !m.os.active || m.os.stage != oLogical || !strings.Contains(screen(m), "wal_level logical") {
		t.Fatalf("screen:\n%s", screen(m))
	}

	// New publication of two tables, one with a column list.
	m = pressExec(m, "n")
	m = typeText(m, "orders_pub")
	m = press(m, "tab", "tab")
	m = typeText(m, "sales.orders(id, total), sales.items")
	m = pressExec(m, "enter")
	if m.os.stage != oReview || !strings.Contains(screen(m), "Create publication orders_pub") {
		t.Fatalf("plan:\n%s", screen(m))
	}
	m = pressExec(m, "y")
	var pub cnpgv1.Publication
	if err := c.Get(ctx, types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name + "-orders-pub"}, &pub); err != nil {
		t.Fatal(err)
	}
	if len(pub.Spec.Target.Objects) != 2 || len(pub.Spec.Target.Objects[0].Table.Columns) != 2 {
		t.Fatalf("publication = %+v", pub.Spec.Target)
	}
	if m.os.stage != oLogical || !strings.Contains(screen(m), "orders_pub") {
		t.Fatalf("after create:\n%s", screen(m))
	}

	// Add postgres_fdw to shop: the form defaults to it.
	m = pressExec(m, "f")
	m = press(m, "tab", "tab")
	m = typeText(m, "app")
	m = pressExec(m, "enter")
	if !strings.Contains(screen(m), "Add foreign data wrapper postgres_fdw to database shop") {
		t.Fatalf("plan:\n%s", screen(m))
	}
	m = pressExec(m, "y")
	var got cnpgv1.Database
	if err := c.Get(ctx, types.NamespacedName{Namespace: db.Namespace, Name: db.Name}, &got); err != nil || len(got.Spec.FDWs) != 1 {
		t.Fatalf("database = %+v, %v", got.Spec, err)
	}
	if !strings.Contains(screen(m), "usage +app") {
		t.Fatalf("list:\n%s", screen(m))
	}

	// Drop the publication: it asks for the name.
	m.os.lg.cursor = 0
	m = pressExec(m, "x")
	if m.os.plan == nil || m.os.plan.Confirm != "orders_pub" {
		t.Fatalf("drop:\n%s", screen(m))
	}
	m = typeText(m, "orders_pub")
	m = pressExec(m, "enter")
	if err := c.Get(ctx, types.NamespacedName{Namespace: sel.Namespace, Name: pub.Name}, &pub); err == nil {
		t.Fatal("publication still there")
	}
}

func TestSplitTables(t *testing.T) {
	got := splitTables(" a.b(x, y), c ,, only d.e ")
	if strings.Join(got, "|") != "a.b(x, y)|c|only d.e" {
		t.Fatalf("got %q", got)
	}
}
