package cluster

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// Labels and annotation the operator puts on an instance's objects, as in
// its pkg/utils, and the PVC status "kubectl cnpg destroy --keep-pvc" sets.
const (
	InstanceNameLabel     = "cnpg.io/instanceName"
	ClusterLabel          = "cnpg.io/cluster"
	PVCRoleLabel          = "cnpg.io/pvcRole"
	PVCStatusAnnotation   = "cnpg.io/pvcStatus"
	PVCStatusDetached     = "detached"
	clusterAPIVersion     = "postgresql.cnpg.io/v1"
	clusterKind           = "Cluster"
	destroyDetachedReason = "already detached from the cluster"
)

// DestroyRequest asks to destroy one instance of a cluster: its pod, its
// jobs and, unless KeepPVC, its volumes.
type DestroyRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Instance is a pod name such as pg-main-2, or just its number (2).
	Instance string `json:"instance"`
	// KeepPVC detaches the instance's volumes from the cluster and keeps
	// them, instead of deleting them.
	KeepPVC bool `json:"keepPVC"`
}

// InstanceName turns "2" into "pg-main-2"; other names are returned as is.
func InstanceName(cluster, instance string) string {
	instance = strings.TrimSpace(instance)
	if _, err := strconv.Atoi(instance); err == nil {
		return cluster + "-" + instance
	}
	return instance
}

// ownedBy reports whether obj's controller is the named CNPG Cluster.
func ownedBy(obj metav1.Object, cluster string) bool {
	ref := metav1.GetControllerOf(obj)
	return ref != nil && ref.Kind == clusterKind && ref.APIVersion == clusterAPIVersion && ref.Name == cluster
}

// PlanDestroy plans what "kubectl cnpg destroy" does: delete the instance's
// pod and jobs, then delete its PersistentVolumeClaims or, with KeepPVC,
// detach them (remove the Cluster owner reference and mark them detached)
// so the data stays. The operator then sees the instance gone and, as
// spec.instances is unchanged, creates a new one with a new name.
func PlanDestroy(ctx context.Context, c client.Reader, req DestroyRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	names := instanceNames(cl)
	instance := InstanceName(cl.Name, req.Instance)
	if instance == "" {
		return nil, fmt.Errorf("pick the instance to destroy; instances: %s", orNoneList(names))
	}
	if Hibernating(cl) {
		return nil, fmt.Errorf("cluster %s is hibernated; wake it up before destroying an instance", cl.Name)
	}

	var pod *corev1.Pod
	var p corev1.Pod
	switch err := c.Get(ctx, types.NamespacedName{Namespace: cl.Namespace, Name: instance}, &p); {
	case err == nil:
		if !ownedBy(&p, cl.Name) {
			return nil, fmt.Errorf("pod %s is not an instance of cluster %s", instance, cl.Name)
		}
		pod = &p
	case apierrors.IsNotFound(err):
	default:
		return nil, fmt.Errorf("reading pod %s/%s: %w", cl.Namespace, instance, err)
	}

	var pvcList corev1.PersistentVolumeClaimList
	if err := c.List(ctx, &pvcList, client.InNamespace(cl.Namespace), client.MatchingLabels{InstanceNameLabel: instance}); err != nil {
		return nil, fmt.Errorf("listing the volumes of %s: %w", instance, err)
	}
	var owned, detached []corev1.PersistentVolumeClaim
	for _, pvc := range pvcList.Items {
		switch {
		case ownedBy(&pvc, cl.Name):
			owned = append(owned, pvc)
		case pvc.Annotations[PVCStatusAnnotation] == PVCStatusDetached && pvc.Labels[ClusterLabel] == cl.Name:
			detached = append(detached, pvc)
		}
	}
	var jobList batchv1.JobList
	if err := c.List(ctx, &jobList, client.InNamespace(cl.Namespace), client.MatchingLabels{InstanceNameLabel: instance}); err != nil {
		return nil, fmt.Errorf("listing the jobs of %s: %w", instance, err)
	}
	var jobs []batchv1.Job
	for _, j := range jobList.Items {
		if ownedBy(&j, cl.Name) {
			jobs = append(jobs, j)
		}
	}
	if pod == nil && len(owned) == 0 && len(jobs) == 0 && (req.KeepPVC || len(detached) == 0) {
		if len(detached) > 0 {
			return nil, fmt.Errorf("%s has no pod and its volumes are already detached; destroy it without keeping the volumes to delete them", instance)
		}
		return nil, fmt.Errorf("%s is not an instance of cluster %s (no pod, job or volume of it); instances: %s", instance, cl.Name, orNoneList(names))
	}

	st := cl.Status
	primary := instance == st.CurrentPrimary || instance == st.TargetPrimary
	role := "replica"
	if primary {
		role = "primary"
	}
	plan := &change.Plan{
		Action:      "instance.destroy",
		Target:      change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Confirm:     instance,
		Destructive: !req.KeepPVC || primary,
	}
	if req.KeepPVC {
		plan.Title = fmt.Sprintf("Destroy instance %s of cluster %s and keep its volumes", instance, cl.Name)
	} else {
		plan.Title = fmt.Sprintf("Destroy instance %s of cluster %s and delete its volumes", instance, cl.Name)
	}
	plan.Add("Cluster", cl.Namespace+"/"+cl.Name)
	if pod != nil {
		where := ""
		if pod.Spec.NodeName != "" {
			where = ", on node " + pod.Spec.NodeName
		}
		plan.Add("Instance", instance+" ("+role+where+")")
	} else {
		plan.Add("Instance", instance+" (no pod right now)")
	}

	if pod != nil {
		gone := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: pod.Namespace, Name: pod.Name, UID: pod.UID}}
		plan.Steps = append(plan.Steps, change.Step{Verb: change.Delete, Kind: "Pod", Object: gone, Why: "delete the instance's pod, as kubectl cnpg destroy does"})
	}
	var jobNames []string
	for _, j := range jobs {
		jobNames = append(jobNames, j.Name)
		gone := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: j.Namespace, Name: j.Name, UID: j.UID}}
		plan.Steps = append(plan.Steps, change.Step{
			Verb: change.Delete, Kind: "Job", Object: gone, Propagation: metav1.DeletePropagationBackground,
			Why: "delete the instance's job (init, join or snapshot recovery) and its pods",
		})
	}
	if len(jobNames) > 0 {
		plan.Add("Jobs", strings.Join(jobNames, ", "))
	}

	if req.KeepPVC {
		for _, pvc := range owned {
			step, err := detachStep(&pvc, cl.Name, instance)
			if err != nil {
				return nil, err
			}
			plan.Steps = append(plan.Steps, step)
		}
		plan.Add("Volumes", volumeWords(owned, "detached and kept"))
		if len(detached) > 0 {
			plan.Add("Already detached", volumeWords(detached, "kept"))
		}
	} else {
		all := append(append([]corev1.PersistentVolumeClaim{}, owned...), detached...)
		for _, pvc := range all {
			gone := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: pvc.Namespace, Name: pvc.Name, UID: pvc.UID}}
			why := "delete the volume with the instance's data"
			if !ownedBy(&pvc, cl.Name) {
				why = "delete the volume, " + destroyDetachedReason + " earlier"
			}
			plan.Steps = append(plan.Steps, change.Step{Verb: change.Delete, Kind: "PersistentVolumeClaim", Object: gone, Why: why})
		}
		plan.Add("Volumes", volumeWords(all, "deleted"))
	}

	remaining := 0
	for _, n := range names {
		if n != instance {
			remaining++
		}
	}
	if cl.Spec.Instances > 0 {
		plan.Add("Replacement", fmt.Sprintf("spec.instances stays %d, so the operator creates a new instance with a new name to replace it", cl.Spec.Instances))
	}

	// Warnings, most serious first.
	switch {
	case primary && remaining == 0:
		plan.Warnings = append(plan.Warnings, instance+" is the only instance: the database is down, and there is no replica to fail over to.")
		if !req.KeepPVC {
			plan.Warnings = append(plan.Warnings, "Its volumes hold the only copy of the data. Without a backup to restore from, the data is gone for good.")
		}
	case primary:
		plan.Warnings = append(plan.Warnings, instance+" is the primary: writes stop and the operator fails over to a replica, so recent unreplicated writes can be lost. Switch over first to avoid that.")
	default:
		plan.Warnings = append(plan.Warnings, instance+" stops serving reads and replication; the -ro and -r services move to the other instances.")
	}
	if !req.KeepPVC {
		plan.Warnings = append(plan.Warnings, "This cannot be undone. The data on the instance's volumes is deleted with them, unless their PersistentVolumes have reclaim policy Retain.")
	} else {
		plan.Warnings = append(plan.Warnings,
			"The kept volumes no longer belong to the cluster: the operator does not reuse them, and deleting the cluster leaves them behind.",
			"To delete them later, destroy "+instance+" again without keeping the volumes, or delete the PersistentVolumeClaims with kubectl.")
	}
	if st.TargetPrimary != st.CurrentPrimary {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("A switchover or failover is in progress (from %s to %s).", st.CurrentPrimary, st.TargetPrimary))
	}
	if !primary && (cl.Spec.MaxSyncReplicas > 0 || (cl.Spec.PostgresConfiguration.Synchronous != nil && cl.Spec.PostgresConfiguration.Synchronous.Number > 0)) {
		plan.Warnings = append(plan.Warnings, "The cluster uses synchronous replication: if this replica is a synchronous standby, commits may wait until its replacement has caught up.")
	}
	if pod == nil && !slices.Contains(names, instance) {
		plan.Warnings = append(plan.Warnings, instance+" is not in the cluster's instance list; only its leftover objects are removed.")
	}
	return plan, nil
}

// detachStep removes the Cluster owner reference from a PVC and marks it
// detached, as "kubectl cnpg destroy --keep-pvc" does. A JSON patch tests
// the owner reference's UID first, so the patch fails rather than remove
// the wrong reference if the list changed since planning.
func detachStep(pvc *corev1.PersistentVolumeClaim, cluster, instance string) (change.Step, error) {
	idx := -1
	for i, ref := range pvc.OwnerReferences {
		if ref.Kind == clusterKind && ref.Name == cluster {
			idx = i
			break
		}
	}
	if idx < 0 {
		return change.Step{}, fmt.Errorf("volume %s has no owner reference to cluster %s", pvc.Name, cluster)
	}
	refPath := fmt.Sprintf("/metadata/ownerReferences/%d", idx)
	ops := []jsonPatchOp{
		{Op: "test", Path: refPath + "/uid", Value: string(pvc.OwnerReferences[idx].UID)},
		{Op: "remove", Path: refPath},
	}
	if pvc.Annotations == nil {
		ops = append(ops, jsonPatchOp{Op: "add", Path: "/metadata/annotations", Value: map[string]string{PVCStatusAnnotation: PVCStatusDetached}})
	} else {
		ops = append(ops, jsonPatchOp{Op: "add", Path: annotationPath(PVCStatusAnnotation), Value: PVCStatusDetached})
	}
	if pvc.Labels == nil {
		ops = append(ops, jsonPatchOp{Op: "add", Path: "/metadata/labels", Value: map[string]string{InstanceNameLabel: instance}})
	} else {
		ops = append(ops, jsonPatchOp{Op: "add", Path: "/metadata/labels/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(InstanceNameLabel), Value: instance})
	}
	patch, err := jsonPatch(ops...)
	if err != nil {
		return change.Step{}, err
	}
	after := pvc.DeepCopy()
	after.ManagedFields = nil
	after.Status = corev1.PersistentVolumeClaimStatus{}
	after.OwnerReferences = slices.Delete(slices.Clone(after.OwnerReferences), idx, idx+1)
	if after.Annotations == nil {
		after.Annotations = map[string]string{}
	}
	after.Annotations[PVCStatusAnnotation] = PVCStatusDetached
	if after.Labels == nil {
		after.Labels = map[string]string{}
	}
	after.Labels[InstanceNameLabel] = instance
	return change.Step{
		Verb: change.Patch, Kind: "PersistentVolumeClaim", Object: after, Patch: patch,
		Why: fmt.Sprintf("detach the volume: remove the Cluster owner reference and set %s=%s, so it is kept", PVCStatusAnnotation, PVCStatusDetached),
	}, nil
}

// volumeWords lists PVCs with their role and requested size.
func volumeWords(pvcs []corev1.PersistentVolumeClaim, fate string) string {
	if len(pvcs) == 0 {
		return "none"
	}
	var parts []string
	var total resource.Quantity
	for _, pvc := range pvcs {
		s := pvc.Name
		var extra []string
		if r := pvc.Labels[PVCRoleLabel]; r != "" {
			extra = append(extra, r)
		}
		if q, ok := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
			extra = append(extra, q.String())
			total.Add(q)
		}
		if len(extra) > 0 {
			s += " (" + strings.Join(extra, ", ") + ")"
		}
		parts = append(parts, s)
	}
	out := fmt.Sprintf("%d %s: %s", len(pvcs), fate, strings.Join(parts, ", "))
	if len(pvcs) > 1 && !total.IsZero() {
		out += "; " + total.String() + " in all"
	}
	return out
}
