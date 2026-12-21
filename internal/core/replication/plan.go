package replication

import (
	"context"
	"errors"
	"fmt"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

// PublicationRequest describes a publication to create.
type PublicationRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Name is the publication's name in PostgreSQL.
	Name string `json:"name"`
	// Database holds the published tables. Empty means the cluster's
	// bootstrap database.
	Database string `json:"database,omitempty"`
	// AllTables publishes every table, now and future (FOR ALL TABLES).
	AllTables bool `json:"allTables,omitempty"`
	// Tables are "[only ]schema.table[(col, …)]".
	Tables []string `json:"tables,omitempty"`
	// Schemas publish every table in each schema (FOR TABLES IN SCHEMA).
	Schemas []string `json:"schemas,omitempty"`
	// Parameters go in the WITH clause, such as publish=insert,update.
	Parameters   map[string]string `json:"parameters,omitempty"`
	ResourceName string            `json:"resourceName,omitempty"`
	// Reclaim is "retain" (default) or "delete".
	Reclaim string `json:"reclaimPolicy,omitempty"`
}

// PlanPublication checks the request against the cluster and returns the
// change. It reads but writes nothing.
func PlanPublication(ctx context.Context, c client.Reader, req PublicationRequest) (*change.Plan, error) {
	if req.Namespace == "" || req.Cluster == "" {
		return nil, errors.New("namespace and cluster are required")
	}
	if err := pgname.Check("publication", req.Name); err != nil {
		return nil, err
	}
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	dbName, err := pickDatabase(cl, req.Database)
	if err != nil {
		return nil, err
	}
	target := cnpgv1.PublicationTarget{AllTables: req.AllTables}
	var schemas, tables []string
	for _, s := range clean(req.Schemas) {
		if err := pgname.Check("schema", s); err != nil {
			return nil, err
		}
		schemas = append(schemas, s)
		target.Objects = append(target.Objects, cnpgv1.PublicationTargetObject{TablesInSchema: s})
	}
	for _, s := range clean(req.Tables) {
		t, err := ParseTable(s)
		if err != nil {
			return nil, err
		}
		tables = append(tables, FormatTable(t))
		target.Objects = append(target.Objects, cnpgv1.PublicationTargetObject{Table: &t})
	}
	switch {
	case req.AllTables && len(target.Objects) > 0:
		return nil, errors.New("publish all tables, or name tables and schemas, not both")
	case !req.AllTables && len(target.Objects) == 0:
		return nil, errors.New("say what to publish: all tables, or one or more tables or schemas")
	case len(schemas) > 0 && hasColumns(target):
		return nil, errors.New("PostgreSQL does not allow column lists in a publication that also publishes whole schemas; make two publications")
	}
	params, err := cleanParams(req.Parameters)
	if err != nil {
		return nil, err
	}
	del, err := checkReclaim(req.Reclaim)
	if err != nil {
		return nil, err
	}
	reclaim := cnpgv1.PublicationReclaimRetain
	if del {
		reclaim = cnpgv1.PublicationReclaimDelete
	}

	existing, err := publications(ctx, c, ListOptions{Namespace: req.Namespace, Cluster: req.Cluster})
	if err != nil {
		return nil, err
	}
	for _, p := range existing {
		if p.Spec.Name == req.Name && p.Spec.DBName == dbName {
			return nil, fmt.Errorf("publication %q in database %s is already declared by Publication %s", req.Name, dbName, p.Name)
		}
	}
	res, err := checkResource(ctx, c, &cnpgv1.Publication{}, req.Namespace, req.ResourceName, req.Cluster, req.Name)
	if err != nil {
		return nil, err
	}

	pub := &cnpgv1.Publication{
		TypeMeta: metav1.TypeMeta{APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "Publication"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: req.Namespace, Name: res,
			Labels: map[string]string{LabelManagedBy: ManagedBy},
		},
		Spec: cnpgv1.PublicationSpec{
			ClusterRef: local(req.Cluster), Name: req.Name, DBName: dbName,
			Parameters: params, Target: target, ReclaimPolicy: reclaim,
		},
	}
	s := SummarizePublication(pub)
	p := &change.Plan{
		Action: "publication.create",
		Target: change.Target{Namespace: req.Namespace, Cluster: req.Cluster},
		Title:  fmt.Sprintf("Create publication %s in %s on cluster %s/%s", req.Name, dbName, req.Namespace, req.Cluster),
	}
	p.Add("Publication", req.Name)
	p.Add("Database", dbName)
	p.Add("Cluster", req.Namespace+"/"+req.Cluster)
	p.Add("Publishes", s.Target())
	if len(params) > 0 {
		p.Add("Parameters", paramWords(params))
	}
	p.Add("Resource", "Publication "+res)
	p.Add("On delete", reclaimWords(del, "publication"))
	p.Warnings = append(p.Warnings, clusterWarnings(cl, "publication")...)
	if lvl := walLevel(cl); lvl != "logical" {
		p.Warnings = append(p.Warnings, fmt.Sprintf("wal_level is %s; subscribers can only connect with wal_level logical (CNPG's default)", lvl))
	}
	if req.AllTables {
		p.Warnings = append(p.Warnings, "FOR ALL TABLES includes tables created later; each needs a primary key or REPLICA IDENTITY to replicate updates and deletes")
	} else if len(schemas) > 0 {
		p.Warnings = append(p.Warnings, "FOR TABLES IN SCHEMA needs PostgreSQL 15 or later")
	}
	for _, t := range target.Objects {
		if t.Table != nil && len(t.Table.Columns) > 0 {
			p.Warnings = append(p.Warnings, "column lists need PostgreSQL 15 or later")
			break
		}
	}
	p.Steps = []change.Step{{Verb: change.Create, Kind: "Publication", Object: pub, Why: "declare the publication; the operator creates it"}}
	p.Manifests = []any{manifest(pub.TypeMeta, pub.ObjectMeta, pub.Spec)}
	return p, nil
}

func hasColumns(t cnpgv1.PublicationTarget) bool {
	for _, o := range t.Objects {
		if o.Table != nil && len(o.Table.Columns) > 0 {
			return true
		}
	}
	return false
}

// SubscriptionRequest describes a subscription to create.
type SubscriptionRequest struct {
	Namespace string `json:"-"`
	// Cluster is the subscriber.
	Cluster string `json:"-"`
	// Name is the subscription's name in PostgreSQL.
	Name string `json:"name"`
	// Database receives the rows. Empty means the bootstrap database.
	Database string `json:"database,omitempty"`
	// Publication is the publication's name on the publisher.
	Publication string `json:"publication"`
	// PublicationDB is the publisher's database. Empty means the one the
	// source connects to.
	PublicationDB string `json:"publicationDatabase,omitempty"`
	// Source names the subscriber's externalClusters entry. With
	// FromCluster and no such entry, one is added.
	Source string `json:"source,omitempty"`
	// FromCluster is a CNPG cluster to subscribe from, "name" in the same
	// namespace or "namespace/name". It fills in Source when that names no
	// existing entry.
	FromCluster string `json:"fromCluster,omitempty"`
	// SourceUser and SourceSecret are the role and Secret (key "password",
	// in the subscriber's namespace) the subscription connects as. The
	// defaults are postgres and FROM-superuser.
	SourceUser   string            `json:"sourceUser,omitempty"`
	SourceSecret string            `json:"sourceSecret,omitempty"`
	Parameters   map[string]string `json:"parameters,omitempty"`
	ResourceName string            `json:"resourceName,omitempty"`
	Reclaim      string            `json:"reclaimPolicy,omitempty"`
}

// PlanSubscription checks the request and returns the change: create the
// Subscription, after adding the source to the cluster when asked. It reads
// but writes nothing.
func PlanSubscription(ctx context.Context, c client.Reader, req SubscriptionRequest) (*change.Plan, error) {
	if req.Namespace == "" || req.Cluster == "" {
		return nil, errors.New("namespace and cluster are required")
	}
	if err := pgname.Check("subscription", req.Name); err != nil {
		return nil, err
	}
	if err := pgname.Check("publication", req.Publication); err != nil {
		return nil, err
	}
	if req.PublicationDB != "" {
		if err := pgname.Check("publication database", req.PublicationDB); err != nil {
			return nil, err
		}
	}
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	dbName, err := pickDatabase(cl, req.Database)
	if err != nil {
		return nil, err
	}
	params, err := cleanParams(req.Parameters)
	if err != nil {
		return nil, err
	}
	del, err := checkReclaim(req.Reclaim)
	if err != nil {
		return nil, err
	}
	reclaim := cnpgv1.SubscriptionReclaimRetain
	if del {
		reclaim = cnpgv1.SubscriptionReclaimDelete
	}

	p := &change.Plan{
		Action: "subscription.create",
		Target: change.Target{Namespace: req.Namespace, Cluster: req.Cluster},
		Title:  fmt.Sprintf("Subscribe %s/%s to publication %s", req.Namespace, req.Cluster, req.Publication),
	}

	source := strings.TrimSpace(req.Source)
	var added *cnpgv1.ExternalCluster
	var fromNS, fromName string
	if req.FromCluster != "" {
		fromNS, fromName = req.Namespace, req.FromCluster
		if ns, n, ok := strings.Cut(req.FromCluster, "/"); ok {
			fromNS, fromName = ns, n
		}
		if fromNS == req.Namespace && fromName == req.Cluster {
			return nil, errors.New("a cluster cannot subscribe to itself; pick the publishing cluster")
		}
		if source == "" {
			source = fromName
		}
	}
	if source == "" {
		return nil, errors.New("say where to subscribe from: an existing source (externalClusters entry) or a CNPG cluster to add as one")
	}
	if err := pgname.CheckResourceName(source); err != nil {
		return nil, fmt.Errorf("source name: %w", err)
	}
	ec := externalCluster(cl, source)
	switch {
	case ec != nil && req.FromCluster != "":
		// The entry exists already: use it as it is.
		p.Warnings = append(p.Warnings, fmt.Sprintf("cluster %s already has a source named %s; the subscription uses it as it is", req.Cluster, source))
	case ec != nil:
	case req.FromCluster == "":
		return nil, fmt.Errorf("cluster %s has no source (externalClusters entry) named %s; known: %s", req.Cluster, source, sourceNames(cl))
	default:
		pubCluster, err := getCluster(ctx, c, fromNS, fromName)
		if err != nil {
			return nil, fmt.Errorf("publishing cluster: %w", err)
		}
		user := req.SourceUser
		if user == "" {
			user = "postgres"
		}
		if err := pgname.Check("role", user); err != nil {
			return nil, err
		}
		secret := req.SourceSecret
		if secret == "" {
			if user == "postgres" {
				secret = fromName + "-superuser"
			} else {
				return nil, fmt.Errorf("say which Secret holds the password of role %s (its key \"password\", in namespace %s)", user, req.Namespace)
			}
		}
		pubDB := req.PublicationDB
		if pubDB == "" {
			pubDB = bootstrapDB(pubCluster)
			if pubDB == "" {
				pubDB = dbName
			}
		}
		added = &cnpgv1.ExternalCluster{
			Name: source,
			ConnectionParameters: map[string]string{
				"host": fmt.Sprintf("%s-rw.%s.svc", fromName, fromNS), "user": user, "dbname": pubDB,
			},
			Password: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: "password"},
		}
		ec = added
		p.Warnings = append(p.Warnings, secretWarnings(ctx, c, req.Namespace, secret, fromNS, fromName, pubCluster, user)...)
		p.Warnings = append(p.Warnings, publicationWarnings(ctx, c, fromNS, fromName, req.Publication, pubDB)...)
	}

	existing, err := subscriptions(ctx, c, ListOptions{Namespace: req.Namespace, Cluster: req.Cluster})
	if err != nil {
		return nil, err
	}
	for _, s := range existing {
		if s.Spec.Name == req.Name && s.Spec.DBName == dbName {
			return nil, fmt.Errorf("subscription %q in database %s is already declared by Subscription %s", req.Name, dbName, s.Name)
		}
	}
	res, err := checkResource(ctx, c, &cnpgv1.Subscription{}, req.Namespace, req.ResourceName, req.Cluster, req.Name)
	if err != nil {
		return nil, err
	}

	sub := &cnpgv1.Subscription{
		TypeMeta: metav1.TypeMeta{APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "Subscription"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: req.Namespace, Name: res,
			Labels: map[string]string{LabelManagedBy: ManagedBy},
		},
		Spec: cnpgv1.SubscriptionSpec{
			ClusterRef: local(req.Cluster), Name: req.Name, DBName: dbName,
			Parameters: params, PublicationName: req.Publication, PublicationDBName: req.PublicationDB,
			ExternalClusterName: source, ReclaimPolicy: reclaim,
		},
	}

	p.Add("Subscription", req.Name)
	p.Add("Database", dbName)
	p.Add("Cluster", req.Namespace+"/"+req.Cluster)
	pubDB := req.PublicationDB
	if pubDB == "" {
		pubDB = ec.ConnectionParameters["dbname"]
	}
	from := ec.ConnectionParameters["host"]
	if pubDB != "" {
		from += ", database " + pubDB
	}
	p.Add("Publication", req.Publication)
	p.Add("From", fmt.Sprintf("%s (%s)", source, from))
	if len(params) > 0 {
		p.Add("Parameters", paramWords(params))
	}
	p.Add("Resource", "Subscription "+res)
	p.Add("On delete", reclaimWords(del, "subscription"))
	p.Warnings = append(p.Warnings, clusterWarnings(cl, "subscription")...)
	p.Warnings = append(p.Warnings, notes...)

	if added != nil {
		patched := cl.DeepCopy()
		patched.Spec.ExternalClusters = append(patched.Spec.ExternalClusters, *added)
		p.Add("Adds source", fmt.Sprintf("externalClusters %s: host %s, user %s, dbname %s, password from Secret %s",
			source, added.ConnectionParameters["host"], added.ConnectionParameters["user"], added.ConnectionParameters["dbname"], added.Password.Name))
		field := "externalClusters." + source
		for _, k := range []string{"host", "user", "dbname"} {
			p.Diff = append(p.Diff, change.FieldChange{Field: field + "." + k, To: added.ConnectionParameters[k]})
		}
		p.Diff = append(p.Diff, change.FieldChange{Field: field + ".password", To: "Secret " + added.Password.Name + ", key password"})
		p.Steps = append(p.Steps, change.Step{
			Verb: change.Patch, Kind: "Cluster", Object: patched,
			Patch: client.MergeFromWithOptions(cl, client.MergeFromWithOptimisticLock{}),
			Why:   "add the publisher as a source (externalClusters " + source + ")",
		})
		p.Manifests = append(p.Manifests, map[string]any{"externalClusters": []cnpgv1.ExternalCluster{*added}})
	}
	p.Steps = append(p.Steps, change.Step{Verb: change.Create, Kind: "Subscription", Object: sub, Why: "declare the subscription; the operator creates it and the initial copy starts"})
	p.Manifests = append(p.Manifests, manifest(sub.TypeMeta, sub.ObjectMeta, sub.Spec))
	return p, nil
}

func sourceNames(cl *cnpgv1.Cluster) string {
	var names []string
	for _, s := range Sources(cl) {
		names = append(names, s.Name)
	}
	if len(names) == 0 {
		return "none; pass a CNPG cluster to subscribe from and one is added"
	}
	return strings.Join(names, ", ")
}

// secretWarnings checks the password Secret the new source points at. It
// stays quiet when it cannot read Secrets: the person may lack that right.
func secretWarnings(ctx context.Context, c client.Reader, ns, secret, fromNS, fromName string, pub *cnpgv1.Cluster, user string) []string {
	var w []string
	var s corev1.Secret
	switch err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: secret}, &s); {
	case err == nil:
		if _, ok := s.Data["password"]; !ok {
			w = append(w, fmt.Sprintf("Secret %s/%s has no key \"password\"", ns, secret))
		}
	case client.IgnoreNotFound(err) == nil:
		msg := fmt.Sprintf("Secret %s/%s does not exist; the subscription cannot connect until it does", ns, secret)
		if fromNS != ns {
			msg += fmt.Sprintf(" (Secrets are not shared across namespaces: copy the publisher's from %s)", fromNS)
		} else if user == "postgres" && (pub.Spec.EnableSuperuserAccess == nil || !*pub.Spec.EnableSuperuserAccess) {
			msg += fmt.Sprintf(" (cluster %s has superuser access off; turn on enableSuperuserAccess or connect as a role with REPLICATION and its own Secret)", fromName)
		}
		w = append(w, msg)
	}
	if user != "postgres" {
		w = append(w, fmt.Sprintf("role %s needs the REPLICATION attribute on %s and SELECT on the published tables", user, fromName))
	}
	return w
}

// publicationWarnings says when the publishing cluster declares no such
// publication. A publication made by SQL is fine, so this only warns.
func publicationWarnings(ctx context.Context, c client.Reader, ns, cluster, name, db string) []string {
	items, err := publications(ctx, c, ListOptions{Namespace: ns, Cluster: cluster})
	if err != nil {
		return nil
	}
	for _, p := range items {
		if p.Spec.Name == name && (db == "" || p.Spec.DBName == db) {
			return nil
		}
	}
	return []string{fmt.Sprintf("cluster %s/%s declares no Publication %s in database %s; create it first unless it was made outside CNPG", ns, cluster, name, db)}
}

// pickDatabase defaults to the bootstrap database and checks the name.
func pickDatabase(cl *cnpgv1.Cluster, db string) (string, error) {
	if db == "" {
		db = bootstrapDB(cl)
		if db == "" {
			return "", fmt.Errorf("cluster %s has no bootstrap database; say which database", cl.Name)
		}
	}
	if err := pgname.Check("database", db); err != nil {
		return "", err
	}
	return db, nil
}

// DropRequest drops a publication or subscription.
type DropRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Name is the PostgreSQL name or the resource name.
	Name string `json:"name"`
	// KeepData deletes only the resource; the object stays in PostgreSQL,
	// no longer managed.
	KeepData bool `json:"keepData,omitempty"`
}

// PlanDropPublication drops a publication the way CNPG documents: reclaim
// policy delete, then delete the resource. It writes nothing.
func PlanDropPublication(ctx context.Context, c client.Reader, req DropRequest) (*change.Plan, error) {
	items, err := publications(ctx, c, ListOptions{Namespace: req.Namespace, Cluster: req.Cluster})
	if err != nil {
		return nil, err
	}
	var pub *cnpgv1.Publication
	for i := range items {
		if items[i].Spec.Name == req.Name || items[i].Name == req.Name {
			pub = &items[i]
			if items[i].Spec.Name == req.Name {
				break
			}
		}
	}
	if pub == nil {
		return nil, fmt.Errorf("no Publication resource for %q on cluster %s/%s", req.Name, req.Namespace, req.Cluster)
	}
	p := &change.Plan{Action: "publication.drop", Target: change.Target{Namespace: pub.Namespace, Cluster: pub.Spec.ClusterRef.Name}, Confirm: pub.Spec.Name}
	p.Add("Publication", pub.Spec.Name)
	p.Add("Database", pub.Spec.DBName)
	p.Add("Cluster", pub.Namespace+"/"+pub.Spec.ClusterRef.Name)
	p.Add("Resource", "Publication "+pub.Name)
	want := cnpgv1.PublicationReclaimDelete
	if req.KeepData {
		want = cnpgv1.PublicationReclaimRetain
		p.Title = fmt.Sprintf("Stop managing publication %s on cluster %s/%s (it stays in PostgreSQL)", pub.Spec.Name, pub.Namespace, pub.Spec.ClusterRef.Name)
		p.Add("Effect", "deletes the Publication resource only; the publication keeps working, unmanaged")
	} else {
		p.Destructive = true
		p.Title = fmt.Sprintf("Drop publication %s on cluster %s/%s", pub.Spec.Name, pub.Namespace, pub.Spec.ClusterRef.Name)
		p.Add("Effect", "the operator runs DROP PUBLICATION; no table data is touched")
		subs := subscribersOf(ctx, c, pub)
		if len(subs) > 0 {
			p.Warnings = append(p.Warnings, "these subscriptions stop receiving changes: "+strings.Join(subs, ", "))
		} else {
			p.Warnings = append(p.Warnings, "any subscriber of this publication stops receiving changes")
		}
	}
	cur := pub.Spec.ReclaimPolicy
	if cur == "" {
		cur = cnpgv1.PublicationReclaimRetain
	}
	if cur != want {
		patched := pub.DeepCopy()
		patched.Spec.ReclaimPolicy = want
		p.Steps = append(p.Steps, change.Step{
			Verb: change.Patch, Kind: "Publication", Object: patched,
			Patch: client.MergeFromWithOptions(pub, client.MergeFromWithOptimisticLock{}),
			Why:   "set publicationReclaimPolicy: " + string(want),
		})
	}
	p.Steps = append(p.Steps, change.Step{Verb: change.Delete, Kind: "Publication", Object: pub.DeepCopy(), Why: "delete the resource"})
	return p, nil
}

// subscribersOf lists Subscriptions in the publisher's namespace whose
// source points at the publisher's rw service. Best effort.
func subscribersOf(ctx context.Context, c client.Reader, pub *cnpgv1.Publication) []string {
	subs, err := subscriptions(ctx, c, ListOptions{Namespace: pub.Namespace})
	if err != nil {
		return nil
	}
	host := pub.Spec.ClusterRef.Name + "-rw"
	var out []string
	for _, s := range subs {
		if s.Spec.PublicationName != pub.Spec.Name {
			continue
		}
		cl, err := getCluster(ctx, c, s.Namespace, s.Spec.ClusterRef.Name)
		if err != nil {
			continue
		}
		if ec := externalCluster(cl, s.Spec.ExternalClusterName); ec != nil && strings.HasPrefix(ec.ConnectionParameters["host"], host) {
			out = append(out, fmt.Sprintf("%s on %s", s.Spec.Name, s.Spec.ClusterRef.Name))
		}
	}
	return out
}

// PlanDropSubscription drops a subscription: reclaim policy delete, then
// delete the resource. It writes nothing.
func PlanDropSubscription(ctx context.Context, c client.Reader, req DropRequest) (*change.Plan, error) {
	items, err := subscriptions(ctx, c, ListOptions{Namespace: req.Namespace, Cluster: req.Cluster})
	if err != nil {
		return nil, err
	}
	var sub *cnpgv1.Subscription
	for i := range items {
		if items[i].Spec.Name == req.Name || items[i].Name == req.Name {
			sub = &items[i]
			if items[i].Spec.Name == req.Name {
				break
			}
		}
	}
	if sub == nil {
		return nil, fmt.Errorf("no Subscription resource for %q on cluster %s/%s", req.Name, req.Namespace, req.Cluster)
	}
	p := &change.Plan{Action: "subscription.drop", Target: change.Target{Namespace: sub.Namespace, Cluster: sub.Spec.ClusterRef.Name}, Confirm: sub.Spec.Name}
	p.Add("Subscription", sub.Spec.Name)
	p.Add("Database", sub.Spec.DBName)
	p.Add("Cluster", sub.Namespace+"/"+sub.Spec.ClusterRef.Name)
	p.Add("Publication", sub.Spec.PublicationName+" via "+sub.Spec.ExternalClusterName)
	p.Add("Resource", "Subscription "+sub.Name)
	want := cnpgv1.SubscriptionReclaimDelete
	if req.KeepData {
		want = cnpgv1.SubscriptionReclaimRetain
		p.Title = fmt.Sprintf("Stop managing subscription %s on cluster %s/%s (it keeps replicating)", sub.Spec.Name, sub.Namespace, sub.Spec.ClusterRef.Name)
		p.Add("Effect", "deletes the Subscription resource only; replication keeps running, unmanaged")
	} else {
		p.Destructive = true
		p.Title = fmt.Sprintf("Drop subscription %s on cluster %s/%s", sub.Spec.Name, sub.Namespace, sub.Spec.ClusterRef.Name)
		p.Add("Effect", "the operator runs DROP SUBSCRIPTION: replication stops and its slot on the publisher is dropped; rows already copied stay")
		p.Warnings = append(p.Warnings, "Changes made on the publisher after this are not copied. Subscribing again copies every table from the start.")
	}
	cur := sub.Spec.ReclaimPolicy
	if cur == "" {
		cur = cnpgv1.SubscriptionReclaimRetain
	}
	if cur != want {
		patched := sub.DeepCopy()
		patched.Spec.ReclaimPolicy = want
		p.Steps = append(p.Steps, change.Step{
			Verb: change.Patch, Kind: "Subscription", Object: patched,
			Patch: client.MergeFromWithOptions(sub, client.MergeFromWithOptimisticLock{}),
			Why:   "set subscriptionReclaimPolicy: " + string(want),
		})
	}
	p.Steps = append(p.Steps, change.Step{Verb: change.Delete, Kind: "Subscription", Object: sub.DeepCopy(), Why: "delete the resource"})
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

// Manifest is a resource as an applyable object, without status.
type Manifest struct {
	APIVersion string       `json:"apiVersion"`
	Kind       string       `json:"kind"`
	Metadata   ManifestMeta `json:"metadata"`
	Spec       any          `json:"spec"`
}

// ManifestMeta is the part of ObjectMeta a new object carries.
type ManifestMeta struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace"`
	Labels    map[string]string `json:"labels,omitempty"`
}

func manifest(t metav1.TypeMeta, m metav1.ObjectMeta, spec any) Manifest {
	return Manifest{APIVersion: t.APIVersion, Kind: t.Kind, Metadata: ManifestMeta{Name: m.Name, Namespace: m.Namespace, Labels: m.Labels}, Spec: spec}
}
