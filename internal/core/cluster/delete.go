package cluster

import (
	"context"
	"fmt"
	"sort"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// DeleteRequest asks to delete a cluster.
type DeleteRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
}

// DeleteConfirm is what a person types to delete a cluster: its namespace
// and name, so a cluster of the same name in another namespace cannot be
// confirmed by habit.
func DeleteConfirm(namespace, name string) string { return namespace + "/" + name }

// Leftover is an object that names the cluster and stays after it is gone.
type Leftover struct {
	Kind  string   `json:"kind"`
	Names []string `json:"names"`
}

// PlanDelete plans deleting a Cluster. Kubernetes then deletes everything the
// cluster owns: its pods, its PersistentVolumeClaims (the data), services,
// and the secrets and certificates the operator made. Backups already in the
// object store or in volume snapshots are not touched. Objects that only name
// the cluster (Databases, Poolers, ScheduledBackups, Backups) stay and are
// listed, so they can be cleaned up or kept for a restore.
func PlanDelete(ctx context.Context, c client.Reader, req DeleteRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	if cl.DeletionTimestamp != nil {
		return nil, fmt.Errorf("cluster %s/%s is already being deleted (since %s)", cl.Namespace, cl.Name, cl.DeletionTimestamp.UTC().Format("2006-01-02 15:04 UTC"))
	}
	target := cl.DeepCopy()
	target.Status = cnpgv1.ClusterStatus{}
	target.ManagedFields = nil

	p := &change.Plan{
		Title:       fmt.Sprintf("Delete cluster %s and all its data", cl.Name),
		Destructive: true,
		Confirm:     DeleteConfirm(cl.Namespace, cl.Name),
		Steps: []change.Step{{
			Verb: change.Delete, Kind: "Cluster", Object: target,
			Why: "delete the Cluster; Kubernetes garbage-collects the pods, volumes, services and secrets it owns",
		}},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Instances", fmt.Sprintf("%d: %s", len(instanceNames(cl)), orNoneList(instanceNames(cl))))
	pvcs, size, pvcErr := clusterVolumes(ctx, c, cl)
	switch {
	case pvcErr != nil:
		p.Add("Volumes", "could not be listed ("+pvcErr.Error()+"); they are deleted with the cluster")
	default:
		v := fmt.Sprintf("%d PersistentVolumeClaim(s) deleted", len(pvcs))
		if !size.IsZero() {
			v += ", " + size.String() + " requested in all"
		}
		p.Add("Volumes", v)
	}
	p.Add("Backups", backupWords(cl)+"; what is already stored is kept")

	p.Warnings = append(p.Warnings,
		"This cannot be undone. The PostgreSQL data on the cluster's volumes is deleted with them, unless their PersistentVolumes have reclaim policy Retain.",
		"Every client loses its connection and the -rw, -ro and -r services are deleted; the app and superuser secrets the operator made go too.")
	if cl.Status.Phase == cnpgv1.PhaseHealthy && cl.Status.ReadyInstances > 0 && !Hibernating(cl) {
		p.Warnings = append(p.Warnings, fmt.Sprintf("The cluster is running and healthy (%d ready instance(s)).", cl.Status.ReadyInstances))
	}
	if strings.Contains(backupWords(cl), "none configured") {
		p.Warnings = append(p.Warnings, "No backup is configured for this cluster: once deleted, there is nothing to restore from.")
	} else {
		p.Warnings = append(p.Warnings, "Backups and WAL in the object store and volume snapshots stay, so you can restore later; retention stops being applied to them.")
	}
	if t := TopologyOf(cl); t.Distributed && !t.Replica {
		p.Warnings = append(p.Warnings, "It is the primary of a distributed topology: replica clusters that follow it stop receiving changes.")
	}
	for _, other := range followers(ctx, c, cl) {
		p.Warnings = append(p.Warnings, "Cluster "+other+" replicates or bootstraps from this cluster and loses its source.")
	}
	left, errs := leftovers(ctx, c, cl)
	for _, l := range left {
		p.Add("Kept", fmt.Sprintf("%s: %s", l.Kind, strings.Join(l.Names, ", ")))
	}
	for _, l := range left {
		switch l.Kind {
		case "ScheduledBackup":
			p.Warnings = append(p.Warnings, "ScheduledBackups that name it stay and start failing; delete them if the cluster is not coming back.")
		case "Pooler":
			p.Warnings = append(p.Warnings, "Poolers that name it stay, with nothing to connect to.")
		}
	}
	for _, e := range errs {
		p.Add("Not checked", e)
	}
	return p, nil
}

func clusterVolumes(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) ([]string, resource.Quantity, error) {
	var list corev1.PersistentVolumeClaimList
	var total resource.Quantity
	if err := c.List(ctx, &list, client.InNamespace(cl.Namespace), client.MatchingLabels{"cnpg.io/cluster": cl.Name}); err != nil {
		return nil, total, err
	}
	var names []string
	for _, pvc := range list.Items {
		names = append(names, pvc.Name)
		if q, ok := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
			total.Add(q)
		}
	}
	sort.Strings(names)
	return names, total, nil
}

// followers are clusters in the same namespace that use this one as an
// external cluster (replica clusters, or ones that bootstrapped from it).
func followers(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) []string {
	var list cnpgv1.ClusterList
	if err := c.List(ctx, &list, client.InNamespace(cl.Namespace)); err != nil {
		return nil
	}
	var out []string
	for _, o := range list.Items {
		if o.Name == cl.Name {
			continue
		}
		for _, e := range o.Spec.ExternalClusters {
			host := e.ConnectionParameters["host"]
			if host == cl.Name+"-rw" || host == cl.Name+"-r" || host == cl.Name+"-ro" ||
				strings.HasPrefix(host, cl.Name+"-rw.") || strings.HasPrefix(host, cl.Name+"-r.") || strings.HasPrefix(host, cl.Name+"-ro.") {
				out = append(out, o.Name)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// leftovers lists objects in the namespace that name the cluster but are
// not owned by it, so Kubernetes keeps them.
func leftovers(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) ([]Leftover, []string) {
	var out []Leftover
	var errs []string
	owned := func(o client.Object) bool {
		for _, r := range o.GetOwnerReferences() {
			if r.UID == cl.UID {
				return true
			}
		}
		return false
	}
	collect := func(kind string, list client.ObjectList, each func(func(client.Object, string))) {
		if err := c.List(ctx, list, client.InNamespace(cl.Namespace)); err != nil {
			if !meta.IsNoMatchError(err) { // not served by this CNPG version
				errs = append(errs, kind+"s: "+err.Error())
			}
			return
		}
		var names []string
		each(func(o client.Object, clusterName string) {
			if clusterName == cl.Name && !owned(o) {
				names = append(names, o.GetName())
			}
		})
		if len(names) > 0 {
			sort.Strings(names)
			out = append(out, Leftover{Kind: kind, Names: names})
		}
	}
	var dbs cnpgv1.DatabaseList
	collect("Database", &dbs, func(f func(client.Object, string)) {
		for i := range dbs.Items {
			f(&dbs.Items[i], dbs.Items[i].Spec.ClusterRef.Name)
		}
	})
	var roles cnpgv1.DatabaseRoleList
	collect("DatabaseRole", &roles, func(f func(client.Object, string)) {
		for i := range roles.Items {
			f(&roles.Items[i], roles.Items[i].Spec.ClusterRef.Name)
		}
	})
	var poolers cnpgv1.PoolerList
	collect("Pooler", &poolers, func(f func(client.Object, string)) {
		for i := range poolers.Items {
			f(&poolers.Items[i], poolers.Items[i].Spec.Cluster.Name)
		}
	})
	var sched cnpgv1.ScheduledBackupList
	collect("ScheduledBackup", &sched, func(f func(client.Object, string)) {
		for i := range sched.Items {
			f(&sched.Items[i], sched.Items[i].Spec.Cluster.Name)
		}
	})
	var backups cnpgv1.BackupList
	collect("Backup", &backups, func(f func(client.Object, string)) {
		for i := range backups.Items {
			f(&backups.Items[i], backups.Items[i].Spec.Cluster.Name)
		}
	})
	return out, errs
}
