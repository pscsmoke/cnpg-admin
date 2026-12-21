//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

func TestMaintenanceAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "maint"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "maint", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{Instances: 1, ImageName: "ghcr.io/cloudnative-pg/postgresql:17.5-system-trixie", EnableSuperuserAccess: ptr.To(true),
			StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "maint", "--yes"}
	for _, s := range [][]string{
		{"maintenance", "vacuum", "pg", "--name", "pg-vac-now", "--jobs", "2"},
		{"maintenance", "reindex", "pg", "--database", "app", "--schedule", "0 3 * * 0", "--time-zone", "Europe/Berlin"},
		{"maintenance", "vacuum-full", "pg", "--name", "pg-full", "-d", "app", "-t", "public.orders"},
	} {
		if out, errOut, err := run(t, append(s, k...)...); err != nil {
			t.Fatalf("%v: %v\n%s%s", s, err, out, errOut)
		}
	}
	var job batchv1.Job
	if err := c.Get(ctx, types.NamespacedName{Namespace: "maint", Name: "pg-vac-now"}, &job); err != nil {
		t.Fatal(err)
	}
	if cmd := strings.Join(job.Spec.Template.Spec.Containers[0].Command, " "); cmd != "vacuumdb --verbose --analyze --skip-locked --jobs 2 --all" {
		t.Fatalf("command = %s", cmd)
	}
	var cj batchv1.CronJob
	if err := c.Get(ctx, types.NamespacedName{Namespace: "maint", Name: "pg-reindex"}, &cj); err != nil || *cj.Spec.TimeZone != "Europe/Berlin" {
		t.Fatalf("cronjob: %v %+v", err, cj.Spec)
	}
	out, _, err := run(t, "maintenance", "list", "pg", "--kubeconfig", kubeconfig, "-n", "maint")
	if err != nil || !strings.Contains(out, "pg-reindex") || !strings.Contains(out, "pg-full") {
		t.Fatalf("list: %v\n%s", err, out)
	}
	if out, errOut, err := run(t, append([]string{"maintenance", "delete", "pg", "pg-reindex"}, k...)...); err != nil {
		t.Fatalf("delete: %v\n%s%s", err, out, errOut)
	}
}
