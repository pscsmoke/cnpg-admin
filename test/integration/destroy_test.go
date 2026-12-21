//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

// TestDestroyAndMaintenanceAgainstAPIServer destroys instances (dropping and
// keeping their volumes) and opens and closes a node maintenance window
// through the CLI against a real API server, so the delete preconditions,
// job propagation, the owner-reference JSON patch and the merge patch on
// spec.nodeMaintenanceWindow are checked by Kubernetes.
func TestDestroyAndMaintenanceAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dest"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "dest", Name: "pg"},
		Spec:       cnpgv1.ClusterSpec{Instances: 3, StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	cl.Status = cnpgv1.ClusterStatus{
		Phase: cnpgv1.PhaseHealthy, Instances: 3, ReadyInstances: 3, CurrentPrimary: "pg-1", TargetPrimary: "pg-1",
		InstanceNames:   []string{"pg-1", "pg-2", "pg-3"},
		InstancesStatus: map[cnpgv1.PodStatus][]string{cnpgv1.PodHealthy: {"pg-1", "pg-2", "pg-3"}},
	}
	if err := c.Status().Update(ctx, cl); err != nil {
		t.Fatal(err)
	}
	owner := []metav1.OwnerReference{{APIVersion: "postgresql.cnpg.io/v1", Kind: "Cluster", Name: "pg", UID: cl.UID, Controller: boolPtr(true)}}
	labels := func(instance string) map[string]string {
		return map[string]string{cluster.InstanceNameLabel: instance, cluster.ClusterLabel: "pg", cluster.PVCRoleLabel: "PG_DATA"}
	}
	instance := func(name string) {
		t.Helper()
		objs := []client.Object{
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "dest", Name: name, Labels: labels(name), OwnerReferences: owner},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "postgres", Image: "postgres"}}},
			},
			&corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Namespace: "dest", Name: name, Labels: labels(name), OwnerReferences: owner,
					Annotations: map[string]string{cluster.PVCStatusAnnotation: "ready"}},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
				},
			},
		}
		for _, o := range objs {
			if err := c.Create(ctx, o); err != nil {
				t.Fatal(err)
			}
		}
	}
	instance("pg-2")
	instance("pg-3")
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Namespace: "dest", Name: "pg-3-join", Labels: labels("pg-3"), OwnerReferences: owner},
		Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"x": "y"}},
			Spec:       corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "join", Image: "postgres"}}},
		}},
	}
	if err := c.Create(ctx, job); err != nil {
		t.Fatal(err)
	}

	k := []string{"--kubeconfig", kubeconfig, "-n", "dest"}
	cmd := func(args ...string) []string { return append(append([]string{"cluster"}, args...), k...) }
	gone := func(obj client.Object, name string) bool {
		t.Helper()
		err := c.Get(ctx, types.NamespacedName{Namespace: "dest", Name: name}, obj)
		if err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
		// envtest has no controllers: a PVC keeps its protection finalizer
		// only when one is set, and none is here.
		return apierrors.IsNotFound(err) || obj.GetDeletionTimestamp() != nil
	}

	// Keep the volume of pg-2.
	if _, _, err := runWithInput(t, "pg-3\n", cmd("destroy", "pg", "2", "--keep-pvc")...); err == nil {
		t.Fatal("destroyed without the right confirmation")
	}
	out, errOut, err := runWithInput(t, "pg-2\n", cmd("destroy", "pg", "2", "--keep-pvc")...)
	if err != nil || !strings.Contains(out, "keep its volumes") {
		t.Fatalf("destroy --keep-pvc: %v\n%s\n%s", err, out, errOut)
	}
	if !gone(&corev1.Pod{}, "pg-2") {
		t.Fatal("pod pg-2 still there")
	}
	var pvc corev1.PersistentVolumeClaim
	if gone(&pvc, "pg-2") || len(pvc.OwnerReferences) != 0 || pvc.Annotations[cluster.PVCStatusAnnotation] != cluster.PVCStatusDetached {
		t.Fatalf("pvc pg-2 = %+v", pvc.ObjectMeta)
	}
	// Now delete the detached volume.
	if _, errOut, err := run(t, cmd("destroy", "pg", "pg-2", "--yes")...); err != nil {
		t.Fatalf("destroy detached: %v\n%s", err, errOut)
	}
	if !gone(&corev1.PersistentVolumeClaim{}, "pg-2") {
		t.Fatal("detached pvc pg-2 still there")
	}

	// Drop pg-3 with its job.
	if _, errOut, err := run(t, cmd("destroy", "pg", "pg-3", "--yes")...); err != nil {
		t.Fatalf("destroy: %v\n%s", err, errOut)
	}
	if !gone(&corev1.Pod{}, "pg-3") || !gone(&corev1.PersistentVolumeClaim{}, "pg-3") || !gone(&batchv1.Job{}, "pg-3-join") {
		t.Fatal("pg-3 objects still there")
	}

	// Maintenance window.
	get := func() cluster.Maintenance {
		t.Helper()
		var got cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: "dest", Name: "pg"}, &got); err != nil {
			t.Fatal(err)
		}
		return cluster.MaintenanceOf(&got)
	}
	if _, errOut, err := runWithInput(t, "pg\n", cmd("maintenance", "set", "pg")...); err != nil {
		t.Fatalf("maintenance set: %v\n%s", err, errOut)
	}
	if m := get(); !m.InProgress || !m.ReusePVC {
		t.Fatalf("after set: %+v", m)
	}
	if _, errOut, err := run(t, cmd("maintenance", "set", "pg", "--reuse-pvc=false", "--yes")...); err != nil {
		t.Fatalf("maintenance reuse off: %v\n%s", err, errOut)
	}
	if m := get(); !m.InProgress || m.ReusePVC {
		t.Fatalf("after reuse off: %+v", m)
	}
	if _, errOut, err := run(t, cmd("maintenance", "unset", "pg")...); err != nil {
		t.Fatalf("maintenance unset: %v\n%s", err, errOut)
	}
	if m := get(); m.InProgress {
		t.Fatalf("after unset: %+v", m)
	}
	if _, _, err := run(t, cmd("maintenance", "unset", "pg")...); err == nil || !strings.Contains(err.Error(), "no node maintenance window") {
		t.Fatalf("unset twice: %v", err)
	}
}
