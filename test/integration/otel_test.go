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

// TestOTelAgainstAPIServer sets and removes the log export settings of a
// cluster and a pooler through the CLI, so the merge patches are checked by
// the API server with strict field validation.
func TestOTelAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "logs"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "logs", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{Instances: 3, StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}}}
	pl := &cnpgv1.Pooler{ObjectMeta: metav1.ObjectMeta{Namespace: "logs", Name: "pg-rw"},
		Spec: cnpgv1.PoolerSpec{Cluster: cnpgv1.LocalObjectReference{Name: "pg"}, Type: "rw", PgBouncer: &cnpgv1.PgBouncerSpec{PoolMode: "session"}}}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, pl); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "logs", "--yes"}
	set := []string{"--endpoint", "https://otel.obs.svc:4317", "--protocol", "grpc", "--headers-secret", "otel-auth", "--ca-secret", "otel-ca"}
	for _, kind := range []string{"cluster", "pooler"} {
		name := map[string]string{"cluster": "pg", "pooler": "pg-rw"}[kind]
		args := append(append([]string{kind, "otel", "set", name}, set...), k...)
		if _, errOut, err := run(t, args...); err != nil {
			t.Fatalf("%s otel set: %v\n%s", kind, err, errOut)
		}
		out, errOut, err := run(t, kind, "otel", "show", name, "--kubeconfig", kubeconfig, "-n", "logs")
		if err != nil {
			t.Fatalf("%s otel show: %v\n%s", kind, err, errOut)
		}
		if !contains(out, "https://otel.obs.svc:4317") || !contains(out, "CA from Secret otel-ca") {
			t.Fatalf("%s show:\n%s", kind, out)
		}
		if _, errOut, err := run(t, append([]string{kind, "otel", "off", name}, k...)...); err != nil {
			t.Fatalf("%s otel off: %v\n%s", kind, err, errOut)
		}
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "logs", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Spec.Env) != 0 || len(got.Spec.EnvFrom) != 0 || got.Spec.ProjectedVolumeTemplate != nil {
		t.Fatalf("cluster spec after off: %+v", got.Spec)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
