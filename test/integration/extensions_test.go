//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// TestExtensionsAgainstAPIServer checks the JSON patches against the real
// CRD schema: append, preload, Database extension, then remove.
func TestExtensionsAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ext"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ext", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{Instances: 1, ImageName: "ghcr.io/cloudnative-pg/postgresql:18.1-minimal-trixie",
			StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}},
	}
	db := &cnpgv1.Database{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ext", Name: "pg-app"},
		Spec:       cnpgv1.DatabaseSpec{Name: "app", Owner: "app", ClusterRef: corev1.LocalObjectReference{Name: "pg"}},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, db); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "ext"}
	args := func(a ...string) []string { return append(a, k...) }
	if out, errOut, err := run(t, args("cluster", "extension", "add", "pg", "pgvector", "--image", "ghcr.io/cloudnative-pg/pgvector:0.8.1-18-trixie", "--database", "app", "--create", "vector", "--yes")...); err != nil {
		t.Fatalf("add: %v\n%s%s", err, out, errOut)
	}
	if out, errOut, err := run(t, args("cluster", "extension", "add", "pg", "pg_ivm", "--image", "example.com/pg_ivm:1.13-18", "--preload", "pg_ivm", "--yes")...); err != nil {
		t.Fatalf("add second: %v\n%s%s", err, out, errOut)
	}
	out, errOut, err := run(t, args("cluster", "extension", "list", "pg")...)
	if err != nil || !strings.Contains(out, "pgvector") || !strings.Contains(out, "pg_ivm") || !strings.Contains(out, "app (pg-app) creates: vector") {
		t.Fatalf("list: %v\n%s%s", err, out, errOut)
	}
	if out, errOut, err := run(t, args("cluster", "extension", "remove", "pg", "pg_ivm", "--yes")...); err != nil {
		t.Fatalf("remove: %v\n%s%s", err, out, errOut)
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "ext", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	e := got.Spec.PostgresConfiguration.Extensions
	if len(e) != 1 || e[0].Name != "pgvector" || len(got.Spec.PostgresConfiguration.AdditionalLibraries) != 0 {
		t.Fatalf("spec = %+v", got.Spec.PostgresConfiguration)
	}
	var d cnpgv1.Database
	if err := c.Get(ctx, types.NamespacedName{Namespace: "ext", Name: "pg-app"}, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Spec.Extensions) != 1 || d.Spec.Extensions[0].Name != "vector" {
		t.Fatalf("database = %+v", d.Spec.Extensions)
	}
}
