package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/pooler"
)

func TestPoolerPlans(t *testing.T) {
	h := newHarness(t, opsCluster())
	ctx := context.Background()
	apply := func(p planView, confirm string) {
		t.Helper()
		if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": confirm}); w.Code != 200 {
			t.Fatalf("apply %s: %d %s", p.Kind, w.Code, w.Body)
		}
	}
	w := h.do("POST", "/api/clusters/prod/db/pg/poolers/plan", map[string]any{"type": "rw", "instances": 2, "poolMode": "transaction"})
	if w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "pooler.create" || !strings.Contains(p.Manifest, "poolMode: transaction") {
		t.Fatalf("plan = %+v", p)
	}
	apply(p, "")

	list := decodeBody[[]pooler.Pooler](t, h.do("GET", "/api/clusters/prod/db/pg/poolers", nil))
	if len(list) != 1 || list[0].Name != "pg-pooler-rw" || list[0].Instances != 2 {
		t.Fatalf("list = %+v", list)
	}

	p = decodeBody[planView](t, h.do("POST", "/api/clusters/prod/db/pg/poolers/pg-pooler-rw/plan", map[string]any{"action": "edit", "set": map[string]string{"default_pool_size": "30"}}))
	apply(p, "")
	p = decodeBody[planView](t, h.do("POST", "/api/clusters/prod/db/pg/poolers/pg-pooler-rw/plan", map[string]any{"action": "pause"}))
	if p.Confirm != "pg-pooler-rw" {
		t.Fatalf("pause = %+v", p)
	}
	apply(p, "pg-pooler-rw")
	var po cnpgv1.Pooler
	if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-pooler-rw"}, &po); err != nil || !*po.Spec.PgBouncer.Paused || po.Spec.PgBouncer.Parameters["default_pool_size"] != "30" {
		t.Fatalf("pooler = %+v, %v", po.Spec.PgBouncer, err)
	}

	// A pooler of another cluster is refused under this cluster's URL.
	if w := h.do("POST", "/api/clusters/prod/db/other/poolers/pg-pooler-rw/plan", map[string]any{"action": "delete"}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("other cluster: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/api/clusters/prod/db/pg/poolers/pg-pooler-rw/plan", map[string]any{"action": "explode"}); w.Code != http.StatusBadRequest {
		t.Fatalf("bad action: %d", w.Code)
	}
	p = decodeBody[planView](t, h.do("POST", "/api/clusters/prod/db/pg/poolers/pg-pooler-rw/plan", map[string]any{"action": "delete"}))
	if !p.Destructive {
		t.Fatalf("delete = %+v", p)
	}
	apply(p, "pg-pooler-rw")
	if list := decodeBody[[]pooler.Pooler](t, h.do("GET", "/api/clusters/prod/db/pg/poolers", nil)); len(list) != 0 {
		t.Fatalf("left %+v", list)
	}
}

func TestUpgradePlans(t *testing.T) {
	cl := opsCluster()
	cl.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:17.6-system-trixie"
	h := newHarness(t, cl)
	info := decodeBody[cluster.VersionInfo](t, h.do("GET", "/api/clusters/prod/db/pg/version", nil))
	if info.Image.Version() != "17.6" {
		t.Fatalf("info = %+v", info)
	}
	if w := h.do("POST", "/api/clusters/prod/db/pg/upgrade/plan", map[string]any{"method": "import", "major": 18}); w.Code != http.StatusBadRequest {
		t.Fatalf("import with major: %d", w.Code)
	}
	w := h.do("POST", "/api/clusters/prod/db/pg/upgrade/plan", map[string]any{"version": "18"})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "cluster.upgrade" || p.Confirm != "pg" || !p.Destructive || !strings.Contains(p.Title, "17 to 18") {
		t.Fatalf("plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var got cnpgv1.Cluster
	if err := h.c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil || got.Spec.ImageName != "ghcr.io/cloudnative-pg/postgresql:18-system-trixie" {
		t.Fatalf("image = %s, %v", got.Spec.ImageName, err)
	}
}
