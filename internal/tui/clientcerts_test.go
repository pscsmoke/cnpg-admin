package tui

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestClientCertsScreen(t *testing.T) {
	m, c, _ := newOperateModel(t)
	m = withRead(m, c)
	sel, _ := m.Selected()
	ctx := context.Background()

	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: sel.Name},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	kd, _ := x509.MarshalECPrivateKey(key)
	if err := c.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: sel.Namespace, Name: sel.Name + "-ca"},
		Data: map[string][]byte{
			"ca.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			"ca.key": pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}),
		},
	}); err != nil {
		t.Fatal(err)
	}

	m = pressExec(m, "C")
	if !m.os.active || m.os.stage != oCerts || !strings.Contains(screen(m), "none · n to issue one") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "n")
	m = typeText(m, "alice")
	if !strings.Contains(screen(m), "cnpg-admin signs it now") {
		t.Fatalf("form:\n%s", screen(m))
	}
	m = pressExec(m, "enter")
	if m.os.stage != oReview || !strings.Contains(screen(m), "Issue a client certificate for alice") || !strings.Contains(screen(m), "hostssl all alice all cert") {
		t.Fatalf("plan:\n%s", screen(m))
	}
	m = pressExec(m, "y")
	secret := sel.Name + "-alice-client-tls"
	if m.os.stage != oCerts || !strings.Contains(screen(m), secret) {
		t.Fatalf("after issue:\n%s", screen(m))
	}

	// The operator mode refuses a role no DatabaseRole declares.
	m = pressExec(m, "n")
	m = typeText(m, "bob")
	m = press(m, "tab", "tab", "right")
	if !strings.Contains(screen(m), "the operator issues") {
		t.Fatalf("form:\n%s", screen(m))
	}
	m = pressExec(m, "enter")
	if m.os.err == nil || !strings.Contains(m.os.err.Error(), "no DatabaseRole") {
		t.Fatalf("auto for an undeclared role: %v", m.os.err)
	}
	m = pressExec(m, "esc")

	m = pressExec(m, "X")
	if m.os.plan == nil || m.os.plan.Confirm != secret {
		t.Fatalf("revoke:\n%s", screen(m))
	}
	m = typeText(m, secret)
	m = pressExec(m, "enter")
	var s corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: sel.Namespace, Name: secret}, &s); !apierrors.IsNotFound(err) {
		t.Fatalf("Secret still there: %v\n%s", err, screen(m))
	}
	var cl cnpgv1.Cluster
	_ = c.Get(ctx, types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name}, &cl)
	if len(cl.Spec.PostgresConfiguration.PgHBA) != 0 {
		t.Fatalf("pg_hba = %v", cl.Spec.PostgresConfiguration.PgHBA)
	}
}
