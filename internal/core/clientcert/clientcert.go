// Package clientcert manages the TLS client certificates people and
// applications use to log in to a CloudNativePG cluster without a password.
//
// There are two ways to get one, and both are covered:
//
//   - The operator issues and renews it, when a DatabaseRole has
//     spec.clientCertificate (CNPG 1.31+). The Secret is
//     <databaserole>-client-cert. EnableAuto turns that on.
//   - cnpg-admin signs one with the cluster's client CA, as
//     "kubectl cnpg certificate" does, and stores it in a kubernetes.io/tls
//     Secret. Nothing renews it; Renew signs a new one in its place.
//
// List finds every client certificate of a cluster, whoever made it, by
// checking which kubernetes.io/tls Secrets in the namespace hold a
// certificate signed by the cluster's client CA. A certificate is only half
// of logging in: PostgreSQL also needs a pg_hba rule with the cert method
// for the user, which CNPG does not add, so each certificate carries that
// check too.
//
// PostgreSQL in CNPG does not check revocation lists, so revoking deletes
// the Secret and can remove the user's cert rule; a copy of the certificate
// made earlier still works until it expires unless the rule goes.
package clientcert

import (
	"context"
	"crypto/x509"
	"fmt"
	"sort"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/support"
)

// Source says who made a certificate, and so who renews it.
type Source string

const (
	// Operator: a DatabaseRole's spec.clientCertificate; the operator renews it.
	Operator Source = "operator"
	// CNPGAdmin: signed by cnpg-admin; renew it with Renew.
	CNPGAdmin Source = "cnpg-admin"
	// Plugin: made by kubectl cnpg certificate; renew it with Renew.
	Plugin Source = "kubectl-cnpg"
	// CertManager: a cert-manager Certificate; cert-manager renews it.
	CertManager Source = "cert-manager"
	// Other: some other tool signed it with the client CA.
	Other Source = "other"
)

// Labels and annotations on the Secrets cnpg-admin writes.
const (
	LabelManagedBy  = "app.kubernetes.io/managed-by"
	ManagedBy       = "cnpg-admin"
	LabelCluster    = "cnpg-admin.io/client-cert-cluster"
	AnnotationUser  = "cnpg-admin.io/client-cert-user"
	operatorManager = "cloudnative-pg"
	certManagerName = "cert-manager.io/certificate-name"
)

// DefaultLifetime is how long a certificate cnpg-admin signs is valid,
// the same as the operator's default CERTIFICATE_DURATION.
const DefaultLifetime = 90 * 24 * time.Hour

// Warn and critical thresholds for certificates nothing renews.
const (
	WarnBefore     = 30 * 24 * time.Hour
	CriticalBefore = 7 * 24 * time.Hour
)

// Cert is one client certificate of a cluster.
type Cert struct {
	// Secret holds it. For an operator certificate not issued yet, Secret is
	// the name it will have and Pending is true.
	Secret  string `json:"secret"`
	Pending bool   `json:"pending,omitempty"`
	// User is the PostgreSQL role it logs in as: the certificate's common name.
	User   string `json:"user"`
	Source Source `json:"source"`
	// DatabaseRole is the resource whose spec.clientCertificate makes it,
	// for Source operator.
	DatabaseRole string     `json:"databaseRole,omitempty"`
	Serial       string     `json:"serial,omitempty"`
	NotBefore    *time.Time `json:"notBefore,omitempty"`
	Expires      *time.Time `json:"expires,omitempty"`
	// AutoRenew is true when the operator or cert-manager renews it.
	AutoRenew bool `json:"autoRenew"`
	// RenewBefore is how long before expiry it is renewed, when known.
	RenewBefore string `json:"renewBefore,omitempty"`
	// Renewable is true when cnpg-admin can sign a new one in its place.
	Renewable bool `json:"renewable"`
	// Message is the operator's status message for an operator certificate.
	Message string        `json:"message,omitempty"`
	HBA     HBA           `json:"hba"`
	Level   support.Level `json:"level"`
	Text    string        `json:"text"`
}

// Inventory is a cluster's client CA and the certificates it signed.
type Inventory struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	// ClientCA is the Secret of the CA that signs client certificates.
	ClientCA        string     `json:"clientCA"`
	ClientCAExpires *time.Time `json:"clientCAExpires,omitempty"`
	// CanSign is true when the client CA Secret has its private key, so
	// cnpg-admin can issue certificates. It is false when you provide the
	// client CA without its key.
	CanSign bool `json:"canSign"`
	// CannotSign says why CanSign is false.
	CannotSign string `json:"cannotSign,omitempty"`
	Certs      []Cert `json:"certs"`
}

// ClientCASecret is the Secret of a cluster's client CA: the one the
// status reports, else the spec's, else CNPG's default CLUSTER-ca.
func ClientCASecret(cl *cnpgv1.Cluster) string {
	if s := cl.Status.Certificates.ClientCASecret; s != "" {
		return s
	}
	if cl.Spec.Certificates != nil && cl.Spec.Certificates.ClientCASecret != "" {
		return cl.Spec.Certificates.ClientCASecret
	}
	return cl.Name + "-ca"
}

// ServerCASecret is the Secret of the CA that signed the server
// certificate, which clients use to check the server (sslrootcert).
func ServerCASecret(cl *cnpgv1.Cluster) string {
	if s := cl.Status.Certificates.ServerCASecret; s != "" {
		return s
	}
	if cl.Spec.Certificates != nil && cl.Spec.Certificates.ServerCASecret != "" {
		return cl.Spec.Certificates.ServerCASecret
	}
	return cl.Name + "-ca"
}

// operatorSecret is the Secret the operator writes a DatabaseRole's
// certificate to.
func operatorSecret(d *cnpgv1.DatabaseRole) string { return d.Name + "-client-cert" }

func autoEnabled(d *cnpgv1.DatabaseRole) bool {
	cc := d.Spec.ClientCertificate
	return cc != nil && (cc.Enabled == nil || *cc.Enabled)
}

// hbaFor checks the cluster's pg_hba rules for user.
func hbaFor(cl *cnpgv1.Cluster, user string) HBA {
	pg := cl.Spec.PostgresConfiguration
	return CheckHBA(pg.PgHBA, user, pg.LDAP != nil)
}

func getCluster(ctx context.Context, c client.Reader, ns, name string) (*cnpgv1.Cluster, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &cl); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("cluster %s/%s not found", ns, name)
		}
		return nil, fmt.Errorf("reading cluster %s/%s: %w", ns, name, err)
	}
	return &cl, nil
}

// readCA reads the cluster's client CA Secret.
func readCA(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) (*corev1.Secret, *x509.Certificate, error) {
	name := ClientCASecret(cl)
	var s corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: cl.Namespace, Name: name}, &s); err != nil {
		return nil, nil, fmt.Errorf("reading the client CA Secret %s/%s: %w", cl.Namespace, name, err)
	}
	ca, err := firstCert(s.Data[keyCACert])
	if err != nil {
		return &s, nil, fmt.Errorf("the client CA Secret %s has no readable %s: %w", name, keyCACert, err)
	}
	return &s, ca, nil
}

// databaseRoles lists the cluster's DatabaseRoles; none when the CRD is
// not installed (CNPG before 1.30).
func databaseRoles(ctx context.Context, c client.Reader, ns, cluster string) ([]cnpgv1.DatabaseRole, error) {
	var l cnpgv1.DatabaseRoleList
	if err := c.List(ctx, &l, client.InNamespace(ns)); err != nil {
		if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("listing DatabaseRole resources: %w", err)
	}
	var out []cnpgv1.DatabaseRole
	for _, d := range l.Items {
		if d.Spec.ClusterRef.Name == cluster {
			out = append(out, d)
		}
	}
	return out, nil
}

// List returns a cluster's client certificates, soonest expiry first. It
// needs list on Secrets in the namespace: it reads every kubernetes.io/tls
// Secret to find the ones the client CA signed. Private keys are never
// returned.
func List(ctx context.Context, c client.Reader, ns, cluster string, now time.Time) (*Inventory, error) {
	cl, err := getCluster(ctx, c, ns, cluster)
	if err != nil {
		return nil, err
	}
	caSecret, ca, err := readCA(ctx, c, cl)
	if err != nil {
		return nil, err
	}
	inv := &Inventory{Namespace: ns, Cluster: cluster, ClientCA: caSecret.Name, Certs: []Cert{}}
	t := ca.NotAfter
	inv.ClientCAExpires = &t
	if _, err := parseAuthority(caSecret.Data[keyCACert], caSecret.Data[keyCAKey]); err != nil {
		inv.CannotSign = cannotSign(caSecret, err)
	} else {
		inv.CanSign = true
	}

	drs, err := databaseRoles(ctx, c, ns, cluster)
	if err != nil {
		return nil, err
	}
	byName := map[string]*cnpgv1.DatabaseRole{}
	for i := range drs {
		byName[drs[i].Name] = &drs[i]
	}

	var secrets corev1.SecretList
	if err := c.List(ctx, &secrets, client.InNamespace(ns)); err != nil {
		return nil, fmt.Errorf("listing Secrets in %s (to find client certificates): %w", ns, err)
	}
	seen := map[string]bool{}
	for i := range secrets.Items {
		s := &secrets.Items[i]
		if s.Type != corev1.SecretTypeTLS || s.Name == cl.Status.Certificates.ReplicationTLSSecret {
			continue
		}
		cert, err := firstCert(s.Data[keyTLSCert])
		if err != nil || !signedBy(cert, ca) {
			continue
		}
		seen[s.Name] = true
		inv.Certs = append(inv.Certs, describe(cl, s, cert, byName, inv.CanSign, now))
	}
	for i := range drs {
		d := &drs[i]
		if !autoEnabled(d) || seen[operatorSecret(d)] {
			continue
		}
		cc := Cert{
			Secret: operatorSecret(d), Pending: true, User: d.Spec.Name, Source: Operator,
			DatabaseRole: d.Name, AutoRenew: true, HBA: hbaFor(cl, d.Spec.Name), Level: support.Unknown,
		}
		if st := d.Status.ClientCertificate; st != nil {
			cc.Message = st.Message
		}
		cc.Text = fmt.Sprintf("the operator has not issued %s's certificate yet", cc.User)
		if cc.Message != "" {
			cc.Text += ": " + cc.Message
		}
		inv.Certs = append(inv.Certs, cc)
	}
	sort.SliceStable(inv.Certs, func(i, j int) bool {
		a, b := inv.Certs[i].Expires, inv.Certs[j].Expires
		switch {
		case a == nil && b == nil:
			return inv.Certs[i].Secret < inv.Certs[j].Secret
		case a == nil:
			return false
		case b == nil:
			return true
		}
		return a.Before(*b)
	})
	return inv, nil
}

func cannotSign(s *corev1.Secret, err error) string {
	if len(s.Data[keyCAKey]) == 0 {
		return fmt.Sprintf("the client CA Secret %s has no %s (you provide this CA), so cnpg-admin cannot sign certificates; sign them with your own CA or cert-manager", s.Name, keyCAKey)
	}
	return fmt.Sprintf("cnpg-admin cannot sign with the client CA in Secret %s: %v", s.Name, err)
}

// describe builds the Cert for one Secret.
func describe(cl *cnpgv1.Cluster, s *corev1.Secret, cert *x509.Certificate, roles map[string]*cnpgv1.DatabaseRole, canSign bool, now time.Time) Cert {
	nb, na := cert.NotBefore, cert.NotAfter
	cc := Cert{
		Secret: s.Name, User: cert.Subject.CommonName, Serial: serialHex(cert.SerialNumber),
		NotBefore: &nb, Expires: &na, Source: Other,
	}
	for _, o := range s.OwnerReferences {
		if o.Kind == "DatabaseRole" {
			cc.Source, cc.DatabaseRole = Operator, o.Name
		}
	}
	switch {
	case cc.Source == Operator:
	case s.Annotations[certManagerName] != "":
		cc.Source = CertManager
	case s.Labels[LabelManagedBy] == ManagedBy:
		cc.Source = CNPGAdmin
	case s.Labels[LabelManagedBy] == operatorManager:
		cc.Source = Plugin
	}
	switch cc.Source {
	case Operator:
		if d := roles[cc.DatabaseRole]; d != nil {
			cc.AutoRenew = autoEnabled(d)
			if st := d.Status.ClientCertificate; st != nil {
				cc.Message = st.Message
			}
			cc.RenewBefore = "7 days (operator default)"
			if spec := d.Spec.ClientCertificate; spec != nil && spec.RenewBefore != nil {
				cc.RenewBefore = durWords(spec.RenewBefore.Duration, "")
			}
		}
	case CertManager:
		cc.AutoRenew = true
	default:
		cc.Renewable = canSign
	}
	cc.HBA = hbaFor(cl, cc.User)
	cc.Level, cc.Text = grade(cc, now)
	if !cc.HBA.Accepts && cc.Level != support.Critical {
		cc.Level = support.Worse(cc.Level, support.Warning)
		cc.Text += "; PostgreSQL will not take it: " + cc.HBA.Text
	}
	return cc
}

func grade(c Cert, now time.Time) (support.Level, string) {
	left := c.Expires.Sub(now)
	when := c.Expires.UTC().Format("2006-01-02")
	switch {
	case left <= 0:
		return support.Critical, fmt.Sprintf("%s's certificate expired on %s; it no longer logs in", c.User, when)
	case c.AutoRenew && left < 24*time.Hour:
		return support.Warning, fmt.Sprintf("%s's certificate expires %s and has not been renewed; check the %s", c.User, when, renewer(c.Source))
	case c.AutoRenew:
		return support.OK, fmt.Sprintf("%s's certificate expires %s and is renewed by the %s", c.User, when, renewer(c.Source))
	case left < CriticalBefore:
		return support.Critical, fmt.Sprintf("%s's certificate expires %s, in %s, and nothing renews it", c.User, when, days(left))
	case left < WarnBefore:
		return support.Warning, fmt.Sprintf("%s's certificate expires %s, in %s; renew it", c.User, when, days(left))
	}
	return support.OK, fmt.Sprintf("%s's certificate expires %s; nothing renews it", c.User, when)
}

func renewer(s Source) string {
	if s == CertManager {
		return "cert-manager"
	}
	return "operator"
}

func days(d time.Duration) string {
	n := int(d.Hours() / 24)
	switch {
	case d < 24*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours())+1)
	case n == 1:
		return "1 day"
	}
	return fmt.Sprintf("%d days", n)
}
