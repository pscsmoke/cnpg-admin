package clientcert

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/support"
)

var now = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func newClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&cnpgv1.Cluster{}, &cnpgv1.DatabaseRole{}).Build()
}

// makeCA returns a CA Secret the way CNPG writes CLUSTER-ca.
func makeCA(t *testing.T, name string) (*corev1.Secret, *authority) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name, OrganizationalUnit: []string{"pg"}},
		NotBefore: now.Add(-24 * time.Hour), NotAfter: now.Add(365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalECPrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})
	a, err := parseAuthority(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name},
		Data:       map[string][]byte{keyCACert: certPEM, keyCAKey: keyPEM},
	}, a
}

func testCluster(hba ...string) *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{
			PostgresConfiguration: cnpgv1.PostgresConfiguration{PgHBA: hba},
			Managed:               &cnpgv1.ManagedConfiguration{Roles: []cnpgv1.RoleConfiguration{{Name: "legacy", Login: true}}},
		},
		Status: cnpgv1.ClusterStatus{Certificates: cnpgv1.CertificatesStatus{
			CertificatesConfiguration: cnpgv1.CertificatesConfiguration{
				ClientCASecret: "pg-ca", ServerCASecret: "pg-ca", ReplicationTLSSecret: "pg-replication",
			},
		}},
	}
}

func tlsSecret(t *testing.T, name, user string, a *authority, labels map[string]string, lifetime time.Duration) *corev1.Secret {
	t.Helper()
	is, err := a.sign(user, now, lifetime)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, Labels: labels},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{keyTLSCert: is.certPEM, keyTLSKey: is.keyPEM},
	}
}

func dbRole(name, pg string, auto bool) *cnpgv1.DatabaseRole {
	d := &cnpgv1.DatabaseRole{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name},
		Spec: cnpgv1.DatabaseRoleSpec{
			RoleConfiguration: cnpgv1.RoleConfiguration{Name: pg, Login: true},
			ClusterRef:        corev1.LocalObjectReference{Name: "pg"},
		},
	}
	if auto {
		d.Spec.ClientCertificate = &cnpgv1.ClientCertificateConfiguration{}
	}
	return d
}

func TestCheckHBA(t *testing.T) {
	cases := []struct {
		name    string
		rules   []string
		user    string
		accepts bool
		cond    bool
		pwToo   bool
	}{
		{"none", nil, "alice", false, false, false},
		{"own rule", []string{Rule("alice")}, "alice", true, false, false},
		{"all users", []string{"hostssl all all all cert"}, "alice", true, false, false},
		{"password first", []string{"host all all 10.0.0.0/8 scram-sha-256", "hostssl all alice all cert"}, "alice", true, false, false},
		{"password for all first", []string{"host all all all md5", "hostssl all alice all cert"}, "alice", false, false, false},
		{"other user", []string{"hostssl all bob all cert"}, "alice", false, false, false},
		{"one db", []string{"hostssl app alice all cert"}, "alice", true, true, false},
		{"verify-full", []string{"hostssl all alice all scram-sha-256 clientcert=verify-full"}, "alice", true, false, true},
		{"netmask", []string{"hostssl all alice 10.0.0.0 255.0.0.0 cert"}, "alice", true, true, false},
		{"quoted", []string{`hostssl all "Odd User" all cert`}, "Odd User", true, false, false},
		{"local ignored", []string{"local all alice peer"}, "alice", false, false, false},
		{"regex", []string{`hostssl all /^etl_ all cert`}, "etl_nightly", true, false, false},
		{"comment", []string{"hostssl all alice all cert # mTLS"}, "alice", true, false, false},
	}
	for _, c := range cases {
		h := CheckHBA(c.rules, c.user, false)
		if h.Accepts != c.accepts || h.Conditional != c.cond || h.PasswordToo != c.pwToo {
			t.Errorf("%s: got %+v", c.name, h)
		}
	}
	if !strings.Contains(CheckHBA(nil, "a", true).Text, "LDAP") {
		t.Error("LDAP not mentioned")
	}
}

func TestRuleQuoting(t *testing.T) {
	for user, want := range map[string]string{
		"alice": "hostssl all alice all cert", "all": `hostssl all "all" all cert`,
		"Odd User": `hostssl all "Odd User" all cert`,
	} {
		if got := Rule(user); got != want {
			t.Errorf("Rule(%q) = %q, want %q", user, got, want)
		}
		if !ownRule(Rule(user), user) {
			t.Errorf("ownRule(Rule(%q)) = false", user)
		}
	}
	if ownRule("hostssl all all all cert", "alice") || ownRule("hostssl all alice,bob all cert", "alice") {
		t.Error("ownRule matched a rule for others")
	}
}

func TestIssueListRenewRevoke(t *testing.T) {
	ctx := context.Background()
	ca, auth := makeCA(t, "pg-ca")
	otherCA, otherAuth := makeCA(t, "other-ca")
	plugin := tlsSecret(t, "bob-cert", "bob", auth, map[string]string{LabelManagedBy: "cloudnative-pg"}, 10*24*time.Hour)
	foreign := tlsSecret(t, "foreign", "eve", otherAuth, nil, DefaultLifetime)
	repl := tlsSecret(t, "pg-replication", "streaming_replica", auth, nil, DefaultLifetime)
	c := newClient(t, testCluster(), ca, otherCA, plugin, foreign, repl, dbRole("pg-alice", "alice", false))

	p, err := PlanIssue(ctx, c, IssueRequest{Namespace: "db", Cluster: "pg", User: "alice", AddHBA: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 2 || p.Steps[1].Kind != "Cluster" {
		t.Fatalf("want Secret create and Cluster patch, got %+v", p.Steps)
	}
	b, _ := json.Marshal(p)
	if strings.Contains(string(b), "PRIVATE KEY") {
		t.Fatal("plan JSON carries the private key")
	}
	if err := p.Apply(ctx, c, true); err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}

	inv, err := List(ctx, c, "db", "pg", now)
	if err != nil {
		t.Fatal(err)
	}
	if !inv.CanSign || len(inv.Certs) != 2 {
		t.Fatalf("want 2 certs (alice, bob), got %+v", inv.Certs)
	}
	got := map[string]Cert{}
	for _, cc := range inv.Certs {
		got[cc.User] = cc
	}
	a, bob := got["alice"], got["bob"]
	if a.Source != CNPGAdmin || a.Secret != "pg-alice-client-tls" || !a.HBA.Accepts || a.Level != support.OK || !a.Renewable {
		t.Errorf("alice: %+v", a)
	}
	if bob.Source != Plugin || bob.HBA.Accepts || bob.Level != support.Warning {
		t.Errorf("bob: %+v", bob)
	}
	if inv.Certs[0].User != "bob" {
		t.Error("not sorted by expiry")
	}

	// Issuing again into the same Secret is refused.
	if _, err := PlanIssue(ctx, c, IssueRequest{Namespace: "db", Cluster: "pg", User: "alice"}, now); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("second issue: %v", err)
	}

	// Renew bob's plugin certificate.
	rp, err := PlanRenew(ctx, c, RenewRequest{Namespace: "db", Cluster: "pg", Secret: "bob-cert", Days: 30}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := rp.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var s corev1.Secret
	_ = c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "bob-cert"}, &s)
	cert, _ := firstCert(s.Data[keyTLSCert])
	if cert.Subject.CommonName != "bob" || cert.NotAfter.Sub(now) < 29*24*time.Hour || len(s.Data[keyCACert]) == 0 {
		t.Errorf("renewed cert: CN %s, expires %s", cert.Subject.CommonName, cert.NotAfter)
	}

	// The foreign Secret is not one of the cluster's.
	if _, err := GetBundle(ctx, c, "db", "pg", "foreign", now); err == nil {
		t.Error("bundle of a foreign Secret was returned")
	}
	if _, err := GetBundle(ctx, c, "db", "pg", "pg-ca", now); err == nil {
		t.Error("bundle of the CA Secret was returned")
	}
	bun, err := GetBundle(ctx, c, "db", "pg", "pg-alice-client-tls", now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bun.TLSKey, "PRIVATE KEY") || !strings.Contains(bun.Conninfo, "user=alice") || !strings.Contains(bun.Conninfo, "host=pg-rw.db.svc") {
		t.Errorf("bundle: %+v", bun.Conninfo)
	}

	// Revoke alice and her rule.
	vp, err := PlanRevoke(ctx, c, RevokeRequest{Namespace: "db", Cluster: "pg", Secret: "pg-alice-client-tls", RemoveHBA: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !vp.Destructive || vp.Confirm != "pg-alice-client-tls" {
		t.Errorf("revoke not destructive: %+v", vp)
	}
	if err := vp.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var cl cnpgv1.Cluster
	_ = c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &cl)
	if len(cl.Spec.PostgresConfiguration.PgHBA) != 0 {
		t.Errorf("pg_hba after revoke: %v", cl.Spec.PostgresConfiguration.PgHBA)
	}
	inv, _ = List(ctx, c, "db", "pg", now)
	if len(inv.Certs) != 1 {
		t.Errorf("after revoke: %+v", inv.Certs)
	}
}

func TestIssueWarnings(t *testing.T) {
	ctx := context.Background()
	ca, _ := makeCA(t, "pg-ca")
	d := dbRole("pg-op", "op", true)
	c := newClient(t, testCluster(), ca, d)
	p, err := PlanIssue(ctx, c, IssueRequest{Namespace: "db", Cluster: "pg", User: "op", Days: 1000}, now)
	if err != nil {
		t.Fatal(err)
	}
	w := strings.Join(p.Warnings, "\n")
	for _, want := range []string{"already issues", "--add-hba", "CA expires"} {
		if !strings.Contains(w, want) {
			t.Errorf("no warning %q in %s", want, w)
		}
	}
	if len(p.Steps) != 1 {
		t.Errorf("without AddHBA want 1 step, got %d", len(p.Steps))
	}
	p, _ = PlanIssue(ctx, c, IssueRequest{Namespace: "db", Cluster: "pg", User: "ghost"}, now)
	if !strings.Contains(strings.Join(p.Warnings, "\n"), "not declared") {
		t.Error("no warning for an undeclared role")
	}
}

func TestCannotSignWithoutKey(t *testing.T) {
	ctx := context.Background()
	ca, _ := makeCA(t, "pg-ca")
	delete(ca.Data, keyCAKey)
	c := newClient(t, testCluster(), ca)
	inv, err := List(ctx, c, "db", "pg", now)
	if err != nil {
		t.Fatal(err)
	}
	if inv.CanSign || !strings.Contains(inv.CannotSign, "ca.key") {
		t.Errorf("inventory: %+v", inv)
	}
	if _, err := PlanIssue(ctx, c, IssueRequest{Namespace: "db", Cluster: "pg", User: "alice"}, now); err == nil {
		t.Error("issue without the CA key")
	}
}

func TestOperatorCertificates(t *testing.T) {
	ctx := context.Background()
	ca, auth := makeCA(t, "pg-ca")
	issuedRole := dbRole("pg-app", "app", true)
	pendingRole := dbRole("pg-new", "new", true)
	pendingRole.Status.ClientCertificate = &cnpgv1.ClientCertificateState{Message: "waiting for the cluster"}
	sec := tlsSecret(t, "pg-app-client-cert", "app", auth, nil, DefaultLifetime)
	sec.OwnerReferences = []metav1.OwnerReference{{APIVersion: "postgresql.cnpg.io/v1", Kind: "DatabaseRole", Name: "pg-app", UID: "u1"}}
	c := newClient(t, testCluster("hostssl all all all cert"), ca, issuedRole, pendingRole, sec)
	inv, err := List(ctx, c, "db", "pg", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Certs) != 2 {
		t.Fatalf("got %+v", inv.Certs)
	}
	app, pend := inv.Certs[0], inv.Certs[1]
	if app.Source != Operator || !app.AutoRenew || app.Renewable || app.Level != support.OK {
		t.Errorf("app: %+v", app)
	}
	if !pend.Pending || !strings.Contains(pend.Text, "waiting for the cluster") {
		t.Errorf("pending: %+v", pend)
	}
	if _, err := PlanRenew(ctx, c, RenewRequest{Namespace: "db", Cluster: "pg", Secret: "pg-app-client-cert"}, now); err == nil {
		t.Error("renewed an operator certificate")
	}
	vp, err := PlanRevoke(ctx, c, RevokeRequest{Namespace: "db", Cluster: "pg", Secret: "pg-app-client-cert"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(vp.Steps) != 2 || vp.Steps[0].Kind != "DatabaseRole" || vp.Steps[1].Verb != change.Delete {
		t.Fatalf("revoke steps: %+v", vp.Steps)
	}
	if err := vp.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var d cnpgv1.DatabaseRole
	_ = c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-app"}, &d)
	if d.Spec.ClientCertificate.Enabled == nil || *d.Spec.ClientCertificate.Enabled {
		t.Error("clientCertificate still enabled")
	}
}

func TestPlanAuto(t *testing.T) {
	ctx := context.Background()
	ca, _ := makeCA(t, "pg-ca")
	nologin := dbRole("pg-grp", "grp", false)
	nologin.Spec.Login = false
	c := newClient(t, testCluster(), ca, dbRole("pg-alice", "alice", false), nologin)
	p, err := PlanAuto(ctx, c, AutoRequest{Namespace: "db", Cluster: "pg", Role: "alice", Days: 30, RenewDays: 7, AddHBA: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var d cnpgv1.DatabaseRole
	_ = c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-alice"}, &d)
	cc := d.Spec.ClientCertificate
	if cc == nil || !*cc.Enabled || cc.Duration.Duration != 30*24*time.Hour || cc.RenewBefore.Duration != 7*24*time.Hour {
		t.Errorf("clientCertificate: %+v", cc)
	}
	for _, bad := range []AutoRequest{
		{Role: "legacy"}, {Role: "nobody"}, {Role: "grp"},
		{Role: "alice", RenewDays: 7}, {Role: "alice", Days: 10, RenewDays: 6},
	} {
		bad.Namespace, bad.Cluster = "db", "pg"
		if _, err := PlanAuto(ctx, c, bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

func TestExpiryGrades(t *testing.T) {
	for _, c := range []struct {
		left time.Duration
		auto bool
		want support.Level
	}{
		{-time.Hour, true, support.Critical},
		{3 * 24 * time.Hour, false, support.Critical},
		{20 * 24 * time.Hour, false, support.Warning},
		{60 * 24 * time.Hour, false, support.OK},
		{3 * 24 * time.Hour, true, support.OK},
		{time.Hour, true, support.Warning},
	} {
		exp := now.Add(c.left)
		if got, _ := grade(Cert{User: "u", Expires: &exp, AutoRenew: c.auto}, now); got != c.want {
			t.Errorf("%s auto=%v: %s, want %s", c.left, c.auto, got, c.want)
		}
	}
}
