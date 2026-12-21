package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	if f, err := Load(p, false); err != nil || len(f.Metrics.Backends) != 0 {
		t.Fatalf("missing default file: %v", err)
	}
	if _, err := Load(p, true); err == nil {
		t.Fatal("a missing named file is an error")
	}
	os.WriteFile(p, []byte(`metrics:
  backends:
    prod:
      url: https://ws.eastus.prometheus.monitor.azure.com
    "*":
      url: http://prom:9090
      podLabel: k8s_pod_name
`), 0o600)
	f, err := Load(p, true)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := f.MetricsBackend("prod"); !strings.Contains(b.URL, "azure") {
		t.Errorf("prod = %+v", b)
	}
	if b, ok := f.MetricsBackend("other"); !ok || b.PodLabel != "k8s_pod_name" {
		t.Errorf("fallback = %+v", b)
	}
	os.WriteFile(p, []byte("metrics:\n  backends:\n    x:\n      url: http://p\n      bearerToken: s3cret\n"), 0o600)
	if _, err := Load(p, true); err == nil || !strings.Contains(err.Error(), "bearerTokenFile") {
		t.Errorf("inline secret: %v", err)
	}
	os.WriteFile(p, []byte("metrics:\n  backend: {}\n"), 0o600)
	if _, err := Load(p, true); err == nil {
		t.Error("unknown keys are refused")
	}
}
