//go:build integration

// Package integration runs the CLI against a real Kubernetes API server
// (envtest) with the CloudNativePG CRDs installed. Run with
// `make test-integration`, which downloads the CRDs and API server binaries.
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/pscsmoke/cnpg-admin/internal/cli"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

// envs holds each test's API server, for tests that add users. Integration
// tests do not run in parallel.
var envs = map[string]*envtest.Environment{}

func currentEnv(t *testing.T) *envtest.Environment {
	t.Helper()
	env, ok := envs[t.Name()]
	if !ok {
		t.Fatal("no API server started for this test")
	}
	return env
}

func startAPIServer(t *testing.T) (client.Client, string) {
	t.Helper()
	return startAPIServerWith(t)
}

// startAPIServerWith also installs the CRD files given.
func startAPIServerWith(t *testing.T, extra ...string) (client.Client, string) {
	t.Helper()
	crds := os.Getenv("CNPG_CRDS")
	if crds == "" {
		t.Skip("CNPG_CRDS not set; run `make test-integration`")
	}
	paths := append([]string{crds}, extra...)
	if dir := os.Getenv("PROMOP_CRDS"); dir != "" {
		paths = append(paths, dir, azureCRD(t, filepath.Join(dir, "podmonitors.yaml")))
	}
	env := &envtest.Environment{CRDInstallOptions: envtest.CRDInstallOptions{Paths: paths, ErrorIfPathMissing: true}}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("starting envtest: %v", err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	envs[t.Name()] = env
	t.Cleanup(func() { delete(envs, t.Name()) })

	user, err := env.AddUser(envtest.User{Name: "admin", Groups: []string{"system:masters"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	kc, err := user.KubeConfig()
	if err != nil {
		t.Fatal(err)
	}
	// Rename the context so the test proves --context selection works.
	parsed, err := clientcmd.Load(kc)
	if err != nil {
		t.Fatal(err)
	}
	renamed := clientcmdapi.NewConfig()
	for k, v := range parsed.Clusters {
		renamed.Clusters[k] = v
	}
	for k, v := range parsed.AuthInfos {
		renamed.AuthInfos[k] = v
	}
	for _, v := range parsed.Contexts {
		v.Namespace = "databases"
		renamed.Contexts["test-cluster"] = v
	}
	renamed.CurrentContext = "test-cluster"
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := clientcmd.WriteToFile(*renamed, path); err != nil {
		t.Fatal(err)
	}

	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(cfg, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	return c, path
}

// azureCRD writes the AKS add-on's PodMonitor CRD: the Prometheus
// Operator's under the azmonitoring.coreos.com group, which is what it is.
func azureCRD(t *testing.T, podMonitors string) string {
	t.Helper()
	b, err := os.ReadFile(podMonitors)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "azmonitoring-podmonitors.yaml")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(b), "monitoring.coreos.com", "azmonitoring.coreos.com")), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func run(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd := cli.NewRootCommand(&out, &errOut)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return out.String(), errOut.String(), err
}

func createCluster(t *testing.T, c client.Client, ns, name string, instances, ready int, phase string) {
	t.Helper()
	ctx := context.Background()
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec:       cnpgv1.ClusterSpec{Instances: instances, StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatalf("create %s/%s: %v", ns, name, err)
	}
	cl.Status = cnpgv1.ClusterStatus{Phase: phase, ReadyInstances: ready, Instances: instances, CurrentPrimary: name + "-1", Image: "ghcr.io/cloudnative-pg/postgresql:18.1"}
	if err := c.Status().Update(ctx, cl); err != nil {
		t.Fatalf("status %s/%s: %v", ns, name, err)
	}
}

func TestCLIAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	for _, ns := range []string{"databases", "analytics"} {
		if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
			t.Fatal(err)
		}
	}
	createCluster(t, c, "databases", "orders", 3, 3, cnpgv1.PhaseHealthy)
	createCluster(t, c, "databases", "billing", 3, 2, cnpgv1.PhaseHealthy)
	createCluster(t, c, "analytics", "warehouse", 2, 2, "Switchover in progress")

	t.Run("context list", func(t *testing.T) {
		out, _, err := run(t, "--kubeconfig", kubeconfig, "context", "list")
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[1], "*") || !strings.Contains(lines[1], "test-cluster") {
			t.Fatalf("output:\n%s", out)
		}
	})

	t.Run("capabilities", func(t *testing.T) {
		out, _, err := run(t, "--kubeconfig", kubeconfig, "capabilities", "-o", "json")
		if err != nil {
			t.Fatal(err)
		}
		var rows []struct {
			CNPGInstalled bool     `json:"cnpgInstalled"`
			CNPGResources []string `json:"cnpgResources"`
		}
		if err := json.Unmarshal([]byte(out), &rows); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if len(rows) != 1 || !rows[0].CNPGInstalled || !strings.Contains(strings.Join(rows[0].CNPGResources, ","), "databases") {
			t.Fatalf("rows = %+v", rows)
		}
	})

	t.Run("cluster list uses context namespace", func(t *testing.T) {
		out, _, err := run(t, "--kubeconfig", kubeconfig, "cluster", "list")
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("\n%s", out)
		if !strings.Contains(out, "orders") || !strings.Contains(out, "billing") || strings.Contains(out, "warehouse") {
			t.Fatalf("output:\n%s", out)
		}
	})

	t.Run("cluster list all namespaces as json", func(t *testing.T) {
		out, _, err := run(t, "--kubeconfig", kubeconfig, "--context", "test-cluster", "cluster", "list", "-A", "-o", "json")
		if err != nil {
			t.Fatal(err)
		}
		var rows []struct {
			Namespace, Name, Health string
		}
		if err := json.Unmarshal([]byte(out), &rows); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		got := map[string]string{}
		for _, r := range rows {
			got[r.Namespace+"/"+r.Name] = r.Health
		}
		want := map[string]string{"analytics/warehouse": "Working", "databases/billing": "Degraded", "databases/orders": "Healthy"}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s health = %q, want %q (all: %v)", k, got[k], v, got)
			}
		}
	})

	t.Run("unknown context fails", func(t *testing.T) {
		if _, _, err := run(t, "--kubeconfig", kubeconfig, "--context", "nope", "cluster", "list"); err == nil {
			t.Fatal("expected an error")
		}
	})
}
