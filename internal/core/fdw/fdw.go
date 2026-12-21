// Package fdw manages foreign data wrappers and foreign servers through the
// fdws and servers lists of CloudNativePG Database resources.
//
// cnpg-admin never runs SQL: it patches the Database resource and the
// operator runs CREATE/ALTER/DROP FOREIGN DATA WRAPPER and SERVER and the
// USAGE grants. User mappings, which hold the remote credentials, are not
// part of the Database resource, so they are left to SQL; for the same
// reason this package refuses credentials as server options, where they
// would sit in the resource in plain text.
package fdw

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/database"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

// Status values of one wrapper or server.
const (
	StatusApplied = "applied"
	StatusPending = "pending"
	StatusFailed  = "failed"
)

// Option is one OPTIONS entry. Absent means the operator removes it.
type Option struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Absent bool   `json:"absent,omitempty"`
}

// Usage is a USAGE grant or revoke for a role ("public" for everyone).
type Usage struct {
	Role string `json:"role"`
	// Type is grant or revoke.
	Type string `json:"type"`
}

// Wrapper is one foreign data wrapper declared on a Database.
type Wrapper struct {
	Name      string   `json:"name"`
	Ensure    string   `json:"ensure"`
	Handler   string   `json:"handler,omitempty"`
	Validator string   `json:"validator,omitempty"`
	Owner     string   `json:"owner,omitempty"`
	Options   []Option `json:"options,omitempty"`
	Usage     []Usage  `json:"usage,omitempty"`
	// Extension is true when the Database also declares the extension of
	// the same name, which provides most wrappers.
	Extension bool   `json:"extension"`
	Status    string `json:"status"`
	Message   string `json:"message,omitempty"`
}

// Server is one foreign server declared on a Database.
type Server struct {
	Name    string   `json:"name"`
	Ensure  string   `json:"ensure"`
	Wrapper string   `json:"fdw"`
	Options []Option `json:"options,omitempty"`
	Usage   []Usage  `json:"usage,omitempty"`
	Status  string   `json:"status"`
	Message string   `json:"message,omitempty"`
}

// Entry is one Database resource with its wrappers and servers.
type Entry struct {
	Context   string    `json:"context,omitempty"`
	Namespace string    `json:"namespace"`
	Cluster   string    `json:"cluster"`
	Database  string    `json:"database"`
	Resource  string    `json:"resource"`
	Wrappers  []Wrapper `json:"fdws"`
	Servers   []Server  `json:"servers"`
	// Extensions are the extensions the Database declares present, to
	// show which wrappers can be created.
	Extensions []string `json:"extensions,omitempty"`
}

// ListOptions narrows a list. Empty fields match everything.
type ListOptions struct {
	Namespace string
	Cluster   string
}

// List returns every Database resource with its wrappers and servers, by
// namespace, cluster and database. Databases without any are included, so
// an interface can offer to add one.
func List(ctx context.Context, c client.Reader, kubeContext string, opts ListOptions) ([]Entry, error) {
	var l cnpgv1.DatabaseList
	var lo []client.ListOption
	if opts.Namespace != "" {
		lo = append(lo, client.InNamespace(opts.Namespace))
	}
	if err := c.List(ctx, &l, lo...); err != nil {
		return nil, fmt.Errorf("listing Database resources: %w", err)
	}
	out := []Entry{}
	for i := range l.Items {
		d := &l.Items[i]
		if opts.Cluster != "" && d.Spec.ClusterRef.Name != opts.Cluster {
			continue
		}
		if d.Spec.Ensure == cnpgv1.EnsureAbsent {
			continue
		}
		e := Summarize(d)
		e.Context = kubeContext
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.Cluster != b.Cluster {
			return a.Cluster < b.Cluster
		}
		return a.Database < b.Database
	})
	return out, nil
}

// Summarize reads one Database resource's wrappers and servers.
func Summarize(d *cnpgv1.Database) Entry {
	e := Entry{Namespace: d.Namespace, Cluster: d.Spec.ClusterRef.Name, Database: d.Spec.Name, Resource: d.Name, Wrappers: []Wrapper{}, Servers: []Server{}}
	stale := d.Status.ObservedGeneration < d.Generation
	exts := map[string]bool{}
	for _, x := range d.Spec.Extensions {
		if x.Ensure != cnpgv1.EnsureAbsent {
			exts[x.Name] = true
			e.Extensions = append(e.Extensions, x.Name)
		}
	}
	for _, f := range d.Spec.FDWs {
		w := Wrapper{
			Name: f.Name, Ensure: ensure(f.Ensure), Handler: f.Handler, Validator: f.Validator, Owner: f.Owner,
			Options: options(f.Options), Usage: usages(f.Usages), Extension: exts[f.Name],
		}
		w.Status, w.Message = objectStatus(d.Status.FDWs, f.Name, stale)
		e.Wrappers = append(e.Wrappers, w)
	}
	for _, s := range d.Spec.Servers {
		sv := Server{Name: s.Name, Ensure: ensure(s.Ensure), Wrapper: s.FdwName, Options: options(s.Options), Usage: usages(s.Usages)}
		sv.Status, sv.Message = objectStatus(d.Status.Servers, s.Name, stale)
		e.Servers = append(e.Servers, sv)
	}
	return e
}

func ensure(e cnpgv1.EnsureOption) string {
	if e == "" {
		return string(cnpgv1.EnsurePresent)
	}
	return string(e)
}

func options(in []cnpgv1.OptionSpec) []Option {
	var out []Option
	for _, o := range in {
		out = append(out, Option{Name: o.Name, Value: o.Value, Absent: o.Ensure == cnpgv1.EnsureAbsent})
	}
	return out
}

func usages(in []cnpgv1.UsageSpec) []Usage {
	var out []Usage
	for _, u := range in {
		t := string(u.Type)
		if t == "" {
			t = string(cnpgv1.GrantUsageSpecType)
		}
		out = append(out, Usage{Role: u.Name, Type: t})
	}
	return out
}

func objectStatus(st []cnpgv1.DatabaseObjectStatus, name string, stale bool) (string, string) {
	if stale {
		return StatusPending, ""
	}
	for _, s := range st {
		if s.Name == name {
			if s.Applied {
				return StatusApplied, s.Message
			}
			return StatusFailed, s.Message
		}
	}
	return StatusPending, ""
}

// Change is the part of a request shared by wrappers and servers: options
// to set or remove and roles to grant or revoke USAGE.
type Change struct {
	SetOptions   map[string]string `json:"setOptions,omitempty"`
	UnsetOptions []string          `json:"unsetOptions,omitempty"`
	Grant        []string          `json:"grant,omitempty"`
	Revoke       []string          `json:"revoke,omitempty"`
}

func (c Change) empty() bool {
	return len(c.SetOptions) == 0 && len(c.UnsetOptions) == 0 && len(c.Grant) == 0 && len(c.Revoke) == 0
}

// WrapperRequest adds a foreign data wrapper to a database or changes one.
type WrapperRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Database is the PostgreSQL name of a database declared by a Database
	// resource (the resource name works too).
	Database string `json:"database"`
	Name     string `json:"name"`
	// Handler, Validator and Owner change only when not nil.
	Handler   *string `json:"handler,omitempty"`
	Validator *string `json:"validator,omitempty"`
	Owner     *string `json:"owner,omitempty"`
	// NoExtension leaves spec.extensions alone. Otherwise a new wrapper
	// also declares the extension of the same name, which provides it.
	NoExtension bool `json:"noExtension,omitempty"`
	Change
}

// ServerRequest adds a foreign server to a database or changes one.
type ServerRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	Database  string `json:"database"`
	Name      string `json:"name"`
	// Wrapper is the server's foreign data wrapper; required for a new
	// server, and it cannot change.
	Wrapper string `json:"fdw,omitempty"`
	Change
}

// RemoveRequest drops a wrapper or server (ensure: absent).
type RemoveRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	Database  string `json:"database"`
	Name      string `json:"name"`
}

// Credentials belong in user mappings, which the Database resource does not
// manage; as options they would be readable by anyone who can read it.
var secretOptions = map[string]bool{"password": true, "passfile": true, "sslpassword": true, "sslkey": true, "secret": true, "token": true}

func checkChange(ch Change) error {
	for k := range ch.SetOptions {
		if strings.TrimSpace(k) == "" {
			return errors.New("an option has no name")
		}
		if secretOptions[strings.ToLower(strings.TrimSpace(k))] {
			return fmt.Errorf("option %q holds a credential: it would be stored in plain text in the Database resource. Credentials go in a user mapping (CREATE USER MAPPING), which CNPG does not manage", k)
		}
	}
	for _, r := range slices.Concat(ch.Grant, ch.Revoke) {
		if err := pgname.Check("role", strings.TrimSpace(r)); err != nil {
			return err
		}
	}
	for _, g := range ch.Grant {
		if slices.Contains(ch.Revoke, g) {
			return fmt.Errorf("role %s is both granted and revoked", g)
		}
	}
	for _, u := range ch.UnsetOptions {
		if _, ok := ch.SetOptions[u]; ok {
			return fmt.Errorf("option %s is both set and removed", u)
		}
	}
	return nil
}

// applyOptions sets and unsets options, recording each change.
func applyOptions(in []cnpgv1.OptionSpec, ch Change, field string, diff *[]change.FieldChange) []cnpgv1.OptionSpec {
	out := slices.Clone(in)
	for _, k := range slices.Sorted(maps.Keys(ch.SetOptions)) {
		k2, v := strings.TrimSpace(k), strings.TrimSpace(ch.SetOptions[k])
		i := slices.IndexFunc(out, func(o cnpgv1.OptionSpec) bool { return o.Name == k2 })
		switch {
		case i < 0:
			out = append(out, cnpgv1.OptionSpec{Name: k2, Value: v, Ensure: cnpgv1.EnsurePresent})
			*diff = append(*diff, change.FieldChange{Field: field + ".options." + k2, To: v})
		case out[i].Value != v || out[i].Ensure == cnpgv1.EnsureAbsent:
			from := out[i].Value
			if out[i].Ensure == cnpgv1.EnsureAbsent {
				from = ""
			}
			out[i].Value, out[i].Ensure = v, cnpgv1.EnsurePresent
			*diff = append(*diff, change.FieldChange{Field: field + ".options." + k2, From: from, To: v})
		}
	}
	for _, k := range clean(ch.UnsetOptions) {
		i := slices.IndexFunc(out, func(o cnpgv1.OptionSpec) bool { return o.Name == k })
		if i < 0 || out[i].Ensure == cnpgv1.EnsureAbsent {
			continue
		}
		*diff = append(*diff, change.FieldChange{Field: field + ".options." + k, From: out[i].Value, Removed: true})
		out[i].Ensure = cnpgv1.EnsureAbsent
	}
	return out
}

// applyUsage grants and revokes USAGE, recording each change.
func applyUsage(in []cnpgv1.UsageSpec, ch Change, field string, diff *[]change.FieldChange) []cnpgv1.UsageSpec {
	out := slices.Clone(in)
	set := func(role string, t cnpgv1.UsageSpecType) {
		i := slices.IndexFunc(out, func(u cnpgv1.UsageSpec) bool { return u.Name == role })
		cur := cnpgv1.UsageSpecType("")
		if i >= 0 {
			cur = out[i].Type
			if cur == "" {
				cur = cnpgv1.GrantUsageSpecType
			}
		}
		if cur == t {
			return
		}
		if i < 0 {
			out = append(out, cnpgv1.UsageSpec{Name: role, Type: t})
		} else {
			out[i].Type = t
		}
		*diff = append(*diff, change.FieldChange{Field: field + ".usage." + role, From: string(cur), To: string(t)})
	}
	for _, r := range clean(ch.Grant) {
		set(r, cnpgv1.GrantUsageSpecType)
	}
	for _, r := range clean(ch.Revoke) {
		set(r, cnpgv1.RevokeUsageSpecType)
	}
	return out
}

func findDB(ctx context.Context, c client.Reader, ns, cluster, name string) (*cnpgv1.Database, error) {
	if ns == "" || cluster == "" {
		return nil, errors.New("namespace and cluster are required")
	}
	if name == "" {
		return nil, errors.New("say which database (declared by a Database resource)")
	}
	return database.Find(ctx, c, ns, cluster, name)
}

func patchStep(d, patched *cnpgv1.Database, why string) change.Step {
	return change.Step{
		Verb: change.Patch, Kind: "Database", Object: patched,
		Patch: client.MergeFromWithOptions(d, client.MergeFromWithOptimisticLock{}),
		Why:   why,
	}
}

// explain turns the API server's "unknown field" into advice.
func explain(err error) error {
	if err != nil && strings.Contains(err.Error(), "unknown field") {
		return fmt.Errorf("%w (the installed CloudNativePG predates Database fdws and servers; upgrade the operator)", err)
	}
	return err
}

// PlanWrapper adds a foreign data wrapper or changes one. It writes nothing.
func PlanWrapper(ctx context.Context, c client.Reader, req WrapperRequest) (*change.Plan, error) {
	if err := pgname.Check("foreign data wrapper", req.Name); err != nil {
		return nil, err
	}
	if err := checkChange(req.Change); err != nil {
		return nil, err
	}
	for _, f := range []struct {
		kind string
		v    *string
	}{{"handler", req.Handler}, {"validator", req.Validator}, {"owner role", req.Owner}} {
		if f.v != nil && *f.v != "" {
			if err := pgname.Check(f.kind, *f.v); err != nil {
				return nil, err
			}
		}
	}
	d, err := findDB(ctx, c, req.Namespace, req.Cluster, req.Database)
	if err != nil {
		return nil, err
	}
	patched := d.DeepCopy()
	var diff []change.FieldChange
	field := "fdws." + req.Name
	i := slices.IndexFunc(patched.Spec.FDWs, func(f cnpgv1.FDWSpec) bool { return f.Name == req.Name })
	isNew := i < 0
	if isNew {
		patched.Spec.FDWs = append(patched.Spec.FDWs, cnpgv1.FDWSpec{DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: req.Name, Ensure: cnpgv1.EnsurePresent}})
		i = len(patched.Spec.FDWs) - 1
		diff = append(diff, change.FieldChange{Field: field, To: "present"})
	} else if patched.Spec.FDWs[i].Ensure == cnpgv1.EnsureAbsent {
		patched.Spec.FDWs[i].Ensure = cnpgv1.EnsurePresent
		diff = append(diff, change.FieldChange{Field: field, From: "absent", To: "present"})
		isNew = true
	}
	f := &patched.Spec.FDWs[i]
	setStr := func(name string, dst *string, v *string) {
		if v == nil || *dst == *v {
			return
		}
		fc := change.FieldChange{Field: field + "." + name, From: *dst, To: *v}
		if *v == "" {
			fc.Removed = true
		}
		diff = append(diff, fc)
		*dst = *v
	}
	setStr("handler", &f.Handler, req.Handler)
	setStr("validator", &f.Validator, req.Validator)
	setStr("owner", &f.Owner, req.Owner)
	f.Options = applyOptions(f.Options, req.Change, field, &diff)
	f.Usages = applyUsage(f.Usages, req.Change, field, &diff)

	addExt := false
	if isNew && !req.NoExtension {
		j := slices.IndexFunc(patched.Spec.Extensions, func(x cnpgv1.ExtensionSpec) bool { return x.Name == req.Name })
		switch {
		case j < 0:
			patched.Spec.Extensions = append(patched.Spec.Extensions, cnpgv1.ExtensionSpec{DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: req.Name, Ensure: cnpgv1.EnsurePresent}})
			addExt = true
		case patched.Spec.Extensions[j].Ensure == cnpgv1.EnsureAbsent:
			patched.Spec.Extensions[j].Ensure = cnpgv1.EnsurePresent
			addExt = true
		}
		if addExt {
			diff = append(diff, change.FieldChange{Field: "extensions." + req.Name, To: "present"})
		}
	}
	if len(diff) == 0 {
		return nil, fmt.Errorf("foreign data wrapper %s on database %s already looks like that; nothing to change", req.Name, d.Spec.Name)
	}

	p := &change.Plan{Action: "fdw.set", Target: change.Target{Namespace: d.Namespace, Cluster: d.Spec.ClusterRef.Name}, Diff: diff, Explain: explain}
	if isNew {
		p.Title = fmt.Sprintf("Add foreign data wrapper %s to database %s on cluster %s/%s", req.Name, d.Spec.Name, d.Namespace, d.Spec.ClusterRef.Name)
	} else {
		p.Title = fmt.Sprintf("Change foreign data wrapper %s in database %s on cluster %s/%s", req.Name, d.Spec.Name, d.Namespace, d.Spec.ClusterRef.Name)
	}
	p.Add("Foreign data wrapper", req.Name)
	p.Add("Database", d.Spec.Name)
	p.Add("Cluster", d.Namespace+"/"+d.Spec.ClusterRef.Name)
	p.Add("Resource", "Database "+d.Name)
	if addExt {
		p.Add("Extension", req.Name+" (declared too: it provides the wrapper)")
		p.Warnings = append(p.Warnings, fmt.Sprintf("the extension %s must be available in the cluster's image; postgres_fdw and file_fdw ship with PostgreSQL, others need an image or an image volume extension that includes them", req.Name))
	}
	if isNew && req.NoExtension && f.Handler == "" {
		p.Warnings = append(p.Warnings, "no extension and no handler: the wrapper has no handler, so it can only be used for validation")
	}
	if req.Owner != nil && *req.Owner != "" {
		p.Warnings = append(p.Warnings, "the owner of a foreign data wrapper must be a superuser")
	}
	p.Steps = []change.Step{patchStep(d, patched, "set spec.fdws on the Database; the operator applies it")}
	return p, nil
}

// PlanServer adds a foreign server or changes one. It writes nothing.
func PlanServer(ctx context.Context, c client.Reader, req ServerRequest) (*change.Plan, error) {
	if err := pgname.Check("foreign server", req.Name); err != nil {
		return nil, err
	}
	if err := checkChange(req.Change); err != nil {
		return nil, err
	}
	d, err := findDB(ctx, c, req.Namespace, req.Cluster, req.Database)
	if err != nil {
		return nil, err
	}
	patched := d.DeepCopy()
	var diff []change.FieldChange
	field := "servers." + req.Name
	i := slices.IndexFunc(patched.Spec.Servers, func(s cnpgv1.ServerSpec) bool { return s.Name == req.Name })
	isNew := i < 0 || patched.Spec.Servers[i].Ensure == cnpgv1.EnsureAbsent
	if i >= 0 && req.Wrapper != "" && req.Wrapper != patched.Spec.Servers[i].FdwName && !isNew {
		return nil, fmt.Errorf("server %s uses foreign data wrapper %s; PostgreSQL cannot move a server to another wrapper (remove it and add it again)", req.Name, patched.Spec.Servers[i].FdwName)
	}
	if isNew && req.Wrapper == "" {
		return nil, fmt.Errorf("say which foreign data wrapper server %s uses, such as postgres_fdw", req.Name)
	}
	if req.Wrapper != "" {
		if err := pgname.Check("foreign data wrapper", req.Wrapper); err != nil {
			return nil, err
		}
	}
	switch {
	case i < 0:
		patched.Spec.Servers = append(patched.Spec.Servers, cnpgv1.ServerSpec{DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: req.Name, Ensure: cnpgv1.EnsurePresent}, FdwName: req.Wrapper})
		i = len(patched.Spec.Servers) - 1
		diff = append(diff, change.FieldChange{Field: field, To: "present, fdw " + req.Wrapper})
	case isNew:
		s := &patched.Spec.Servers[i]
		s.Ensure, s.FdwName = cnpgv1.EnsurePresent, req.Wrapper
		diff = append(diff, change.FieldChange{Field: field, From: "absent", To: "present, fdw " + req.Wrapper})
	}
	s := &patched.Spec.Servers[i]
	s.Options = applyOptions(s.Options, req.Change, field, &diff)
	s.Usages = applyUsage(s.Usages, req.Change, field, &diff)
	if len(diff) == 0 {
		return nil, fmt.Errorf("server %s on database %s already looks like that; nothing to change", req.Name, d.Spec.Name)
	}

	p := &change.Plan{Action: "fdw.server.set", Target: change.Target{Namespace: d.Namespace, Cluster: d.Spec.ClusterRef.Name}, Diff: diff, Explain: explain}
	if isNew {
		p.Title = fmt.Sprintf("Add foreign server %s to database %s on cluster %s/%s", req.Name, d.Spec.Name, d.Namespace, d.Spec.ClusterRef.Name)
	} else {
		p.Title = fmt.Sprintf("Change foreign server %s in database %s on cluster %s/%s", req.Name, d.Spec.Name, d.Namespace, d.Spec.ClusterRef.Name)
	}
	p.Add("Foreign server", req.Name)
	p.Add("Wrapper", s.FdwName)
	p.Add("Database", d.Spec.Name)
	p.Add("Cluster", d.Namespace+"/"+d.Spec.ClusterRef.Name)
	p.Add("Resource", "Database "+d.Name)
	if !wrapperAvailable(d, s.FdwName) {
		p.Warnings = append(p.Warnings, fmt.Sprintf("database %s declares neither the wrapper nor the extension %s; the server fails until the wrapper exists", d.Spec.Name, s.FdwName))
	}
	if isNew {
		p.Warnings = append(p.Warnings, "Queries through the server also need a user mapping with the remote credentials (CREATE USER MAPPING); CNPG does not manage those.")
	}
	p.Steps = []change.Step{patchStep(d, patched, "set spec.servers on the Database; the operator applies it")}
	return p, nil
}

func wrapperAvailable(d *cnpgv1.Database, name string) bool {
	for _, f := range d.Spec.FDWs {
		if f.Name == name && f.Ensure != cnpgv1.EnsureAbsent {
			return true
		}
	}
	for _, x := range d.Spec.Extensions {
		if x.Name == name && x.Ensure != cnpgv1.EnsureAbsent {
			return true
		}
	}
	return false
}

// PlanRemoveWrapper drops a foreign data wrapper by setting it absent. It
// refuses while a declared server still uses it.
func PlanRemoveWrapper(ctx context.Context, c client.Reader, req RemoveRequest) (*change.Plan, error) {
	d, err := findDB(ctx, c, req.Namespace, req.Cluster, req.Database)
	if err != nil {
		return nil, err
	}
	patched := d.DeepCopy()
	i := slices.IndexFunc(patched.Spec.FDWs, func(f cnpgv1.FDWSpec) bool { return f.Name == req.Name })
	if i < 0 {
		return nil, fmt.Errorf("database %s declares no foreign data wrapper %s", d.Spec.Name, req.Name)
	}
	if patched.Spec.FDWs[i].Ensure == cnpgv1.EnsureAbsent {
		return nil, fmt.Errorf("foreign data wrapper %s is already set to absent", req.Name)
	}
	var users []string
	for _, s := range d.Spec.Servers {
		if s.FdwName == req.Name && s.Ensure != cnpgv1.EnsureAbsent {
			users = append(users, s.Name)
		}
	}
	if len(users) > 0 {
		return nil, fmt.Errorf("servers %s use foreign data wrapper %s; remove them first", strings.Join(users, ", "), req.Name)
	}
	patched.Spec.FDWs[i].Ensure = cnpgv1.EnsureAbsent
	p := &change.Plan{
		Action: "fdw.remove", Target: change.Target{Namespace: d.Namespace, Cluster: d.Spec.ClusterRef.Name},
		Title:       fmt.Sprintf("Drop foreign data wrapper %s from database %s on cluster %s/%s", req.Name, d.Spec.Name, d.Namespace, d.Spec.ClusterRef.Name),
		Destructive: true, Confirm: req.Name, Explain: explain,
		Diff: []change.FieldChange{{Field: "fdws." + req.Name, From: "present", To: "absent"}},
	}
	p.Add("Foreign data wrapper", req.Name)
	p.Add("Database", d.Spec.Name)
	p.Add("Cluster", d.Namespace+"/"+d.Spec.ClusterRef.Name)
	p.Add("Effect", "the operator runs DROP FOREIGN DATA WRAPPER; objects made outside CNPG that depend on it (servers, user mappings, foreign tables) can make the drop fail")
	if wrapperAvailable(&cnpgv1.Database{Spec: cnpgv1.DatabaseSpec{Extensions: d.Spec.Extensions}}, req.Name) {
		p.Warnings = append(p.Warnings, fmt.Sprintf("the extension %s stays declared; the wrapper it created may come back when the extension is recreated. Remove the extension too to be rid of it", req.Name))
	}
	p.Steps = []change.Step{patchStep(d, patched, "set fdws."+req.Name+" ensure: absent")}
	return p, nil
}

// PlanRemoveServer drops a foreign server by setting it absent.
func PlanRemoveServer(ctx context.Context, c client.Reader, req RemoveRequest) (*change.Plan, error) {
	d, err := findDB(ctx, c, req.Namespace, req.Cluster, req.Database)
	if err != nil {
		return nil, err
	}
	patched := d.DeepCopy()
	i := slices.IndexFunc(patched.Spec.Servers, func(s cnpgv1.ServerSpec) bool { return s.Name == req.Name })
	if i < 0 {
		return nil, fmt.Errorf("database %s declares no foreign server %s", d.Spec.Name, req.Name)
	}
	if patched.Spec.Servers[i].Ensure == cnpgv1.EnsureAbsent {
		return nil, fmt.Errorf("server %s is already set to absent", req.Name)
	}
	patched.Spec.Servers[i].Ensure = cnpgv1.EnsureAbsent
	p := &change.Plan{
		Action: "fdw.server.remove", Target: change.Target{Namespace: d.Namespace, Cluster: d.Spec.ClusterRef.Name},
		Title:       fmt.Sprintf("Drop foreign server %s from database %s on cluster %s/%s", req.Name, d.Spec.Name, d.Namespace, d.Spec.ClusterRef.Name),
		Destructive: true, Confirm: req.Name, Explain: explain,
		Diff: []change.FieldChange{{Field: "servers." + req.Name, From: "present", To: "absent"}},
	}
	p.Add("Foreign server", req.Name)
	p.Add("Database", d.Spec.Name)
	p.Add("Cluster", d.Namespace+"/"+d.Spec.ClusterRef.Name)
	p.Add("Effect", "the operator runs DROP SERVER; user mappings and foreign tables that depend on it can make the drop fail")
	p.Steps = []change.Step{patchStep(d, patched, "set servers."+req.Name+" ensure: absent")}
	return p, nil
}

func clean(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
