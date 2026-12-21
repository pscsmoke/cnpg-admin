//go:build integration

package integration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// TestClientCertsAgainstAPIServer issues, lists, renews, downloads and
// revokes client certificates through the CLI, and turns on operator
// issuance for a DatabaseRole, which the CNPG CRDs check strictly. No
// operator acts on any of it.
func TestClientCertsAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "certs"}}); err != nil {
		t.Fatal(err)
	}
	createCluster(t, c, "certs", "pg", 1, 1, cnpgv1.PhaseHealthy)

	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "pg"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	kd, _ := x509.MarshalECPrivateKey(key)
	if err := c.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "certs", Name: "pg-ca"},
		Data: map[string][]byte{
			"ca.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			"ca.key": pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}),
		},
	}); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "certs"}
	cmd := func(args ...string) []string { return append(append([]string{"client-cert"}, args...), k...) }

	// A DatabaseRole with an operator certificate, made by role create.
	// --no-password: CNPG 1.30 cannot generate passwords, and the role logs
	// in by certificate.
	if _, errOut, err := run(t, append([]string{"role", "create", "app_user", "-c", "pg", "--login", "--no-password", "--client-cert"}, k...)...); err != nil {
		t.Fatalf("role create --client-cert: %v\n%s", err, errOut)
	}
	var d cnpgv1.DatabaseRole
	if err := c.Get(ctx, types.NamespacedName{Namespace: "certs", Name: "pg-app-user"}, &d); err != nil || d.Spec.ClientCertificate == nil {
		t.Fatalf("DatabaseRole: %+v %v", d.Spec, err)
	}
	// CNPG 1.30 has spec.clientCertificate but not its lifetime fields.
	switch _, errOut, err := run(t, cmd("auto", "pg", "app_user", "--lifetime", "720h", "--renew-before", "168h", "--add-hba")...); {
	case err != nil && strings.Contains(err.Error(), "cannot set their lifetime (CNPG 1.31+ can)"):
		if _, errOut, err := run(t, cmd("issue", "pg", "app_user", "--secret", "app-user-tls", "--add-hba")...); err != nil {
			t.Fatalf("issue for app_user: %v\n%s", err, errOut)
		}
	case err != nil:
		t.Fatalf("auto: %v\n%s", err, errOut)
	default:
		_ = c.Get(ctx, types.NamespacedName{Namespace: "certs", Name: "pg-app-user"}, &d)
		if d.Spec.ClientCertificate.Duration == nil || d.Spec.ClientCertificate.Duration.Duration != 720*time.Hour {
			t.Fatalf("clientCertificate = %+v", d.Spec.ClientCertificate)
		}
	}
	wantHBA := []string{"hostssl all alice all cert", "hostssl all app_user all cert"}

	out, _, err := run(t, cmd("issue", "pg", "alice", "--days", "30", "--add-hba", "--dry-run")...)
	if err != nil || !strings.Contains(out, "Issue a client certificate for alice") || strings.Contains(out, "PRIVATE KEY") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	out, _, err = run(t, cmd("issue", "pg", "alice", "--days", "30", "--add-hba", "-o", "yaml", "--dry-run")...)
	if err != nil || strings.Contains(out, "PRIVATE KEY") || !strings.Contains(out, "left out") {
		t.Fatalf("yaml shows the key: %v\n%s", err, out)
	}
	if _, errOut, err := run(t, cmd("issue", "pg", "alice", "--days", "30", "--add-hba")...); err != nil {
		t.Fatalf("issue: %v\n%s", err, errOut)
	}
	var cl cnpgv1.Cluster
	_ = c.Get(ctx, types.NamespacedName{Namespace: "certs", Name: "pg"}, &cl)
	hba := strings.Join(cl.Spec.PostgresConfiguration.PgHBA, "\n")
	for _, w := range wantHBA {
		if !strings.Contains(hba, w) {
			t.Fatalf("pg_hba = %s", hba)
		}
	}

	out, _, err = run(t, cmd("list", "pg", "-o", "json")...)
	if err != nil || !strings.Contains(out, `"secret": "pg-alice-client-tls"`) || !strings.Contains(out, `"pending": true`) || strings.Contains(out, "PRIVATE KEY") {
		t.Fatalf("list: %v\n%s", err, out)
	}

	if _, errOut, err := run(t, cmd("renew", "pg", "pg-alice-client-tls", "--days", "60")...); err != nil {
		t.Fatalf("renew: %v\n%s", err, errOut)
	}
	dir := filepath.Join(t.TempDir(), "alice")
	out, errOut, err := run(t, cmd("get", "pg", "pg-alice-client-tls", "--out", dir)...)
	if err != nil || !strings.Contains(out, "user=alice") {
		t.Fatalf("get: %v\n%s%s", err, out, errOut)
	}
	if fi, err := os.Stat(filepath.Join(dir, "tls.key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("tls.key: %v %v", fi, err)
	}
	crt, _ := os.ReadFile(filepath.Join(dir, "tls.crt"))
	b, _ := pem.Decode(crt)
	cert, err := x509.ParseCertificate(b.Bytes)
	if err != nil || cert.Subject.CommonName != "alice" || time.Until(cert.NotAfter) < 59*24*time.Hour {
		t.Fatalf("written cert: %v %v", cert.NotAfter, err)
	}
	if _, _, err := run(t, cmd("get", "pg", "pg-ca", "--out", t.TempDir())...); err == nil {
		t.Fatal("get returned the CA Secret")
	}

	if _, _, err := runWithInput(t, "nope\n", cmd("revoke", "pg", "pg-alice-client-tls")...); err == nil {
		t.Fatal("revoked without confirmation")
	}
	if _, errOut, err := run(t, cmd("revoke", "pg", "pg-alice-client-tls", "--remove-hba", "--yes")...); err != nil {
		t.Fatalf("revoke: %v\n%s", err, errOut)
	}
	var gone corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: "certs", Name: "pg-alice-client-tls"}, &gone); !apierrors.IsNotFound(err) {
		t.Fatalf("Secret still there: %v", err)
	}
	_ = c.Get(ctx, types.NamespacedName{Namespace: "certs", Name: "pg"}, &cl)
	if hba := strings.Join(cl.Spec.PostgresConfiguration.PgHBA, "\n"); strings.Contains(hba, "alice") || !strings.Contains(hba, "app_user") {
		t.Fatalf("pg_hba after revoke = %s", hba)
	}
}
