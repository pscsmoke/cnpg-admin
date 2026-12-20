package backup

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Level grades a cluster's backups.
type Level string

const (
	// OK: recent backups, WAL archiving works, a schedule runs.
	OK Level = "ok"
	// Warning: something needs a look, such as an old backup or no schedule.
	Warning Level = "warning"
	// Critical: a restore may not be possible or would lose data, such as
	// WAL archiving failing or no successful backup at all.
	Critical Level = "critical"
)

func (l Level) rank() int {
	switch l {
	case Critical:
		return 2
	case Warning:
		return 1
	}
	return 0
}

// Issue is one finding. Info issues explain without changing the level.
type Issue struct {
	Level Level  `json:"level"` // ok (info), warning or critical
	Text  string `json:"text"`
}

// WAL says whether continuous WAL archiving works.
type WAL struct {
	// State is ok, failing, starting (not reported yet) or off.
	State   string     `json:"state"`
	Message string     `json:"message,omitempty"`
	Since   *time.Time `json:"since,omitempty"`
}

// ObjectStoreRef is a Barman Cloud plugin ObjectStore a cluster archives to.
type ObjectStoreRef struct {
	Name       string `json:"name"`
	ServerName string `json:"serverName"`
	Retention  string `json:"retention,omitempty"`
	// Error is set when the ObjectStore could not be read.
	Error string `json:"error,omitempty"`
}

// Health is the backup health of one cluster.
type Health struct {
	Level   Level    `json:"level"`
	Methods []Method `json:"methods"`
	// LastSuccessful is the newest completed backup, from Backup resources,
	// the cluster status or the plugin's ObjectStore, whichever is newest.
	LastSuccessful     *time.Time `json:"lastSuccessful,omitempty"`
	LastSuccessfulName string     `json:"lastSuccessfulName,omitempty"`
	LastFailed         *time.Time `json:"lastFailed,omitempty"`
	LastFailedName     string     `json:"lastFailedName,omitempty"`
	LastFailedError    string     `json:"lastFailedError,omitempty"`
	// Running names a backup in progress.
	Running             string     `json:"running,omitempty"`
	FirstRecoverability *time.Time `json:"firstRecoverability,omitempty"`
	WAL                 WAL        `json:"wal"`
	// Retention is the retention policy in words, empty if none is set.
	Retention    string          `json:"retention,omitempty"`
	ObjectStore  *ObjectStoreRef `json:"objectStore,omitempty"`
	Schedules    []Schedule      `json:"schedules"`
	ActiveCount  int             `json:"activeSchedules"`
	NextRun      *time.Time      `json:"nextRun,omitempty"`
	MaxAge       time.Duration   `json:"-"`
	MaxAgeSecond int64           `json:"maxAgeSeconds"`
	Issues       []Issue         `json:"issues"`
}

// Headline is the most important issue, or a one-line "all good".
func (h *Health) Headline() string {
	for _, l := range []Level{Critical, Warning} {
		for _, i := range h.Issues {
			if i.Level == l {
				return i.Text
			}
		}
	}
	return "Backups look healthy"
}

// HealthOptions tune Assess.
type HealthOptions struct {
	// MaxAge is how old the newest successful backup may be before it is a
	// warning (twice that is critical). Zero derives it from the active
	// schedules (1.5 × the shortest interval, at least 1h) or uses
	// DefaultMaxAge without a schedule.
	MaxAge time.Duration
}

// DefaultMaxAge is used when no active schedule says how often backups run.
const DefaultMaxAge = 26 * time.Hour

// Inputs are what Assess grades. Everything but Cluster is optional; the
// fleet view lists Backups and ScheduledBackups once per namespace.
type Inputs struct {
	Cluster   *cnpgv1.Cluster
	Backups   []Summary  // this cluster's, any order
	Schedules []Schedule // this cluster's
	Store     *ObjectStoreStatus
	// ListErrors are reads that failed, such as RBAC refusing Backups.
	ListErrors []string
}

// ObjectStoreStatus is the part of a plugin ObjectStore the health check
// reads.
type ObjectStoreStatus struct {
	Ref                 ObjectStoreRef
	FirstRecoverability *time.Time
	LastSuccessful      *time.Time
	LastFailed          *time.Time
}

// ObjectStoreGVK is the Barman Cloud plugin's ObjectStore kind.
var ObjectStoreGVK = schema.GroupVersionKind{Group: "barmancloud.cnpg.io", Version: "v1", Kind: "ObjectStore"}

// BarmanPlugin is the Barman Cloud plugin's name.
const BarmanPlugin = "barman-cloud.cloudnative-pg.io"

// StoreFor returns the plugin ObjectStore and server name a cluster
// archives WAL to, or empty names when it does not use the plugin.
func StoreFor(cl *cnpgv1.Cluster) (store, server string) {
	for _, p := range cl.Spec.Plugins {
		if p.Enabled != nil && !*p.Enabled {
			continue
		}
		if p.Name == BarmanPlugin && p.Parameters["barmanObjectName"] != "" && ptr.Deref(p.IsWALArchiver, false) {
			server = p.Parameters["serverName"]
			if server == "" {
				server = cl.Name
			}
			return p.Parameters["barmanObjectName"], server
		}
	}
	return "", ""
}

// ReadObjectStore reads a plugin ObjectStore without needing its Go types.
func ReadObjectStore(ctx context.Context, c client.Reader, namespace, name, server string) *ObjectStoreStatus {
	st := &ObjectStoreStatus{Ref: ObjectStoreRef{Name: name, ServerName: server}}
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(ObjectStoreGVK)
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, u); err != nil {
		st.Ref.Error = err.Error()
		return st
	}
	return objectStoreStatus(u, server)
}

// ListObjectStores reads every plugin ObjectStore in a namespace ("" = all),
// keyed by namespace/name. A missing CRD or RBAC refusal returns the error.
func ListObjectStores(ctx context.Context, c client.Reader, namespace string) (map[string]*unstructured.Unstructured, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(ObjectStoreGVK.GroupVersion().WithKind("ObjectStoreList"))
	var lo []client.ListOption
	if namespace != "" {
		lo = append(lo, client.InNamespace(namespace))
	}
	if err := c.List(ctx, l, lo...); err != nil {
		return nil, err
	}
	out := map[string]*unstructured.Unstructured{}
	for i := range l.Items {
		u := &l.Items[i]
		out[u.GetNamespace()+"/"+u.GetName()] = u
	}
	return out, nil
}

func objectStoreStatus(u *unstructured.Unstructured, server string) *ObjectStoreStatus {
	st := &ObjectStoreStatus{Ref: ObjectStoreRef{Name: u.GetName(), ServerName: server}}
	st.Ref.Retention, _, _ = unstructured.NestedString(u.Object, "spec", "retentionPolicy")
	w, _, _ := unstructured.NestedMap(u.Object, "status", "serverRecoveryWindow", server)
	at := func(k string) *time.Time {
		s, _ := w[k].(string)
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return &t
		}
		return nil
	}
	st.FirstRecoverability = at("firstRecoverabilityPoint")
	st.LastSuccessful = at("lastSuccessfulBackupTime")
	st.LastFailed = at("lastFailedBackupTime")
	return st
}

// StoreFromList picks a cluster's ObjectStore out of ListObjectStores'
// result. listErr, if set, is reported as the reason it is unknown.
func StoreFromList(cl *cnpgv1.Cluster, stores map[string]*unstructured.Unstructured, listErr error) *ObjectStoreStatus {
	name, server := StoreFor(cl)
	if name == "" {
		return nil
	}
	if listErr != nil {
		return &ObjectStoreStatus{Ref: ObjectStoreRef{Name: name, ServerName: server, Error: listErr.Error()}}
	}
	u, ok := stores[cl.Namespace+"/"+name]
	if !ok {
		return &ObjectStoreStatus{Ref: ObjectStoreRef{Name: name, ServerName: server, Error: "not found"}}
	}
	return objectStoreStatus(u, server)
}

// CheckCluster reads everything the health check needs for one cluster.
func CheckCluster(ctx context.Context, c client.Reader, namespace, name string, now time.Time, opts HealthOptions) (*Health, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &cl); err != nil {
		return nil, err
	}
	in := Inputs{Cluster: &cl}
	lo := ListOptions{Namespace: namespace, Cluster: name}
	var err error
	if in.Backups, err = List(ctx, c, lo); err != nil {
		in.ListErrors = append(in.ListErrors, "Backups: "+err.Error())
	}
	if in.Schedules, err = ListSchedules(ctx, c, lo, now); err != nil {
		in.ListErrors = append(in.ListErrors, "ScheduledBackups: "+err.Error())
	}
	if store, server := StoreFor(&cl); store != "" {
		in.Store = ReadObjectStore(ctx, c, namespace, store, server)
	}
	return Assess(in, now, opts), nil
}

// Assess grades a cluster's backups. It reads nothing, so the fleet view
// can grade many clusters from one list of each kind.
func Assess(in Inputs, now time.Time, opts HealthOptions) *Health {
	cl := in.Cluster
	h := &Health{Level: OK, Methods: Methods(cl), Schedules: in.Schedules, Issues: []Issue{}}
	if h.Methods == nil {
		h.Methods = []Method{}
	}
	if h.Schedules == nil {
		h.Schedules = []Schedule{}
	}
	issue := func(l Level, format string, a ...any) {
		h.Issues = append(h.Issues, Issue{Level: l, Text: fmt.Sprintf(format, a...)})
		if l.rank() > h.Level.rank() {
			h.Level = l
		}
	}
	newer := func(cur **time.Time, t *time.Time) bool {
		if t != nil && (*cur == nil || t.After(**cur)) {
			v := *t
			*cur = &v
			return true
		}
		return false
	}
	parse := func(s string) *time.Time {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return &t
		}
		return nil
	}

	// Newest success and failure, from every source.
	st := cl.Status
	for _, t := range st.LastSuccessfulBackupByMethod {
		newer(&h.LastSuccessful, &t.Time)
	}
	newer(&h.LastSuccessful, parse(st.LastSuccessfulBackup))
	newer(&h.LastFailed, parse(st.LastFailedBackup))
	for _, t := range st.FirstRecoverabilityPointByMethod {
		if h.FirstRecoverability == nil || t.Time.Before(*h.FirstRecoverability) {
			v := t.Time
			h.FirstRecoverability = &v
		}
	}
	if h.FirstRecoverability == nil {
		h.FirstRecoverability = parse(st.FirstRecoverabilityPoint)
	}
	for _, b := range in.Backups {
		switch {
		case b.Completed():
			if newer(&h.LastSuccessful, b.Stopped) {
				h.LastSuccessfulName = b.Name
			}
		case b.Failed():
			t := b.Stopped
			if t == nil {
				t = b.Started
			}
			if newer(&h.LastFailed, t) {
				h.LastFailedName, h.LastFailedError = b.Name, b.Error
			}
		case b.Phase != "" && h.Running == "":
			h.Running = b.Name // List is newest first
		}
	}
	if s := in.Store; s != nil {
		ref := s.Ref
		h.ObjectStore = &ref
		newer(&h.LastSuccessful, s.LastSuccessful)
		newer(&h.LastFailed, s.LastFailed)
		if s.FirstRecoverability != nil && (h.FirstRecoverability == nil || s.FirstRecoverability.Before(*h.FirstRecoverability)) {
			v := *s.FirstRecoverability
			h.FirstRecoverability = &v
		}
	}

	// Schedules.
	interval := time.Duration(0)
	for _, s := range in.Schedules {
		if s.Error != "" {
			issue(Warning, "Schedule %s reports an error: %s", s.Name, s.Error)
		}
		if s.Suspended {
			continue
		}
		h.ActiveCount++
		if s.NextSchedule != nil && (h.NextRun == nil || s.NextSchedule.Before(*h.NextRun)) {
			v := *s.NextSchedule
			h.NextRun = &v
		}
		if s.Interval > 0 && (interval == 0 || s.Interval < interval) {
			interval = s.Interval
		}
	}
	h.MaxAge = opts.MaxAge
	if h.MaxAge == 0 {
		h.MaxAge = DefaultMaxAge
		if interval > 0 {
			h.MaxAge = max(interval+interval/2, time.Hour)
		}
	}
	h.MaxAgeSecond = int64(h.MaxAge.Seconds())

	// WAL archiving.
	archiver := walArchiver(cl)
	h.WAL = WAL{State: "off"}
	if archiver != "" {
		h.WAL = WAL{State: "starting"}
		for _, c := range st.Conditions {
			if c.Type != string(cnpgv1.ConditionContinuousArchiving) {
				continue
			}
			since := c.LastTransitionTime.Time
			h.WAL.Since, h.WAL.Message = &since, c.Message
			if c.Status == "True" {
				h.WAL.State = "ok"
			} else {
				h.WAL.State = "failing"
			}
		}
	}

	// Retention.
	switch {
	case in.Store != nil:
		if in.Store.Ref.Retention != "" {
			h.Retention = in.Store.Ref.Retention + " (ObjectStore " + in.Store.Ref.Name + ")"
		}
	case cl.Spec.Backup != nil && cl.Spec.Backup.BarmanObjectStore != nil:
		h.Retention = cl.Spec.Backup.RetentionPolicy
	}

	// Findings, worst first within each topic.
	if len(h.Methods) == 0 {
		issue(Warning, "No backups configured: no Barman Cloud plugin, barmanObjectStore or volume snapshots. The cluster cannot be restored if its volumes are lost.")
	}
	switch h.WAL.State {
	case "failing":
		msg := h.WAL.Message
		if msg == "" {
			msg = "no message"
		}
		issue(Critical, "WAL archiving is failing (%s). Point-in-time recovery stops at the last archived WAL, and WAL piles up on the primary's volume.", msg)
	case "starting":
		if st.Phase == cnpgv1.PhaseHealthy {
			issue(OK, "WAL archiving has not reported yet.")
		}
	case "off":
		if len(h.Methods) > 0 {
			issue(Warning, "No WAL archiving: restores go back to a snapshot only, not to a point in time.")
		}
	}
	if s := in.Store; s != nil && s.Ref.Error != "" {
		issue(OK, "Could not read ObjectStore %s: %s", s.Ref.Name, s.Ref.Error)
	}
	age := time.Duration(0)
	if h.LastSuccessful != nil {
		age = now.Sub(*h.LastSuccessful)
	}
	clusterAge := now.Sub(cl.CreationTimestamp.Time)
	switch {
	case len(h.Methods) == 0:
	case h.LastSuccessful == nil && h.Running != "":
		issue(OK, "First backup %s is running.", h.Running)
	case h.LastSuccessful == nil && (cl.CreationTimestamp.IsZero() || clusterAge > h.MaxAge):
		issue(Critical, "No successful backup found.")
	case h.LastSuccessful == nil:
		issue(Warning, "No successful backup yet; the cluster is %s old.", roughDuration(clusterAge))
	case age > 2*h.MaxAge:
		issue(Critical, "Last successful backup was %s ago (expected within %s).", roughDuration(age), roughDuration(h.MaxAge))
	case age > h.MaxAge:
		issue(Warning, "Last successful backup was %s ago (expected within %s).", roughDuration(age), roughDuration(h.MaxAge))
	}
	if h.LastFailed != nil && (h.LastSuccessful == nil || h.LastFailed.After(*h.LastSuccessful)) {
		what := "The latest backup failed"
		if h.LastFailedName != "" {
			what += " (" + h.LastFailedName + ")"
		}
		if h.LastFailedError != "" {
			what += ": " + h.LastFailedError
		}
		issue(Warning, "%s.", strings.TrimSuffix(what, "."))
	}
	if len(h.Methods) > 0 {
		switch {
		case len(in.Schedules) == 0:
			issue(Warning, "No ScheduledBackup: base backups are only taken by hand.")
		case h.ActiveCount == 0:
			issue(Warning, "Every backup schedule is suspended.")
		}
	}
	if h.Retention == "" && archiver != "" {
		issue(OK, "No retention policy: old base backups and WAL stay in the object store until removed by hand.")
	}
	for _, m := range h.Methods {
		if m.Method == string(cnpgv1.BackupMethodBarmanObjectStore) {
			issue(OK, "Uses in-core Barman Cloud (spec.backup.barmanObjectStore), which CNPG 1.32 removes; move to the Barman Cloud plugin.")
		}
	}
	for _, e := range in.ListErrors {
		issue(OK, "Could not read %s", e)
	}
	sort.SliceStable(h.Issues, func(i, j int) bool { return h.Issues[i].Level.rank() > h.Issues[j].Level.rank() })
	return h
}

// walArchiver names what archives WAL for a cluster, or "".
func walArchiver(cl *cnpgv1.Cluster) string {
	for _, p := range cl.Spec.Plugins {
		if ptr.Deref(p.IsWALArchiver, false) && ptr.Deref(p.Enabled, true) {
			return p.Name
		}
	}
	if b := cl.Spec.Backup; b != nil && b.BarmanObjectStore != nil {
		return "barmanObjectStore"
	}
	return ""
}

// roughDuration prints a duration as 45m, 3h or 2d4h.
func roughDuration(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	days := int(d.Hours()) / 24
	if h := int(d.Hours()) % 24; h > 0 {
		return fmt.Sprintf("%dd%dh", days, h)
	}
	return fmt.Sprintf("%dd", days)
}
