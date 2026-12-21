package replication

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

func cl(name string) *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name},
		Spec:       cnpgv1.ClusterSpec{Bootstrap: &cnpgv1.BootstrapConfiguration{InitDB: &cnpgv1.BootstrapInitDB{Database: "shop"}}},
	}
}

func TestParseTable(t *testing.T) {
	for in, want := range map[string]string{
		"orders":                          "orders",
		"sales.orders":                    "sales.orders",
		"ONLY sales.orders":               "only sales.orders",
		"sales.orders(id, total , state)": "sales.orders(id, total, state)",
	} {
		got, err := ParseTable(in)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if s := FormatTable(got); s != want {
			t.Errorf("%s: got %s, want %s", in, s, want)
		}
	}
	for _, bad := range []string{"", "a.b.c", "t(a", "s.(x)"} {
		if _, err := ParseTable(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestPlanPublication(t *testing.T) {
	ctx := context.Background()
	c := newClient(t, cl("pg"))
	if _, err := PlanPublication(ctx, c, PublicationRequest{Namespace: "db", Cluster: "pg", Name: "p"}); err == nil {
		t.Fatal("want an error when nothing is published")
	}
	if _, err := PlanPublication(ctx, c, PublicationRequest{Namespace: "db", Cluster: "pg", Name: "p", AllTables: true, Tables: []string{"x"}}); err == nil {
		t.Fatal("want an error for all tables plus a table")
	}
	p, err := PlanPublication(ctx, c, PublicationRequest{Namespace: "db", Cluster: "pg", Name: "orders_pub", Tables: []string{"sales.orders(id)", "items"}, Parameters: map[string]string{"publish": "insert"}})
	if err != nil {
		t.Fatal(err)
	}
	pub := p.Steps[0].Object.(*cnpgv1.Publication)
	if pub.Name != "pg-orders-pub" || pub.Spec.DBName != "shop" || len(pub.Spec.Target.Objects) != 2 || pub.Spec.ReclaimPolicy != "retain" {
		t.Fatalf("unexpected publication %+v", pub)
	}
	if _, err := PlanPublication(ctx, c, PublicationRequest{Namespace: "db", Cluster: "pg", Name: "x", Tables: []string{"a(b)"}, Schemas: []string{"s"}}); err == nil {
		t.Fatal("want an error: column lists with schemas")
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanPublication(ctx, c, PublicationRequest{Namespace: "db", Cluster: "pg", Name: "orders_pub", AllTables: true, ResourceName: "other"}); err == nil || !strings.Contains(err.Error(), "already declared") {
		t.Fatalf("want a duplicate error, got %v", err)
	}
}

func TestPlanSubscriptionFromCluster(t *testing.T) {
	ctx := context.Background()
	src := cl("src")
	src.Spec.EnableSuperuserAccess = ptr.To(true)
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "src-superuser"}, Data: map[string][]byte{"password": []byte("x")}}
	pub := &cnpgv1.Publication{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "src-pub"}, Spec: cnpgv1.PublicationSpec{ClusterRef: local("src"), Name: "pub", DBName: "shop", Target: cnpgv1.PublicationTarget{AllTables: true}}}
	c := newClient(t, cl("dst"), src, sec, pub)

	if _, err := PlanSubscription(ctx, c, SubscriptionRequest{Namespace: "db", Cluster: "dst", Name: "s", Publication: "pub", Source: "nope"}); err == nil {
		t.Fatal("want an error for an unknown source")
	}
	if _, err := PlanSubscription(ctx, c, SubscriptionRequest{Namespace: "db", Cluster: "dst", Name: "s", Publication: "pub", FromCluster: "dst"}); err == nil {
		t.Fatal("want an error subscribing to itself")
	}
	p, err := PlanSubscription(ctx, c, SubscriptionRequest{Namespace: "db", Cluster: "dst", Name: "s", Publication: "pub", FromCluster: "src"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 2 || p.Steps[0].Verb != change.Patch || p.Steps[1].Kind != "Subscription" {
		t.Fatalf("unexpected steps %+v", p.Steps)
	}
	for _, w := range p.Warnings {
		if strings.Contains(w, "Secret") || strings.Contains(w, "declares no Publication") {
			t.Errorf("unexpected warning %q", w)
		}
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	o, err := Get(ctx, c, "kind", "db", "dst")
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Sources) != 1 || o.Sources[0].Host != "src-rw.db.svc" || o.Sources[0].Database != "shop" || o.Sources[0].PasswordSecret != "src-superuser/password" {
		t.Fatalf("unexpected sources %+v", o.Sources)
	}
	if len(o.Subscriptions) != 1 || o.Subscriptions[0].SourceHost != "src-rw.db.svc" || o.Subscriptions[0].Status != StatusPending {
		t.Fatalf("unexpected subscriptions %+v", o.Subscriptions)
	}

	// A second subscription reuses the source and patches nothing.
	p, err = PlanSubscription(ctx, c, SubscriptionRequest{Namespace: "db", Cluster: "dst", Name: "s2", Publication: "pub", Source: "src"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 1 {
		t.Fatalf("want only the create, got %+v", p.Steps)
	}

	// Dropping the publication names its subscriber.
	d, err := PlanDropPublication(ctx, c, DropRequest{Namespace: "db", Cluster: "src", Name: "pub"})
	if err != nil {
		t.Fatal(err)
	}
	if !d.Destructive || d.Confirm != "pub" || len(d.Steps) != 2 || !strings.Contains(strings.Join(d.Warnings, " "), "s on dst") {
		t.Fatalf("unexpected drop plan %+v", d)
	}
}

func TestPlanSubscriptionWarnsMissingSecret(t *testing.T) {
	ctx := context.Background()
	c := newClient(t, cl("dst"), cl("src"))
	p, err := PlanSubscription(ctx, c, SubscriptionRequest{Namespace: "db", Cluster: "dst", Name: "s", Publication: "pub", FromCluster: "src"})
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(p.Warnings, "\n")
	if !strings.Contains(all, "superuser access off") || !strings.Contains(all, "declares no Publication pub") {
		t.Fatalf("missing warnings:\n%s", all)
	}
	if _, err := PlanSubscription(ctx, c, SubscriptionRequest{Namespace: "db", Cluster: "dst", Name: "s", Publication: "pub", FromCluster: "src", SourceUser: "repl"}); err == nil {
		t.Fatal("want an error: a non-postgres user needs a Secret")
	}
}

func TestPlanDropSubscriptionKeepData(t *testing.T) {
	ctx := context.Background()
	sub := &cnpgv1.Subscription{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "dst-s"}, Spec: cnpgv1.SubscriptionSpec{ClusterRef: local("dst"), Name: "s", DBName: "shop", PublicationName: "pub", ExternalClusterName: "src"}}
	c := newClient(t, cl("dst"), sub)
	p, err := PlanDropSubscription(ctx, c, DropRequest{Namespace: "db", Cluster: "dst", Name: "s", KeepData: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Destructive || len(p.Steps) != 1 || p.Steps[0].Verb != change.Delete {
		t.Fatalf("unexpected plan %+v", p)
	}
	p, err = PlanDropSubscription(ctx, c, DropRequest{Namespace: "db", Cluster: "dst", Name: "dst-s"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || len(p.Steps) != 2 {
		t.Fatalf("unexpected plan %+v", p)
	}
}

func TestReplicaClusterWarns(t *testing.T) {
	ctx := context.Background()
	r := cl("pg")
	r.Spec.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Primary: "other", Source: "other"}
	c := newClient(t, r)
	p, err := PlanPublication(ctx, c, PublicationRequest{Namespace: "db", Cluster: "pg", Name: "p", AllTables: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "replica cluster") {
		t.Fatalf("want a replica warning, got %v", p.Warnings)
	}
}
