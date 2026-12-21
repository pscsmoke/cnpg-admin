// Package database manages PostgreSQL databases through CloudNativePG
// Database resources (postgresql.cnpg.io/v1 Database).
//
// cnpg-admin never runs SQL: it writes Database resources and the operator
// creates, changes and drops the databases. Dropping a database is done the
// way CNPG documents it: the resource's databaseReclaimPolicy is set to
// "delete" and the resource is deleted, so the operator drops the database
// before it lets the resource go.
package database

import (
	"context"
	"errors"
	"fmt"
	"sort"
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

// LabelManagedBy marks resources cnpg-admin created.
const LabelManagedBy = "app.kubernetes.io/managed-by"

// ManagedBy is the value of LabelManagedBy.
const ManagedBy = "cnpg-admin"

// Summary is one Database resource.
type Summary struct {
	Context    string   `json:"context,omitempty"`
	Namespace  string   `json:"namespace"`
	Resource   string   `json:"resource"`
	Cluster    string   `json:"cluster"`
	Name       string   `json:"name"`
	Owner      string   `json:"owner"`
	Ensure     string   `json:"ensure"`
	Reclaim    string   `json:"reclaimPolicy"`
	Status     string   `json:"status"`
	Message    string   `json:"message,omitempty"`
	Extensions []string `json:"extensions,omitempty"`
	Schemas    []string `json:"schemas,omitempty"`
	// Grants are the declared database and schema permissions (CNPG 1.31+).
	Grants  []Grant   `json:"grants,omitempty"`
	Created time.Time `json:"created"`
}

// Status values.
const (
	StatusApplied = "applied"
	StatusPending = "pending"
	StatusFailed  = "failed"
)

// ListOptions narrows a list. Empty Namespace means every namespace, empty
// Cluster every cluster.
type ListOptions struct {
	Namespace string
	Cluster   string
}

// List returns Database resources sorted by namespace, cluster and name.
func List(ctx context.Context, c client.Reader, opts ListOptions) ([]Summary, error) {
	items, err := list(ctx, c, opts)
	if err != nil {
		return nil, err
	}
	out := make([]Summary, 0, len(items))
	for i := range items {
		out = append(out, Summarize(&items[i]))
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.Cluster != b.Cluster {
			return a.Cluster < b.Cluster
		}
		return a.Name < b.Name
	})
	return out, nil
}

func list(ctx context.Context, c client.Reader, opts ListOptions) ([]cnpgv1.Database, error) {
	var l cnpgv1.DatabaseList
	var lo []client.ListOption
	if opts.Namespace != "" {
		lo = append(lo, client.InNamespace(opts.Namespace))
	}
	if err := c.List(ctx, &l, lo...); err != nil {
		return nil, fmt.Errorf("listing Database resources: %w", err)
	}
	if opts.Cluster == "" {
		return l.Items, nil
	}
	out := l.Items[:0]
	for _, d := range l.Items {
		if d.Spec.ClusterRef.Name == opts.Cluster {
			out = append(out, d)
		}
	}
	return out, nil
}

// Summarize turns one Database into a Summary.
func Summarize(d *cnpgv1.Database) Summary {
	s := Summary{
		Namespace: d.Namespace,
		Resource:  d.Name,
		Cluster:   d.Spec.ClusterRef.Name,
		Name:      d.Spec.Name,
		Owner:     d.Spec.Owner,
		Ensure:    string(d.Spec.Ensure),
		Reclaim:   string(d.Spec.ReclaimPolicy),
		Message:   d.Status.Message,
		Created:   d.CreationTimestamp.Time,
	}
	if s.Ensure == "" {
		s.Ensure = string(cnpgv1.EnsurePresent)
	}
	if s.Reclaim == "" {
		s.Reclaim = string(cnpgv1.DatabaseReclaimRetain)
	}
	s.Status = status(d.Status.Applied, d.Status.ObservedGeneration, d.Generation)
	s.Grants = Grants(d)
	for _, e := range d.Spec.Extensions {
		if e.Ensure != cnpgv1.EnsureAbsent {
			s.Extensions = append(s.Extensions, e.Name)
		}
	}
	for _, sc := range d.Spec.Schemas {
		if sc.Ensure != cnpgv1.EnsureAbsent {
			s.Schemas = append(s.Schemas, sc.Name)
		}
	}
	return s
}

// status turns the operator's applied flag into a word. A resource changed
// since the operator last looked is pending, whatever it said before.
func status(applied *bool, observed, generation int64) string {
	switch {
	case applied == nil || observed < generation:
		return StatusPending
	case *applied:
		return StatusApplied
	}
	return StatusFailed
}

// Find returns the Database resource that manages database name on cluster.
// name is the PostgreSQL name; the resource's own name is accepted too.
func Find(ctx context.Context, c client.Reader, namespace, cluster, name string) (*cnpgv1.Database, error) {
	items, err := list(ctx, c, ListOptions{Namespace: namespace, Cluster: cluster})
	if err != nil {
		return nil, err
	}
	var byResource *cnpgv1.Database
	for i := range items {
		d := &items[i]
		if d.Spec.Name == name {
			return d, nil
		}
		if d.Name == name {
			byResource = d
		}
	}
	if byResource != nil {
		return byResource, nil
	}
	return nil, fmt.Errorf("no Database resource for database %q on cluster %s/%s; cnpg-admin only manages databases declared as Database resources", name, namespace, cluster)
}

// CreateRequest describes a database to create.
type CreateRequest struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	// Name is the database name in PostgreSQL.
	Name  string `json:"name"`
	Owner string `json:"owner"`
	// ResourceName is the Database resource's name. Empty means "<cluster>-<name>".
	ResourceName string `json:"resourceName,omitempty"`

	Template        string   `json:"template,omitempty"`
	Encoding        string   `json:"encoding,omitempty"`
	Locale          string   `json:"locale,omitempty"`
	LocaleProvider  string   `json:"localeProvider,omitempty"`
	Tablespace      string   `json:"tablespace,omitempty"`
	ConnectionLimit *int     `json:"connectionLimit,omitempty"`
	Extensions      []string `json:"extensions,omitempty"`
	Schemas         []string `json:"schemas,omitempty"`
	// Reclaim is what happens to the database when the resource is deleted:
	// "retain" (default) keeps it, "delete" drops it.
	Reclaim string `json:"reclaimPolicy,omitempty"`
}

var reserved = map[string]bool{"postgres": true, "template0": true, "template1": true}

// PlanCreate checks the request against the cluster and returns the change.
// It reads but writes nothing.
func PlanCreate(ctx context.Context, c client.Reader, req CreateRequest) (*change.Plan, error) {
	if req.Namespace == "" || req.Cluster == "" {
		return nil, errors.New("namespace and cluster are required")
	}
	if err := pgname.Check("database", req.Name); err != nil {
		return nil, err
	}
	if reserved[req.Name] {
		return nil, fmt.Errorf("database %q is managed by PostgreSQL itself", req.Name)
	}
	if req.Owner == "" {
		return nil, errors.New("an owner role is required (--owner); CNPG creates the database owned by it")
	}
	if err := pgname.Check("owner role", req.Owner); err != nil {
		return nil, err
	}
	reclaim := cnpgv1.DatabaseReclaimPolicy(req.Reclaim)
	switch reclaim {
	case "":
		reclaim = cnpgv1.DatabaseReclaimRetain
	case cnpgv1.DatabaseReclaimRetain, cnpgv1.DatabaseReclaimDelete:
	default:
		return nil, fmt.Errorf("reclaim policy %q: want retain or delete", req.Reclaim)
	}
	res := req.ResourceName
	var err error
	if res == "" {
		if res, err = pgname.ResourceName(req.Cluster, req.Name); err != nil {
			return nil, err
		}
	} else if err := pgname.CheckResourceName(res); err != nil {
		return nil, err
	}

	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	existing, err := list(ctx, c, ListOptions{Namespace: req.Namespace, Cluster: req.Cluster})
	if err != nil {
		return nil, err
	}
	for _, d := range existing {
		if d.Spec.Name == req.Name {
			return nil, fmt.Errorf("database %q on cluster %s is already declared by Database %s", req.Name, req.Cluster, d.Name)
		}
	}
	var other cnpgv1.Database
	switch err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: res}, &other); {
	case err == nil:
		return nil, fmt.Errorf("a Database resource named %s already exists (for %q on cluster %s); pass another --resource-name", res, other.Spec.Name, other.Spec.ClusterRef.Name)
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("checking for Database %s: %w", res, err)
	}

	d := &cnpgv1.Database{
		TypeMeta: metav1.TypeMeta{APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "Database"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: req.Namespace, Name: res,
			Labels: map[string]string{LabelManagedBy: ManagedBy},
		},
		Spec: cnpgv1.DatabaseSpec{
			ClusterRef:      corev1.LocalObjectReference{Name: req.Cluster},
			Ensure:          cnpgv1.EnsurePresent,
			Name:            req.Name,
			Owner:           req.Owner,
			Template:        req.Template,
			Encoding:        req.Encoding,
			Locale:          req.Locale,
			LocaleProvider:  req.LocaleProvider,
			Tablespace:      req.Tablespace,
			ConnectionLimit: req.ConnectionLimit,
			ReclaimPolicy:   reclaim,
		},
	}
	for _, e := range clean(req.Extensions) {
		d.Spec.Extensions = append(d.Spec.Extensions, cnpgv1.ExtensionSpec{DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: e, Ensure: cnpgv1.EnsurePresent}})
	}
	for _, s := range clean(req.Schemas) {
		d.Spec.Schemas = append(d.Spec.Schemas, cnpgv1.SchemaSpec{DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: s, Ensure: cnpgv1.EnsurePresent}, Owner: req.Owner})
	}

	console := false
	if hasConsole(cl) {
		if console, _ = needsConnectGrant(ctx, c, req.Namespace); console {
			grantConnect(d)
		}
	}

	p := &change.Plan{Action: "database.create", Target: change.Target{Namespace: req.Namespace, Cluster: req.Cluster}, Title: fmt.Sprintf("Create database %s on cluster %s/%s", req.Name, req.Namespace, req.Cluster)}
	p.Add("Database", req.Name)
	p.Add("Owner", req.Owner)
	p.Add("Cluster", req.Namespace+"/"+req.Cluster)
	p.Add("Resource", "Database "+res)
	if len(d.Spec.Extensions) > 0 {
		p.Add("Extensions", strings.Join(clean(req.Extensions), ", "))
	}
	if len(d.Spec.Schemas) > 0 {
		p.Add("Schemas", strings.Join(clean(req.Schemas), ", ")+" (owned by "+req.Owner+")")
	}
	if console {
		p.Add("Console", ConsoleRole+" may connect, for the read-only query console")
	}
	p.Add("On delete", reclaimWords(reclaim))
	if !roleDeclared(ctx, c, cl, req.Owner) {
		p.Warnings = append(p.Warnings, fmt.Sprintf("role %q is not declared on the cluster (managed roles, DatabaseRole or the bootstrap owner); the operator cannot create the database until the role exists", req.Owner))
	}
	p.Steps = []change.Step{{Verb: change.Create, Kind: "Database", Object: d, Why: "declare the database; the operator creates it"}}
	p.Manifests = []any{manifest(d)}
	return p, nil
}

func reclaimWords(r cnpgv1.DatabaseReclaimPolicy) string {
	if r == cnpgv1.DatabaseReclaimDelete {
		return "delete (deleting the resource drops the database)"
	}
	return "retain (deleting the resource leaves the database in place)"
}

// DropRequest describes a database to drop.
type DropRequest struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	Name      string `json:"name"`
	// KeepData deletes only the Database resource and leaves the database in
	// PostgreSQL, unmanaged.
	KeepData bool `json:"keepData,omitempty"`
}

// PlanDrop returns the change that drops a database. It writes nothing.
func PlanDrop(ctx context.Context, c client.Reader, req DropRequest) (*change.Plan, error) {
	d, err := Find(ctx, c, req.Namespace, req.Cluster, req.Name)
	if err != nil {
		return nil, err
	}
	p := &change.Plan{Action: "database.drop", Target: change.Target{Namespace: d.Namespace, Cluster: d.Spec.ClusterRef.Name}, Confirm: d.Spec.Name}
	p.Add("Database", d.Spec.Name)
	p.Add("Cluster", d.Namespace+"/"+d.Spec.ClusterRef.Name)
	p.Add("Resource", "Database "+d.Name)
	p.Add("Owner", d.Spec.Owner)

	want := cnpgv1.DatabaseReclaimDelete
	if req.KeepData {
		want = cnpgv1.DatabaseReclaimRetain
		p.Title = fmt.Sprintf("Stop managing database %s on cluster %s/%s (the data stays)", d.Spec.Name, d.Namespace, d.Spec.ClusterRef.Name)
		p.Add("Effect", "deletes the Database resource only; the database stays in PostgreSQL, no longer managed")
	} else {
		p.Destructive = true
		p.Title = fmt.Sprintf("Drop database %s on cluster %s/%s", d.Spec.Name, d.Namespace, d.Spec.ClusterRef.Name)
		p.Add("Effect", "the operator runs DROP DATABASE; every object and row in it is lost")
		p.Warnings = append(p.Warnings, "Dropping cannot be undone except by restoring a backup. PostgreSQL refuses to drop a database with open connections; the operator retries until they close.")
	}
	if d.Spec.Ensure == cnpgv1.EnsureAbsent {
		p.Warnings = append(p.Warnings, "the resource already says ensure: absent, so the database should already be gone; this removes the resource")
	}
	if cl, err := getCluster(ctx, c, d.Namespace, d.Spec.ClusterRef.Name); err == nil {
		if b := cl.Spec.Bootstrap; b != nil && b.InitDB != nil && bootstrapDB(b.InitDB) == d.Spec.Name {
			p.Warnings = append(p.Warnings, fmt.Sprintf("%q is the cluster's bootstrap database; its app Secret and applications may still point at it", d.Spec.Name))
		}
	}

	cur := d.Spec.ReclaimPolicy
	if cur == "" {
		cur = cnpgv1.DatabaseReclaimRetain
	}
	if cur != want {
		patched := d.DeepCopy()
		patched.Spec.ReclaimPolicy = want
		p.Steps = append(p.Steps, change.Step{
			Verb: change.Patch, Kind: "Database", Object: patched,
			Patch: client.MergeFromWithOptions(d, client.MergeFromWithOptimisticLock{}),
			Why:   "set databaseReclaimPolicy: " + string(want),
		})
	}
	p.Steps = append(p.Steps, change.Step{Verb: change.Delete, Kind: "Database", Object: d.DeepCopy(), Why: "delete the resource"})
	return p, nil
}

func bootstrapDB(i *cnpgv1.BootstrapInitDB) string {
	if i.Database == "" {
		return "app"
	}
	return i.Database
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

// roleDeclared is a best-effort check that a role will exist. It returns
// true when it cannot tell, so a missing permission never blocks a create.
func roleDeclared(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster, role string) bool {
	if role == "postgres" {
		return true
	}
	if b := cl.Spec.Bootstrap; b != nil && b.InitDB != nil {
		owner := b.InitDB.Owner
		if owner == "" {
			owner = bootstrapDB(b.InitDB)
		}
		if owner == role {
			return true
		}
	}
	if m := cl.Spec.Managed; m != nil {
		for _, r := range m.Roles {
			if r.Name == role && r.Ensure != cnpgv1.EnsureAbsent {
				return true
			}
		}
	}
	var roles cnpgv1.DatabaseRoleList
	if err := c.List(ctx, &roles, client.InNamespace(cl.Namespace)); err != nil {
		return true
	}
	for _, r := range roles.Items {
		if r.Spec.ClusterRef.Name == cl.Name && r.Spec.Name == role {
			return true
		}
	}
	return false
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

// Manifest is a resource as an applyable object, without status.
type Manifest struct {
	APIVersion string              `json:"apiVersion"`
	Kind       string              `json:"kind"`
	Metadata   ManifestMeta        `json:"metadata"`
	Spec       cnpgv1.DatabaseSpec `json:"spec"`
}

// ManifestMeta is the part of ObjectMeta a new object carries.
type ManifestMeta struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace"`
	Labels    map[string]string `json:"labels,omitempty"`
}

func manifest(d *cnpgv1.Database) Manifest {
	return Manifest{
		APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "Database",
		Metadata: ManifestMeta{Name: d.Name, Namespace: d.Namespace, Labels: d.Labels},
		Spec:     d.Spec,
	}
}
