package catalog

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

const (
	img171 = "ghcr.io/cloudnative-pg/postgresql:17.1-system-bookworm"
	img175 = "ghcr.io/cloudnative-pg/postgresql:17.5-system-bookworm@sha256:abc"
	img181 = "ghcr.io/cloudnative-pg/postgresql:18.1-system-trixie"
)

func newClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
}

func apply(t *testing.T, c client.Client, p *change.Plan) {
	t.Helper()
	for _, dry := range []bool{true, false} {
		if err := p.Apply(context.Background(), c, dry); err != nil {
			t.Fatalf("apply (dry run %v): %v", dry, err)
		}
	}
}

func wantErr(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func pg(name string, image string, ref *cnpgv1.ImageCatalogRef) *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name},
		Spec:       cnpgv1.ClusterSpec{Instances: 3, ImageName: image, ImageCatalogRef: ref},
		Status:     cnpgv1.ClusterStatus{Image: image},
	}
}

func catRef(kind, name string, major int) *cnpgv1.ImageCatalogRef {
	return &cnpgv1.ImageCatalogRef{TypedLocalObjectReference: corev1.TypedLocalObjectReference{APIGroup: ptr(group), Kind: kind, Name: name}, Major: major}
}

func TestCatalogLifecycle(t *testing.T) {
	ctx := context.Background()
	old := pg("old", img171, nil)
	c := newClient(t, old)
	ref := Ref{Kind: "ImageCatalog", Namespace: "db", Name: "pg"}

	p, err := Plan(ctx, c, Request{Ref: ref, Action: "create", Images: map[int]string{17: img171, 18: img181}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "not pinned") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
	apply(t, c, p)
	_, err = Plan(ctx, c, Request{Ref: ref, Action: "create", Images: map[int]string{17: img171}})
	wantErr(t, err, "already exists")

	// Move the cluster from imageName onto the catalog: same image, no restart.
	p, err = PlanUse(ctx, c, UseRequest{Namespace: "db", Cluster: "old", Catalog: Ref{Name: "pg"}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "old" || len(p.Diff) != 1 {
		t.Fatalf("plan = %+v", p)
	}
	apply(t, c, p)
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "old"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.ImageName != "" || got.Spec.ImageCatalogRef == nil || got.Spec.ImageCatalogRef.Major != 17 || *got.Spec.ImageCatalogRef.APIGroup != group {
		t.Fatalf("spec = %+v", got.Spec)
	}

	cats, notes, err := List(ctx, c, "db")
	if err != nil || len(notes) > 0 {
		t.Fatal(err)
	}
	if len(cats) != 1 || len(cats[0].Users) != 1 || cats[0].Images[0].Major != 18 || cats[0].Images[1].Version != "17.1" {
		t.Fatalf("catalogs = %+v", cats)
	}

	// Moving 17 to a new minor rolls the cluster and asks for the name.
	p, err = Plan(ctx, c, Request{Ref: ref, Action: "set", Major: 17, Image: img175})
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "db/pg" || p.Diff[0].Effect != change.Restart || !strings.Contains(p.Details[1].Value, "db/old") {
		t.Fatalf("plan = %+v", p)
	}
	apply(t, c, p)
	cat, err := Get(ctx, c, ref)
	if err != nil {
		t.Fatal(err)
	}
	if cat.Images[1].Image != img175 || !cat.Images[1].Pinned {
		t.Fatalf("catalog = %+v", cat)
	}
	// A downgrade warns.
	p, err = Plan(ctx, c, Request{Ref: ref, Action: "set", Major: 17, Image: img171})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "goes back") {
		t.Fatalf("warnings = %v", p.Warnings)
	}

	// Components for poolers.
	p, err = Plan(ctx, c, Request{Ref: ref, Action: "set-component", Key: "pgbouncer", Image: "ghcr.io/cloudnative-pg/pgbouncer:1.25.1"})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, c, p)
	p, err = Plan(ctx, c, Request{Ref: ref, Action: "set-component", Key: "pgbouncer", Image: "ghcr.io/cloudnative-pg/pgbouncer:1.25.2"})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, c, p)
	if cat, _ := Get(ctx, c, ref); len(cat.Components) != 1 || !strings.HasSuffix(cat.Components[0].Image, "1.25.2") {
		t.Fatalf("components = %+v", cat.Components)
	}

	// Removing an entry in use, or the catalog, is refused.
	_, err = Plan(ctx, c, Request{Ref: ref, Action: "remove", Major: 17})
	wantErr(t, err, "uses PostgreSQL 17")
	_, err = Plan(ctx, c, Request{Ref: ref, Action: "delete"})
	wantErr(t, err, "used by cluster db/old")
	p, err = Plan(ctx, c, Request{Ref: ref, Action: "remove", Major: 18})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, c, p)
	_, err = Plan(ctx, c, Request{Ref: ref, Action: "remove", Major: 17})
	wantErr(t, err, "only entry")
	p, err = Plan(ctx, c, Request{Ref: ref, Action: "remove-component", Key: "pgbouncer"})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, c, p)

	for _, tc := range []struct {
		req  Request
		want string
	}{
		{Request{Ref: ref, Action: "set", Major: 17, Image: "postgres"}, "no tag"},
		{Request{Ref: ref, Action: "set", Major: 17, Image: img181}, "not 17"},
		{Request{Ref: ref, Action: "set", Major: 9, Image: "postgres:9.6"}, "10 and later"},
		{Request{Ref: ref, Action: "set-component", Key: "PgBouncer", Image: "x:1"}, "component key"},
		{Request{Ref: Ref{Name: "pg"}, Action: "create", Images: map[int]string{17: img171}}, "needs a namespace"},
		{Request{Ref: ref, Action: "rename"}, "action"},
	} {
		_, err := Plan(ctx, c, tc.req)
		wantErr(t, err, tc.want)
	}
	_, err = PlanUse(ctx, c, UseRequest{Namespace: "db", Cluster: "old", Catalog: Ref{Name: "pg"}})
	wantErr(t, err, "already uses")
}

func TestClusterCatalogAndPoolerUsers(t *testing.T) {
	ctx := context.Background()
	cw := &cnpgv1.ClusterImageCatalog{
		ObjectMeta: metav1.ObjectMeta{Name: "fleet"},
		Spec: cnpgv1.ImageCatalogSpec{
			Images:          []cnpgv1.CatalogImage{{Major: 18, Image: img181}},
			ComponentImages: []cnpgv1.CatalogComponentImage{{Key: "pgbouncer", Image: "pgbouncer:1"}},
		},
	}
	a := pg("a", img181, catRef(KindCluster, "fleet", 18))
	a.Spec.ImageName = ""
	pool := &cnpgv1.Pooler{
		ObjectMeta: metav1.ObjectMeta{Namespace: "web", Name: "pool"},
		Spec: cnpgv1.PoolerSpec{Cluster: cnpgv1.LocalObjectReference{Name: "a"}, PgBouncer: &cnpgv1.PgBouncerSpec{
			ImageCatalogRef: &cnpgv1.ImageCatalogComponentRef{TypedLocalObjectReference: corev1.TypedLocalObjectReference{APIGroup: ptr(group), Kind: KindCluster, Name: "fleet"}, Key: "pgbouncer"},
		}},
	}
	b := pg("b", "ghcr.io/cloudnative-pg/postgresql:18.0", nil)
	c := newClient(t, cw, a, pool, b)
	cats, _, err := List(ctx, c, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(cats) != 1 || len(cats[0].Users) != 2 {
		t.Fatalf("catalogs = %+v", cats)
	}
	p, err := Plan(ctx, c, Request{Ref: Ref{Kind: "cluster", Name: "fleet"}, Action: "set-component", Key: "pgbouncer", Image: "pgbouncer:2"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Details[1].Value, "web/pool") {
		t.Fatalf("details = %+v", p.Details)
	}
	// Taking b onto the catalog restarts it on 18.1.
	p, err = PlanUse(ctx, c, UseRequest{Namespace: "db", Cluster: "b", Catalog: Ref{Kind: "ClusterImageCatalog", Name: "fleet"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Diff) != 2 || p.Diff[1].Effect != change.Restart {
		t.Fatalf("diff = %+v", p.Diff)
	}
	apply(t, c, p)
	_, err = Plan(ctx, c, Request{Ref: Ref{Kind: "cluster", Name: "fleet"}, Action: "delete"})
	wantErr(t, err, "used by")
}
