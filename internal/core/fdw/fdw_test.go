package fdw

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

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

func db() *cnpgv1.Database {
	return &cnpgv1.Database{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-shop", Generation: 1},
		Spec:       cnpgv1.DatabaseSpec{ClusterRef: corev1.LocalObjectReference{Name: "pg"}, Name: "shop", Owner: "app"},
	}
}

func get(t *testing.T, c client.Client) *cnpgv1.Database {
	t.Helper()
	var d cnpgv1.Database
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "db", Name: "pg-shop"}, &d); err != nil {
		t.Fatal(err)
	}
	return &d
}

func TestWrapperAndServerLifecycle(t *testing.T) {
	ctx := context.Background()
	c := newClient(t, db())

	p, err := PlanWrapper(ctx, c, WrapperRequest{Namespace: "db", Cluster: "pg", Database: "shop", Name: "postgres_fdw", Change: Change{Grant: []string{"app"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Diff) != 3 { // fdw, usage, extension
		t.Fatalf("unexpected diff %+v", p.Diff)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	d := get(t, c)
	if len(d.Spec.FDWs) != 1 || len(d.Spec.Extensions) != 1 || d.Spec.FDWs[0].Usages[0].Type != cnpgv1.GrantUsageSpecType {
		t.Fatalf("unexpected spec %+v", d.Spec)
	}

	if _, err := PlanServer(ctx, c, ServerRequest{Namespace: "db", Cluster: "pg", Database: "shop", Name: "remote"}); err == nil {
		t.Fatal("want an error: a new server needs a wrapper")
	}
	if _, err := PlanServer(ctx, c, ServerRequest{Namespace: "db", Cluster: "pg", Database: "shop", Name: "remote", Wrapper: "postgres_fdw", Change: Change{SetOptions: map[string]string{"Password": "x"}}}); err == nil {
		t.Fatal("want a credential option refused")
	}
	p, err = PlanServer(ctx, c, ServerRequest{Namespace: "db", Cluster: "pg", Database: "shop", Name: "remote", Wrapper: "postgres_fdw", Change: Change{SetOptions: map[string]string{"host": "h", "dbname": "x"}, Grant: []string{"app"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range p.Warnings {
		if strings.Contains(w, "declares neither") {
			t.Errorf("unexpected warning %q", w)
		}
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}

	if _, err := PlanRemoveWrapper(ctx, c, RemoveRequest{Namespace: "db", Cluster: "pg", Database: "shop", Name: "postgres_fdw"}); err == nil || !strings.Contains(err.Error(), "remove them first") {
		t.Fatalf("want a refusal while a server uses it, got %v", err)
	}
	if _, err := PlanServer(ctx, c, ServerRequest{Namespace: "db", Cluster: "pg", Database: "shop", Name: "remote", Wrapper: "file_fdw"}); err == nil {
		t.Fatal("want an error moving a server to another wrapper")
	}

	// Change an option, drop another, revoke usage.
	p, err = PlanServer(ctx, c, ServerRequest{Namespace: "db", Cluster: "pg", Database: "shop", Name: "remote", Change: Change{SetOptions: map[string]string{"host": "h2"}, UnsetOptions: []string{"dbname"}, Revoke: []string{"app"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Diff) != 3 {
		t.Fatalf("unexpected diff %+v", p.Diff)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanServer(ctx, c, ServerRequest{Namespace: "db", Cluster: "pg", Database: "shop", Name: "remote", Change: Change{SetOptions: map[string]string{"host": "h2"}}}); err == nil {
		t.Fatal("want nothing-to-change error")
	}

	p, err = PlanRemoveServer(ctx, c, RemoveRequest{Namespace: "db", Cluster: "pg", Database: "shop", Name: "remote"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || p.Confirm != "remote" {
		t.Fatalf("unexpected plan %+v", p)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanRemoveWrapper(ctx, c, RemoveRequest{Namespace: "db", Cluster: "pg", Database: "shop", Name: "postgres_fdw"}); err != nil {
		t.Fatal(err)
	}

	es, err := List(ctx, c, "kind", ListOptions{Namespace: "db", Cluster: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	s := es[0].Servers[0]
	if s.Ensure != "absent" || len(s.Options) != 2 || !s.Options[1].Absent && !s.Options[0].Absent || s.Usage[0].Type != "revoke" {
		t.Fatalf("unexpected server %+v", s)
	}
}

func TestSummarizeStatus(t *testing.T) {
	d := db()
	d.Spec.FDWs = []cnpgv1.FDWSpec{{DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: "a"}}, {DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: "b"}}, {DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: "c"}}}
	d.Status = cnpgv1.DatabaseStatus{ObservedGeneration: 1, Applied: ptr.To(true), FDWs: []cnpgv1.DatabaseObjectStatus{{Name: "a", Applied: true}, {Name: "b", Message: "boom"}}}
	e := Summarize(d)
	got := []string{e.Wrappers[0].Status, e.Wrappers[1].Status, e.Wrappers[2].Status}
	if strings.Join(got, ",") != "applied,failed,pending" || e.Wrappers[1].Message != "boom" {
		t.Fatalf("got %v", e.Wrappers)
	}
	d.Generation = 2
	if Summarize(d).Wrappers[0].Status != StatusPending {
		t.Fatal("a stale resource is pending")
	}
}
