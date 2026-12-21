package inspect

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
)

const fixedAtCreation = "set when the database was created; the operator does not change it"

// databaseDrift compares one present Database resource with its database.
// Only fields the resource sets are compared.
func databaseDrift(d *cnpgv1.Database, db *Database) []Drift {
	res := "Database " + d.Name
	var out []Drift
	add := func(field, declared, actual, note string) {
		out = append(out, Drift{Kind: "database", Name: db.Name, Resource: res, Problem: DriftMismatch, Field: field, Declared: declared, Actual: actual, Note: note})
	}
	s := d.Spec
	if s.Owner != "" && s.Owner != db.Owner {
		add("owner", s.Owner, db.Owner, "")
	}
	if s.ConnectionLimit != nil && *s.ConnectionLimit != db.ConnectionLimit {
		add("connectionLimit", strconv.Itoa(*s.ConnectionLimit), strconv.Itoa(db.ConnectionLimit), "")
	}
	if s.AllowConnections != nil && *s.AllowConnections != db.AllowConnections {
		add("allowConnections", strconv.FormatBool(*s.AllowConnections), strconv.FormatBool(db.AllowConnections), "")
	}
	if s.IsTemplate != nil && *s.IsTemplate != db.IsTemplate {
		add("isTemplate", strconv.FormatBool(*s.IsTemplate), strconv.FormatBool(db.IsTemplate), "")
	}
	if s.Tablespace != "" && s.Tablespace != db.Tablespace {
		add("tablespace", s.Tablespace, db.Tablespace, "")
	}
	if s.Encoding != "" && normEncoding(s.Encoding) != normEncoding(db.Encoding) {
		add("encoding", s.Encoding, db.Encoding, fixedAtCreation)
	}
	if s.LocaleProvider != "" && !strings.EqualFold(s.LocaleProvider, db.LocaleProvider) && db.LocaleProvider != "" {
		add("localeProvider", s.LocaleProvider, db.LocaleProvider, fixedAtCreation)
	}
	libc := db.LocaleProvider == "" || db.LocaleProvider == "libc"
	if s.Locale != "" && libc {
		if normLocale(s.Locale) != normLocale(db.Collate) {
			add("locale (collate)", s.Locale, db.Collate, fixedAtCreation)
		}
		if normLocale(s.Locale) != normLocale(db.Ctype) {
			add("locale (ctype)", s.Locale, db.Ctype, fixedAtCreation)
		}
	}
	if s.LcCollate != "" && normLocale(s.LcCollate) != normLocale(db.Collate) {
		add("localeCollate", s.LcCollate, db.Collate, fixedAtCreation)
	}
	if s.LcCtype != "" && normLocale(s.LcCtype) != normLocale(db.Ctype) {
		add("localeCType", s.LcCtype, db.Ctype, fixedAtCreation)
	}
	if s.IcuLocale != "" && db.LocaleProvider == "icu" && normLocale(s.IcuLocale) != normLocale(db.Locale) {
		add("icuLocale", s.IcuLocale, db.Locale, fixedAtCreation)
	}
	if s.BuiltinLocale != "" && db.LocaleProvider == "builtin" && normLocale(s.BuiltinLocale) != normLocale(db.Locale) {
		add("builtinLocale", s.BuiltinLocale, db.Locale, fixedAtCreation)
	}
	return out
}

// normEncoding makes "UTF-8", "utf8" and "UTF8" equal.
func normEncoding(s string) string {
	return strings.ToUpper(strings.ReplaceAll(s, "-", ""))
}

// normLocale makes "en_US.UTF-8" and "en_US.utf8" equal.
func normLocale(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "-", ""))
}

// roleDrift compares one present declared role with the role. CNPG applies
// every attribute of a declared role, so every attribute is compared, with
// CNPG's defaults for the ones left out.
func roleDrift(d declaredRole, r *Role) []Drift {
	var out []Drift
	add := func(field, declared, actual string) {
		out = append(out, Drift{Kind: "role", Name: r.Name, Resource: d.label(), Problem: DriftMismatch, Field: field, Declared: declared, Actual: actual, Note: d.note})
	}
	c := d.cfg
	flags := []struct {
		name         string
		want, actual bool
	}{
		{"superuser", c.Superuser, r.Superuser},
		{"createdb", c.CreateDB, r.CreateDB},
		{"createrole", c.CreateRole, r.CreateRole},
		{"login", c.Login, r.Login},
		{"replication", c.Replication, r.Replication},
		{"bypassrls", c.BypassRLS, r.BypassRLS},
		{"inherit", c.Inherit == nil || *c.Inherit, r.Inherit},
	}
	for _, f := range flags {
		if f.want != f.actual {
			add(f.name, strconv.FormatBool(f.want), strconv.FormatBool(f.actual))
		}
	}
	if int(c.ConnectionLimit) != r.ConnectionLimit && !(c.ConnectionLimit == 0 && r.ConnectionLimit == -1) {
		add("connectionLimit", strconv.FormatInt(c.ConnectionLimit, 10), strconv.Itoa(r.ConnectionLimit))
	}
	want := append([]string(nil), c.InRoles...)
	sort.Strings(want)
	if strings.Join(want, ",") != strings.Join(r.InRoles, ",") {
		add("inRoles", strings.Join(want, ", "), strings.Join(r.InRoles, ", "))
	}
	if c.ValidUntil != nil && !sameInstant(c.ValidUntil.Time, r.ValidUntil) {
		add("validUntil", c.ValidUntil.UTC().Format(time.RFC3339), r.ValidUntil)
	}
	return out
}

// sameInstant compares a declared expiry with PostgreSQL's text form of
// rolvaliduntil, such as "2027-01-01 00:00:00+00".
func sameInstant(want time.Time, actual string) bool {
	for _, layout := range []string{"2006-01-02 15:04:05-07", "2006-01-02 15:04:05-07:00", "2006-01-02 15:04:05.999999-07", "2006-01-02 15:04:05.999999-07:00", time.RFC3339Nano} {
		if t, err := time.Parse(layout, actual); err == nil {
			return t.Truncate(time.Second).Equal(want.Truncate(time.Second))
		}
	}
	return false
}

// Objects are a database's extensions and schemas.
type Objects struct {
	Extensions []Extension `json:"extensions"`
	Schemas    []Schema    `json:"schemas"`
}

// Extension is one installed extension.
type Extension struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Schema  string `json:"schema"`
}

// Schema is one schema.
type Schema struct {
	Name  string `json:"name"`
	Owner string `json:"owner"`
}

// objectDrift reads the extensions and schemas of every present database
// whose resource declares some, and compares them.
func (t *target) objectDrift(ctx context.Context, rep *Report, dbs []cnpgv1.Database, byName map[string]*Database) []Drift {
	var todo []*cnpgv1.Database
	for i := range dbs {
		d := &dbs[i]
		db := byName[d.Spec.Name]
		if d.Spec.Ensure == cnpgv1.EnsureAbsent || db == nil || !db.AllowConnections {
			continue
		}
		if len(d.Spec.Extensions) > 0 || len(d.Spec.Schemas) > 0 {
			todo = append(todo, d)
		}
	}
	results := make([][]Drift, len(todo))
	errs := make([]error, len(todo))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, d := range todo {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var o Objects
			if err := t.query(ctx, t.pod, d.Spec.Name, objectsQuery, &o); err != nil {
				errs[i] = err
				return
			}
			results[i] = ObjectDrift(d, o)
		}()
	}
	wg.Wait()
	var out []Drift
	for i, d := range todo {
		if errs[i] != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("extensions and schemas of %s not compared: %v", d.Spec.Name, errs[i]))
		}
		out = append(out, results[i]...)
	}
	return out
}

// ObjectDrift compares the extensions and schemas a Database resource
// declares with the ones in the database.
func ObjectDrift(d *cnpgv1.Database, o Objects) []Drift {
	res := "Database " + d.Name
	exts := map[string]Extension{}
	for _, e := range o.Extensions {
		exts[e.Name] = e
	}
	schemas := map[string]Schema{}
	for _, s := range o.Schemas {
		schemas[s.Name] = s
	}
	var out []Drift
	for _, e := range d.Spec.Extensions {
		got, ok := exts[e.Name]
		base := Drift{Kind: "extension", Database: d.Spec.Name, Name: e.Name, Resource: res}
		switch {
		case e.Ensure == cnpgv1.EnsureAbsent && ok:
			base.Problem = DriftUnexpected
			out = append(out, base)
		case e.Ensure != cnpgv1.EnsureAbsent && !ok:
			base.Problem = DriftMissing
			out = append(out, base)
		case e.Ensure != cnpgv1.EnsureAbsent:
			base.Problem = DriftMismatch
			if e.Version != "" && e.Version != got.Version {
				m := base
				m.Field, m.Declared, m.Actual = "version", e.Version, got.Version
				out = append(out, m)
			}
			if e.Schema != "" && e.Schema != got.Schema {
				m := base
				m.Field, m.Declared, m.Actual = "schema", e.Schema, got.Schema
				out = append(out, m)
			}
		}
	}
	for _, s := range d.Spec.Schemas {
		got, ok := schemas[s.Name]
		base := Drift{Kind: "schema", Database: d.Spec.Name, Name: s.Name, Resource: res}
		switch {
		case s.Ensure == cnpgv1.EnsureAbsent && ok:
			base.Problem = DriftUnexpected
			out = append(out, base)
		case s.Ensure != cnpgv1.EnsureAbsent && !ok:
			base.Problem = DriftMissing
			out = append(out, base)
		case s.Ensure != cnpgv1.EnsureAbsent && s.Owner != "" && s.Owner != got.Owner:
			base.Problem, base.Field, base.Declared, base.Actual = DriftMismatch, "owner", s.Owner, got.Owner
			out = append(out, base)
		}
	}
	return out
}
