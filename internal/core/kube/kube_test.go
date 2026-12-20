package kube

import (
	"os"
	"path/filepath"
	"testing"
)

const twoContexts = `apiVersion: v1
kind: Config
current-context: prod
clusters:
- name: c1
  cluster: {server: https://127.0.0.1:6443}
- name: c2
  cluster: {server: https://127.0.0.1:7443}
users:
- name: u1
  user: {token: t1}
contexts:
- name: prod
  context: {cluster: c1, user: u1, namespace: databases}
- name: dev
  context: {cluster: c2, user: u1}
`

func writeKubeconfig(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(p, []byte(twoContexts), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestContexts(t *testing.T) {
	l := Loader{Kubeconfig: writeKubeconfig(t)}
	ctxs, err := l.Contexts()
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxs) != 2 || ctxs[0].Name != "dev" || ctxs[1].Name != "prod" {
		t.Fatalf("contexts = %+v", ctxs)
	}
	if ctxs[0].Current || !ctxs[1].Current {
		t.Fatalf("current flag wrong: %+v", ctxs)
	}
}

func TestDefaultNamespace(t *testing.T) {
	l := Loader{Kubeconfig: writeKubeconfig(t)}
	for ctx, want := range map[string]string{"prod": "databases", "dev": "default", "": "databases"} {
		got, err := l.DefaultNamespace(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("DefaultNamespace(%q) = %q, want %q", ctx, got, want)
		}
	}
}

func TestConnectUnknownContext(t *testing.T) {
	l := Loader{Kubeconfig: writeKubeconfig(t)}
	if _, err := l.Connect("missing"); err == nil {
		t.Fatal("expected an error for an unknown context")
	}
}
