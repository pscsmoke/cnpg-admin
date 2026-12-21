package tui

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

func TestOperateDestroyInstance(t *testing.T) {
	m, c, _ := newOperateModel(t)
	ctx := context.Background()
	owner := []metav1.OwnerReference{{APIVersion: "postgresql.cnpg.io/v1", Kind: "Cluster", Name: "billing", UID: "u", Controller: ptr.To(true)}}
	labels := map[string]string{cluster.InstanceNameLabel: "billing-1", cluster.ClusterLabel: "billing"}
	for _, o := range []client.Object{
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "billing-1", Labels: labels, OwnerReferences: owner}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "billing-1", Labels: labels, OwnerReferences: owner}},
	} {
		if err := c.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	m = pressExec(m, "O")
	m = press(m, "down") // billing-1
	m = pressExec(m, "z")
	if !strings.Contains(screen(m), "Destroy instance billing-1 of cluster billing and keep its volumes") || !strings.Contains(screen(m), `Type "billing-1"`) {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = typeText(m, "billing-1")
	m = pressExec(m, "enter")
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "billing-1"}, &corev1.Pod{}); !apierrors.IsNotFound(err) {
		t.Fatalf("pod: %v", err)
	}
	var pvc corev1.PersistentVolumeClaim
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "billing-1"}, &pvc); err != nil || pvc.Annotations[cluster.PVCStatusAnnotation] != cluster.PVCStatusDetached {
		t.Fatalf("pvc: %v %+v", err, pvc.ObjectMeta)
	}
	// Z drops the (now detached) volume.
	m = pressExec(m, "Z")
	if !strings.Contains(screen(m), "and delete its volumes") {
		t.Fatalf("screen:\n%s", screen(m))
	}
}

func TestOperateMaintenanceWindow(t *testing.T) {
	m, c, _ := newOperateModel(t)
	m = pressExec(m, "O")
	m = pressExec(m, "m")
	if !strings.Contains(screen(m), "Start a node maintenance window on cluster billing") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = typeText(m, "billing")
	m = pressExec(m, "enter")
	if got := cluster.MaintenanceOf(readCluster(t, c, m)); !got.InProgress || !got.ReusePVC {
		t.Fatalf("maintenance = %+v", got)
	}
	if !strings.Contains(screen(m), "node maintenance window open, reusePVC on") {
		t.Fatalf("screen should show the window:\n%s", screen(m))
	}
	// M flips reusePVC while open.
	m = pressExec(m, "M")
	if !strings.Contains(screen(m), "Turn reusePVC off") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = typeText(m, "billing")
	m = pressExec(m, "enter")
	if got := cluster.MaintenanceOf(readCluster(t, c, m)); !got.InProgress || got.ReusePVC {
		t.Fatalf("maintenance = %+v", got)
	}
	// m ends it, with y/n.
	m = pressExec(m, "m")
	if !strings.Contains(screen(m), "End the node maintenance window") || !strings.Contains(screen(m), "(y/n)") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "y")
	if got := cluster.MaintenanceOf(readCluster(t, c, m)); got.InProgress {
		t.Fatalf("maintenance = %+v", got)
	}
}
