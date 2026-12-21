//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestSchedulingAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "sched"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "sched", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{Instances: 3, ImageName: "ghcr.io/cloudnative-pg/postgresql:17.5-system-trixie",
			StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "sched", "--yes"}
	for _, s := range [][]string{
		{"cluster", "scheduling", "set", "pg", "--anti-affinity", "required", "--zone-spread", "preferred"},
		{"cluster", "scheduling", "set", "pg", "--node-selector", "pool=db", "--toleration", "dedicated=postgres:NoSchedule"},
		{"cluster", "scheduling", "set", "pg", "--primary-update-strategy", "supervised", "--primary-update-method", "switchover"},
		{"cluster", "scheduling", "set", "pg", "--zone-spread", "required"},
	} {
		if out, errOut, err := run(t, append(s, k...)...); err != nil {
			t.Fatalf("%v: %v\n%s%s", s, err, out, errOut)
		}
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "sched", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	a := got.Spec.Affinity
	if a.PodAntiAffinityType != cnpgv1.PodAntiAffinityTypeRequired || a.NodeSelector["pool"] != "db" || len(a.Tolerations) != 1 ||
		len(got.Spec.TopologySpreadConstraints) != 1 || got.Spec.TopologySpreadConstraints[0].WhenUnsatisfiable != corev1.DoNotSchedule ||
		got.Spec.PrimaryUpdateMethod != cnpgv1.PrimaryUpdateMethodSwitchover || got.Spec.PrimaryUpdateStrategy != cnpgv1.PrimaryUpdateStrategySupervised {
		t.Fatalf("spec = %+v %+v", a, got.Spec.TopologySpreadConstraints)
	}
	out, _, err := run(t, "cluster", "scheduling", "show", "pg", "--kubeconfig", kubeconfig, "-n", "sched")
	if err != nil || !strings.Contains(out, "Scheduling of sched/pg") {
		t.Fatalf("show: %v\n%s", err, out)
	}
}
