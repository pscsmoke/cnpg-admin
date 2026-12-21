package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// retentionPattern is what CloudNativePG and the Barman Cloud plugin accept:
// a recovery window in days, weeks or months.
var retentionPattern = regexp.MustCompile(`^[1-9][0-9]*[dwm]$`)

// ParseRetention checks a retention policy such as 30d and returns its
// window. Months count as 30 days, which is close enough to estimate.
func ParseRetention(policy string) (time.Duration, error) {
	if !retentionPattern.MatchString(policy) {
		return 0, fmt.Errorf("retention %q: write a number and a unit, d (days), w (weeks) or m (months), such as 30d", policy)
	}
	n, err := strconv.Atoi(policy[:len(policy)-1])
	if err != nil {
		return 0, fmt.Errorf("retention %q: %w", policy, err)
	}
	day := 24 * time.Hour
	switch policy[len(policy)-1] {
	case 'w':
		return time.Duration(n) * 7 * day, nil
	case 'm':
		return time.Duration(n) * 30 * day, nil
	}
	return time.Duration(n) * day, nil
}

// RetentionRequest sets or removes the retention policy that applies to a
// cluster's object store backups.
type RetentionRequest struct {
	Namespace string `json:"-"`
	// Cluster picks the store the cluster archives to: its plugin
	// ObjectStore, or its in-core barmanObjectStore.
	Cluster string `json:"cluster,omitempty"`
	// ObjectStore names a plugin ObjectStore directly, instead of Cluster.
	ObjectStore string `json:"objectStore,omitempty"`
	// Policy is a recovery window such as 30d, 4w or 6m.
	Policy string `json:"policy,omitempty"`
	// Remove deletes the policy, so backups are kept forever.
	Remove bool `json:"remove,omitempty"`
}

// PlanRetention plans a change to a retention policy. For a cluster on the
// Barman Cloud plugin it patches the ObjectStore's spec.retentionPolicy (and
// says which other clusters share that store); for in-core Barman Cloud it
// patches the Cluster's spec.backup.retentionPolicy. Volume snapshots have
// no retention policy in CloudNativePG, so those are refused with advice.
func PlanRetention(ctx context.Context, c client.Reader, req RetentionRequest, now time.Time) (*change.Plan, error) {
	if req.Remove == (req.Policy != "") {
		return nil, fmt.Errorf("give a retention policy such as 30d, or remove the policy")
	}
	var window time.Duration
	if !req.Remove {
		w, err := ParseRetention(req.Policy)
		if err != nil {
			return nil, err
		}
		window = w
	}
	switch {
	case req.Cluster == "" && req.ObjectStore == "":
		return nil, fmt.Errorf("name a cluster or an ObjectStore")
	case req.Cluster != "" && req.ObjectStore != "":
		return nil, fmt.Errorf("name a cluster or an ObjectStore, not both")
	}

	var cl *cnpgv1.Cluster
	store := req.ObjectStore
	if req.Cluster != "" {
		var got cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Cluster}, &got); err != nil {
			return nil, fmt.Errorf("reading cluster %s/%s: %w", req.Namespace, req.Cluster, err)
		}
		cl = &got
		store, _ = StoreFor(cl)
		if store == "" {
			if cl.Spec.Backup != nil && cl.Spec.Backup.BarmanObjectStore != nil {
				return planClusterRetention(ctx, c, cl, req, window, now)
			}
			if cl.Spec.Backup != nil && cl.Spec.Backup.VolumeSnapshot != nil {
				return nil, fmt.Errorf("cluster %s backs up with volume snapshots only, which have no retention policy in CloudNativePG; delete old Backups (backup delete --older-than) or let a ScheduledBackup own them", cl.Name)
			}
			return nil, fmt.Errorf("cluster %s does not archive to an object store, so there is no retention policy to set", cl.Name)
		}
	}
	return planStoreRetention(ctx, c, req.Namespace, store, cl, req, window, now)
}

func planStoreRetention(ctx context.Context, c client.Reader, namespace, store string, cl *cnpgv1.Cluster, req RetentionRequest, window time.Duration, now time.Time) (*change.Plan, error) {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(ObjectStoreGVK)
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: store}, u); err != nil {
		return nil, fmt.Errorf("reading ObjectStore %s/%s: %w", namespace, store, err)
	}
	cur, _, _ := unstructured.NestedString(u.Object, "spec", "retentionPolicy")
	if req.Remove && cur == "" {
		return nil, fmt.Errorf("ObjectStore %s has no retention policy", store)
	}
	if !req.Remove && cur == req.Policy {
		return nil, fmt.Errorf("nothing to change: ObjectStore %s already keeps %s", store, cur)
	}

	// Which clusters archive to this store: all of them are affected.
	var users []string
	var list cnpgv1.ClusterList
	if err := c.List(ctx, &list, client.InNamespace(namespace)); err == nil {
		for i := range list.Items {
			if s, _ := StoreFor(&list.Items[i]); s == store {
				users = append(users, list.Items[i].Name)
			}
		}
	}
	target := change.Target{Namespace: namespace}
	if cl != nil {
		target.Cluster = cl.Name
	} else if len(users) == 1 {
		target.Cluster = users[0]
	}

	var ops []map[string]any
	if cur != "" {
		ops = append(ops, map[string]any{"op": "test", "path": "/spec/retentionPolicy", "value": cur})
	}
	after := u.DeepCopy()
	after.SetManagedFields(nil)
	delete(after.Object, "status")
	if req.Remove {
		ops = append(ops, map[string]any{"op": "remove", "path": "/spec/retentionPolicy"})
		unstructured.RemoveNestedField(after.Object, "spec", "retentionPolicy")
	} else {
		ops = append(ops, map[string]any{"op": "add", "path": "/spec/retentionPolicy", "value": req.Policy})
		_ = unstructured.SetNestedField(after.Object, req.Policy, "spec", "retentionPolicy")
	}
	b, err := json.Marshal(ops)
	if err != nil {
		return nil, err
	}
	p := &change.Plan{
		Action:  "backup.retention",
		Target:  target,
		Title:   retentionTitle("ObjectStore "+store, req),
		Confirm: store,
		Diff:    []change.FieldChange{retentionDiff("ObjectStore.spec.retentionPolicy", cur, req)},
		Steps: []change.Step{{
			Verb: change.Patch, Kind: "ObjectStore", Object: after, Patch: client.RawPatch(types.JSONPatchType, b),
			Why: "set spec.retentionPolicy; refused if it changed since it was read",
		}},
		Manifests: []any{after},
	}
	p.Add("ObjectStore", namespace+"/"+store)
	if len(users) > 0 {
		p.Add("Used by", strings.Join(users, ", "))
	}
	if len(users) > 1 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("ObjectStore %s is shared by %d clusters (%s); the policy applies to every one of them.", store, len(users), strings.Join(users, ", ")))
	}
	retentionNotes(ctx, c, p, namespace, users, cur, req, window, now, "The Barman Cloud plugin")
	return p, nil
}

func planClusterRetention(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster, req RetentionRequest, window time.Duration, now time.Time) (*change.Plan, error) {
	cur := cl.Spec.Backup.RetentionPolicy
	if req.Remove && cur == "" {
		return nil, fmt.Errorf("cluster %s has no retention policy", cl.Name)
	}
	if !req.Remove && cur == req.Policy {
		return nil, fmt.Errorf("nothing to change: cluster %s already keeps %s", cl.Name, cur)
	}
	var ops []map[string]any
	if cur != "" {
		ops = append(ops, map[string]any{"op": "test", "path": "/spec/backup/retentionPolicy", "value": cur})
	}
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	if req.Remove {
		ops = append(ops, map[string]any{"op": "remove", "path": "/spec/backup/retentionPolicy"})
		after.Spec.Backup.RetentionPolicy = ""
	} else {
		ops = append(ops, map[string]any{"op": "add", "path": "/spec/backup/retentionPolicy", "value": req.Policy})
		after.Spec.Backup.RetentionPolicy = req.Policy
	}
	b, err := json.Marshal(ops)
	if err != nil {
		return nil, err
	}
	p := &change.Plan{
		Action:  "backup.retention",
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:   retentionTitle("cluster "+cl.Name, req),
		Confirm: cl.Name,
		Diff:    []change.FieldChange{retentionDiff("backup.retentionPolicy", cur, req)},
		Steps: []change.Step{{
			Verb: change.Patch, Kind: "Cluster", Object: after, Patch: client.RawPatch(types.JSONPatchType, b),
			Why: "set spec.backup.retentionPolicy; refused if it changed since it was read",
		}},
		Manifests: []any{after},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Backups", "in-core Barman Cloud (spec.backup.barmanObjectStore)")
	p.Warnings = append(p.Warnings, "In-core Barman Cloud and spec.backup.retentionPolicy are deprecated and removed in CloudNativePG 1.32; move the cluster to the Barman Cloud plugin, where retention is set on the ObjectStore.")
	retentionNotes(ctx, c, p, cl.Namespace, []string{cl.Name}, cur, req, window, now, "The operator")
	return p, nil
}

func retentionTitle(what string, req RetentionRequest) string {
	if req.Remove {
		return "Remove the backup retention policy of " + what
	}
	return "Keep backups for " + req.Policy + " on " + what
}

func retentionDiff(field, cur string, req RetentionRequest) change.FieldChange {
	d := change.FieldChange{Field: field, From: cur, To: req.Policy, Removed: req.Remove}
	if req.Remove {
		d.Note = "backups are kept until deleted by hand"
	}
	return d
}

// retentionNotes adds what the new window means for existing backups.
func retentionNotes(ctx context.Context, c client.Reader, p *change.Plan, namespace string, clusters []string, cur string, req RetentionRequest, window time.Duration, now time.Time, who string) {
	if req.Remove {
		p.Add("Takes effect", "nothing is deleted any more; the object store grows until backups are removed by hand")
		p.Warnings = append(p.Warnings, "Without a retention policy, base backups and WAL accumulate in the object store forever.")
		return
	}
	p.Add("Keeps", "every backup and WAL needed to restore to any point in the last "+windowWords(req.Policy))
	p.Add("Takes effect", who+" applies it at its next retention run: expired base backups and their WAL are deleted from the object store")
	if cur != "" {
		if old, err := ParseRetention(cur); err == nil && window < old {
			p.Warnings = append(p.Warnings, fmt.Sprintf("The window shrinks from %s to %s: backups and WAL older than that are deleted from the object store for good, and restores to earlier points become impossible.", windowWords(cur), windowWords(req.Policy)))
		}
	}
	// Estimate from the Backup records which base backups fall outside.
	var list cnpgv1.BackupList
	if err := c.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return
	}
	cut := now.Add(-window)
	var outside []Summary
	for i := range list.Items {
		s := Summarize(&list.Items[i])
		if !slices.Contains(clusters, s.Cluster) || !s.Completed() || s.Method == string(cnpgv1.BackupMethodVolumeSnapshot) || s.Stopped == nil {
			continue
		}
		if s.Stopped.Before(cut) {
			outside = append(outside, s)
		}
	}
	// The newest backup before the window is still needed to restore to
	// its start.
	if n := len(outside) - 1; n > 0 {
		p.Add("Expires", fmt.Sprintf("about %d base backup(s) older than %s (the newest one before the window is kept to reach its start)", n, cut.UTC().Format("2006-01-02")))
	}
}

func windowWords(policy string) string {
	n, unit := policy[:len(policy)-1], policy[len(policy)-1]
	word := map[byte]string{'d': "day", 'w': "week", 'm': "month"}[unit]
	if n != "1" {
		word += "s"
	}
	return n + " " + word
}
