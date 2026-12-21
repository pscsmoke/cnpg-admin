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

func TestServicesAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "svc"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "svc", Name: "pg"},
		Spec:       cnpgv1.ClusterSpec{Instances: 3, StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	get := func() *cnpgv1.Cluster {
		var got cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: "svc", Name: "pg"}, &got); err != nil {
			t.Fatal(err)
		}
		return &got
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "svc", "--yes"}
	steps := [][]string{
		{"cluster", "service", "add", "pg", "pg-ext", "--source-range", "203.0.113.0/24", "--annotation", "service.beta.kubernetes.io/azure-load-balancer-internal=true"},
		{"cluster", "service", "add", "pg", "pg-reports", "--selector", "ro", "--type", "NodePort", "--external-traffic-policy", "Local"},
		{"cluster", "service", "disable", "pg", "ro"},
		{"cluster", "service", "disable", "pg", "r"},
		{"cluster", "service", "enable", "pg", "ro"},
		{"cluster", "service", "remove", "pg", "pg-ext"},
	}
	for _, s := range steps {
		if out, errOut, err := run(t, append(s, k...)...); err != nil {
			t.Fatalf("%v: %v\n%s%s", s, err, out, errOut)
		}
	}
	ms := get().Spec.Managed.Services
	if len(ms.Additional) != 1 || ms.Additional[0].ServiceTemplate.ObjectMeta.Name != "pg-reports" ||
		ms.Additional[0].ServiceTemplate.Spec.ExternalTrafficPolicy != corev1.ServiceExternalTrafficPolicyLocal {
		t.Fatalf("additional = %+v", ms.Additional)
	}
	if len(ms.DisabledDefaultServices) != 1 || ms.DisabledDefaultServices[0] != cnpgv1.ServiceSelectorTypeR {
		t.Fatalf("disabled = %v", ms.DisabledDefaultServices)
	}
	out, _, err := run(t, "cluster", "service", "list", "pg", "--kubeconfig", kubeconfig, "-n", "svc")
	if err != nil || !strings.Contains(out, "pg-reports") || !strings.Contains(out, "turned off") {
		t.Fatalf("list: %v\n%s", err, out)
	}
	if _, errOut, err := run(t, append([]string{"cluster", "service", "disable", "pg", "rw"}, k...)...); err == nil || !strings.Contains(errOut+err.Error(), "cannot be turned off") {
		t.Fatalf("disable rw: %v %s", err, errOut)
	}
}
