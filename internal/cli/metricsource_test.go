package cli

import (
	"context"
	"testing"

	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

// Exporter sources carry the caller's clients, which in team mode act as one
// signed-in person, so they must not be shared through the cache.
func TestMetricsSourceKeepsCallerClients(t *testing.T) {
	g := &globalOptions{}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	alice := &kube.Clients{Context: "prod", Kubernetes: k8sfake.NewClientset()}
	bob := &kube.Clients{Context: "prod", Kubernetes: k8sfake.NewClientset()}
	for _, c := range []*kube.Clients{alice, bob} {
		src, err := g.metricsSource(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		p, ok := src.(metrics.ProxySource)
		if !ok || p.Kubernetes != c.Kubernetes {
			t.Fatalf("source for %p: %#v", c, src)
		}
	}
}
