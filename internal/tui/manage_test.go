package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/database"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/role"
)

// newManageModel opens a fleet view whose databases and roles screen runs
// the real core against a fake API server holding the selected cluster.
func newManageModel(t *testing.T) (Model, client.Client) {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	snap := sampleSnapshot()
	m := New(context.Background(), Config{
		Fetch: func(context.Context, time.Time) fleet.Snapshot { return snap },
		Now:   func() time.Time { return now },
	})
	m = step(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	m = step(m, m.Init()())
	sel, _ := m.Selected()

	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		&cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: sel.Namespace, Name: sel.Name}},
		&cnpgv1.Database{
			ObjectMeta: metav1.ObjectMeta{Namespace: sel.Namespace, Name: sel.Name + "-orders"},
			Spec:       cnpgv1.DatabaseSpec{ClusterRef: corev1.LocalObjectReference{Name: sel.Name}, Name: "orders", Owner: "orders_app"},
		},
		&cnpgv1.DatabaseRole{
			ObjectMeta: metav1.ObjectMeta{Namespace: sel.Namespace, Name: sel.Name + "-orders-app"},
			Spec: cnpgv1.DatabaseRoleSpec{
				RoleConfiguration: cnpgv1.RoleConfiguration{Name: "orders_app", Login: true},
				ClusterRef:        corev1.LocalObjectReference{Name: sel.Name},
			},
		},
	).Build()
	m.cfg.Manage = &ManageConfig{
		Load: func(ctx context.Context, kc, ns, name string) ([]database.Summary, []role.Summary, error) {
			dbs, err := database.List(ctx, c, database.ListOptions{Namespace: ns, Cluster: name})
			if err != nil {
				return nil, nil, err
			}
			roles, err := role.List(ctx, c, role.ListOptions{Namespace: ns, Cluster: name})
			return dbs, roles, err
		},
		Plan: func(ctx context.Context, kc string, build Builder) (*change.Plan, error) {
			p, err := build(ctx, c)
			if err != nil {
				return nil, err
			}
			return p, p.Apply(ctx, c, true)
		},
		Apply: func(ctx context.Context, kc string, p *change.Plan) error { return p.Apply(ctx, c, false) },
	}
	return m, c
}

func typeText(m Model, s string) Model {
	for _, r := range s {
		m = press(m, string(r))
	}
	return m
}

func TestManageListsAndDropsWithTypedConfirmation(t *testing.T) {
	m, c := newManageModel(t)
	sel, _ := m.Selected()
	if !strings.Contains(screen(m), "D dbs & roles") {
		t.Fatalf("footer should offer D:\n%s", screen(m))
	}
	m = pressExec(m, "D")
	out := screen(m)
	if !m.ms.active || !strings.Contains(out, "Databases (1)") || !strings.Contains(out, "orders_app") || !strings.Contains(out, "Roles (1)") {
		t.Fatalf("screen:\n%s", out)
	}

	// Drop the database: the plan is shown, and a wrong name does nothing.
	m = pressExec(m, "x")
	if m.ms.stage != mReview || !strings.Contains(screen(m), "Drop database orders") || !strings.Contains(screen(m), `Type "orders" to drop it`) {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = typeText(m, "order")
	m = pressExec(m, "enter")
	if m.ms.stage != mReview || !strings.Contains(screen(m), "exactly") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	var d cnpgv1.Database
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name + "-orders"}, &d); err != nil {
		t.Fatalf("dropped without confirmation: %v", err)
	}
	m = typeText(m, "s")
	m = pressExec(m, "enter")
	if m.ms.stage != mList || !strings.Contains(screen(m), "✓ Drop database orders") || !strings.Contains(screen(m), "Databases (0)") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name + "-orders"}, &d); err == nil {
		t.Fatal("database resource should be gone")
	}

	m = press(m, "esc")
	if m.ms.active || !strings.Contains(screen(m), "cnpg-admin fleet") {
		t.Fatal("esc should return to the fleet")
	}
}

func TestManageCreatesDatabaseAndRole(t *testing.T) {
	m, c := newManageModel(t)
	sel, _ := m.Selected()
	m = pressExec(m, "D")

	m = press(m, "n")
	m = typeText(m, "analytics")
	m = press(m, "tab")
	m = typeText(m, "orders_app")
	m = pressExec(m, "enter")
	if m.ms.stage != mReview || !strings.Contains(screen(m), "Create database analytics") || !strings.Contains(screen(m), "(y/n)") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "y")
	var d cnpgv1.Database
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name + "-analytics"}, &d); err != nil || d.Spec.Owner != "orders_app" {
		t.Fatalf("database = %+v, %v", d.Spec, err)
	}

	// A group role: toggle login off.
	m = press(m, "a")
	m = typeText(m, "readers")
	m = press(m, "tab", "right")
	m = pressExec(m, "enter")
	if !strings.Contains(screen(m), "nologin") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "y")
	if !strings.Contains(screen(m), "Roles (2)") {
		t.Fatalf("screen:\n%s", screen(m))
	}
}

func TestManagePlanErrorStaysOnForm(t *testing.T) {
	m, _ := newManageModel(t)
	m = pressExec(m, "D")
	m = press(m, "a")
	m = typeText(m, "orders_app") // already declared
	m = press(m, "tab")
	m = pressExec(m, "enter")
	if m.ms.stage != mForm || !strings.Contains(screen(m), "already declared") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = press(m, "esc")
	if m.ms.stage != mList {
		t.Fatal("esc should go back to the list")
	}
}

func TestManageHiddenWithoutConfig(t *testing.T) {
	m := newLoaded(t)
	m = press(m, "D")
	if m.ms.active || strings.Contains(screen(m), "D dbs & roles") {
		t.Fatal("the screen must be off without a ManageConfig")
	}
}

func TestManageScreenFitsNarrowTerminal(t *testing.T) {
	m, _ := newManageModel(t)
	m = pressExec(m, "D")
	m = step(m, tea.WindowSizeMsg{Width: 50, Height: 20})
	for _, l := range strings.Split(screen(m), "\n") {
		if len([]rune(l)) > 50 {
			t.Fatalf("line wider than 50: %q", l)
		}
	}
}
