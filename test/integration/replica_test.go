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
	"k8s.io/utils/ptr"
)

// TestReplicaCreateAgainstAPIServer creates a replica cluster through the
// CLI, so the API server checks the new Cluster and the JSON patch that adds
// it to the source's externalClusters with strict field validation.
func TestReplicaCreateAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "dr"}}); err != nil {
		t.Fatal(err)
	}
	src := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "dr", Name: "pg-east"},
		Spec: cnpgv1.ClusterSpec{
			Instances:            3,
			StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"},
			Plugins: []cnpgv1.PluginConfiguration{{
				Name: "barman-cloud.cloudnative-pg.io", IsWALArchiver: ptr.To(true),
				Parameters: map[string]string{"barmanObjectName": "east-store"},
			}},
		},
	}
	if err := c.Create(ctx, src); err != nil {
		t.Fatal(err)
	}
	args := []string{"cluster", "replica", "create", "pg-west", "--source", "pg-east", "--archive-to", "west-store", "--kubeconfig", kubeconfig, "-n", "dr"}
	if _, errOut, err := runWithInput(t, "nope\n", args...); err == nil {
		t.Fatalf("created without confirmation:\n%s", errOut)
	}
	out, errOut, err := runWithInput(t, "pg-west\n", args...)
	if err != nil {
		t.Fatalf("replica create: %v\n%s", err, errOut)
	}
	if !strings.Contains(out, "Create replica cluster pg-west of pg-east") {
		t.Fatalf("output:\n%s", out)
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "dr", Name: "pg-west"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.ReplicaCluster == nil || got.Spec.ReplicaCluster.Primary != "pg-east" || got.Spec.Bootstrap.Recovery == nil {
		t.Fatalf("replica spec = %+v", got.Spec)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "dr", Name: "pg-east"}, src); err != nil {
		t.Fatal(err)
	}
	if src.Spec.ReplicaCluster == nil || src.Spec.ReplicaCluster.Primary != "pg-east" || len(src.Spec.ExternalClusters) != 1 {
		t.Fatalf("source spec = %+v", src.Spec)
	}

	// The new cluster can now be the target of a demotion of the source.
	if _, errOut, err := run(t, "cluster", "replica", "demote", "pg-east", "--to", "pg-west", "--dry-run", "--kubeconfig", kubeconfig, "-n", "dr"); err != nil {
		t.Fatalf("demote dry run: %v\n%s", err, errOut)
	}
}
