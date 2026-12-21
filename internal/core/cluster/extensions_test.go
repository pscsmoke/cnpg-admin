package cluster

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

func pg18() *cnpgv1.Cluster {
	cl := threeNodes()
	cl.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:18.1-minimal-trixie"
	return cl
}

func appDB() *cnpgv1.Database {
	return &cnpgv1.Database{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-app"},
		Spec:       cnpgv1.DatabaseSpec{Name: "app", Owner: "app", ClusterRef: corev1.LocalObjectReference{Name: "pg"}},
	}
}

func TestPlanExtension(t *testing.T) {
	ctx := context.Background()
	c := opsClient(t, pg18(), appDB())

	x, err := GetExtensions(ctx, c, "db", "pg")
	if err != nil {
		t.Fatal(err)
	}
	if !x.Supported || x.Major != 18 || len(x.Items) != 0 || len(x.Databases) != 1 {
		t.Fatalf("extensions = %+v", x)
	}

	p, err := PlanExtension(ctx, c, ExtensionRequest{Namespace: "db", Cluster: "pg", Name: "pgvector",
		Image: "ghcr.io/cloudnative-pg/pgvector:0.8.1-18-trixie", Database: "app", Create: "vector"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 2 || p.Diff[0].Effect != change.Rolling || p.Steps[1].Kind != "Database" {
		t.Fatalf("plan = %+v", p)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "ImageVolume") {
		t.Fatalf("first extension should warn about image volumes: %v", p.Warnings)
	}
	applyBoth(t, c, p)
	got := reread(t, c, "pg")
	if e := got.Spec.PostgresConfiguration.Extensions; len(e) != 1 || e[0].ImageVolumeSource.Reference != "ghcr.io/cloudnative-pg/pgvector:0.8.1-18-trixie" {
		t.Fatalf("extensions = %+v", e)
	}
	var d cnpgv1.Database
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-app"}, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Spec.Extensions) != 1 || d.Spec.Extensions[0].Name != "vector" || d.Spec.Extensions[0].Ensure != cnpgv1.EnsurePresent {
		t.Fatalf("database extensions = %+v", d.Spec.Extensions)
	}

	// A second one appends, with a preload library.
	p, err = PlanExtension(ctx, c, ExtensionRequest{Namespace: "db", Cluster: "pg", Name: "pg_ivm", Image: "example.com/pg_ivm:1.13-18", Preload: []string{"pg_ivm"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Diff) != 2 || p.Diff[1].Effect != change.Restart {
		t.Fatalf("diff = %+v", p.Diff)
	}
	applyBoth(t, c, p)
	got = reread(t, c, "pg")
	if len(got.Spec.PostgresConfiguration.Extensions) != 2 || got.Spec.PostgresConfiguration.AdditionalLibraries[0] != "pg_ivm" {
		t.Fatalf("spec = %+v", got.Spec.PostgresConfiguration)
	}

	// Names that collide as volume names are refused.
	_, err = PlanExtension(ctx, c, ExtensionRequest{Namespace: "db", Cluster: "pg", Name: "pg-ivm", Image: "x"})
	wantErr(t, err, "clashes")
	// Same settings again: nothing to do.
	_, err = PlanExtension(ctx, c, ExtensionRequest{Namespace: "db", Cluster: "pg", Name: "pg_ivm", Image: "example.com/pg_ivm:1.13-18"})
	wantErr(t, err, "nothing to change")
	_, err = PlanExtension(ctx, c, ExtensionRequest{Namespace: "db", Cluster: "pg", Name: "Bad!", Image: "x"})
	wantErr(t, err, "not valid")
	_, err = PlanExtension(ctx, c, ExtensionRequest{Namespace: "db", Cluster: "pg", Name: "postgis"})
	wantErr(t, err, "give the image")

	// Changing the image replaces the entry in place.
	p, err = PlanExtension(ctx, c, ExtensionRequest{Namespace: "db", Cluster: "pg", Name: "pg_ivm", Image: "example.com/pg_ivm:1.14-18"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.Title, "Change") || p.Diff[0].From != "example.com/pg_ivm:1.13-18" {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)

	// Removing takes the preload library out too and warns about databases.
	p, err = PlanRemoveExtension(ctx, c, RemoveExtensionRequest{Namespace: "db", Cluster: "pg", Name: "pg_ivm"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Diff) != 2 || !strings.Contains(strings.Join(p.Warnings, " "), "app: vector") {
		t.Fatalf("plan = %+v warnings %v", p.Diff, p.Warnings)
	}
	applyBoth(t, c, p)
	got = reread(t, c, "pg")
	if len(got.Spec.PostgresConfiguration.Extensions) != 1 || len(got.Spec.PostgresConfiguration.AdditionalLibraries) != 0 {
		t.Fatalf("spec = %+v", got.Spec.PostgresConfiguration)
	}
	_, err = PlanRemoveExtension(ctx, c, RemoveExtensionRequest{Namespace: "db", Cluster: "pg", Name: "pg_ivm"})
	wantErr(t, err, "no extension image")
}

func TestExtensionsNeedPG18(t *testing.T) {
	ctx := context.Background()
	c := opsClient(t, slots17())
	x, err := GetExtensions(ctx, c, "db", "pg")
	if err != nil {
		t.Fatal(err)
	}
	if x.Supported || len(x.Warnings) == 0 {
		t.Fatalf("extensions = %+v", x)
	}
	_, err = PlanExtension(ctx, c, ExtensionRequest{Namespace: "db", Cluster: "pg", Name: "pgvector", Image: "x"})
	wantErr(t, err, "PostgreSQL 18")
}

func TestExtensionFromCatalog(t *testing.T) {
	ctx := context.Background()
	cl := pg18()
	cl.Spec.ImageName = ""
	cl.Spec.ImageCatalogRef = &cnpgv1.ImageCatalogRef{TypedLocalObjectReference: corev1.TypedLocalObjectReference{Kind: "ImageCatalog", Name: "pg"}, Major: 18}
	cl.Status.Image = "ghcr.io/cloudnative-pg/postgresql:18.1-minimal-trixie"
	cat := &cnpgv1.ImageCatalog{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
		Spec: cnpgv1.ImageCatalogSpec{Images: []cnpgv1.CatalogImage{{Image: "ghcr.io/cloudnative-pg/postgresql:18.1-minimal-trixie", Major: 18,
			Extensions: []cnpgv1.ExtensionConfiguration{{Name: "postgis", ImageVolumeSource: corev1.ImageVolumeSource{Reference: "ghcr.io/cloudnative-pg/postgis-extension:3.6-18"}}}}}},
	}
	c := opsClient(t, cl, cat)
	x, err := GetExtensions(ctx, c, "db", "pg")
	if err != nil {
		t.Fatal(err)
	}
	if len(x.Offered) != 1 || x.Offered[0].Name != "postgis" || x.Catalog != "ImageCatalog/pg" {
		t.Fatalf("extensions = %+v", x)
	}
	p, err := PlanExtension(ctx, c, ExtensionRequest{Namespace: "db", Cluster: "pg", Name: "postgis"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Diff[0].To != "from catalog" {
		t.Fatalf("diff = %+v", p.Diff)
	}
	applyBoth(t, c, p)
	x, _ = GetExtensions(ctx, c, "db", "pg")
	if len(x.Items) != 1 || x.Items[0].Source != "cluster+catalog" || x.Items[0].Resolved != "ghcr.io/cloudnative-pg/postgis-extension:3.6-18" || len(x.Offered) != 0 {
		t.Fatalf("extensions = %+v", x)
	}
}
