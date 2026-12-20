package metrics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestProxySource(t *testing.T) {
	body, err := os.ReadFile("testdata/primary.txt")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	src := ProxySource{Kubernetes: cs}
	raw, err := src.Read(context.Background(), Target{Namespace: "db", Pod: "pg-main-1"})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := raw.Max(mUp, nil); v != 1 {
		t.Errorf("up = %v", v)
	}
	if _, err := src.Read(context.Background(), Target{Namespace: "db", Pod: "pg-main-1", TLS: true}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/api/v1/namespaces/db/pods/pg-main-1:9187/proxy/metrics",
		"/api/v1/namespaces/db/pods/https:pg-main-1:9187/proxy/metrics",
	}
	for i, p := range want {
		if i >= len(paths) || paths[i] != p {
			t.Errorf("path %d = %v, want %s", i, paths, p)
		}
	}
}
