package alerts

import (
	"os"
	"testing"

	"sigs.k8s.io/yaml"
)

// TestGoldenRules keeps testdata/rules.yaml in step with the catalog. CI
// checks it with promtool (check rules, and test rules against
// testdata/rules_test.yaml). Run with UPDATE=1 to rewrite it.
func TestGoldenRules(t *testing.T) {
	gs, err := Groups([]Target{{Namespace: "db", Name: "pg", Instances: 3}, {Namespace: "db", Name: "dev", Instances: 1}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := yaml.Marshal(map[string]any{"groups": gs})
	if err != nil {
		t.Fatal(err)
	}
	const path = "testdata/rules.yaml"
	if os.Getenv("UPDATE") != "" {
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(b) {
		t.Fatalf("%s is stale: run UPDATE=1 go test ./internal/core/alerts/", path)
	}
}
