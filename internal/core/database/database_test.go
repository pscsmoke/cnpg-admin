package database

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func newClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
}

func cluster() *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{
			Bootstrap: &cnpgv1.BootstrapConfiguration{InitDB: &cnpgv1.BootstrapInitDB{}},
			Managed:   &cnpgv1.ManagedConfiguration{Roles: []cnpgv1.RoleConfiguration{{Name: "orders_app"}}},
		},
	}
}

func db(name, pgName string, reclaim cnpgv1.DatabaseReclaimPolicy) *cnpgv1.Database {
	return &cnpgv1.Database{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name},
		Spec:       cnpgv1.DatabaseSpec{ClusterRef: corev1.LocalObjectReference{Name: "pg"}, Name: pgName, Owner: "app", ReclaimPolicy: reclaim},
	}
}

func TestPlanCreate(t *testing.T) {
	ctx := context.Background()
	c := newClient(t, cluster(), db("pg-legacy", "legacy", ""))
	p, err := PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg", Name: "orders", Owner: "orders_app", Extensions: []string{"a", " a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	d := p.Steps[0].Object.(*cnpgv1.Database)
	if d.Name != "pg-orders" || d.Spec.ReclaimPolicy != cnpgv1.DatabaseReclaimRetain || len(d.Spec.Extensions) != 2 {
		t.Fatalf("database = %+v", d)
	}
	if len(p.Warnings) != 0 || p.Destructive {
		t.Fatalf("plan = %+v", p)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}

	for name, req := range map[string]CreateRequest{
		"declared twice":   {Name: "legacy", Owner: "app"},
		"resource taken":   {Name: "x", Owner: "app", ResourceName: "pg-legacy"},
		"reserved":         {Name: "template1", Owner: "app"},
		"no owner":         {Name: "y"},
		"bad reclaim":      {Name: "z", Owner: "app", Reclaim: "forever"},
		"missing cluster":  {Name: "z", Owner: "app", Cluster: "nope"},
		"bad resourcename": {Name: "z", Owner: "app", ResourceName: "Not_Valid"},
	} {
		req.Namespace = "db"
		if req.Cluster == "" {
			req.Cluster = "pg"
		}
		if _, err := PlanCreate(ctx, c, req); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}

	p, err = PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg", Name: "ghost", Owner: "nobody"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "nobody") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
	// The bootstrap owner (app by default) counts as declared.
	p, err = PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg", Name: "more", Owner: "app"})
	if err != nil || len(p.Warnings) != 0 {
		t.Fatalf("warnings = %v, err %v", p.Warnings, err)
	}
}

func TestPlanDrop(t *testing.T) {
	ctx := context.Background()
	c := newClient(t, cluster(), db("pg-app", "app", ""), db("pg-gone", "gone", cnpgv1.DatabaseReclaimDelete))

	p, err := PlanDrop(ctx, c, DropRequest{Namespace: "db", Cluster: "pg", Name: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || p.Confirm != "app" || len(p.Steps) != 2 || p.Steps[0].Verb != change.Patch || p.Steps[1].Verb != change.Delete {
		t.Fatalf("plan = %+v", p)
	}
	if !strings.Contains(strings.Join(p.Warnings, "\n"), "bootstrap database") {
		t.Fatalf("warnings = %v", p.Warnings)
	}

	// Already set to delete: no patch needed.
	p, err = PlanDrop(ctx, c, DropRequest{Namespace: "db", Cluster: "pg", Name: "pg-gone"})
	if err != nil || len(p.Steps) != 1 {
		t.Fatalf("plan = %+v, err %v", p, err)
	}

	// Keep data on a delete-policy database: switch it to retain first.
	p, err = PlanDrop(ctx, c, DropRequest{Namespace: "db", Cluster: "pg", Name: "gone", KeepData: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Destructive || len(p.Steps) != 2 || p.Steps[0].Object.(*cnpgv1.Database).Spec.ReclaimPolicy != cnpgv1.DatabaseReclaimRetain {
		t.Fatalf("plan = %+v", p)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanDrop(ctx, c, DropRequest{Namespace: "db", Cluster: "pg", Name: "gone"}); err == nil {
		t.Fatal("expected not found")
	}
}

func TestSummarizeStatus(t *testing.T) {
	yes, no := true, false
	d := db("x", "x", "")
	d.Generation = 2
	d.Status = cnpgv1.DatabaseStatus{Applied: &yes, ObservedGeneration: 1}
	if s := Summarize(d); s.Status != StatusPending || s.Reclaim != "retain" || s.Ensure != "present" {
		t.Fatalf("summary = %+v", s)
	}
	d.Status.ObservedGeneration = 2
	if s := Summarize(d); s.Status != StatusApplied {
		t.Fatalf("status = %s", s.Status)
	}
	d.Status.Applied = &no
	if s := Summarize(d); s.Status != StatusFailed {
		t.Fatalf("status = %s", s.Status)
	}
}
