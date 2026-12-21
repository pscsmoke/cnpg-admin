//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// TestPoolersAgainstAPIServer creates, edits, pauses and deletes a Pooler
// through the CLI, so the CRD schema and strict field validation check
// every change. There is no operator, so no PgBouncer runs.
func TestPoolersAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "pool"}}); err != nil {
		t.Fatal(err)
	}
	createCluster(t, c, "pool", "pg", 3, 3, cnpgv1.PhaseHealthy)
	k := []string{"--kubeconfig", kubeconfig, "-n", "pool"}
	cmd := func(args ...string) []string { return append(append([]string{"pooler"}, args...), k...) }
	get := func(name string) *cnpgv1.Pooler {
		t.Helper()
		var p cnpgv1.Pooler
		if err := c.Get(ctx, types.NamespacedName{Namespace: "pool", Name: name}, &p); err != nil {
			t.Fatal(err)
		}
		return &p
	}

	out, _, err := run(t, cmd("create", "pg", "--mode", "transaction", "--instances", "2", "--param", "max_client_conn=500", "--dry-run")...)
	if err != nil || !strings.Contains(out, "Create pooler pg-pooler-rw for cluster pg (dry run)") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if _, errOut, err := run(t, cmd("create", "pg", "--mode", "transaction", "--instances", "2", "--param", "max_client_conn=500")...); err != nil {
		t.Fatalf("create: %v\n%s", err, errOut)
	}
	if _, errOut, err := run(t, cmd("create", "pg", "--type", "ro")...); err != nil {
		t.Fatalf("create ro: %v\n%s", err, errOut)
	}
	p := get("pg-pooler-rw")
	if *p.Spec.Instances != 2 || p.Spec.PgBouncer.PoolMode != "transaction" || p.Spec.PgBouncer.Parameters["max_client_conn"] != "500" {
		t.Fatalf("pooler = %+v", p.Spec)
	}
	out, _, err = run(t, cmd("list", "-o", "json")...)
	if err != nil || !strings.Contains(out, `"name": "pg-pooler-ro"`) || !strings.Contains(out, `"poolMode": "transaction"`) {
		t.Fatalf("list: %v\n%s", err, out)
	}

	if _, errOut, err := run(t, cmd("edit", "pg-pooler-rw", "--set", "default_pool_size=40", "--unset", "max_client_conn", "--instances", "3")...); err != nil {
		t.Fatalf("edit: %v\n%s", err, errOut)
	}
	p = get("pg-pooler-rw")
	if *p.Spec.Instances != 3 || p.Spec.PgBouncer.Parameters["default_pool_size"] != "40" || len(p.Spec.PgBouncer.Parameters) != 1 {
		t.Fatalf("pooler = %+v %+v", p.Spec, p.Spec.PgBouncer)
	}

	if _, _, err := runWithInput(t, "nope\n", cmd("pause", "pg-pooler-rw")...); err == nil {
		t.Fatal("paused without confirmation")
	}
	if _, errOut, err := runWithInput(t, "pg-pooler-rw\n", cmd("pause", "pg-pooler-rw")...); err != nil {
		t.Fatalf("pause: %v\n%s", err, errOut)
	}
	if !*get("pg-pooler-rw").Spec.PgBouncer.Paused {
		t.Fatal("not paused")
	}
	if _, errOut, err := run(t, cmd("resume", "pg-pooler-rw")...); err != nil {
		t.Fatalf("resume: %v\n%s", err, errOut)
	}
	if *get("pg-pooler-rw").Spec.PgBouncer.Paused {
		t.Fatal("still paused")
	}

	if _, errOut, err := runWithInput(t, "pg-pooler-ro\n", cmd("delete", "pg-pooler-ro")...); err != nil {
		t.Fatalf("delete: %v\n%s", err, errOut)
	}
	var gone cnpgv1.Pooler
	if err := c.Get(ctx, types.NamespacedName{Namespace: "pool", Name: "pg-pooler-ro"}, &gone); !apierrors.IsNotFound(err) {
		t.Fatalf("still there: %v", err)
	}
}

// TestUpgradesAgainstAPIServer runs a minor update, an in-place major
// upgrade with a new archive server name, and an import-based upgrade
// through the CLI. The API server checks the JSON patches and the new
// cluster's manifest; no operator acts on them.
func TestUpgradesAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "up"}}); err != nil {
		t.Fatal(err)
	}
	on := true
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "up", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{
			Instances:             3,
			ImageName:             "ghcr.io/cloudnative-pg/postgresql:17.6-standard-trixie",
			EnableSuperuserAccess: &on,
			StorageConfiguration:  cnpgv1.StorageConfiguration{Size: "1Gi"},
			Plugins: []cnpgv1.PluginConfiguration{{Name: "barman-cloud.cloudnative-pg.io", IsWALArchiver: &on,
				Parameters: map[string]string{"barmanObjectName": "store"}}},
		},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	cl.Status = cnpgv1.ClusterStatus{Phase: cnpgv1.PhaseHealthy, Instances: 3, ReadyInstances: 3, CurrentPrimary: "pg-1", TargetPrimary: "pg-1",
		Image: cl.Spec.ImageName, PGDataImageInfo: &cnpgv1.ImageInfo{Image: cl.Spec.ImageName, MajorVersion: 17}}
	if err := c.Status().Update(ctx, cl); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "up"}
	cmd := func(args ...string) []string { return append(append([]string{"cluster"}, args...), k...) }
	get := func(name string) *cnpgv1.Cluster {
		t.Helper()
		var got cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: "up", Name: name}, &got); err != nil {
			t.Fatal(err)
		}
		return &got
	}

	out, _, err := run(t, cmd("version", "pg")...)
	if err != nil || !strings.Contains(out, "17.6") {
		t.Fatalf("version: %v\n%s", err, out)
	}
	if _, errOut, err := run(t, cmd("upgrade", "pg", "--version", "17.7", "--yes")...); err != nil {
		t.Fatalf("minor: %v\n%s", err, errOut)
	}
	if got := get("pg").Spec.ImageName; got != "ghcr.io/cloudnative-pg/postgresql:17.7-standard-trixie" {
		t.Fatalf("image = %s", got)
	}

	out, _, err = run(t, cmd("upgrade", "pg", "--version", "18", "--server-name", "pg-18", "--dry-run")...)
	if err != nil || !strings.Contains(out, "from PostgreSQL 17 to 18 (in place) (dry run)") || !strings.Contains(out, "no successful backup") {
		t.Fatalf("major dry run: %v\n%s", err, out)
	}
	if _, errOut, err := runWithInput(t, "pg\n", cmd("upgrade", "pg", "--version", "18", "--server-name", "pg-18")...); err != nil {
		t.Fatalf("major: %v\n%s", err, errOut)
	}
	got := get("pg")
	if got.Spec.ImageName != "ghcr.io/cloudnative-pg/postgresql:18-standard-trixie" || got.Spec.Plugins[0].Parameters["serverName"] != "pg-18" {
		t.Fatalf("spec = %+v", got.Spec)
	}

	if _, errOut, err := run(t, cmd("upgrade", "pg", "--import", "--version", "18", "--new-name", "pg-new", "--yes")...); err != nil {
		t.Fatalf("import: %v\n%s", err, errOut)
	}
	nc := get("pg-new")
	if nc.Spec.Bootstrap == nil || nc.Spec.Bootstrap.InitDB.Import.Type != cnpgv1.MonolithSnapshotType || nc.Spec.ExternalClusters[0].Name != "source-pg" {
		t.Fatalf("new cluster = %+v", nc.Spec)
	}
}
