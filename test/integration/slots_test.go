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

func TestSlotsAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "slots"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "slots", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{Instances: 3, ImageName: "ghcr.io/cloudnative-pg/postgresql:17.5-system-trixie",
			StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "slots", "--yes"}
	for _, s := range [][]string{
		{"cluster", "slots", "set", "pg", "--logical-sync"},
		{"cluster", "slots", "set", "pg", "--sync-replicas", "--exclude", "^tmp_", "--update-interval", "15"},
		{"cluster", "slots", "set", "pg", "--logical-sync=false"},
		{"cluster", "slots", "set", "pg", "--logical-sync"},
	} {
		if out, errOut, err := run(t, append(s, k...)...); err != nil {
			t.Fatalf("%v: %v\n%s%s", s, err, out, errOut)
		}
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "slots", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	rs := got.Spec.ReplicationSlots
	if !rs.HighAvailability.SynchronizeLogicalDecoding || rs.UpdateInterval != 15 || rs.SynchronizeReplicas == nil || rs.SynchronizeReplicas.ExcludePatterns[0] != "^tmp_" ||
		got.Spec.PostgresConfiguration.Parameters["hot_standby_feedback"] != "on" {
		t.Fatalf("spec = %+v %+v", rs, got.Spec.PostgresConfiguration.Parameters)
	}
	out, _, err := run(t, "cluster", "slots", "show", "pg", "--kubeconfig", kubeconfig, "-n", "slots")
	if err != nil || !strings.Contains(out, "carries on after a failover") {
		t.Fatalf("show: %v\n%s", err, out)
	}
}
