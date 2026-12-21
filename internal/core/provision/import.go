package provision

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

// Import types, as CNPG names them.
const (
	ImportMicroservice = "microservice"
	ImportMonolith     = "monolith"
)

// ImportRequest bootstraps the new cluster from a PostgreSQL server outside
// it (a VM, RDS, Cloud SQL, Azure, another Kubernetes cluster) with
// pg_dump and pg_restore, through CNPG's bootstrap.initdb.import. The
// source is only read.
type ImportRequest struct {
	// Type is microservice (one database, into the new cluster's
	// application database) or monolith (several databases and roles).
	Type string `json:"type"`

	Host string `json:"host"`
	// Port defaults to 5432.
	Port int `json:"port,omitempty"`
	// User connects to the source; it needs to read everything imported
	// (a superuser for monolith role import).
	User string `json:"user"`
	// DBName is the database to connect to first; default postgres.
	DBName string `json:"dbname,omitempty"`
	// SSLMode defaults to verify-full with a CA, otherwise require.
	SSLMode string `json:"sslMode,omitempty"`

	// PasswordSecret names an existing Secret with the password under
	// PasswordKey (default password). Password, instead, creates the
	// Secret NAME-import-source; it is never shown back.
	PasswordSecret string `json:"passwordSecret,omitempty"`
	PasswordKey    string `json:"passwordKey,omitempty"`
	Password       string `json:"password,omitempty"`

	// CASecret names a Secret with the source's CA certificate under
	// CAKey (default ca.crt), for sslmode verify-ca or verify-full.
	CASecret string `json:"caSecret,omitempty"`
	CAKey    string `json:"caKey,omitempty"`

	// Databases to import: exactly one for microservice; names or "*" for
	// monolith. Roles (monolith only) default to "*".
	Databases []string `json:"databases"`
	Roles     []string `json:"roles,omitempty"`

	SchemaOnly            bool     `json:"schemaOnly,omitempty"`
	PgDumpExtraOptions    []string `json:"pgDumpExtraOptions,omitempty"`
	PgRestoreExtraOptions []string `json:"pgRestoreExtraOptions,omitempty"`

	// SourceMajor, when known, is the source's PostgreSQL major version:
	// pg_restore cannot load into an older major, so it is checked.
	SourceMajor int `json:"sourceMajor,omitempty"`
}

var sslModes = []string{"disable", "allow", "prefer", "require", "verify-ca", "verify-full"}

// importSource adds the import to the new cluster: the external cluster,
// bootstrap.initdb.import and, when a password is given, the Secret that
// holds it (a step before the Cluster).
func (b *builder) importSource(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) (*corev1.Secret, error) {
	q, p := b.req.Import, b.plan
	if cl.Spec.Bootstrap == nil {
		cl.Spec.Bootstrap = &cnpgv1.BootstrapConfiguration{}
	}
	if cl.Spec.Bootstrap.InitDB == nil {
		cl.Spec.Bootstrap.InitDB = &cnpgv1.BootstrapInitDB{}
	}
	typ := strings.ToLower(strings.TrimSpace(q.Type))
	if typ == "" {
		typ = ImportMicroservice
		if len(q.Databases) != 1 || len(q.Roles) > 0 || q.Databases[0] == "*" {
			typ = ImportMonolith
		}
	}
	if typ != ImportMicroservice && typ != ImportMonolith {
		return nil, fmt.Errorf("import type %q: use microservice or monolith", q.Type)
	}
	host := strings.TrimSpace(q.Host)
	if host == "" {
		return nil, fmt.Errorf("the source host is required")
	}
	if strings.ContainsAny(host, "/@ ") || strings.Contains(host, "://") {
		return nil, fmt.Errorf("source host %q: give a host name or IP address, not a URL", host)
	}
	port := q.Port
	if port == 0 {
		port = 5432
	}
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("source port %d is out of range", port)
	}
	user := strings.TrimSpace(q.User)
	if user == "" {
		return nil, fmt.Errorf("the source user is required")
	}
	dbname := orElse(strings.TrimSpace(q.DBName), "postgres")

	dbs := trimAll(q.Databases)
	roles := trimAll(q.Roles)
	switch typ {
	case ImportMicroservice:
		if len(dbs) != 1 || strings.Contains(dbs[0], "*") {
			return nil, fmt.Errorf("a microservice import takes exactly one database by name; use monolith for several or \"*\"")
		}
		if len(roles) > 0 {
			return nil, fmt.Errorf("a microservice import does not import roles; the database's objects are owned by %s on the new cluster. Use monolith to bring roles", cl.Spec.Bootstrap.InitDB.Owner)
		}
	case ImportMonolith:
		if len(dbs) == 0 {
			return nil, fmt.Errorf("a monolith import needs at least one database, or \"*\" for all")
		}
		if len(dbs) > 1 && slices.Contains(dbs, "*") {
			return nil, fmt.Errorf("\"*\" imports every database, so it cannot be mixed with names")
		}
		if len(roles) == 0 {
			roles = []string{"*"}
		}
		if len(roles) > 1 && slices.Contains(roles, "*") {
			return nil, fmt.Errorf("\"*\" imports every role, so it cannot be mixed with names")
		}
	}
	for _, d := range dbs {
		if d != "*" {
			if err := pgname.Check("database", d); err != nil {
				return nil, err
			}
		}
	}

	// Password: an existing Secret, or a new one from the given value.
	var secret *corev1.Secret
	pwName, pwKey := strings.TrimSpace(q.PasswordSecret), orElse(strings.TrimSpace(q.PasswordKey), "password")
	switch {
	case q.Password != "" && pwName != "":
		return nil, fmt.Errorf("give the password or the Secret that holds it, not both")
	case q.Password != "":
		pwName = b.req.Name + "-import-source"
		var cur corev1.Secret
		switch err := c.Get(ctx, types.NamespacedName{Namespace: b.req.Namespace, Name: pwName}, &cur); {
		case err == nil:
			return nil, fmt.Errorf("Secret %s/%s already exists; pass --password-secret %s to use it, or delete it first", b.req.Namespace, pwName, pwName)
		case !apierrors.IsNotFound(err):
			p.Warnings = append(p.Warnings, fmt.Sprintf("Could not check for Secret %s: %v", pwName, err))
		}
		secret = &corev1.Secret{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Namespace: b.req.Namespace, Name: pwName,
				Labels: map[string]string{backup.ManagedByLabel: backup.ManagedBy, LabelCreated: "true"}},
			Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{pwKey: []byte(q.Password)},
		}
		p.Add("Source password", fmt.Sprintf("Secret %s, key %s (created by this change; value not shown)", pwName, pwKey))
	case pwName != "":
		if err := pgname.CheckResourceName(pwName); err != nil {
			return nil, fmt.Errorf("password secret: %w", err)
		}
		if err := checkSecretKey(ctx, c, b.req.Namespace, pwName, pwKey); err != nil {
			return nil, err
		}
		p.Add("Source password", fmt.Sprintf("Secret %s, key %s (existing)", pwName, pwKey))
	default:
		p.Warnings = append(p.Warnings, "No password is set for the source, so it must let this user in without one (trust or certificate authentication).")
	}

	caName, caKey := strings.TrimSpace(q.CASecret), orElse(strings.TrimSpace(q.CAKey), "ca.crt")
	if caName != "" {
		if err := pgname.CheckResourceName(caName); err != nil {
			return nil, fmt.Errorf("CA secret: %w", err)
		}
		if err := checkSecretKey(ctx, c, b.req.Namespace, caName, caKey); err != nil {
			return nil, err
		}
	}
	mode := strings.ToLower(strings.TrimSpace(q.SSLMode))
	if mode == "" {
		mode = "require"
		if caName != "" {
			mode = "verify-full"
		}
	}
	if !slices.Contains(sslModes, mode) {
		return nil, fmt.Errorf("sslmode %q: use one of %s", q.SSLMode, strings.Join(sslModes, ", "))
	}
	if (mode == "verify-ca" || mode == "verify-full") && caName == "" {
		return nil, fmt.Errorf("sslmode %s checks the server certificate, so it needs the source's CA in a Secret (--ca-secret)", mode)
	}

	// Version: pg_restore can load into the same or a newer major only.
	target := cluster.ParseImage(cl.Spec.ImageName).Major
	if b.req.PostgresMajor > 0 {
		target = b.req.PostgresMajor
	}
	switch {
	case q.SourceMajor > 0 && target > 0 && q.SourceMajor > target:
		return nil, fmt.Errorf("the source runs PostgreSQL %d, and pg_restore cannot load it into the older %d; pick --pg-version %d or later", q.SourceMajor, target, q.SourceMajor)
	case q.SourceMajor > 0 && target > q.SourceMajor:
		p.Add("Upgrade", fmt.Sprintf("PostgreSQL %d to %d as part of the import", q.SourceMajor, target))
	case q.SourceMajor == 0:
		p.Warnings = append(p.Warnings, "Make sure the new cluster's PostgreSQL major is the same as the source's or newer: pg_restore cannot load into an older one. Pass the source's version to have it checked.")
	}

	const source = "import-source"
	conn := map[string]string{"host": host, "port": strconv.Itoa(port), "user": user, "dbname": dbname, "sslmode": mode}
	ext := cnpgv1.ExternalCluster{Name: source, ConnectionParameters: conn}
	if pwName != "" {
		ext.Password = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: pwName}, Key: pwKey}
	}
	if caName != "" {
		ext.SSLRootCert = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: caName}, Key: caKey}
	}
	cl.Spec.ExternalClusters = append(cl.Spec.ExternalClusters, ext)

	imp := &cnpgv1.Import{
		Source:                cnpgv1.ImportSource{ExternalCluster: source},
		Type:                  cnpgv1.SnapshotType(typ),
		Databases:             dbs,
		SchemaOnly:            q.SchemaOnly,
		PgDumpExtraOptions:    trimAll(q.PgDumpExtraOptions),
		PgRestoreExtraOptions: trimAll(q.PgRestoreExtraOptions),
	}
	if typ == ImportMonolith {
		imp.Roles = roles
	}
	cl.Spec.Bootstrap.InitDB.Import = imp

	p.Add("Import from", fmt.Sprintf("%s:%d as %s (sslmode %s), not changed", host, port, user, mode))
	what := "schema and data"
	if q.SchemaOnly {
		what = "schema only"
	}
	if typ == ImportMicroservice {
		db := orElse(cl.Spec.Bootstrap.InitDB.Database, "app")
		p.Add("Imports", fmt.Sprintf("database %s into %s (microservice, %s); objects end up owned by %s", dbs[0], db, what, orElse(cl.Spec.Bootstrap.InitDB.Owner, "app")))
	} else {
		d := strings.Join(dbs, ", ")
		if dbs[0] == "*" {
			d = "every database"
		}
		r := strings.Join(roles, ", ")
		if roles[0] == "*" {
			r = "every role"
		}
		p.Add("Imports", fmt.Sprintf("%s and %s (monolith, %s)", d, r, what))
	}

	p.Warnings = append(p.Warnings,
		"The import is a pg_dump snapshot taken when the new cluster starts: writes to the source after that are not copied. Stop writes first for a clean cutover, or keep the source writable and use a logical replication Subscription to catch up.",
		"The new cluster's instances must reach "+host+":"+strconv.Itoa(port)+" (network policy, security group or firewall).",
		"Extensions the source uses must be in the new cluster's image, or pg_restore fails on them.")
	if typ == ImportMonolith && (roles[0] == "*" || len(roles) > 0) {
		p.Warnings = append(p.Warnings, "Role import runs pg_dumpall --roles-only, which needs a superuser on the source. Managed services (RDS, Cloud SQL, Azure) may not allow it; if it fails, import with microservice per database and create the roles with cnpg-admin role create.")
	}
	if secret != nil {
		p.Warnings = append(p.Warnings, fmt.Sprintf("Secret %s holds the source password; delete it once the import has finished and you no longer need the source.", pwName))
	}
	return secret, nil
}

func checkSecretKey(ctx context.Context, c client.Reader, ns, name, key string) error {
	var s corev1.Secret
	switch err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &s); {
	case apierrors.IsNotFound(err):
		return fmt.Errorf("Secret %s/%s does not exist", ns, name)
	case err != nil:
		return nil // may lack get on Secrets; the operator checks at bootstrap
	}
	if _, ok := s.Data[key]; !ok {
		return fmt.Errorf("Secret %s/%s has no key %s", ns, name, key)
	}
	return nil
}

func trimAll(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func maskedSecret(s *corev1.Secret) *corev1.Secret {
	m := s.DeepCopy()
	m.StringData = map[string]string{}
	for k := range s.Data {
		m.StringData[k] = "(hidden)"
	}
	m.Data = nil
	return m
}
