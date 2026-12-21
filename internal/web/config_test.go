package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

func TestConfigEdit(t *testing.T) {
	cl := opsCluster()
	cl.Spec.PostgresConfiguration.Parameters = map[string]string{"work_mem": "4MB"}
	h := newHarness(t, cl)

	w := h.do("GET", "/api/clusters/prod/db/pg/config", nil)
	if w.Code != 200 {
		t.Fatalf("config: %d %s", w.Code, w.Body)
	}
	cfg := decodeBody[cluster.Config](t, w)
	if cfg.Parameters["work_mem"] != "4MB" || len(cfg.Catalog) < 300 {
		t.Fatalf("config = %+v (catalog %d)", cfg.Parameters, len(cfg.Catalog))
	}

	w = h.do("POST", "/api/clusters/prod/db/pg/config/plan", map[string]any{"set": map[string]string{"port": "5433"}})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "managed by the operator") {
		t.Fatalf("managed: %d %s", w.Code, w.Body)
	}

	w = h.do("POST", "/api/clusters/prod/db/pg/config/plan", map[string]any{
		"set":      map[string]string{"work_mem": "16MB", "shared_buffers": "256MB"},
		"requests": map[string]string{"memory": "2Gi"},
	})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "cluster.config" || p.Confirm != "pg" || len(p.Diff) != 3 {
		t.Fatalf("plan = %+v", p)
	}
	effects := map[string]change.Effect{}
	for _, d := range p.Diff {
		effects[d.Field] = d.Effect
	}
	if effects["postgresql.parameters.shared_buffers"] != change.Restart || effects["postgresql.parameters.work_mem"] != change.Reload || effects["resources.requests.memory"] != change.Rolling {
		t.Fatalf("effects = %v", effects)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "nope"}); w.Code != http.StatusBadRequest {
		t.Fatalf("apply with the wrong name: %d", w.Code)
	}
	// A wrong name does not use up the plan (the user can retype).
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var got cnpgv1.Cluster
	if err := h.c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.PostgresConfiguration.Parameters["shared_buffers"] != "256MB" || got.Spec.Resources.Requests.Memory().String() != "2Gi" {
		t.Fatalf("after: %v %+v", got.Spec.PostgresConfiguration.Parameters, got.Spec.Resources)
	}
}
