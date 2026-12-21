package pooler

import (
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func testClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
}

func cluster(instances int) *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
		Spec:       cnpgv1.ClusterSpec{Instances: instances},
	}
}

func existing() *cnpgv1.Pooler {
	return &cnpgv1.Pooler{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-pooler-rw", CreationTimestamp: metav1.NewTime(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))},
		Spec: cnpgv1.PoolerSpec{
			Cluster:   cnpgv1.LocalObjectReference{Name: "pg"},
			Type:      cnpgv1.PoolerTypeRW,
			Instances: ptr.To(int32(2)),
			PgBouncer: &cnpgv1.PgBouncerSpec{
				PoolMode:   cnpgv1.PgBouncerPoolModeSession,
				Parameters: map[string]string{"max_client_conn": "500", "default_pool_size": "20"},
			},
		},
		Status: cnpgv1.PoolerStatus{Instances: 2, Phase: cnpgv1.PoolerPhaseActive},
	}
}

func applyBoth(t *testing.T, c client.Client, p *change.Plan) {
	t.Helper()
	ctx := context.Background()
	if err := p.Apply(ctx, c, true); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatalf("apply: %v", err)
	}
}

func wantErr(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func reread(t *testing.T, c client.Client, name string) *cnpgv1.Pooler {
	t.Helper()
	var p cnpgv1.Pooler
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: name}, &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

func joined(p *change.Plan) string {
	return strings.Join(p.Warnings, "\n")
}

func TestList(t *testing.T) {
	other := existing()
	other.Name, other.Spec.Cluster.Name = "other-pooler", "other"
	paused := existing()
	paused.Name = "pg-pooler-ro"
	paused.Spec.Type = cnpgv1.PoolerTypeRO
	paused.Spec.PgBouncer.Paused = ptr.To(true)
	c := testClient(t, existing(), other, paused)
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	items, err := List(context.Background(), c, "kind", ListOptions{Namespace: "db", Cluster: "pg"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Name != "pg-pooler-ro" || items[1].Name != "pg-pooler-rw" {
		t.Fatalf("items = %+v", items)
	}
	if items[0].State() != "paused" || items[1].State() != "active" || items[1].Instances != 2 || items[1].Age != 19*24*time.Hour {
		t.Fatalf("items = %+v", items)
	}
	if items[1].Parameters["max_client_conn"] != "500" || items[1].Context != "kind" {
		t.Fatalf("item = %+v", items[1])
	}
}

func TestPlanCreate(t *testing.T) {
	ctx := context.Background()
	c := testClient(t, cluster(1))

	_, err := PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg", Type: "wr"})
	wantErr(t, err, "rw, ro or r")
	_, err = PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg", PoolMode: "statement"})
	wantErr(t, err, "session or transaction")
	_, err = PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg", Name: "pg-rw"})
	wantErr(t, err, "taken by the cluster's own rw service")
	_, err = PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "missing"})
	wantErr(t, err, "reading cluster")

	p, err := PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg", Type: "ro", PoolMode: "transaction",
		Parameters: map[string]string{"max_client_conn": "1000"}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Steps[0].Verb != change.Create || p.Steps[0].Object.GetName() != "pg-pooler-ro" {
		t.Fatalf("plan = %+v", p)
	}
	w := joined(p)
	for _, want := range []string{"no replica for an ro pooler", "Transaction mode", "single point of failure"} {
		if !strings.Contains(w, want) {
			t.Errorf("warnings miss %q:\n%s", want, w)
		}
	}
	applyBoth(t, c, p)
	got := reread(t, c, "pg-pooler-ro")
	if got.Spec.Type != cnpgv1.PoolerTypeRO || *got.Spec.Instances != 1 || got.Spec.PgBouncer.PoolMode != cnpgv1.PgBouncerPoolModeTransaction ||
		got.Spec.PgBouncer.Parameters["max_client_conn"] != "1000" || got.Labels["cnpg.io/cluster"] != "pg" {
		t.Fatalf("pooler = %+v", got.Spec)
	}

	// A second ro pooler is allowed but called out.
	p, err = PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg", Name: "pg-ro-2", Type: "ro", Instances: 3})
	if err != nil {
		t.Fatal(err)
	}
	if w := joined(p); !strings.Contains(w, "already serves the ro service") || strings.Contains(w, "single point") {
		t.Fatalf("warnings = %s", w)
	}
}

func TestPlanEdit(t *testing.T) {
	ctx := context.Background()
	c := testClient(t, cluster(3), existing())
	req := EditRequest{Namespace: "db", Name: "pg-pooler-rw"}

	_, err := PlanEdit(ctx, c, req)
	wantErr(t, err, "nothing to change")
	_, err = PlanEdit(ctx, c, EditRequest{Namespace: "db", Name: "pg-pooler-rw", Unset: []string{"nope"}})
	wantErr(t, err, `no parameter "nope"`)

	req.Instances = ptr.To(int32(3))
	req.PoolMode = ptr.To("transaction")
	req.Set = map[string]string{"default_pool_size": "40", "max_prepared_statements": "100"}
	req.Unset = []string{"max_client_conn"}
	p, err := PlanEdit(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "" {
		t.Fatalf("scaling up should not ask: %+v", p)
	}
	var details []string
	for _, d := range p.Details {
		details = append(details, d.Label+": "+d.Value)
	}
	d := strings.Join(details, "\n")
	for _, want := range []string{"Instances: 2 → 3", "Pool mode: session → transaction", "Parameter default_pool_size: 20 → 40",
		"Parameter max_prepared_statements: (default) → 100", "Parameter max_client_conn: 500 → (default)"} {
		if !strings.Contains(d, want) {
			t.Errorf("details miss %q:\n%s", want, d)
		}
	}
	applyBoth(t, c, p)
	got := reread(t, c, "pg-pooler-rw")
	if *got.Spec.Instances != 3 || got.Spec.PgBouncer.PoolMode != "transaction" || len(got.Spec.PgBouncer.Parameters) != 2 ||
		got.Spec.PgBouncer.Parameters["max_prepared_statements"] != "100" {
		t.Fatalf("spec = %+v %+v", got.Spec, got.Spec.PgBouncer)
	}

	// Scaling down asks for the name.
	p, err = PlanEdit(ctx, c, EditRequest{Namespace: "db", Name: "pg-pooler-rw", Instances: ptr.To(int32(1))})
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "pg-pooler-rw" {
		t.Fatalf("plan = %+v", p)
	}
}

func TestPlanEditConflict(t *testing.T) {
	ctx := context.Background()
	c := testClient(t, existing())
	p, err := PlanEdit(ctx, c, EditRequest{Namespace: "db", Name: "pg-pooler-rw", Instances: ptr.To(int32(4))})
	if err != nil {
		t.Fatal(err)
	}
	// Someone changes it in between.
	po := reread(t, c, "pg-pooler-rw")
	po.Spec.Instances = ptr.To(int32(5))
	if err := c.Update(ctx, po); err != nil {
		t.Fatal(err)
	}
	wantErr(t, p.Apply(ctx, c, false), "changed since it was read")
}

func TestPlanPause(t *testing.T) {
	ctx := context.Background()
	c := testClient(t, existing())
	_, err := PlanPause(ctx, c, "db", "pg-pooler-rw", false)
	wantErr(t, err, "already running")

	p, err := PlanPause(ctx, c, "db", "pg-pooler-rw", true)
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "Pause pooler pg-pooler-rw" || p.Confirm != "pg-pooler-rw" || !strings.Contains(joined(p), "query_wait_timeout") {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	if got := reread(t, c, "pg-pooler-rw"); !*got.Spec.PgBouncer.Paused || got.Spec.PgBouncer.Parameters["max_client_conn"] != "500" {
		t.Fatalf("pgbouncer = %+v", got.Spec.PgBouncer)
	}
	_, err = PlanPause(ctx, c, "db", "pg-pooler-rw", true)
	wantErr(t, err, "already paused")

	p, err = PlanPause(ctx, c, "db", "pg-pooler-rw", false)
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "Resume pooler pg-pooler-rw" || p.Confirm != "" {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	if got := reread(t, c, "pg-pooler-rw"); *got.Spec.PgBouncer.Paused {
		t.Fatal("still paused")
	}
}

func TestPlanDelete(t *testing.T) {
	ctx := context.Background()
	c := testClient(t, existing())
	_, err := PlanDelete(ctx, c, "db", "nope")
	wantErr(t, err, "reading Pooler")
	p, err := PlanDelete(ctx, c, "db", "pg-pooler-rw")
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || p.Confirm != "pg-pooler-rw" || !strings.Contains(joined(p), "pg-rw service") {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	var list cnpgv1.PoolerList
	if err := c.List(ctx, &list); err != nil || len(list.Items) != 0 {
		t.Fatalf("left %d, %v", len(list.Items), err)
	}
}
