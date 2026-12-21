package provision

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

func stepOf(t *testing.T, p *change.Plan, kind string) change.Step {
	t.Helper()
	for _, s := range p.Steps {
		if s.Kind == kind {
			return s
		}
	}
	t.Fatalf("no %s step in %+v", kind, p.Steps)
	return change.Step{}
}

func TestImportMicroservice(t *testing.T) {
	ca := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "rds-ca"}, Data: map[string][]byte{"ca.crt": []byte("x")}}
	c := fixture(t, ca)
	p, err := Build(context.Background(), c, Request{Namespace: "db", Name: "orders", Database: "orders", PostgresMajor: 18,
		Import: &ImportRequest{Host: "orders.abc.rds.amazonaws.com", User: "admin", Password: "s3cret", CASecret: "rds-ca",
			Databases: []string{"orders"}, SourceMajor: 16}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 2 || p.Steps[0].Kind != "Secret" {
		t.Fatalf("steps = %+v", p.Steps)
	}
	sec := p.Steps[0].Object.(*corev1.Secret)
	if sec.Name != "orders-import-source" || string(sec.Data["password"]) != "s3cret" {
		t.Fatalf("secret = %+v", sec)
	}
	m := p.Manifests[0].(*corev1.Secret)
	if m.Data != nil || m.StringData["password"] != "(hidden)" {
		t.Fatalf("manifest leaks the password: %+v", m)
	}
	cl := stepOf(t, p, "Cluster").Object.(*cnpgv1.Cluster)
	imp := cl.Spec.Bootstrap.InitDB.Import
	if imp == nil || imp.Type != cnpgv1.MicroserviceSnapshotType || imp.Databases[0] != "orders" || len(imp.Roles) != 0 || cl.Spec.Bootstrap.InitDB.Database != "orders" {
		t.Fatalf("import = %+v", cl.Spec.Bootstrap.InitDB)
	}
	ext := cl.Spec.ExternalClusters[0]
	if ext.ConnectionParameters["sslmode"] != "verify-full" || ext.ConnectionParameters["port"] != "5432" || ext.Password.Name != "orders-import-source" || ext.SSLRootCert.Name != "rds-ca" {
		t.Fatalf("external cluster = %+v", ext)
	}
	if !strings.Contains(detail(p, "Upgrade"), "16 to 18") || !strings.Contains(p.Title, "by importing") {
		t.Fatalf("details = %+v title %q", p.Details, p.Title)
	}
}

func TestImportMonolith(t *testing.T) {
	pw := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "vm-pw"}, Data: map[string][]byte{"password": []byte("x")}}
	c := fixture(t, pw)
	p, err := Build(context.Background(), c, Request{Namespace: "db", Name: "moved",
		Import: &ImportRequest{Type: "monolith", Host: "10.0.0.5", Port: 5433, User: "postgres", PasswordSecret: "vm-pw",
			Databases: []string{"*"}, SchemaOnly: true}}, now)
	if err != nil {
		t.Fatal(err)
	}
	cl := clusterOf(t, p)
	imp := cl.Spec.Bootstrap.InitDB.Import
	if imp.Type != cnpgv1.MonolithSnapshotType || imp.Roles[0] != "*" || !imp.SchemaOnly || cl.Spec.ExternalClusters[0].ConnectionParameters["sslmode"] != "require" {
		t.Fatalf("import = %+v %+v", imp, cl.Spec.ExternalClusters)
	}
	if !hasWarning(p, "pg_dumpall --roles-only") || !hasWarning(p, "older one") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
}

func TestImportRefusals(t *testing.T) {
	pw := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "vm-pw"}, Data: map[string][]byte{"pass": []byte("x")}}
	taken := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "n-import-source"}}
	c := fixture(t, pw, taken)
	for want, q := range map[string]ImportRequest{
		"host is required":      {User: "u", Databases: []string{"a"}},
		"not a URL":             {Host: "postgres://h", User: "u", Databases: []string{"a"}},
		"user is required":      {Host: "h", Databases: []string{"a"}},
		"exactly one database":  {Type: "microservice", Host: "h", User: "u", Databases: []string{"a", "b"}},
		"does not import roles": {Type: "microservice", Host: "h", User: "u", Databases: []string{"a"}, Roles: []string{"r"}},
		"cannot be mixed":       {Type: "monolith", Host: "h", User: "u", Databases: []string{"*", "a"}},
		"at least one database": {Type: "monolith", Host: "h", User: "u"},
		"not both":              {Host: "h", User: "u", Databases: []string{"a"}, Password: "p", PasswordSecret: "vm-pw"},
		"has no key password":   {Host: "h", User: "u", Databases: []string{"a"}, PasswordSecret: "vm-pw"},
		"does not exist":        {Host: "h", User: "u", Databases: []string{"a"}, PasswordSecret: "nope"},
		"already exists":        {Host: "h", User: "u", Databases: []string{"a"}, Password: "p"},
		"needs the source's CA": {Host: "h", User: "u", Databases: []string{"a"}, SSLMode: "verify-full"},
		"cannot load it":        {Host: "h", User: "u", Databases: []string{"a"}, SourceMajor: 18},
		"use microservice or":   {Type: "copy", Host: "h", User: "u", Databases: []string{"a"}},
		"out of range":          {Host: "h", Port: 70000, User: "u", Databases: []string{"a"}},
	} {
		q := q
		_, err := Build(context.Background(), c, Request{Namespace: "db", Name: "n", PostgresMajor: 17, Import: &q}, now)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", want, err)
		}
	}
}
