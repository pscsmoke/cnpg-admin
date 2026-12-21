package cluster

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
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func ownerRef(cluster string) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: "postgresql.cnpg.io/v1", Kind: "Cluster", Name: cluster, UID: "cl-uid", Controller: ptr.To(true)}
}

func instancePod(name string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, UID: types.UID(name + "-uid"),
			Labels: map[string]string{InstanceNameLabel: name, ClusterLabel: "pg"}, OwnerReferences: []metav1.OwnerReference{ownerRef("pg")}},
		Spec: corev1.PodSpec{NodeName: "node-a"},
	}
}

func instancePVC(name, instance, role string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, UID: types.UID(name + "-uid"),
			Labels:          map[string]string{InstanceNameLabel: instance, ClusterLabel: "pg", PVCRoleLabel: role},
			Annotations:     map[string]string{PVCStatusAnnotation: "ready"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Other", Name: "x", UID: "x"}, ownerRef("pg")}},
		Spec: corev1.PersistentVolumeClaimSpec{Resources: corev1.VolumeResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}}},
	}
}

func destroyObjects() []client.Object {
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-2-join", UID: "job-uid",
		Labels: map[string]string{InstanceNameLabel: "pg-2"}, OwnerReferences: []metav1.OwnerReference{ownerRef("pg")}}}
	otherJob := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "not-ours", UID: "other",
		Labels: map[string]string{InstanceNameLabel: "pg-2"}}}
	return []client.Object{threeNodes(), instancePod("pg-1"), instancePod("pg-2"), instancePod("pg-3"),
		instancePVC("pg-2", "pg-2", "PG_DATA"), instancePVC("pg-2-wal", "pg-2", "PG_WAL"), instancePVC("pg-3", "pg-3", "PG_DATA"), job, otherJob}
}

func exists(t *testing.T, c client.Client, obj client.Object, name string) bool {
	t.Helper()
	err := c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: name}, obj)
	if apierrors.IsNotFound(err) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}

func TestPlanDestroyDeletesVolumes(t *testing.T) {
	ctx := context.Background()
	c := opsClient(t, destroyObjects()...)
	p, err := PlanDestroy(ctx, c, DestroyRequest{Namespace: "db", Cluster: "pg", Instance: "2"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "pg-2" || !p.Destructive || p.Action != "instance.destroy" || !strings.Contains(p.Title, "delete its volumes") {
		t.Fatalf("plan = %+v", p)
	}
	var kinds []string
	for _, s := range p.Steps {
		kinds = append(kinds, string(s.Verb)+" "+s.Kind+" "+s.Object.GetName())
	}
	want := "delete Pod pg-2,delete Job pg-2-join,delete PersistentVolumeClaim pg-2,delete PersistentVolumeClaim pg-2-wal"
	if strings.Join(kinds, ",") != want {
		t.Fatalf("steps = %v", kinds)
	}
	if p.Steps[1].Propagation != metav1.DeletePropagationBackground {
		t.Fatalf("job propagation = %q", p.Steps[1].Propagation)
	}
	applyBoth(t, c, p)
	if exists(t, c, &corev1.Pod{}, "pg-2") || exists(t, c, &corev1.PersistentVolumeClaim{}, "pg-2") || exists(t, c, &corev1.PersistentVolumeClaim{}, "pg-2-wal") || exists(t, c, &batchv1.Job{}, "pg-2-join") {
		t.Fatal("pg-2's objects should be gone")
	}
	if !exists(t, c, &corev1.Pod{}, "pg-3") || !exists(t, c, &corev1.PersistentVolumeClaim{}, "pg-3") || !exists(t, c, &batchv1.Job{}, "not-ours") {
		t.Fatal("other objects must stay")
	}
}

func TestPlanDestroyKeepsVolumes(t *testing.T) {
	ctx := context.Background()
	c := opsClient(t, destroyObjects()...)
	p, err := PlanDestroy(ctx, c, DestroyRequest{Namespace: "db", Cluster: "pg", Instance: "pg-2", KeepPVC: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Destructive || p.Confirm != "pg-2" || !strings.Contains(p.Title, "keep its volumes") {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	var pvc corev1.PersistentVolumeClaim
	if !exists(t, c, &pvc, "pg-2") {
		t.Fatal("volume should be kept")
	}
	if len(pvc.OwnerReferences) != 1 || pvc.OwnerReferences[0].Kind != "Other" {
		t.Fatalf("owner refs = %+v", pvc.OwnerReferences)
	}
	if pvc.Annotations[PVCStatusAnnotation] != PVCStatusDetached || pvc.Labels[InstanceNameLabel] != "pg-2" {
		t.Fatalf("metadata = %v %v", pvc.Annotations, pvc.Labels)
	}
	if exists(t, c, &corev1.Pod{}, "pg-2") {
		t.Fatal("pod should be gone")
	}

	// Again with keep: nothing left to do.
	_, err = PlanDestroy(ctx, c, DestroyRequest{Namespace: "db", Cluster: "pg", Instance: "pg-2", KeepPVC: true})
	wantErr(t, err, "already detached")

	// Without keep, the detached volumes are deleted.
	p, err = PlanDestroy(ctx, c, DestroyRequest{Namespace: "db", Cluster: "pg", Instance: "pg-2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 2 || !strings.Contains(p.Steps[0].Why, "already detached") {
		t.Fatalf("steps = %+v", p.Steps)
	}
	applyBoth(t, c, p)
	if exists(t, c, &corev1.PersistentVolumeClaim{}, "pg-2") {
		t.Fatal("detached volume should be deleted")
	}
}

func TestPlanDestroyChecks(t *testing.T) {
	ctx := context.Background()
	stranger := instancePod("pg-9")
	stranger.OwnerReferences = []metav1.OwnerReference{ownerRef("other")}
	c := opsClient(t, append(destroyObjects(), stranger)...)
	req := DestroyRequest{Namespace: "db", Cluster: "pg"}

	_, err := PlanDestroy(ctx, c, req)
	wantErr(t, err, "pick the instance")
	req.Instance = "pg-7"
	_, err = PlanDestroy(ctx, c, req)
	wantErr(t, err, "not an instance of cluster pg")
	req.Instance = "pg-9"
	_, err = PlanDestroy(ctx, c, req)
	wantErr(t, err, "not an instance of cluster pg")

	req.Instance = "pg-1"
	p, err := PlanDestroy(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "is the primary") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
	req.KeepPVC = true
	if p, err = PlanDestroy(ctx, c, req); err != nil || !p.Destructive {
		t.Fatalf("destroying the primary is destructive even when keeping volumes: %v %+v", err, p)
	}

	hib := threeNodes()
	hib.Annotations = map[string]string{HibernationAnnotation: "on"}
	_, err = PlanDestroy(ctx, opsClient(t, hib), DestroyRequest{Namespace: "db", Cluster: "pg", Instance: "pg-2"})
	wantErr(t, err, "hibernated")
}

func TestPlanDestroyOnlyInstance(t *testing.T) {
	cl := threeNodes()
	cl.Spec.Instances = 1
	cl.Status.InstanceNames = []string{"pg-1"}
	cl.Status.InstancesStatus = map[cnpgv1.PodStatus][]string{cnpgv1.PodHealthy: {"pg-1"}}
	c := opsClient(t, cl, instancePod("pg-1"), instancePVC("pg-1", "pg-1", "PG_DATA"))
	p, err := PlanDestroy(context.Background(), c, DestroyRequest{Namespace: "db", Cluster: "pg", Instance: "pg-1"})
	if err != nil {
		t.Fatal(err)
	}
	w := strings.Join(p.Warnings, " ")
	if !strings.Contains(w, "only instance") || !strings.Contains(w, "only copy") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
}

func TestInstanceName(t *testing.T) {
	if InstanceName("pg", "3") != "pg-3" || InstanceName("pg", "pg-3") != "pg-3" || InstanceName("pg", " ") != "" {
		t.Fatal("InstanceName")
	}
}
