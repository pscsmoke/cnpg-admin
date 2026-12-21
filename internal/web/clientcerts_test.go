package web

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pscsmoke/cnpg-admin/internal/core/clientcert"
)

func caSecret(t *testing.T) *corev1.Secret {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "pg"},
		NotBefore: t0.Add(-time.Hour), NotAfter: t0.Add(365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalECPrivateKey(key)
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-ca"},
		Data: map[string][]byte{
			"ca.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			"ca.key": pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}),
		},
	}
}

func TestClientCerts(t *testing.T) {
	h := newHarness(t, opsCluster(), caSecret(t))
	base := "/api/clusters/prod/db/pg/client-certs"
	w := h.do("POST", base+"/plan", map[string]any{"action": "issue", "user": "orders_app", "days": 30, "addHBA": true})
	if w.Code != 200 {
		t.Fatalf("issue: %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "PRIVATE KEY") {
		t.Fatal("the plan shows the private key")
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "clientcert.issue" || len(p.Steps) != 2 {
		t.Fatalf("plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": ""}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}

	inv := decodeBody[clientcert.Inventory](t, h.do("GET", base, nil))
	if len(inv.Certs) != 1 || inv.Certs[0].User != "orders_app" || !inv.Certs[0].HBA.Accepts {
		t.Fatalf("inventory = %+v", inv)
	}
	secret := inv.Certs[0].Secret
	if strings.Contains(h.do("GET", base, nil).Body.String(), "PRIVATE KEY") {
		t.Fatal("the list shows the private key")
	}

	w = h.do("POST", base+"/"+secret+"/bundle", map[string]any{})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "PRIVATE KEY") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("bundle: %d %s", w.Code, w.Body)
	}
	log, _ := os.ReadFile(h.log)
	if !strings.Contains(string(log), "clientcert.reveal") {
		t.Errorf("reveal not in the audit log: %s", log)
	}
	if w := h.do("POST", base+"/pg-ca/bundle", map[string]any{}); w.Code == 200 {
		t.Fatal("the CA Secret was returned as a bundle")
	}

	if w := h.do("POST", base+"/"+secret+"/plan", map[string]any{"action": "renew", "days": 10}); w.Code != 200 {
		t.Fatalf("renew: %d %s", w.Code, w.Body)
	}
	p = decodeBody[planView](t, h.do("POST", base+"/"+secret+"/plan", map[string]any{"action": "revoke", "removeHBA": true}))
	if !p.Destructive || p.Confirm != secret {
		t.Fatalf("revoke = %+v", p)
	}
	if w := h.do("POST", base+"/"+secret+"/plan", map[string]any{"action": "burn"}); w.Code != http.StatusBadRequest {
		t.Fatalf("bad action: %d", w.Code)
	}
	if w := h.do("POST", base+"/plan", map[string]any{"action": "auto", "user": "orders_app", "secret": "x"}); w.Code != http.StatusBadRequest {
		t.Fatalf("auto with secret: %d", w.Code)
	}
	// orders_app is in spec.managed.roles, so the operator cannot issue it.
	if w := h.do("POST", base+"/plan", map[string]any{"action": "auto", "user": "orders_app"}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("auto for a managed role: %d %s", w.Code, w.Body)
	}
}
