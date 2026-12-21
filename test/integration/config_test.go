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
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TestConfigAgainstAPIServer edits parameters, resources and the volume size
// through the CLI against a real API server with the CNPG CRDs. The
// resources are first written the way people write them ("1024Mi", a bare
// 1 for CPU), which the API server stores as given, to check the patch does
// not depend on the canonical form.
func TestConfigAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "cfg"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "cfg", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{
			Instances:             2,
			StorageConfiguration:  cnpgv1.StorageConfiguration{Size: "1Gi"},
			PostgresConfiguration: cnpgv1.PostgresConfiguration{Parameters: map[string]string{"work_mem": "4MB"}},
		},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"spec":{"resources":{"requests":{"memory":"1024Mi","cpu":1}}}}`)
	if err := c.Patch(ctx, cl, client.RawPatch(types.MergePatchType, raw)); err != nil {
		t.Fatal(err)
	}
	get := func() *cnpgv1.Cluster {
		var got cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: "cfg", Name: "pg"}, &got); err != nil {
			t.Fatal(err)
		}
		return &got
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "cfg"}

	out, _, err := run(t, append([]string{"cluster", "config", "show", "pg"}, k...)...)
	if err != nil || !strings.Contains(out, "work_mem") || !strings.Contains(out, "memory 1Gi") {
		t.Fatalf("show: %v\n%s", err, out)
	}

	args := append([]string{"cluster", "config", "set", "pg", "work_mem=16MB", "shared_buffers=256MB",
		"--memory-limit", "2Gi", "--cpu-request", "500m", "--storage-size", "2Gi"}, k...)
	out, _, err = run(t, append(args, "--dry-run")...)
	if err != nil || !strings.Contains(out, "+ postgresql.parameters.shared_buffers") || !strings.Contains(out, "[restart]") || !strings.Contains(out, "[rolling update]") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if got := get(); got.Spec.PostgresConfiguration.Parameters["work_mem"] != "4MB" {
		t.Fatalf("dry run changed parameters: %v", got.Spec.PostgresConfiguration.Parameters)
	}
	if _, _, err := runWithInput(t, "nope\n", args...); err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("wrong confirmation: %v", err)
	}
	if _, errOut, err := runWithInput(t, "pg\n", args...); err != nil {
		t.Fatalf("set: %v\n%s", err, errOut)
	}
	got := get()
	p := got.Spec.PostgresConfiguration.Parameters
	r := got.Spec.Resources
	if p["work_mem"] != "16MB" || p["shared_buffers"] != "256MB" || r.Requests.Cpu().String() != "500m" ||
		r.Requests.Memory().String() != "1Gi" || r.Limits.Memory().String() != "2Gi" || got.Spec.StorageConfiguration.Size != "2Gi" {
		t.Fatalf("after: parameters %v, resources %+v, size %s", p, r, got.Spec.StorageConfiguration.Size)
	}

	// Refusals before anything is sent.
	for want, a := range map[string][]string{
		"cannot shrink":           {"--storage-size", "1Gi"},
		"managed by the operator": {"port=5433"},
		"not a parameter":         {"wrk_mem=1MB"},
	} {
		if _, _, err := run(t, append(append([]string{"cluster", "config", "set", "pg", "--yes"}, a...), k...)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: err = %v, want %q", a, err, want)
		}
	}

	// Unset with --yes.
	if _, errOut, err := run(t, append([]string{"cluster", "config", "set", "pg", "--unset", "shared_buffers", "--memory-limit", "none", "--yes"}, k...)...); err != nil {
		t.Fatalf("unset: %v\n%s", err, errOut)
	}
	got = get()
	if _, ok := got.Spec.PostgresConfiguration.Parameters["shared_buffers"]; ok || got.Spec.Resources.Limits.Memory().String() != "0" {
		t.Fatalf("after unset: %v %+v", got.Spec.PostgresConfiguration.Parameters, got.Spec.Resources)
	}
}
