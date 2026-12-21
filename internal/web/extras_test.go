package web

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

type fakeGitHub struct{ manifest []byte }

func (f fakeGitHub) Do(r *http.Request) (*http.Response, error) {
	body := `[{"tag_name":"v1.31.0"},{"tag_name":"v1.30.3"}]`
	if strings.HasSuffix(r.URL.Path, ".yaml") {
		body = string(f.manifest)
	}
	return &http.Response{StatusCode: 200, Status: "200 OK", Body: io.NopCloser(bytes.NewBufferString(body))}, nil
}

func TestExtrasPlans(t *testing.T) {
	src := opsCluster()
	src.Status.Image = "ghcr.io/cloudnative-pg/postgresql:17.6"
	src.Spec.Plugins = []cnpgv1.PluginConfiguration{{Name: "barman-cloud.cloudnative-pg.io", IsWALArchiver: ptr.To(true), Parameters: map[string]string{"barmanObjectName": "store"}}}
	h := newHarness(t, src)
	ctx := context.Background()

	// Replica cluster of pg.
	w := h.do("POST", "/api/clusters/prod/db/pg/replica/create/plan", map[string]any{"name": "pg-dr", "archiveTo": "dr-store"})
	if w.Code != 200 {
		t.Fatalf("replica: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "replica.create" || p.Confirm != "pg-dr" || len(p.Steps) != 2 {
		t.Fatalf("plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg-dr"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var dr cnpgv1.Cluster
	if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-dr"}, &dr); err != nil || dr.Spec.ReplicaCluster.Source != "pg" {
		t.Fatalf("pg-dr = %+v, %v", dr.Spec.ReplicaCluster, err)
	}

	// Log export.
	w = h.do("POST", "/api/clusters/prod/db/pg/otel/plan", map[string]any{"settings": map[string]any{"endpoint": "https://otel:4318"}})
	if w.Code != 200 {
		t.Fatalf("otel: %d %s", w.Code, w.Body)
	}
	if p := decodeBody[planView](t, w); p.Kind != "cluster.otel" || len(p.Diff) == 0 {
		t.Fatalf("otel plan = %+v", p)
	}
	if w := h.do("GET", "/api/clusters/prod/db/pg/otel", nil); w.Code != 200 {
		t.Fatalf("otel show: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/api/clusters/prod/db/pg/poolers/nope/otel/plan", map[string]any{"off": true}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("pooler of nobody: %d %s", w.Code, w.Body)
	}

	// pgbench.
	w = h.do("POST", "/api/clusters/prod/db/pg/bench/pgbench/plan", map[string]any{"init": true, "clients": 4, "duration": "30s"})
	if w.Code != 200 {
		t.Fatalf("pgbench: %d %s", w.Code, w.Body)
	}
	if p := decodeBody[planView](t, w); p.Kind != "bench.pgbench" || !strings.Contains(p.Manifest, "pgbench -i") && !strings.Contains(p.Manifest, "- -i") {
		t.Fatalf("pgbench plan = %+v", p)
	}
}

func TestOperatorEndpoints(t *testing.T) {
	manifest, err := os.ReadFile("../core/operator/testdata/cnpg-1.31.0-small.yaml")
	if err != nil {
		t.Fatal(err)
	}
	old := operatorHTTP
	operatorHTTP = fakeGitHub{manifest: manifest}
	defer func() { operatorHTTP = old }()
	h := newHarness(t)

	st := decodeBody[map[string]any](t, h.do("GET", "/api/contexts/prod/operator", nil))
	if st["latest"] != "1.31.0" {
		t.Fatalf("status = %v", st)
	}
	w := h.do("POST", "/api/contexts/prod/operator/manifest", map[string]any{"namespace": "pg-op", "watchNamespaces": []string{"db"}, "inPlaceUpdates": true})
	if w.Code != 200 {
		t.Fatalf("manifest: %d %s", w.Code, w.Body)
	}
	m := decodeBody[map[string]any](t, w)
	y, _ := m["yaml"].(string)
	if !strings.Contains(y, "WATCH_NAMESPACE: db") || !strings.Contains(y, "namespace: pg-op") || m["version"] != "1.31.0" {
		t.Fatalf("manifest = %v", m["upgrade"])
	}
	if w := h.do("POST", "/api/contexts/prod/operator/manifest", map[string]any{"otel": map[string]any{"endpoint": "nope"}}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad otel: %d", w.Code)
	}
}
