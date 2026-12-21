//go:build integration

package integration

import (
	"context"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TestBenchAgainstAPIServer creates pgbench and fio Jobs through the CLI so
// the API server validates them strictly, then cleans them up.
func TestBenchAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "bench"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "bench", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{Instances: 3, ImageName: "ghcr.io/cloudnative-pg/postgresql:17.6", StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}}}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "bench", "--yes"}
	if _, errOut, err := run(t, append([]string{"bench", "pgbench", "pg", "--init", "--job-name", "pgb", "--clients", "4", "--threads", "2", "--node-selector", "disk=ssd"}, append(k, "--", "-N")...)...); err != nil {
		t.Fatalf("pgbench: %v\n%s", err, errOut)
	}
	if _, errOut, err := run(t, append([]string{"bench", "fio", "fiot", "--storage-class", "standard", "--size", "2Gi"}, k...)...); err != nil {
		t.Fatalf("fio: %v\n%s", err, errOut)
	}
	var jobs batchv1.JobList
	if err := c.List(ctx, &jobs, client.InNamespace("bench")); err != nil || len(jobs.Items) != 2 {
		t.Fatalf("jobs: %v %d", err, len(jobs.Items))
	}
	for _, name := range []string{"pgb", "fiot"} {
		if _, errOut, err := run(t, append([]string{"bench", "cleanup", name}, k...)...); err != nil {
			t.Fatalf("cleanup %s: %v\n%s", name, err, errOut)
		}
	}
	var pvcs corev1.PersistentVolumeClaimList
	if err := c.List(ctx, &pvcs, client.InNamespace("bench")); err != nil {
		t.Fatal(err)
	}
	for _, p := range pvcs.Items {
		if p.DeletionTimestamp == nil {
			t.Fatalf("pvc %s left", p.Name)
		}
	}
}
