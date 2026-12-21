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

func TestCatalogsAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "cat"}}); err != nil {
		t.Fatal(err)
	}
	const img = "ghcr.io/cloudnative-pg/postgresql:18.1-system-trixie"
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "cat", Name: "pg"},
		Spec:       cnpgv1.ClusterSpec{Instances: 3, ImageName: img, StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "cat", "--yes"}
	steps := [][]string{
		{"catalog", "create", "postgresql", "--image", "18=" + img, "--image", "17=ghcr.io/cloudnative-pg/postgresql:17.7-system-trixie"},
		{"catalog", "create", "fleet", "--cluster-wide", "--image", "18=" + img},
		{"catalog", "use", "postgresql", "--cluster", "pg"},
		{"catalog", "set", "postgresql", "18", "ghcr.io/cloudnative-pg/postgresql:18.2-system-trixie"},
		{"catalog", "set", "postgresql", "16", "ghcr.io/cloudnative-pg/postgresql:16.11-system-trixie"},
		{"catalog", "remove", "postgresql", "17"},
		{"catalog", "use", "fleet", "--cluster-wide", "--cluster", "pg"},
		{"catalog", "delete", "postgresql"},
	}
	for _, s := range steps {
		if out, errOut, err := run(t, append(s, k...)...); err != nil {
			t.Fatalf("%v: %v\n%s%s", s, err, out, errOut)
		}
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "cat", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	if r := got.Spec.ImageCatalogRef; got.Spec.ImageName != "" || r == nil || r.Kind != "ClusterImageCatalog" || r.Name != "fleet" || r.Major != 18 {
		t.Fatalf("spec = %+v", got.Spec)
	}
	out, _, err := run(t, "catalog", "list", "-A", "--kubeconfig", kubeconfig)
	if err != nil || !strings.Contains(out, "ClusterImageCatalog fleet") || !strings.Contains(out, "cat/pg") || strings.Contains(out, "ImageCatalog cat/postgresql") {
		t.Fatalf("list: %v\n%s", err, out)
	}
	if _, errOut, err := run(t, append([]string{"catalog", "delete", "fleet", "--cluster-wide"}, k...)...); err == nil || !strings.Contains(errOut+err.Error(), "used by") {
		t.Fatalf("delete in use: %v %s", err, errOut)
	}
}
