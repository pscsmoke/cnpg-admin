// Package replication manages PostgreSQL logical replication through
// CloudNativePG Publication and Subscription resources
// (postgresql.cnpg.io/v1, CNPG 1.25+).
//
// cnpg-admin never runs SQL: it writes the resources and the operator runs
// CREATE/DROP PUBLICATION and SUBSCRIPTION. A subscription reaches its
// publisher through an entry of the subscriber Cluster's externalClusters,
// which this package can add for a publisher that is itself a CNPG cluster.
//
// What the resources cannot do, this package says rather than hides: the
// table definitions must exist on the subscriber before it subscribes, and
// sequence values are not replicated (the kubectl cnpg plugin's
// "subscription sync-sequences" runs SQL to copy them).
package replication

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

// LabelManagedBy and ManagedBy mark resources cnpg-admin created.
const (
	LabelManagedBy = "app.kubernetes.io/managed-by"
	ManagedBy      = "cnpg-admin"
)

// Status values, as for Database resources.
const (
	StatusApplied = "applied"
	StatusPending = "pending"
	StatusFailed  = "failed"
)

// Publication is one Publication resource as the interfaces show it.
type Publication struct {
	Context   string `json:"context,omitempty"`
	Namespace string `json:"namespace"`
	Resource  string `json:"resource"`
	Cluster   string `json:"cluster"`
	Name      string `json:"name"`
	Database  string `json:"database"`
	AllTables bool   `json:"allTables"`
	// Tables are "schema.table" with "(col, …)" when only some columns are
	// published, and "only " first when descendants are left out.
	Tables     []string          `json:"tables,omitempty"`
	Schemas    []string          `json:"schemas,omitempty"`
	Parameters map[string]string `json:"parameters,omitempty"`
	Reclaim    string            `json:"reclaimPolicy"`
	Status     string            `json:"status"`
	Message    string            `json:"message,omitempty"`
	Created    time.Time         `json:"created"`
}

// Target is the publication's target in words.
func (p Publication) Target() string {
	if p.AllTables {
		return "all tables"
	}
	var parts []string
	for _, s := range p.Schemas {
		parts = append(parts, "schema "+s)
	}
	parts = append(parts, p.Tables...)
	return strings.Join(parts, ", ")
}

// Subscription is one Subscription resource as the interfaces show it.
type Subscription struct {
	Context   string `json:"context,omitempty"`
	Namespace string `json:"namespace"`
	Resource  string `json:"resource"`
	Cluster   string `json:"cluster"`
	Name      string `json:"name"`
	Database  string `json:"database"`
	// Publication is the publication's name on the publisher, in
	// PublicationDB (empty: the database the source connects to).
	Publication   string `json:"publication"`
	PublicationDB string `json:"publicationDatabase,omitempty"`
	// Source is the subscriber cluster's externalClusters entry; SourceHost
	// is its host connection parameter, when the entry exists.
	Source     string            `json:"source"`
	SourceHost string            `json:"sourceHost,omitempty"`
	Parameters map[string]string `json:"parameters,omitempty"`
	Reclaim    string            `json:"reclaimPolicy"`
	Status     string            `json:"status"`
	Message    string            `json:"message,omitempty"`
	Created    time.Time         `json:"created"`
}

// Source is one externalClusters entry a subscription can use. Secrets are
// named, never read.
type Source struct {
	Name     string `json:"name"`
	Host     string `json:"host,omitempty"`
	Port     string `json:"port,omitempty"`
	Database string `json:"database,omitempty"`
	User     string `json:"user,omitempty"`
	// PasswordSecret is "secret/key", empty when no password is set.
	PasswordSecret string `json:"passwordSecret,omitempty"`
	// TLS is true when client certificates are configured.
	TLS bool `json:"tls"`
}

// Overview is a cluster's logical replication: what it publishes, what it
// subscribes to, and what it can subscribe from.
type Overview struct {
	Publications  []Publication  `json:"publications"`
	Subscriptions []Subscription `json:"subscriptions"`
	Sources       []Source       `json:"sources"`
	// Databases are the databases publications and subscriptions can be
	// declared in: the bootstrap database and every Database resource.
	Databases []string `json:"databases"`
	// WALLevel is the cluster's wal_level; CNPG's default is logical.
	WALLevel string `json:"walLevel"`
	// Replica is true for a replica cluster, which cannot publish or
	// subscribe until it is promoted.
	Replica bool `json:"replica"`
	// SlotSync is true when the operator keeps logical replication slots
	// on the replicas, so subscribers survive a failover.
	SlotSync bool `json:"slotSync"`
	// Notes say what the resources cannot do.
	Notes []string `json:"notes,omitempty"`
}

// Notes that apply to every cluster.
var notes = []string{
	"Subscribers need the tables already: logical replication copies rows, not table definitions.",
	"Sequence values are not replicated. Before switching writers to a subscriber, copy them (the kubectl cnpg plugin's \"subscription sync-sequences\" does this with SQL).",
}

// ListOptions narrows a list. Empty fields match everything.
type ListOptions struct {
	Namespace string
	Cluster   string
}

// ListPublications returns Publication resources by namespace, cluster and name.
func ListPublications(ctx context.Context, c client.Reader, kubeContext string, opts ListOptions) ([]Publication, error) {
	items, err := publications(ctx, c, opts)
	if err != nil {
		return nil, err
	}
	out := make([]Publication, 0, len(items))
	for i := range items {
		p := SummarizePublication(&items[i])
		p.Context = kubeContext
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		return less(out[i].Namespace, out[i].Cluster, out[i].Name, out[j].Namespace, out[j].Cluster, out[j].Name)
	})
	return out, nil
}

// ListSubscriptions returns Subscription resources by namespace, cluster and
// name, with each source's host when its cluster can be read.
func ListSubscriptions(ctx context.Context, c client.Reader, kubeContext string, opts ListOptions) ([]Subscription, error) {
	items, err := subscriptions(ctx, c, opts)
	if err != nil {
		return nil, err
	}
	clusters := map[types.NamespacedName]*cnpgv1.Cluster{}
	out := make([]Subscription, 0, len(items))
	for i := range items {
		s := SummarizeSubscription(&items[i])
		s.Context = kubeContext
		key := types.NamespacedName{Namespace: s.Namespace, Name: s.Cluster}
		cl, seen := clusters[key]
		if !seen {
			var got cnpgv1.Cluster
			if c.Get(ctx, key, &got) == nil {
				cl = &got
			}
			clusters[key] = cl
		}
		if cl != nil {
			if ec := externalCluster(cl, s.Source); ec != nil {
				s.SourceHost = ec.ConnectionParameters["host"]
			}
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		return less(out[i].Namespace, out[i].Cluster, out[i].Name, out[j].Namespace, out[j].Cluster, out[j].Name)
	})
	return out, nil
}

func less(an, ac, a, bn, bc, b string) bool {
	if an != bn {
		return an < bn
	}
	if ac != bc {
		return ac < bc
	}
	return a < b
}

// Get returns a cluster's whole logical replication picture.
func Get(ctx context.Context, c client.Reader, kubeContext, namespace, cluster string) (*Overview, error) {
	cl, err := getCluster(ctx, c, namespace, cluster)
	if err != nil {
		return nil, err
	}
	opts := ListOptions{Namespace: namespace, Cluster: cluster}
	pubs, err := ListPublications(ctx, c, kubeContext, opts)
	if err != nil {
		return nil, err
	}
	subs, err := ListSubscriptions(ctx, c, kubeContext, opts)
	if err != nil {
		return nil, err
	}
	o := &Overview{Publications: pubs, Subscriptions: subs, Sources: Sources(cl), WALLevel: walLevel(cl), Replica: isReplica(cl), Notes: notes}
	if rs := cl.Spec.ReplicationSlots; rs != nil && rs.HighAvailability != nil {
		ha := rs.HighAvailability
		o.SlotSync = (ha.Enabled == nil || *ha.Enabled) && ha.SynchronizeLogicalDecoding
	}
	o.Databases = databases(ctx, c, cl)
	return o, nil
}

// Sources lists a cluster's externalClusters entries that have connection
// parameters, the ones a subscription can connect through.
func Sources(cl *cnpgv1.Cluster) []Source {
	out := []Source{}
	for _, ec := range cl.Spec.ExternalClusters {
		if len(ec.ConnectionParameters) == 0 {
			continue // an object store only, for restore or replica clusters
		}
		s := Source{
			Name: ec.Name, Host: ec.ConnectionParameters["host"], Port: ec.ConnectionParameters["port"],
			Database: ec.ConnectionParameters["dbname"], User: ec.ConnectionParameters["user"],
			TLS: ec.SSLCert != nil || ec.SSLKey != nil,
		}
		if ec.Password != nil {
			s.PasswordSecret = ec.Password.Name + "/" + ec.Password.Key
		}
		out = append(out, s)
	}
	return out
}

func walLevel(cl *cnpgv1.Cluster) string {
	if v := cl.Spec.PostgresConfiguration.Parameters["wal_level"]; v != "" {
		return v
	}
	return "logical"
}

// databases lists the database names on the cluster cnpg-admin knows of.
func databases(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) []string {
	set := map[string]bool{}
	if b := bootstrapDB(cl); b != "" {
		set[b] = true
	}
	var l cnpgv1.DatabaseList
	if c.List(ctx, &l, client.InNamespace(cl.Namespace)) == nil {
		for _, d := range l.Items {
			if d.Spec.ClusterRef.Name == cl.Name && d.Spec.Ensure != cnpgv1.EnsureAbsent {
				set[d.Spec.Name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// bootstrapDB is the database initdb created, "" when the cluster was not
// bootstrapped by initdb.
func bootstrapDB(cl *cnpgv1.Cluster) string {
	b := cl.Spec.Bootstrap
	switch {
	case b == nil:
		return "app" // CNPG's default bootstrap is initdb of app
	case b.InitDB != nil:
		if b.InitDB.Database == "" {
			return "app"
		}
		return b.InitDB.Database
	case b.PgBaseBackup != nil:
		return b.PgBaseBackup.Database
	case b.Recovery != nil:
		return b.Recovery.Database
	}
	return ""
}

func publications(ctx context.Context, c client.Reader, opts ListOptions) ([]cnpgv1.Publication, error) {
	var l cnpgv1.PublicationList
	var lo []client.ListOption
	if opts.Namespace != "" {
		lo = append(lo, client.InNamespace(opts.Namespace))
	}
	if err := c.List(ctx, &l, lo...); err != nil {
		return nil, fmt.Errorf("listing Publication resources: %w", explainMissing(err))
	}
	out := l.Items[:0]
	for _, p := range l.Items {
		if opts.Cluster == "" || p.Spec.ClusterRef.Name == opts.Cluster {
			out = append(out, p)
		}
	}
	return out, nil
}

func subscriptions(ctx context.Context, c client.Reader, opts ListOptions) ([]cnpgv1.Subscription, error) {
	var l cnpgv1.SubscriptionList
	var lo []client.ListOption
	if opts.Namespace != "" {
		lo = append(lo, client.InNamespace(opts.Namespace))
	}
	if err := c.List(ctx, &l, lo...); err != nil {
		return nil, fmt.Errorf("listing Subscription resources: %w", explainMissing(err))
	}
	out := l.Items[:0]
	for _, s := range l.Items {
		if opts.Cluster == "" || s.Spec.ClusterRef.Name == opts.Cluster {
			out = append(out, s)
		}
	}
	return out, nil
}

// explainMissing turns "no matches for kind" into advice: the CRDs came
// with CNPG 1.25.
func explainMissing(err error) error {
	if err != nil && (strings.Contains(err.Error(), "no matches for kind") || strings.Contains(err.Error(), "the server could not find the requested resource")) {
		return fmt.Errorf("%w (Publication and Subscription resources need CloudNativePG 1.25 or later)", err)
	}
	return err
}

// SummarizePublication turns one Publication into a Publication summary.
func SummarizePublication(p *cnpgv1.Publication) Publication {
	s := Publication{
		Namespace: p.Namespace, Resource: p.Name, Cluster: p.Spec.ClusterRef.Name,
		Name: p.Spec.Name, Database: p.Spec.DBName, AllTables: p.Spec.Target.AllTables,
		Parameters: p.Spec.Parameters, Reclaim: string(p.Spec.ReclaimPolicy),
		Status:  status(p.Status.Applied, p.Status.ObservedGeneration, p.Generation),
		Message: p.Status.Message, Created: p.CreationTimestamp.Time,
	}
	if s.Reclaim == "" {
		s.Reclaim = string(cnpgv1.PublicationReclaimRetain)
	}
	for _, o := range p.Spec.Target.Objects {
		if o.TablesInSchema != "" {
			s.Schemas = append(s.Schemas, o.TablesInSchema)
		}
		if t := o.Table; t != nil {
			s.Tables = append(s.Tables, FormatTable(*t))
		}
	}
	return s
}

// SummarizeSubscription turns one Subscription into a Subscription summary.
func SummarizeSubscription(sub *cnpgv1.Subscription) Subscription {
	s := Subscription{
		Namespace: sub.Namespace, Resource: sub.Name, Cluster: sub.Spec.ClusterRef.Name,
		Name: sub.Spec.Name, Database: sub.Spec.DBName, Publication: sub.Spec.PublicationName,
		PublicationDB: sub.Spec.PublicationDBName, Source: sub.Spec.ExternalClusterName,
		Parameters: sub.Spec.Parameters, Reclaim: string(sub.Spec.ReclaimPolicy),
		Status:  status(sub.Status.Applied, sub.Status.ObservedGeneration, sub.Generation),
		Message: sub.Status.Message, Created: sub.CreationTimestamp.Time,
	}
	if s.Reclaim == "" {
		s.Reclaim = string(cnpgv1.SubscriptionReclaimRetain)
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

// FormatTable writes a publication table as "[only ]schema.table[(a, b)]".
func FormatTable(t cnpgv1.PublicationTargetTable) string {
	s := t.Name
	if t.Schema != "" {
		s = t.Schema + "." + s
	}
	if len(t.Columns) > 0 {
		s += "(" + strings.Join(t.Columns, ", ") + ")"
	}
	if t.Only {
		s = "only " + s
	}
	return s
}

// ParseTable reads "[only ]schema.table[(a, b)]" or "table". Names are
// taken as written; quoting is the operator's job.
func ParseTable(s string) (cnpgv1.PublicationTargetTable, error) {
	var t cnpgv1.PublicationTargetTable
	in := strings.TrimSpace(s)
	if rest, ok := strings.CutPrefix(strings.ToLower(in), "only "); ok {
		t.Only = true
		in = strings.TrimSpace(in[len(in)-len(rest):])
	}
	if i := strings.IndexByte(in, '('); i >= 0 {
		if !strings.HasSuffix(in, ")") {
			return t, fmt.Errorf("table %q: a column list ends with )", s)
		}
		for _, col := range strings.Split(in[i+1:len(in)-1], ",") {
			col = strings.TrimSpace(col)
			if err := pgname.Check("column", col); err != nil {
				return t, fmt.Errorf("table %q: %w", s, err)
			}
			t.Columns = append(t.Columns, col)
		}
		in = strings.TrimSpace(in[:i])
	}
	if schema, name, ok := strings.Cut(in, "."); ok {
		t.Schema, t.Name = schema, name
		if err := pgname.Check("schema", schema); err != nil {
			return t, fmt.Errorf("table %q: %w", s, err)
		}
	} else {
		t.Name = in
	}
	if err := pgname.Check("table", t.Name); err != nil {
		return t, fmt.Errorf("table %q: %w", s, err)
	}
	if strings.Contains(t.Name, ".") {
		return t, fmt.Errorf("table %q: write schema.table", s)
	}
	return t, nil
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

// checkResource picks the resource name and checks it is free.
func checkResource(ctx context.Context, c client.Reader, obj client.Object, ns, given, cluster, name string) (string, error) {
	res := given
	var err error
	if res == "" {
		if res, err = pgname.ResourceName(cluster, name); err != nil {
			return "", err
		}
	} else if err := pgname.CheckResourceName(res); err != nil {
		return "", err
	}
	switch err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: res}, obj); {
	case err == nil:
		return "", fmt.Errorf("a %s resource named %s already exists; pass another --resource-name", kindOf(obj), res)
	case !apierrors.IsNotFound(err):
		return "", fmt.Errorf("checking for %s %s: %w", kindOf(obj), res, explainMissing(err))
	}
	return res, nil
}

func kindOf(obj client.Object) string {
	switch obj.(type) {
	case *cnpgv1.Publication:
		return "Publication"
	case *cnpgv1.Subscription:
		return "Subscription"
	}
	return "resource"
}

func cleanParams(in map[string]string) (map[string]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		k = strings.TrimSpace(k)
		if k == "" {
			return nil, errors.New("a parameter has no name")
		}
		out[k] = strings.TrimSpace(v)
	}
	return out, nil
}

func paramWords(m map[string]string) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, ", ")
}

func clusterWarnings(cl *cnpgv1.Cluster, what string) []string {
	var w []string
	if isReplica(cl) {
		w = append(w, fmt.Sprintf("cluster %s is a replica cluster: it is read-only, so the operator cannot create the %s until it is promoted", cl.Name, what))
	}
	return w
}

// isReplica is true for a replica cluster: replica.enabled, or a
// distributed topology whose primary is another cluster.
func isReplica(cl *cnpgv1.Cluster) bool {
	r := cl.Spec.ReplicaCluster
	if r == nil {
		return false
	}
	if r.Enabled != nil {
		return *r.Enabled
	}
	self := r.Self
	if self == "" {
		self = cl.Name
	}
	return r.Primary != "" && r.Primary != self
}

func externalCluster(cl *cnpgv1.Cluster, name string) *cnpgv1.ExternalCluster {
	for i := range cl.Spec.ExternalClusters {
		if cl.Spec.ExternalClusters[i].Name == name {
			return &cl.Spec.ExternalClusters[i]
		}
	}
	return nil
}

// local is a LocalObjectReference to a cluster.
func local(name string) corev1.LocalObjectReference { return corev1.LocalObjectReference{Name: name} }

// Plan helpers shared by publications and subscriptions.

func reclaimWords(del bool, kind string) string {
	if del {
		return fmt.Sprintf("delete (deleting the resource drops the %s)", kind)
	}
	return fmt.Sprintf("retain (deleting the resource leaves the %s in place)", kind)
}

func checkReclaim(r string) (bool, error) {
	switch r {
	case "", "retain":
		return false, nil
	case "delete":
		return true, nil
	}
	return false, fmt.Errorf("reclaim policy %q: want retain or delete", r)
}
