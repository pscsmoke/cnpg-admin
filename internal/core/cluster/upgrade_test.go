package cluster

import (
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

var upgradeNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func TestParseImage(t *testing.T) {
	for in, want := range map[string]ImageRef{
		"ghcr.io/cloudnative-pg/postgresql:17.6-standard-trixie": {Repository: "ghcr.io/cloudnative-pg/postgresql", Tag: "17.6-standard-trixie", Major: 17, Minor: 6, Suffix: "-standard-trixie", Distro: "trixie", Flavor: "standard"},
		"registry:5000/pg:18":                               {Repository: "registry:5000/pg", Tag: "18", Major: 18, Minor: -1},
		"ghcr.io/cloudnative-pg/postgresql:16.4@sha256:abc": {Repository: "ghcr.io/cloudnative-pg/postgresql", Tag: "16.4", Digest: "sha256:abc", Major: 16, Minor: 4},
		"postgres:latest":                                   {Repository: "postgres", Tag: "latest", Minor: -1},
		"ghcr.io/cloudnative-pg/postgresql:17.5-202505190807-minimal-bookworm": {Repository: "ghcr.io/cloudnative-pg/postgresql", Tag: "17.5-202505190807-minimal-bookworm", Major: 17, Minor: 5, Suffix: "-202505190807-minimal-bookworm", Distro: "bookworm", Flavor: "minimal"},
	} {
		got := ParseImage(in)
		want.Image = in
		if got != want {
			t.Errorf("ParseImage(%q) =\n %+v, want\n %+v", in, got, want)
		}
	}
	img, err := ParseImage("ghcr.io/cloudnative-pg/postgresql:17.6-standard-trixie@sha256:x").WithVersion("18")
	if err != nil || img != "ghcr.io/cloudnative-pg/postgresql:18-standard-trixie" {
		t.Fatalf("WithVersion = %q, %v", img, err)
	}
	_, err = ParseImage("postgres:latest").WithVersion("18")
	wantErr(t, err, "cannot tell the version")
	_, err = ParseImage("pg:17").WithVersion("v18")
	wantErr(t, err, "should look like")
}

func pg17() *cnpgv1.Cluster {
	cl := threeNodes()
	cl.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:17.6-standard-trixie"
	cl.Spec.Plugins = []cnpgv1.PluginConfiguration{{Name: "barman-cloud.cloudnative-pg.io", IsWALArchiver: ptr.To(true),
		Parameters: map[string]string{"barmanObjectName": "store"}}}
	cl.Status.Image = cl.Spec.ImageName
	cl.Status.PGDataImageInfo = &cnpgv1.ImageInfo{Image: cl.Spec.ImageName, MajorVersion: 17}
	return cl
}

func freshBackup() *cnpgv1.Backup {
	return &cnpgv1.Backup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-nightly"},
		Spec:       cnpgv1.BackupSpec{Cluster: cnpgv1.LocalObjectReference{Name: "pg"}, Method: cnpgv1.BackupMethodPlugin},
		Status: cnpgv1.BackupStatus{Phase: cnpgv1.BackupPhaseCompleted,
			StartedAt: ptr.To(metav1.NewTime(upgradeNow.Add(-3 * time.Hour))), StoppedAt: ptr.To(metav1.NewTime(upgradeNow.Add(-2 * time.Hour)))},
	}
}

func details(p *change.Plan) string {
	var s []string
	for _, d := range p.Details {
		s = append(s, d.Label+": "+d.Value)
	}
	return strings.Join(s, "\n")
}

func TestPlanUpgradeMinor(t *testing.T) {
	ctx := context.Background()
	c := opsClient(t, pg17())
	req := UpgradeRequest{Namespace: "db", Cluster: "pg"}

	_, err := PlanUpgrade(ctx, c, req, upgradeNow)
	wantErr(t, err, "exactly one")
	req.Major = 18
	_, err = PlanUpgrade(ctx, c, req, upgradeNow)
	wantErr(t, err, "does not use an image catalog")
	req.Major = 0
	req.Version = "17.6"
	_, err = PlanUpgrade(ctx, c, req, upgradeNow)
	wantErr(t, err, "already asks for")
	req.Version = "16"
	_, err = PlanUpgrade(ctx, c, req, upgradeNow)
	wantErr(t, err, "major downgrade")

	req.Version = "17.7"
	p, err := PlanUpgrade(ctx, c, req, upgradeNow)
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "Update cluster pg to PostgreSQL 17.7" || p.Destructive || p.Confirm != "pg" {
		t.Fatalf("plan = %+v", p)
	}
	if d := details(p); !strings.Contains(d, "To: PostgreSQL 17.7 (ghcr.io/cloudnative-pg/postgresql:17.7-standard-trixie)") || !strings.Contains(d, "primary by restart") {
		t.Fatalf("details:\n%s", d)
	}
	applyBoth(t, c, p)
	if got := reread(t, c, "pg"); got.Spec.ImageName != "ghcr.io/cloudnative-pg/postgresql:17.7-standard-trixie" || len(got.Spec.Plugins) != 1 {
		t.Fatalf("spec = %+v", got.Spec)
	}
	// The plan tests the old image, so a second apply of the same plan fails.
	if err := p.Apply(ctx, c, false); err == nil {
		t.Fatal("stale plan applied")
	}

	// A different OS on a minor update is allowed, with a collation note.
	p, err = PlanUpgrade(ctx, c, UpgradeRequest{Namespace: "db", Cluster: "pg", Image: "ghcr.io/cloudnative-pg/postgresql:17.7-standard-bookworm"}, upgradeNow)
	if err != nil {
		t.Fatal(err)
	}
	if w := strings.Join(p.Warnings, "\n"); !strings.Contains(w, "REINDEX") {
		t.Fatalf("warnings: %s", w)
	}
}

func TestPlanUpgradeMajor(t *testing.T) {
	ctx := context.Background()
	c := opsClient(t, pg17(), freshBackup())
	req := UpgradeRequest{Namespace: "db", Cluster: "pg", Version: "18", ServerName: "pg-pg18"}
	p, err := PlanUpgrade(ctx, c, req, upgradeNow)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || p.Confirm != "pg" || p.Title != "Upgrade cluster pg from PostgreSQL 17 to 18 (in place)" {
		t.Fatalf("plan = %+v", p)
	}
	d := details(p)
	for _, want := range []string{"Last backup: pg-nightly, 2h ago", "server name pg-pg18", "pg-1-major-upgrade", "2 replica(s)"} {
		if !strings.Contains(d, want) {
			t.Errorf("details miss %q:\n%s", want, d)
		}
	}
	w := strings.Join(p.Warnings, "\n")
	for _, want := range []string{"down until pg_upgrade", "ANALYZE", "cloned again", "extension"} {
		if !strings.Contains(w, want) {
			t.Errorf("warnings miss %q:\n%s", want, w)
		}
	}
	if strings.Contains(w, "timeline 1") {
		t.Errorf("server name given, but still warned:\n%s", w)
	}
	applyBoth(t, c, p)
	got := reread(t, c, "pg")
	if got.Spec.ImageName != "ghcr.io/cloudnative-pg/postgresql:18-standard-trixie" || got.Spec.Plugins[0].Parameters["serverName"] != "pg-pg18" ||
		got.Spec.Plugins[0].Parameters["barmanObjectName"] != "store" {
		t.Fatalf("spec = %+v", got.Spec)
	}
}

func TestPlanUpgradeMajorPrechecks(t *testing.T) {
	ctx := context.Background()
	req := UpgradeRequest{Namespace: "db", Cluster: "pg", Version: "18"}

	cl := pg17()
	p, err := PlanUpgrade(ctx, opsClient(t, cl), req, upgradeNow)
	if err != nil {
		t.Fatal(err)
	}
	if w := strings.Join(p.Warnings, "\n"); !strings.Contains(w, "no successful backup") || !strings.Contains(w, "timeline 1") {
		t.Fatalf("warnings:\n%s", w)
	}

	cl = pg17()
	_, err = PlanUpgrade(ctx, opsClient(t, cl), UpgradeRequest{Namespace: "db", Cluster: "pg", Image: "ghcr.io/cloudnative-pg/postgresql:18-standard-bookworm"}, upgradeNow)
	wantErr(t, err, "same operating system")

	cl = pg17()
	cl.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:17.4-standard-trixie"
	cl.Spec.PostgresConfiguration.Parameters = map[string]string{"max_slot_wal_keep_size": "10GB"}
	_, err = PlanUpgrade(ctx, opsClient(t, cl), req, upgradeNow)
	wantErr(t, err, "17.0 to 17.5")

	cl = pg17()
	cl.Annotations = map[string]string{HibernationAnnotation: "on"}
	_, err = PlanUpgrade(ctx, opsClient(t, cl), req, upgradeNow)
	wantErr(t, err, "hibernated")

	cl = pg17()
	cl.Spec.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Enabled: ptr.To(true), Source: "east"}
	_, err = PlanUpgrade(ctx, opsClient(t, cl), req, upgradeNow)
	wantErr(t, err, "replica cluster")

	cl = pg17()
	cl.Status.TargetPGDataImageInfo = &cnpgv1.ImageInfo{Image: "x:18", MajorVersion: 18}
	_, err = PlanUpgrade(ctx, opsClient(t, cl), req, upgradeNow)
	wantErr(t, err, "already in progress")

	cl = pg17()
	cl.Spec.Plugins = nil
	_, err = PlanUpgrade(ctx, opsClient(t, cl), UpgradeRequest{Namespace: "db", Cluster: "pg", Version: "18", ServerName: "x"}, upgradeNow)
	wantErr(t, err, "does not archive")
}

func TestPlanUpgradeRollback(t *testing.T) {
	ctx := context.Background()
	cl := pg17()
	cl.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:18-standard-trixie"
	cl.Status.Phase = "Upgrading Postgres major version"
	cl.Status.TargetPGDataImageInfo = &cnpgv1.ImageInfo{Image: cl.Spec.ImageName, MajorVersion: 18}
	c := opsClient(t, cl)
	p, err := PlanUpgrade(ctx, c, UpgradeRequest{Namespace: "db", Cluster: "pg", Version: "17.6"}, upgradeNow)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.Title, "Roll cluster pg back to PostgreSQL 17") || p.Confirm != "pg" {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	if got := reread(t, c, "pg"); got.Spec.ImageName != "ghcr.io/cloudnative-pg/postgresql:17.6-standard-trixie" {
		t.Fatalf("image = %s", got.Spec.ImageName)
	}
}

func TestPlanUpgradeCatalog(t *testing.T) {
	ctx := context.Background()
	cl := threeNodes()
	cl.Spec.ImageCatalogRef = &cnpgv1.ImageCatalogRef{
		TypedLocalObjectReference: corev1.TypedLocalObjectReference{APIGroup: ptr.To("postgresql.cnpg.io"), Kind: "ImageCatalog", Name: "pg-images"},
		Major:                     16,
	}
	cl.Status.Image = "ghcr.io/cloudnative-pg/postgresql:16.10-minimal-trixie"
	cat := &cnpgv1.ImageCatalog{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-images"},
		Spec: cnpgv1.ImageCatalogSpec{Images: []cnpgv1.CatalogImage{
			{Major: 16, Image: "ghcr.io/cloudnative-pg/postgresql:16.10-minimal-trixie"},
			{Major: 18, Image: "ghcr.io/cloudnative-pg/postgresql:18.1-minimal-trixie"},
		}},
	}
	c := opsClient(t, cl, cat)

	info, _, err := Versions(ctx, c, "db", "pg")
	if err != nil || info.Catalog != "pg-images" || len(info.CatalogMajors) != 2 || info.Image.Version() != "16.10" {
		t.Fatalf("info = %+v, %v", info, err)
	}
	_, err = PlanUpgrade(ctx, c, UpgradeRequest{Namespace: "db", Cluster: "pg", Version: "16.11"}, upgradeNow)
	wantErr(t, err, "minor upgrades by changing the image in the catalog")
	_, err = PlanUpgrade(ctx, c, UpgradeRequest{Namespace: "db", Cluster: "pg", Major: 17}, upgradeNow)
	wantErr(t, err, "has no image for major 17; it has: 16, 18")

	p, err := PlanUpgrade(ctx, c, UpgradeRequest{Namespace: "db", Cluster: "pg", Major: 18}, upgradeNow)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Title, "from PostgreSQL 16 to 18") || !strings.Contains(details(p), "Skips: 1 major") {
		t.Fatalf("plan = %+v\n%s", p, details(p))
	}
	applyBoth(t, c, p)
	if got := reread(t, c, "pg"); got.Spec.ImageCatalogRef.Major != 18 {
		t.Fatalf("ref = %+v", got.Spec.ImageCatalogRef)
	}
}

func TestPlanImportUpgrade(t *testing.T) {
	ctx := context.Background()
	cl := pg17()
	c := opsClient(t, cl)
	req := ImportUpgradeRequest{Namespace: "db", Cluster: "pg", Version: "18"}
	_, err := PlanImportUpgrade(ctx, c, req)
	wantErr(t, err, "superuser access is off")

	cl = pg17()
	cl.Spec.EnableSuperuserAccess = ptr.To(true)
	cl.Spec.PostgresConfiguration.Parameters = map[string]string{"work_mem": "64MB"}
	c = opsClient(t, cl)
	_, err = PlanImportUpgrade(ctx, c, ImportUpgradeRequest{Namespace: "db", Cluster: "pg", Version: "16"})
	wantErr(t, err, "older 16")
	p, err := PlanImportUpgrade(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	applyBoth(t, c, p)
	got := reread(t, c, "pg-pg18")
	im := got.Spec.Bootstrap.InitDB.Import
	if got.Spec.ImageName != "ghcr.io/cloudnative-pg/postgresql:18-standard-trixie" || got.Spec.Instances != 3 ||
		im.Type != cnpgv1.MonolithSnapshotType || im.Databases[0] != "*" || im.Source.ExternalCluster != "source-pg" ||
		got.Spec.ExternalClusters[0].Password.Name != "pg-superuser" || got.Spec.PostgresConfiguration.Parameters["work_mem"] != "64MB" ||
		len(got.Spec.Plugins) != 0 {
		t.Fatalf("spec = %+v", got.Spec)
	}
	_, err = PlanImportUpgrade(ctx, c, req)
	wantErr(t, err, "already exists")
}
