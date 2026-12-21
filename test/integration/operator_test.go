//go:build integration

package integration

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

// TestOperatorManifestAgainstAPIServer customises the real release manifest
// through the CLI and has the API server check every object with strict
// field validation (a dry run; the namespace is created for real).
func TestOperatorManifestAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	out, errOut, err := run(t, "operator", "manifest", "--from-file", os.Getenv("CNPG_CRDS"), "-n", "pg-operator",
		"--replicas", "2", "--watch-namespace", "db", "--in-place-updates=true", "--control-plane",
		"--otel-endpoint", "https://otel.obs.svc:4317", "--otel-protocol", "grpc", "--otel-headers-secret", "otel-auth", "--otel-ca-secret", "otel-ca",
		"--kubeconfig", kubeconfig)
	if err != nil {
		t.Fatalf("manifest: %v\n%s", err, errOut)
	}
	// CI runs the suite against several releases; the version comes from the
	// manifest file name (cnpg-X.Y.Z.yaml).
	version := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(os.Getenv("CNPG_CRDS")), "cnpg-"), ".yaml")
	if !strings.Contains(errOut, "Install CloudNativePG "+version) {
		t.Fatalf("summary:\n%s", errOut)
	}
	docs := strings.Split(out, "\n---\n")
	if len(docs) < 20 {
		t.Fatalf("only %d objects", len(docs))
	}
	for i, d := range docs {
		var obj map[string]any
		if err := yaml.Unmarshal([]byte(d), &obj); err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: obj}
		var opts []client.CreateOption
		if u.GetKind() != "Namespace" {
			opts = append(opts, client.DryRunAll)
		}
		opts = append(opts, client.FieldValidation("Strict"))
		err := c.Create(ctx, u, opts...)
		if err != nil && u.GetKind() == "CustomResourceDefinition" && strings.Contains(err.Error(), "already exists") {
			continue // installed by the test setup
		}
		if err != nil {
			t.Fatalf("object %d (%s %s): %v", i, u.GetKind(), u.GetName(), err)
		}
	}
}
