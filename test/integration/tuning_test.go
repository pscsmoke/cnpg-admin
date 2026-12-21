//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestTuneAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "tune"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "tune", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{Instances: 3, ImageName: "ghcr.io/cloudnative-pg/postgresql:17.5-system-trixie",
			Resources:            corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourceCPU: resource.MustParse("4")}},
			StorageConfiguration: cnpgv1.StorageConfiguration{Size: "100Gi"}},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := run(t, "cluster", "tune", "pg", "--kubeconfig", kubeconfig, "-n", "tune")
	if err != nil || !strings.Contains(out, "shared_buffers") || !strings.Contains(out, "2GB") {
		t.Fatalf("tune: %v\n%s%s", err, out, errOut)
	}
	if out, errOut, err := run(t, "cluster", "tune", "pg", "--kubeconfig", kubeconfig, "-n", "tune", "--apply", "--only", "shared_buffers,random_page_cost", "--yes"); err != nil {
		t.Fatalf("apply: %v\n%s%s", err, out, errOut)
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "tune", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	p := got.Spec.PostgresConfiguration.Parameters
	if p["shared_buffers"] != "2GB" || p["random_page_cost"] != "1.1" || len(p) != 2 {
		t.Fatalf("parameters = %v", p)
	}
}
