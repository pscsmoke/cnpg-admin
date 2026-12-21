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

// The console's role must pass the real CRD validation, and its Secret must
// be created with the password, which is never printed.
func TestConsoleSetup(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "insp"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "insp", Name: "pg"},
		Spec:       cnpgv1.ClusterSpec{Instances: 1, StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "--audit-log", "off"}
	out, errOut, err := run(t, append(k, "database", "console-setup", "-c", "pg", "-n", "insp", "--dry-run", "-o", "yaml")...)
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, errOut)
	}
	if strings.Contains(out, "stringData") {
		t.Fatalf("dry run printed the Secret:\n%s", out)
	}
	if _, errOut, err := run(t, append(k, "database", "console-setup", "-c", "pg", "-n", "insp", "--yes")...); err != nil {
		t.Fatalf("setup: %v\n%s", err, errOut)
	}
	var sec corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: "insp", Name: "pg-cnpg-admin-readonly"}, &sec); err != nil {
		t.Fatal(err)
	}
	if len(sec.Data["password"]) < 30 || string(sec.Data["username"]) != "cnpgadmin_readonly" || sec.Type != corev1.SecretTypeBasicAuth {
		t.Fatalf("secret = %v %v", sec.Type, sec.Data["username"])
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "insp", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	r := got.Spec.Managed.Roles[0]
	if r.Name != "cnpgadmin_readonly" || !r.Login || r.Superuser || r.PasswordSecret.Name != sec.Name || r.ConnectionLimit != 5 {
		t.Fatalf("role = %+v", r)
	}
	if _, _, err := run(t, append(k, "database", "console-setup", "-c", "pg", "-n", "insp", "--yes")...); err == nil {
		t.Fatal("second setup accepted")
	}
	// Querying needs a running instance; with none, it says so.
	if _, errOut, err := run(t, append(k, "database", "query", "-c", "pg", "-n", "insp", "--db", "app", "SELECT 1")...); err == nil || !strings.Contains(errOut+err.Error(), "no ready instance") {
		t.Fatalf("query without instances: %v %s", err, errOut)
	}
}
