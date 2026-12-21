// Package inspect reads what is really in a cluster's PostgreSQL: every
// database (declared as a Database resource or not), its size and
// connections, every role, and where that differs from what the Database,
// DatabaseRole and Cluster resources declare (drift).
//
// It is read-only. The rest of cnpg-admin never connects to PostgreSQL and
// changes go through CNPG resources only; this package is the one exception,
// and it only reads: a fixed set of SELECT queries (queries.go) run with psql
// inside an instance pod, in sessions opened read-only with a statement
// timeout. See Exec for how and with what permission.
package inspect

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// How a database or role came to exist, as far as the resources tell.
const (
	ManagedDatabase    = "Database"     // a Database resource
	ManagedRole        = "DatabaseRole" // a DatabaseRole resource
	ManagedClusterSpec = "Cluster"      // the Cluster's spec.managed.roles
	ManagedBootstrap   = "bootstrap"    // created by the Cluster's bootstrap
	ManagedSystem      = "system"       // PostgreSQL's or CNPG's own
	ManagedNone        = ""             // nothing declares it
)

// Drift problems.
const (
	DriftMissing    = "missing"    // declared present, not in PostgreSQL
	DriftUnexpected = "unexpected" // declared absent, still in PostgreSQL
	DriftMismatch   = "mismatch"   // in both, a field differs
)

// Options picks the cluster and what to read.
type Options struct {
	Namespace string
	Cluster   string
	// Instance is the pod to read databases and roles from; empty means the
	// current primary. Connections are always counted on every instance.
	Instance string
	// SkipObjects skips reading the extensions and schemas of databases
	// whose Database resource declares some, which costs one exec each.
	SkipObjects bool
}

// Report is everything read from one cluster.
type Report struct {
	Context        string     `json:"context,omitempty"`
	Namespace      string     `json:"namespace"`
	Cluster        string     `json:"cluster"`
	Instance       string     `json:"instance"`
	Primary        bool       `json:"primary"`
	Version        string     `json:"version"`
	MaxConnections int        `json:"maxConnections"`
	CollectedAt    time.Time  `json:"collectedAt"`
	Instances      []Instance `json:"instances"`
	Databases      []Database `json:"databases"`
	Roles          []Role     `json:"roles"`
	Drift          []Drift    `json:"drift"`
	Warnings       []string   `json:"warnings,omitempty"`
}

// Instance is one instance pod and whether it could be read.
type Instance struct {
	Pod         string `json:"pod"`
	Primary     bool   `json:"primary"`
	Connections int    `json:"connections"`
	Error       string `json:"error,omitempty"`
}

// Database is one database in PostgreSQL, or one declared and missing.
type Database struct {
	Name             string      `json:"name"`
	Owner            string      `json:"owner"`
	SizeBytes        *int64      `json:"sizeBytes"`
	Encoding         string      `json:"encoding"`
	Collate          string      `json:"collate"`
	Ctype            string      `json:"ctype"`
	LocaleProvider   string      `json:"localeProvider,omitempty"`
	Locale           string      `json:"locale,omitempty"`
	ConnectionLimit  int         `json:"connectionLimit"`
	AllowConnections bool        `json:"allowConnections"`
	IsTemplate       bool        `json:"isTemplate"`
	Tablespace       string      `json:"tablespace"`
	XIDAge           int64       `json:"xidAge"`
	Exists           bool        `json:"exists"`
	ManagedBy        string      `json:"managedBy"`
	Resource         string      `json:"resource,omitempty"`
	ResourceStatus   string      `json:"resourceStatus,omitempty"`
	Connections      Connections `json:"connections"`
	Drift            int         `json:"drift"`
}

// Connections counts client sessions on a database across instances.
type Connections struct {
	Total             int            `json:"total"`
	Active            int            `json:"active"`
	Idle              int            `json:"idle"`
	IdleInTransaction int            `json:"idleInTransaction"`
	WaitingOnLock     int            `json:"waitingOnLock"`
	OldestXactSeconds float64        `json:"oldestXactSeconds"`
	ByInstance        map[string]int `json:"byInstance,omitempty"`
}

// Role is one role in PostgreSQL, or one declared and missing.
type Role struct {
	Name            string   `json:"name"`
	Superuser       bool     `json:"superuser"`
	Inherit         bool     `json:"inherit"`
	CreateRole      bool     `json:"createRole"`
	CreateDB        bool     `json:"createDB"`
	Login           bool     `json:"login"`
	Replication     bool     `json:"replication"`
	BypassRLS       bool     `json:"bypassRLS"`
	ConnectionLimit int      `json:"connectionLimit"`
	ValidUntil      string   `json:"validUntil,omitempty"`
	InRoles         []string `json:"inRoles"`
	Exists          bool     `json:"exists"`
	ManagedBy       string   `json:"managedBy"`
	Resource        string   `json:"resource,omitempty"`
	Drift           int      `json:"drift"`
}

// Drift is one difference between what a resource declares and what
// PostgreSQL has.
type Drift struct {
	Kind     string `json:"kind"` // database, role, extension, schema
	Database string `json:"database,omitempty"`
	Name     string `json:"name"`
	Resource string `json:"resource"`
	Problem  string `json:"problem"`
	Field    string `json:"field,omitempty"`
	Declared string `json:"declared,omitempty"`
	Actual   string `json:"actual,omitempty"`
	Note     string `json:"note,omitempty"`
}

func (d Drift) String() string {
	what := d.Kind + " " + d.Name
	if d.Database != "" {
		what += " in database " + d.Database
	}
	switch d.Problem {
	case DriftMissing:
		return what + " is declared but does not exist"
	case DriftUnexpected:
		return what + " is declared absent but exists"
	}
	return fmt.Sprintf("%s: %s is %s, declared %s", what, d.Field, orDash(d.Actual), orDash(d.Declared))
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// Inventory reads a cluster's databases, roles and connections and compares
// them with the resources that declare them.
func Inventory(ctx context.Context, c client.Reader, run Runner, opts Options) (*Report, error) {
	rep, _, _, err := inventory(ctx, c, run, opts)
	return rep, err
}

func inventory(ctx context.Context, c client.Reader, run Runner, opts Options) (*Report, []session, *target, error) {
	t, err := resolve(ctx, c, run, opts)
	if err != nil {
		return nil, nil, nil, err
	}
	srv, err := t.server(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	rep := t.report(srv)
	sessions := t.activity(ctx, rep)
	declared, err := readDeclared(ctx, c, t.cluster)
	if err != nil {
		return nil, nil, nil, err
	}

	byName := map[string]*Database{}
	for _, d := range srv.Databases {
		db := d.toDatabase()
		rep.Databases = append(rep.Databases, db)
	}
	for i := range rep.Databases {
		byName[rep.Databases[i].Name] = &rep.Databases[i]
	}
	for _, s := range sessions {
		if db := byName[s.Database]; db != nil {
			db.Connections.add(s)
		}
	}

	// Databases. byName points into rep.Databases, so declared databases
	// that are missing are collected apart and appended at the end.
	var missingDBs []Database
	for i := range declared.databases {
		d := &declared.databases[i]
		db := byName[d.Spec.Name]
		res := "Database " + d.Name
		absent := d.Spec.Ensure == cnpgv1.EnsureAbsent
		if db == nil {
			if absent {
				continue
			}
			missingDBs = append(missingDBs, Database{Name: d.Spec.Name, Owner: d.Spec.Owner, ManagedBy: ManagedDatabase, Resource: d.Name, ResourceStatus: resourceStatus(d), ConnectionLimit: -1})
			rep.Drift = append(rep.Drift, Drift{Kind: "database", Name: d.Spec.Name, Resource: res, Problem: DriftMissing, Note: d.Status.Message})
			continue
		}
		db.ManagedBy, db.Resource, db.ResourceStatus = ManagedDatabase, d.Name, resourceStatus(d)
		if absent {
			rep.Drift = append(rep.Drift, Drift{Kind: "database", Name: d.Spec.Name, Resource: res, Problem: DriftUnexpected, Note: d.Status.Message})
			continue
		}
		rep.Drift = append(rep.Drift, databaseDrift(d, db)...)
	}
	for i := range rep.Databases {
		db := &rep.Databases[i]
		if db.ManagedBy != ManagedNone {
			continue
		}
		switch {
		case systemDatabases[db.Name]:
			db.ManagedBy = ManagedSystem
		case db.Name == declared.bootstrapDB:
			db.ManagedBy = ManagedBootstrap
		}
	}
	if !opts.SkipObjects {
		rep.Drift = append(rep.Drift, t.objectDrift(ctx, rep, declared.databases, byName)...)
	}
	rep.Databases = append(rep.Databases, missingDBs...)

	// Roles.
	rolesByName := map[string]*Role{}
	for _, r := range srv.Roles {
		rep.Roles = append(rep.Roles, r.toRole())
	}
	for i := range rep.Roles {
		rolesByName[rep.Roles[i].Name] = &rep.Roles[i]
	}
	var missingRoles []Role
	for _, d := range declared.roles {
		r := rolesByName[d.cfg.Name]
		absent := d.cfg.Ensure == cnpgv1.EnsureAbsent
		if r == nil {
			if absent {
				continue
			}
			missingRoles = append(missingRoles, Role{Name: d.cfg.Name, ManagedBy: d.via, Resource: d.resource, ConnectionLimit: -1, InRoles: []string{}})
			rep.Drift = append(rep.Drift, Drift{Kind: "role", Name: d.cfg.Name, Resource: d.label(), Problem: DriftMissing, Note: d.note})
			continue
		}
		r.ManagedBy, r.Resource = d.via, d.resource
		if absent {
			rep.Drift = append(rep.Drift, Drift{Kind: "role", Name: d.cfg.Name, Resource: d.label(), Problem: DriftUnexpected, Note: d.note})
			continue
		}
		rep.Drift = append(rep.Drift, roleDrift(d, r)...)
	}
	for i := range rep.Roles {
		r := &rep.Roles[i]
		if r.ManagedBy != ManagedNone {
			continue
		}
		switch {
		case systemRoles[r.Name]:
			r.ManagedBy = ManagedSystem
		case r.Name == declared.bootstrapOwner:
			r.ManagedBy = ManagedBootstrap
		}
	}
	rep.Roles = append(rep.Roles, missingRoles...)

	countDrift(rep)
	sort.Slice(rep.Databases, func(i, j int) bool { return rep.Databases[i].Name < rep.Databases[j].Name })
	sort.Slice(rep.Roles, func(i, j int) bool { return rep.Roles[i].Name < rep.Roles[j].Name })
	if rep.Drift == nil {
		rep.Drift = []Drift{}
	}
	return rep, sessions, t, nil
}

func countDrift(rep *Report) {
	dbs, roles := map[string]int{}, map[string]int{}
	for _, d := range rep.Drift {
		switch d.Kind {
		case "role":
			roles[d.Name]++
		case "database":
			dbs[d.Name]++
		default:
			dbs[d.Database]++
		}
	}
	for i := range rep.Databases {
		rep.Databases[i].Drift = dbs[rep.Databases[i].Name]
	}
	for i := range rep.Roles {
		rep.Roles[i].Drift = roles[rep.Roles[i].Name]
	}
}

// Unmanaged returns the databases no resource declares and that PostgreSQL
// or the bootstrap did not create.
func (r *Report) Unmanaged() []Database {
	var out []Database
	for _, d := range r.Databases {
		if d.Exists && d.ManagedBy == ManagedNone {
			out = append(out, d)
		}
	}
	return out
}

var systemDatabases = map[string]bool{"postgres": true, "template0": true, "template1": true}

// systemRoles are created by PostgreSQL or by CNPG itself.
var systemRoles = map[string]bool{"postgres": true, "streaming_replica": true, "cnpg_pooler_pgbouncer": true}

func resourceStatus(d *cnpgv1.Database) string {
	switch {
	case d.Status.Applied == nil || d.Status.ObservedGeneration < d.Generation:
		return "pending"
	case *d.Status.Applied:
		return "applied"
	}
	return "failed"
}

// target is the cluster and the instance pods to read.
type target struct {
	run      Runner
	cluster  *cnpgv1.Cluster
	pod      string
	primary  string
	running  []string
	ctxName  string
	collects time.Time
}

func resolve(ctx context.Context, c client.Reader, run Runner, opts Options) (*target, error) {
	if run == nil {
		return nil, fmt.Errorf("reading PostgreSQL needs pod exec, which this connection cannot do")
	}
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: opts.Namespace, Name: opts.Cluster}, &cl); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("cluster %s/%s not found", opts.Namespace, opts.Cluster)
		}
		return nil, fmt.Errorf("reading cluster %s/%s: %w", opts.Namespace, opts.Cluster, err)
	}
	var pods corev1.PodList
	if err := c.List(ctx, &pods, client.InNamespace(opts.Namespace), client.MatchingLabels{"cnpg.io/cluster": cl.Name}); err != nil {
		return nil, fmt.Errorf("listing instances of %s: %w", cl.Name, err)
	}
	t := &target{run: run, cluster: &cl, primary: cl.Status.CurrentPrimary, collects: time.Now()}
	for _, p := range pods.Items {
		if p.DeletionTimestamp == nil && p.Status.Phase == corev1.PodRunning && p.Labels["cnpg.io/podRole"] != "pooler" && isInstance(&p) {
			t.running = append(t.running, p.Name)
		}
	}
	sort.Strings(t.running)
	t.pod = opts.Instance
	if t.pod == "" {
		t.pod = t.primary
	}
	if t.pod == "" {
		return nil, fmt.Errorf("cluster %s has no primary yet; name an instance", cl.Name)
	}
	if !contains(t.running, t.pod) {
		if opts.Instance != "" {
			return nil, fmt.Errorf("%s is not a running instance of cluster %s; running: %s", t.pod, cl.Name, orDash(strings.Join(t.running, ", ")))
		}
		return nil, fmt.Errorf("the primary %s is not running; name another instance", t.pod)
	}
	return t, nil
}

func isInstance(p *corev1.Pod) bool {
	for _, c := range p.Spec.Containers {
		if c.Name == Container {
			return true
		}
	}
	return false
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func (t *target) query(ctx context.Context, pod, database, q string, into any) error {
	out, err := t.run.Run(ctx, t.cluster.Namespace, pod, database, q)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(out, into); err != nil {
		return fmt.Errorf("reading psql output from %s: %w", pod, err)
	}
	return nil
}

type serverResult struct {
	Version        string   `json:"version"`
	InRecovery     bool     `json:"inRecovery"`
	MaxConnections int      `json:"maxConnections"`
	Databases      []pgDB   `json:"databases"`
	Roles          []pgRole `json:"roles"`
}

type pgDB struct {
	Name             string `json:"name"`
	Owner            string `json:"owner"`
	SizeBytes        *int64 `json:"sizeBytes"`
	Encoding         string `json:"encoding"`
	Collate          string `json:"collate"`
	Ctype            string `json:"ctype"`
	LocaleProvider   string `json:"localeProvider"`
	Locale           string `json:"locale"`
	ConnectionLimit  int    `json:"connectionLimit"`
	AllowConnections bool   `json:"allowConnections"`
	IsTemplate       bool   `json:"isTemplate"`
	Tablespace       string `json:"tablespace"`
	XIDAge           int64  `json:"xidAge"`
}

var providers = map[string]string{"c": "libc", "i": "icu", "b": "builtin"}

func (d pgDB) toDatabase() Database {
	p := d.LocaleProvider
	if v, ok := providers[p]; ok {
		p = v
	}
	return Database{
		Name: d.Name, Owner: d.Owner, SizeBytes: d.SizeBytes, Encoding: d.Encoding,
		Collate: d.Collate, Ctype: d.Ctype, LocaleProvider: p, Locale: d.Locale,
		ConnectionLimit: d.ConnectionLimit, AllowConnections: d.AllowConnections,
		IsTemplate: d.IsTemplate, Tablespace: d.Tablespace, XIDAge: d.XIDAge, Exists: true,
	}
}

type pgRole struct {
	Name            string   `json:"name"`
	Superuser       bool     `json:"superuser"`
	Inherit         bool     `json:"inherit"`
	CreateRole      bool     `json:"createRole"`
	CreateDB        bool     `json:"createDB"`
	Login           bool     `json:"login"`
	Replication     bool     `json:"replication"`
	BypassRLS       bool     `json:"bypassRLS"`
	ConnectionLimit int      `json:"connectionLimit"`
	ValidUntil      *string  `json:"validUntil"`
	InRoles         []string `json:"inRoles"`
}

func (r pgRole) toRole() Role {
	out := Role{
		Name: r.Name, Superuser: r.Superuser, Inherit: r.Inherit, CreateRole: r.CreateRole,
		CreateDB: r.CreateDB, Login: r.Login, Replication: r.Replication, BypassRLS: r.BypassRLS,
		ConnectionLimit: r.ConnectionLimit, InRoles: r.InRoles, Exists: true,
	}
	if r.ValidUntil != nil {
		out.ValidUntil = *r.ValidUntil
	}
	if out.InRoles == nil {
		out.InRoles = []string{}
	}
	return out
}

func (t *target) server(ctx context.Context) (*serverResult, error) {
	var srv serverResult
	if err := t.query(ctx, t.pod, "postgres", serverQuery, &srv); err != nil {
		return nil, err
	}
	return &srv, nil
}

func (t *target) report(srv *serverResult) *Report {
	return &Report{
		Namespace: t.cluster.Namespace, Cluster: t.cluster.Name, Instance: t.pod,
		Primary: !srv.InRecovery, Version: srv.Version, MaxConnections: srv.MaxConnections,
		CollectedAt: t.collects.UTC(), Databases: []Database{}, Roles: []Role{},
	}
}

// session is one row of activityQuery, tagged with its instance.
// session is a group of client connections on one instance.
type session struct {
	Instance          string  `json:"instance,omitempty"`
	Database          string  `json:"database"`
	User              string  `json:"user"`
	Application       string  `json:"application"`
	State             string  `json:"state"`
	Count             int     `json:"count"`
	WaitingOnLock     int     `json:"waitingOnLock"`
	OldestXactSeconds float64 `json:"oldestXactSeconds"`
}

func (c *Connections) add(s session) {
	c.Total += s.Count
	switch {
	case s.State == "active":
		c.Active += s.Count
	case s.State == "idle":
		c.Idle += s.Count
	case strings.HasPrefix(s.State, "idle in transaction"):
		c.IdleInTransaction += s.Count
	}
	c.WaitingOnLock += s.WaitingOnLock
	if s.OldestXactSeconds > c.OldestXactSeconds {
		c.OldestXactSeconds = s.OldestXactSeconds
	}
	if c.ByInstance == nil {
		c.ByInstance = map[string]int{}
	}
	c.ByInstance[s.Instance] += s.Count
}

// activity reads pg_stat_activity on every running instance, at most four
// at a time, and fills rep.Instances. An instance that cannot be read is
// reported, not fatal.
func (t *target) activity(ctx context.Context, rep *Report) []session {
	type result struct {
		rows []session
		err  error
	}
	res := make([]result, len(t.running))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, pod := range t.running {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var a struct {
				Sessions []session `json:"sessions"`
			}
			if err := t.query(ctx, pod, "postgres", activityQuery, &a); err != nil {
				res[i].err = err
				return
			}
			for j := range a.Sessions {
				a.Sessions[j].Instance = pod
			}
			res[i].rows = a.Sessions
		}()
	}
	wg.Wait()
	var all []session
	for i, pod := range t.running {
		in := Instance{Pod: pod, Primary: pod == t.primary}
		if err := res[i].err; err != nil {
			in.Error = err.Error()
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("connections on %s not counted: %v", pod, err))
		}
		for _, s := range res[i].rows {
			in.Connections += s.Count
		}
		all = append(all, res[i].rows...)
		rep.Instances = append(rep.Instances, in)
	}
	return all
}

// declaredRole is one role a resource declares.
type declaredRole struct {
	cfg      cnpgv1.RoleConfiguration
	via      string
	resource string
	note     string
}

func (d declaredRole) label() string {
	if d.via == ManagedRole {
		return "DatabaseRole " + d.resource
	}
	return "Cluster spec.managed.roles"
}

type declaredSet struct {
	databases      []cnpgv1.Database
	roles          []declaredRole
	bootstrapDB    string
	bootstrapOwner string
}

func readDeclared(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) (*declaredSet, error) {
	out := &declaredSet{}
	var dbs cnpgv1.DatabaseList
	if err := c.List(ctx, &dbs, client.InNamespace(cl.Namespace)); err != nil {
		if !meta.IsNoMatchError(err) {
			return nil, fmt.Errorf("listing Database resources: %w", err)
		}
	}
	for _, d := range dbs.Items {
		if d.Spec.ClusterRef.Name == cl.Name {
			out.databases = append(out.databases, d)
		}
	}
	sort.Slice(out.databases, func(i, j int) bool { return out.databases[i].Name < out.databases[j].Name })

	if m := cl.Spec.Managed; m != nil {
		for _, r := range m.Roles {
			note := ""
			if msgs := cl.Status.ManagedRolesStatus.CannotReconcile[r.Name]; len(msgs) > 0 {
				note = strings.Join(msgs, "; ")
			}
			out.roles = append(out.roles, declaredRole{cfg: r, via: ManagedClusterSpec, note: note})
		}
	}
	var drs cnpgv1.DatabaseRoleList
	if err := c.List(ctx, &drs, client.InNamespace(cl.Namespace)); err != nil {
		if !meta.IsNoMatchError(err) && !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("listing DatabaseRole resources: %w", err)
		}
	}
	for _, r := range drs.Items {
		if r.Spec.ClusterRef.Name == cl.Name {
			out.roles = append(out.roles, declaredRole{cfg: r.Spec.RoleConfiguration, via: ManagedRole, resource: r.Name, note: r.Status.Message})
		}
	}

	if b := cl.Spec.Bootstrap; b != nil {
		switch {
		case b.InitDB != nil:
			out.bootstrapDB, out.bootstrapOwner = b.InitDB.Database, b.InitDB.Owner
		case b.Recovery != nil:
			out.bootstrapDB, out.bootstrapOwner = b.Recovery.Database, b.Recovery.Owner
		case b.PgBaseBackup != nil:
			out.bootstrapDB, out.bootstrapOwner = b.PgBaseBackup.Database, b.PgBaseBackup.Owner
		}
	}
	if out.bootstrapDB == "" {
		out.bootstrapDB = "app"
	}
	if out.bootstrapOwner == "" {
		out.bootstrapOwner = out.bootstrapDB
	}
	return out, nil
}
