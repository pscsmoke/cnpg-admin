package clientcert

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

// IssueRequest asks cnpg-admin to sign a client certificate.
type IssueRequest struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	// User is the PostgreSQL role the certificate logs in as.
	User string `json:"user"`
	// Secret names the kubernetes.io/tls Secret to write; default
	// CLUSTER-USER-client-tls.
	Secret string `json:"secret,omitempty"`
	// Lifetime defaults to DefaultLifetime; it is capped at the CA's expiry.
	Lifetime time.Duration `json:"-"`
	// Days sets Lifetime in whole days, for the web API.
	Days int `json:"days,omitempty"`
	// AddHBA adds a pg_hba cert rule for the user when none takes the
	// certificate.
	AddHBA bool `json:"addHBA,omitempty"`
}

// DefaultSecret is the Secret name Issue uses when none is given.
func DefaultSecret(cluster, user string) (string, error) {
	base, err := pgname.ResourceName(cluster, user)
	if err != nil {
		return "", fmt.Errorf("cannot make a Secret name from user %q; pass one", user)
	}
	return base + "-client-tls", nil
}

func lifetime(d time.Duration, days int) (time.Duration, error) {
	if days != 0 {
		if d != 0 {
			return 0, errors.New("give the lifetime once")
		}
		d = time.Duration(days) * 24 * time.Hour
	}
	switch {
	case d == 0:
		return DefaultLifetime, nil
	case d < time.Hour:
		return 0, fmt.Errorf("lifetime %s is too short; give at least 1h", d)
	}
	return d, nil
}

// PlanIssue returns the change that signs a new client certificate for a
// user with the cluster's client CA and stores it, with the server CA so
// clients can check the server, in a new kubernetes.io/tls Secret. The key
// is made now and kept only in the plan until it is applied.
func PlanIssue(ctx context.Context, c client.Reader, req IssueRequest, now time.Time) (*change.Plan, error) {
	if req.Namespace == "" || req.Cluster == "" {
		return nil, errors.New("namespace and cluster are required")
	}
	if err := pgname.Check("user", req.User); err != nil {
		return nil, err
	}
	life, err := lifetime(req.Lifetime, req.Days)
	if err != nil {
		return nil, err
	}
	name := req.Secret
	if name == "" {
		if name, err = DefaultSecret(req.Cluster, req.User); err != nil {
			return nil, err
		}
	} else if err := pgname.CheckResourceName(name); err != nil {
		return nil, err
	}
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	caSecret, _, err := readCA(ctx, c, cl)
	if err != nil {
		return nil, err
	}
	auth, err := parseAuthority(caSecret.Data[keyCACert], caSecret.Data[keyCAKey])
	if err != nil {
		return nil, errors.New(cannotSign(caSecret, err))
	}
	if !auth.cert.NotAfter.After(now) {
		return nil, fmt.Errorf("the client CA in Secret %s expired on %s; the operator renews its own CA, so check the operator", caSecret.Name, auth.cert.NotAfter.UTC().Format(time.RFC3339))
	}
	var existing corev1.Secret
	switch err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: name}, &existing); {
	case err == nil:
		return nil, fmt.Errorf("Secret %s already exists; renew the certificate in it with client-cert renew, or pass another Secret name", name)
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("checking for Secret %s: %w", name, err)
	}
	serverCA, err := readServerCA(ctx, c, cl)
	if err != nil {
		return nil, err
	}
	is, err := auth.sign(req.User, now, life)
	if err != nil {
		return nil, err
	}

	s := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: req.Namespace, Name: name,
			Labels:      map[string]string{LabelManagedBy: ManagedBy, LabelCluster: req.Cluster},
			Annotations: map[string]string{AnnotationUser: req.User},
		},
		Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{keyTLSCert: is.certPEM, keyTLSKey: is.keyPEM, keyCACert: serverCA},
	}
	p := &change.Plan{
		Action: "clientcert.issue", Target: change.Target{Namespace: req.Namespace, Cluster: req.Cluster},
		Title: fmt.Sprintf("Issue a client certificate for %s on cluster %s/%s", req.User, req.Namespace, req.Cluster),
	}
	p.Add("User", req.User+" (certificate common name)")
	p.Add("Secret", name+" (kubernetes.io/tls: tls.crt, tls.key, ca.crt)")
	p.Add("Signed by", "client CA in Secret "+caSecret.Name)
	p.Add("Valid", validity(is))
	p.Add("Serial", serialHex(is.cert.SerialNumber))
	p.Add("Renewal", "none; renew it with client-cert renew before it expires")
	if is.cert.NotAfter.Before(now.Add(-backdate).Add(life)) {
		p.Warnings = append(p.Warnings, fmt.Sprintf("the client CA expires on %s, so the certificate cannot be valid for longer", auth.cert.NotAfter.UTC().Format("2006-01-02")))
	}
	if err := roleWarnings(ctx, c, cl, req.User, p); err != nil {
		return nil, err
	}
	p.Steps = []change.Step{{Verb: change.Create, Kind: "Secret", Object: s, Why: "store the new key and certificate"}}
	p.Manifests = []any{redacted(s)}
	addHBA(cl, req.User, req.AddHBA, p)
	return p, nil
}

// readServerCA reads the CA certificate clients check the server with.
func readServerCA(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) ([]byte, error) {
	name := ServerCASecret(cl)
	var s corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: cl.Namespace, Name: name}, &s); err != nil {
		return nil, fmt.Errorf("reading the server CA Secret %s/%s: %w", cl.Namespace, name, err)
	}
	if len(s.Data[keyCACert]) == 0 {
		return nil, fmt.Errorf("the server CA Secret %s has no %s", name, keyCACert)
	}
	return s.Data[keyCACert], nil
}

func validity(is *issued) string {
	f := "2006-01-02 15:04 UTC"
	return fmt.Sprintf("%s to %s (%s)", is.cert.NotBefore.UTC().Format(f), is.cert.NotAfter.UTC().Format(f), days(is.cert.NotAfter.Sub(is.cert.NotBefore)))
}

// roleWarnings warns about issuing for a role that will not log in with it,
// or that the operator already issues a certificate for.
func roleWarnings(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster, user string, p *change.Plan) error {
	switch user {
	case "postgres":
		p.Warnings = append(p.Warnings, "postgres is the superuser; a certificate for it is as powerful as the superuser password")
	case "streaming_replica", "cnpg_pooler_pgbouncer":
		p.Warnings = append(p.Warnings, user+" is used by the operator, which has its own certificate for it")
	}
	drs, err := databaseRoles(ctx, c, cl.Namespace, cl.Name)
	if err != nil {
		return err
	}
	for i := range drs {
		d := &drs[i]
		if d.Spec.Name != user {
			continue
		}
		if !d.Spec.Login {
			p.Warnings = append(p.Warnings, fmt.Sprintf("role %s cannot log in (DatabaseRole %s has login off), so the certificate will not work until it can", user, d.Name))
		}
		if autoEnabled(d) {
			p.Warnings = append(p.Warnings, fmt.Sprintf("the operator already issues and renews a certificate for %s in Secret %s; this one would be a second, renewed by nobody", user, operatorSecret(d)))
		}
		return nil
	}
	if cl.Spec.Managed != nil {
		for _, r := range cl.Spec.Managed.Roles {
			if r.Name == user {
				if !r.Login {
					p.Warnings = append(p.Warnings, fmt.Sprintf("role %s cannot log in (login is off in spec.managed.roles), so the certificate will not work until it can", user))
				}
				return nil
			}
		}
	}
	p.Warnings = append(p.Warnings, fmt.Sprintf("role %s is not declared on cluster %s (no DatabaseRole or spec.managed.roles entry); make sure it exists in PostgreSQL and can log in", user, cl.Name))
	return nil
}

// addHBA puts the pg_hba check in the plan and, when asked and needed, a
// step that adds the user's cert rule at the top of spec.postgresql.pg_hba,
// so it comes before any password rule that would match the user.
func addHBA(cl *cnpgv1.Cluster, user string, add bool, p *change.Plan) {
	h := hbaFor(cl, user)
	if h.Accepts && !h.Conditional {
		p.Add("Login", h.Text)
		return
	}
	rule := Rule(user)
	if !add {
		p.Add("Login", "not yet: "+h.Text)
		p.Warnings = append(p.Warnings, fmt.Sprintf("PostgreSQL will not accept the certificate until pg_hba has a cert rule for %s; add it with --add-hba (the web form has a box for it): %s", user, rule))
		return
	}
	patched := cl.DeepCopy()
	patched.Spec.PostgresConfiguration.PgHBA = append([]string{rule}, cl.Spec.PostgresConfiguration.PgHBA...)
	p.Add("Login", "adds pg_hba rule "+rule+" (a reload, no restart)")
	fc := change.FieldChange{Field: "postgresql.pg_hba[0]", To: rule, Effect: change.Reload}
	if n := len(cl.Spec.PostgresConfiguration.PgHBA); n > 0 {
		fc.Note = fmt.Sprintf("added first, so it comes before the %d rule(s) already there", n)
	}
	p.Diff = append(p.Diff, fc)
	p.Steps = append(p.Steps, change.Step{
		Verb: change.Patch, Kind: "Cluster", Object: patched,
		Patch: client.MergeFromWithOptions(cl, client.MergeFromWithOptimisticLock{}),
		Why:   "let " + user + " log in with a certificate (pg_hba cert rule)",
	})
}

// redacted is a Secret as -o yaml and the web show it: the private key is
// left out, so it is only ever written to the API server.
func redacted(s *corev1.Secret) map[string]any {
	data := map[string]string{}
	for k, v := range s.Data {
		if k == keyTLSKey {
			data[k] = "(private key, left out; it is written only to the Secret)"
			continue
		}
		data[k] = string(v)
	}
	return map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": string(s.Type),
		"metadata":   map[string]any{"name": s.Name, "namespace": s.Namespace, "labels": s.Labels, "annotations": s.Annotations},
		"stringData": data,
	}
}

// find returns the client certificate in a Secret, refusing a Secret that
// is not one of the cluster's.
func find(ctx context.Context, c client.Reader, ns, cluster, secret string, now time.Time) (*Inventory, *Cert, error) {
	inv, err := List(ctx, c, ns, cluster, now)
	if err != nil {
		return nil, nil, err
	}
	for i := range inv.Certs {
		if inv.Certs[i].Secret == secret && !inv.Certs[i].Pending {
			return inv, &inv.Certs[i], nil
		}
	}
	return nil, nil, fmt.Errorf("Secret %s/%s does not hold a client certificate signed by cluster %s's client CA", ns, secret, cluster)
}

// RenewRequest asks for a new key and certificate in an existing Secret.
type RenewRequest struct {
	Namespace string        `json:"namespace"`
	Cluster   string        `json:"cluster"`
	Secret    string        `json:"secret"`
	Lifetime  time.Duration `json:"-"`
	Days      int           `json:"days,omitempty"`
}

// PlanRenew returns the change that signs a new key and certificate for
// the same user and writes them over the old ones in the Secret. The update
// carries the Secret's resourceVersion, so it fails if the Secret changed
// since it was read. Certificates the operator or cert-manager renews are
// refused.
func PlanRenew(ctx context.Context, c client.Reader, req RenewRequest, now time.Time) (*change.Plan, error) {
	life, err := lifetime(req.Lifetime, req.Days)
	if err != nil {
		return nil, err
	}
	_, cert, err := find(ctx, c, req.Namespace, req.Cluster, req.Secret, now)
	if err != nil {
		return nil, err
	}
	switch cert.Source {
	case Operator:
		return nil, fmt.Errorf("the operator renews %s (DatabaseRole %s, %s before expiry); it is not renewed by hand", cert.Secret, cert.DatabaseRole, cert.RenewBefore)
	case CertManager:
		return nil, fmt.Errorf("cert-manager renews %s; to renew it now run: cmctl renew -n %s <certificate>", cert.Secret, req.Namespace)
	}
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	caSecret, _, err := readCA(ctx, c, cl)
	if err != nil {
		return nil, err
	}
	auth, err := parseAuthority(caSecret.Data[keyCACert], caSecret.Data[keyCAKey])
	if err != nil {
		return nil, errors.New(cannotSign(caSecret, err))
	}
	var s corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Secret}, &s); err != nil {
		return nil, fmt.Errorf("reading Secret %s: %w", req.Secret, err)
	}
	serverCA, err := readServerCA(ctx, c, cl)
	if err != nil {
		return nil, err
	}
	is, err := auth.sign(cert.User, now, life)
	if err != nil {
		return nil, err
	}
	upd := s.DeepCopy()
	upd.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"}
	upd.Data = map[string][]byte{}
	for k, v := range s.Data {
		upd.Data[k] = v
	}
	upd.Data[keyTLSCert], upd.Data[keyTLSKey], upd.Data[keyCACert] = is.certPEM, is.keyPEM, serverCA

	p := &change.Plan{
		Action: "clientcert.renew", Target: change.Target{Namespace: req.Namespace, Cluster: req.Cluster},
		Title: fmt.Sprintf("Renew %s's client certificate in Secret %s on cluster %s/%s", cert.User, req.Secret, req.Namespace, req.Cluster),
	}
	p.Add("User", cert.User)
	p.Add("Secret", req.Secret)
	p.Add("Old", fmt.Sprintf("serial %s, expires %s", cert.Serial, cert.Expires.UTC().Format("2006-01-02 15:04 UTC")))
	p.Add("New", fmt.Sprintf("serial %s, %s", serialHex(is.cert.SerialNumber), validity(is)))
	p.Add("Login", cert.HBA.Text)
	p.Warnings = append(p.Warnings, "the old certificate keeps working until it expires; copy the new tls.crt and tls.key to every client that uses this Secret's files (pods that mount the Secret get them automatically)")
	if !cert.HBA.Accepts {
		p.Warnings = append(p.Warnings, "PostgreSQL does not accept this user's certificate yet: "+cert.HBA.Text)
	}
	p.Steps = []change.Step{{Verb: change.Update, Kind: "Secret", Object: upd, Why: "replace the key and certificate"}}
	p.Manifests = []any{redacted(upd)}
	return p, nil
}

// RevokeRequest asks to remove a client certificate.
type RevokeRequest struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	Secret    string `json:"secret"`
	// RemoveHBA also removes pg_hba cert rules written for exactly this
	// user, which stops every certificate for the user from logging in,
	// including copies of this one.
	RemoveHBA bool `json:"removeHBA,omitempty"`
}

// PlanRevoke returns the change that deletes a client certificate's
// Secret. For an operator certificate it first turns off the
// DatabaseRole's spec.clientCertificate, so the operator does not issue a
// new one. PostgreSQL does not check revocation in CNPG, so the plan says
// what still works afterwards.
func PlanRevoke(ctx context.Context, c client.Reader, req RevokeRequest, now time.Time) (*change.Plan, error) {
	_, cert, err := find(ctx, c, req.Namespace, req.Cluster, req.Secret, now)
	if err != nil {
		return nil, err
	}
	if cert.Source == CertManager {
		return nil, fmt.Errorf("cert-manager makes %s and would make it again; delete its Certificate resource instead", cert.Secret)
	}
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	var s corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Secret}, &s); err != nil {
		return nil, fmt.Errorf("reading Secret %s: %w", req.Secret, err)
	}
	p := &change.Plan{
		Action: "clientcert.revoke", Target: change.Target{Namespace: req.Namespace, Cluster: req.Cluster},
		Title:       fmt.Sprintf("Revoke %s's client certificate in Secret %s on cluster %s/%s", cert.User, req.Secret, req.Namespace, req.Cluster),
		Destructive: true, Confirm: req.Secret,
	}
	p.Add("User", cert.User)
	p.Add("Secret", req.Secret)
	p.Add("Certificate", fmt.Sprintf("serial %s, expires %s", cert.Serial, cert.Expires.UTC().Format("2006-01-02 15:04 UTC")))
	p.Add("Made by", string(cert.Source))

	if cert.Source == Operator {
		var d cnpgv1.DatabaseRole
		if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: cert.DatabaseRole}, &d); err != nil {
			return nil, fmt.Errorf("reading DatabaseRole %s: %w", cert.DatabaseRole, err)
		}
		if autoEnabled(&d) {
			off := false
			patched := d.DeepCopy()
			patched.Spec.ClientCertificate.Enabled = &off
			p.Steps = append(p.Steps, change.Step{
				Verb: change.Patch, Kind: "DatabaseRole", Object: patched,
				Patch: client.MergeFromWithOptions(&d, client.MergeFromWithOptimisticLock{}),
				Why:   "stop the operator issuing and renewing the certificate",
			})
			p.Add("DatabaseRole", d.Name+": spec.clientCertificate.enabled set to false")
		}
	}
	del := s.DeepCopy()
	del.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"}
	p.Steps = append(p.Steps, change.Step{Verb: change.Delete, Kind: "Secret", Object: del, Why: "delete the key and certificate"})

	pg := cl.Spec.PostgresConfiguration.PgHBA
	kept := slices.DeleteFunc(slices.Clone(pg), func(l string) bool { return ownRule(l, cert.User) })
	switch {
	case req.RemoveHBA && len(kept) < len(pg):
		patched := cl.DeepCopy()
		patched.Spec.PostgresConfiguration.PgHBA = kept
		for i, l := range pg {
			if ownRule(l, cert.User) {
				p.Diff = append(p.Diff, change.FieldChange{Field: fmt.Sprintf("postgresql.pg_hba[%d]", i), From: l, Removed: true, Effect: change.Reload})
			}
		}
		p.Steps = append(p.Steps, change.Step{
			Verb: change.Patch, Kind: "Cluster", Object: patched,
			Patch: client.MergeFromWithOptions(cl, client.MergeFromWithOptimisticLock{}),
			Why:   "stop " + cert.User + " logging in with any certificate",
		})
		p.Add("Login", fmt.Sprintf("removes %s's pg_hba cert rule, so no certificate logs in as %s", cert.User, cert.User))
	case req.RemoveHBA:
		p.Warnings = append(p.Warnings, fmt.Sprintf("no pg_hba cert rule names %s alone, so none is removed; a broader rule (such as user all) may still take certificates", cert.User))
		fallthrough
	default:
		p.Warnings = append(p.Warnings, fmt.Sprintf("PostgreSQL in CNPG does not check revocation lists: a copy of this certificate made before (serial %s) still logs in as %s until %s. To cut that off now, also remove the user's pg_hba cert rule (--remove-hba) or turn off login for the role", cert.Serial, cert.User, cert.Expires.UTC().Format("2006-01-02")))
	}
	return p, nil
}

// AutoRequest turns on operator-issued certificates for a DatabaseRole.
type AutoRequest struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	// Role is the PostgreSQL role name.
	Role string `json:"role"`
	// Lifetime and RenewBefore are optional; the operator defaults are 90
	// days and 7 days.
	Lifetime    time.Duration `json:"-"`
	RenewBefore time.Duration `json:"-"`
	Days        int           `json:"days,omitempty"`
	RenewDays   int           `json:"renewDays,omitempty"`
	AddHBA      bool          `json:"addHBA,omitempty"`
}

// PlanAuto returns the change that sets a DatabaseRole's
// spec.clientCertificate, so the operator (CNPG 1.30+) issues the role a
// certificate in Secret <databaserole>-client-cert and renews it.
func PlanAuto(ctx context.Context, c client.Reader, req AutoRequest) (*change.Plan, error) {
	if req.Namespace == "" || req.Cluster == "" {
		return nil, errors.New("namespace and cluster are required")
	}
	life, renew := req.Lifetime, req.RenewBefore
	if req.Days != 0 {
		life = time.Duration(req.Days) * 24 * time.Hour
	}
	if req.RenewDays != 0 {
		renew = time.Duration(req.RenewDays) * 24 * time.Hour
	}
	switch {
	case renew != 0 && life == 0:
		return nil, errors.New("the operator takes a renew-before time only with a lifetime; give both")
	case life != 0 && life < time.Minute:
		return nil, errors.New("the lifetime must be at least 1m")
	case renew != 0 && renew < 30*time.Second:
		return nil, errors.New("renew-before must be at least 30s")
	case renew != 0 && 2*renew > life:
		return nil, fmt.Errorf("renew-before (%s) must be at most half the lifetime (%s)", renew, life)
	}
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	drs, err := databaseRoles(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	var d *cnpgv1.DatabaseRole
	for i := range drs {
		if drs[i].Spec.Name == req.Role {
			d = &drs[i]
		}
	}
	if d == nil {
		if cl.Spec.Managed != nil {
			for _, r := range cl.Spec.Managed.Roles {
				if r.Name == req.Role {
					return nil, fmt.Errorf("role %s is declared in cluster %s's spec.managed.roles; only a DatabaseRole (CNPG 1.30+) can have the operator issue its certificate. Issue one with client-cert issue instead", req.Role, req.Cluster)
				}
			}
		}
		return nil, fmt.Errorf("no DatabaseRole declares role %s on cluster %s; create it with role create --login --client-cert, or issue a certificate with client-cert issue", req.Role, req.Cluster)
	}
	if !d.Spec.Login {
		return nil, fmt.Errorf("role %s cannot log in (DatabaseRole %s has login off); the operator only issues certificates to roles that can", req.Role, d.Name)
	}
	on := true
	want := &cnpgv1.ClientCertificateConfiguration{Enabled: &on}
	if life != 0 {
		want.Duration = &metav1.Duration{Duration: life}
	}
	if renew != 0 {
		want.RenewBefore = &metav1.Duration{Duration: renew}
	}
	patched := d.DeepCopy()
	patched.Spec.ClientCertificate = want

	p := &change.Plan{
		Action: "clientcert.auto", Target: change.Target{Namespace: req.Namespace, Cluster: req.Cluster},
		Title: fmt.Sprintf("Have the operator issue and renew %s's client certificate on cluster %s/%s", req.Role, req.Namespace, req.Cluster),
	}
	p.Add("Role", req.Role)
	p.Add("DatabaseRole", d.Name)
	p.Add("Secret", operatorSecret(d)+" (written by the operator)")
	p.Add("Lifetime", durWords(life, "90 days (operator default)"))
	if renew != 0 {
		p.Add("Renewed", durWords(renew, "")+" before expiry")
	} else {
		p.Add("Renewed", "7 days before expiry (operator default)")
	}
	p.Diff = []change.FieldChange{{Field: "clientCertificate", From: autoWords(d.Spec.ClientCertificate), To: autoWords(want)}}
	if autoEnabled(d) && d.Spec.ClientCertificate.Duration == nil && want.Duration == nil && d.Spec.ClientCertificate.RenewBefore == nil {
		return nil, fmt.Errorf("the operator already issues %s's certificate (DatabaseRole %s)", req.Role, d.Name)
	}
	p.Steps = []change.Step{{
		Verb: change.Patch, Kind: "DatabaseRole", Object: patched,
		Patch: client.MergeFromWithOptions(d, client.MergeFromWithOptimisticLock{}),
		Why:   "ask the operator for a client certificate",
	}}
	p.Explain = func(err error) error {
		if strings.Contains(err.Error(), `unknown field "spec.clientCertificate.`) {
			return fmt.Errorf("this CNPG version issues role certificates but cannot set their lifetime (CNPG 1.31+ can); drop --lifetime and --renew-before to use the operator's defaults: %w", err)
		}
		if strings.Contains(err.Error(), `unknown field "spec.clientCertificate"`) {
			return fmt.Errorf("this CNPG version cannot issue role certificates (CNPG 1.30+ can); issue one with client-cert issue instead: %w", err)
		}
		return err
	}
	addHBA(cl, req.Role, req.AddHBA, p)
	return p, nil
}

func durWords(d time.Duration, def string) string {
	if d == 0 {
		return def
	}
	if d%(24*time.Hour) == 0 {
		return days(d)
	}
	return d.String()
}

func autoWords(cc *cnpgv1.ClientCertificateConfiguration) string {
	if cc == nil {
		return ""
	}
	if cc.Enabled != nil && !*cc.Enabled {
		return "enabled: false"
	}
	s := "enabled: true"
	if cc.Duration != nil {
		s += ", duration: " + cc.Duration.Duration.String()
	}
	if cc.RenewBefore != nil {
		s += ", renewBefore: " + cc.RenewBefore.Duration.String()
	}
	return s
}
