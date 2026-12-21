//go:build integration

package integration

import (
	"context"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestImportAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "imp"}}); err != nil {
		t.Fatal(err)
	}
	ca := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "imp", Name: "src-ca"}, Data: map[string][]byte{"ca.crt": []byte("pem")}}
	if err := c.Create(ctx, ca); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SRC_PW", "not-shown")
	k := []string{"--kubeconfig", kubeconfig, "-n", "imp", "--yes"}
	if out, errOut, err := run(t, append([]string{"cluster", "import", "shop", "--pg-version", "18", "--database", "shop",
		"--host", "pg.example.com", "--user", "admin", "--password-env", "SRC_PW", "--ca-secret", "src-ca",
		"--import-database", "shop", "--source-version", "16", "--pg-restore-option=--jobs=2"}, k...)...); err != nil {
		t.Fatalf("microservice: %v\n%s%s", err, out, errOut)
	}
	if out, errOut, err := run(t, append([]string{"cluster", "import", "all", "--host", "10.0.0.5", "--user", "postgres",
		"--import-database", "*", "--schema-only"}, k...)...); err != nil {
		t.Fatalf("monolith: %v\n%s%s", err, out, errOut)
	}
	var shop, all cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "imp", Name: "shop"}, &shop); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "imp", Name: "all"}, &all); err != nil {
		t.Fatal(err)
	}
	si, ai := shop.Spec.Bootstrap.InitDB.Import, all.Spec.Bootstrap.InitDB.Import
	if si.Type != cnpgv1.MicroserviceSnapshotType || si.PgRestoreExtraOptions[0] != "--jobs=2" || shop.Spec.ExternalClusters[0].ConnectionParameters["sslmode"] != "verify-full" ||
		ai.Type != cnpgv1.MonolithSnapshotType || ai.Roles[0] != "*" || !ai.SchemaOnly {
		t.Fatalf("imports = %+v / %+v", si, ai)
	}
	var pw corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: "imp", Name: "shop-import-source"}, &pw); err != nil || string(pw.Data["password"]) != "not-shown" {
		t.Fatalf("password secret: %v %v", err, pw.Data)
	}
}
