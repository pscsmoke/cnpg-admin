package backup

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// DeleteRequest picks Backup resources to delete: by name, or every backup
// of one cluster that matches the filters.
type DeleteRequest struct {
	Namespace string   `json:"-"`
	Names     []string `json:"names,omitempty"`
	// Cluster, with Failed or OlderThan, selects backups of that cluster.
	Cluster string `json:"cluster,omitempty"`
	// Failed selects backups that failed.
	Failed bool `json:"failed,omitempty"`
	// OlderThan selects backups that finished (or, failed ones, started)
	// longer ago than this. The newest completed backup is never selected.
	OlderThan time.Duration `json:"olderThan,omitempty"`
}

var volumeSnapshotGVK = schema.GroupVersionKind{Group: "snapshot.storage.k8s.io", Version: "v1", Kind: "VolumeSnapshot"}

// PlanDelete plans deleting Backup resources. It says, per backup, what
// goes with the record: object store data stays (retention removes it);
// VolumeSnapshots go only when the Backup owns them. Deleting the newest
// completed backup of a cluster, or a running one, is warned about.
func PlanDelete(ctx context.Context, c client.Reader, req DeleteRequest, now time.Time) (*change.Plan, error) {
	byName := len(req.Names) > 0
	filtered := req.Failed || req.OlderThan > 0
	switch {
	case byName && (req.Cluster != "" || filtered):
		return nil, fmt.Errorf("name the backups, or pick them with a cluster and --failed or --older-than, not both")
	case !byName && req.Cluster == "":
		return nil, fmt.Errorf("name the backups to delete, or give a cluster with --failed or --older-than")
	case !byName && !filtered:
		return nil, fmt.Errorf("to delete backups of cluster %s, add --failed or --older-than; to delete every one, name them", req.Cluster)
	case req.OlderThan < 0:
		return nil, fmt.Errorf("--older-than must be positive")
	}

	var list cnpgv1.BackupList
	if err := c.List(ctx, &list, client.InNamespace(req.Namespace)); err != nil {
		return nil, fmt.Errorf("listing backups in %s: %w", req.Namespace, err)
	}
	all := map[string]*cnpgv1.Backup{}
	newest := map[string]Summary{} // newest completed backup per cluster
	completed := map[string]int{}
	for i := range list.Items {
		b := &list.Items[i]
		all[b.Name] = b
		s := Summarize(b)
		if s.Completed() {
			completed[s.Cluster]++
			if n, ok := newest[s.Cluster]; !ok || sortTime(s).After(sortTime(n)) {
				newest[s.Cluster] = s
			}
		}
	}

	var picked []*cnpgv1.Backup
	if byName {
		for _, n := range req.Names {
			b, ok := all[n]
			if !ok {
				return nil, fmt.Errorf("backup %s/%s not found", req.Namespace, n)
			}
			if !slices.Contains(picked, b) {
				picked = append(picked, b)
			}
		}
	} else {
		cut := now.Add(-req.OlderThan)
		for _, b := range list.Items {
			s := Summarize(&b)
			if s.Cluster != req.Cluster {
				continue
			}
			if req.Failed && !s.Failed() {
				continue
			}
			if req.OlderThan > 0 {
				t := sortTime(s)
				if t.IsZero() || !t.Before(cut) {
					continue
				}
			}
			if n, ok := newest[s.Cluster]; ok && n.Name == s.Name {
				continue // never pick the newest restorable backup by filter
			}
			if !s.Completed() && !s.Failed() {
				continue // running or pending: leave it to finish
			}
			picked = append(picked, all[b.Name])
		}
		if len(picked) == 0 {
			return nil, fmt.Errorf("no backup of cluster %s matches; nothing to delete", req.Cluster)
		}
	}
	slices.SortFunc(picked, func(a, b *cnpgv1.Backup) int { return strings.Compare(a.Name, b.Name) })

	// The clusters, for the snapshot ownership setting.
	clusters := map[string]*cnpgv1.Cluster{}
	for _, b := range picked {
		name := b.Spec.Cluster.Name
		if _, ok := clusters[name]; ok {
			continue
		}
		var cl cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: name}, &cl); err == nil {
			clusters[name] = &cl
		} else {
			clusters[name] = nil
		}
	}

	p := &change.Plan{Action: "backup.delete"}
	var names, clusterNames []string
	snapshotsGone, objectStore := 0, 0
	deleted := map[string]int{}
	for _, b := range picked {
		s := Summarize(b)
		names = append(names, b.Name)
		if !slices.Contains(clusterNames, s.Cluster) {
			clusterNames = append(clusterNames, s.Cluster)
		}
		what := s.Method
		if s.Plugin != "" {
			what += " (" + s.Plugin + ")"
		}
		when := "-"
		if t := sortTime(s); !t.IsZero() {
			when = t.UTC().Format("2006-01-02 15:04 UTC")
		}
		line := fmt.Sprintf("%s, %s, %s", orDashWord(s.Phase), what, when)
		switch s.Method {
		case string(cnpgv1.BackupMethodVolumeSnapshot):
			gone, kept := snapshotFate(ctx, c, b, clusters[s.Cluster])
			if len(gone) > 0 {
				snapshotsGone += len(gone)
				line += "; deletes VolumeSnapshot(s) " + strings.Join(gone, ", ")
			}
			if len(kept) > 0 {
				line += "; keeps VolumeSnapshot(s) " + strings.Join(kept, ", ")
			}
		case string(cnpgv1.BackupMethodBarmanObjectStore), string(cnpgv1.BackupMethodPlugin):
			if s.Completed() {
				objectStore++
			}
		}
		p.Add(b.Name, line)
		if s.Completed() {
			deleted[s.Cluster]++
		}
		if !s.Completed() && !s.Failed() {
			p.Warnings = append(p.Warnings, fmt.Sprintf("Backup %s is %s; deleting it while it runs may leave a partial backup in the object store or a stray snapshot.", b.Name, orDashWord(s.Phase)))
		}
		if n, ok := newest[s.Cluster]; ok && n.Name == b.Name {
			p.Warnings = append(p.Warnings, fmt.Sprintf("Backup %s is the newest completed backup of cluster %s.", b.Name, s.Cluster))
		}
		del := b.DeepCopy()
		p.Steps = append(p.Steps, change.Step{Verb: change.Delete, Kind: "Backup", Object: del, Why: "delete the Backup record " + b.Name})
	}
	for _, cn := range clusterNames {
		if completed[cn] > 0 && deleted[cn] == completed[cn] {
			p.Warnings = append(p.Warnings, fmt.Sprintf("These are all the completed backups of cluster %s: it has no Backup left to restore from in Kubernetes.", cn))
		}
	}
	if objectStore > 0 {
		p.Warnings = append(p.Warnings, "Deleting a Barman Cloud Backup removes only the record in Kubernetes: the base backup stays in the object store until the retention policy removes it, and a restore can still use it by reading the object store.")
	}
	if snapshotsGone > 0 {
		p.Destructive = true
		p.Warnings = append(p.Warnings, fmt.Sprintf("%d VolumeSnapshot(s) are owned by these Backups and are deleted with them; whether the storage snapshot goes too depends on the VolumeSnapshotClass deletionPolicy.", snapshotsGone))
	}

	if len(picked) == 1 {
		p.Title = "Delete backup " + names[0]
		p.Confirm = names[0]
	} else {
		p.Title = fmt.Sprintf("Delete %d backups", len(picked))
		p.Confirm = fmt.Sprintf("delete %d backups", len(picked))
	}
	if len(clusterNames) == 1 {
		p.Target = change.Target{Namespace: req.Namespace, Cluster: clusterNames[0]}
		p.Title += " of cluster " + clusterNames[0]
	} else {
		p.Target = change.Target{Namespace: req.Namespace}
	}
	p.Details = append([]change.Detail{{Label: "Namespace", Value: req.Namespace}}, p.Details...)
	return p, nil
}

// snapshotFate reads which VolumeSnapshots of a backup Kubernetes deletes
// with it (those it owns) and which stay. When a snapshot cannot be read,
// the cluster's snapshotOwnerReference setting decides.
func snapshotFate(ctx context.Context, c client.Reader, b *cnpgv1.Backup, cl *cnpgv1.Cluster) (gone, kept []string) {
	ownedByBackup := cl != nil && cl.Spec.Backup != nil && cl.Spec.Backup.VolumeSnapshot != nil &&
		cl.Spec.Backup.VolumeSnapshot.SnapshotOwnerReference == cnpgv1.SnapshotOwnerReferenceBackup
	for _, e := range b.Status.BackupSnapshotStatus.Elements {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(volumeSnapshotGVK)
		owned := ownedByBackup
		if err := c.Get(ctx, types.NamespacedName{Namespace: b.Namespace, Name: e.Name}, u); err == nil {
			owned = false
			for _, o := range u.GetOwnerReferences() {
				if o.UID == b.UID {
					owned = true
				}
			}
		}
		if owned {
			gone = append(gone, e.Name)
		} else {
			kept = append(kept, e.Name)
		}
	}
	return gone, kept
}

func orDashWord(s string) string {
	if s == "" {
		return "pending"
	}
	return s
}
