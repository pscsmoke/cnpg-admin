package web

import (
	"context"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestCatalogsAPI(t *testing.T) {
	cl := opsCluster()
	cl.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:18.1-system-trixie"
	cl.Status.Image = cl.Spec.ImageName
	h := newHarness(t, cl)
	ctx := context.Background()
	base := "/api/contexts/prod/namespaces/db/catalogs"

	w := h.do("GET", base, nil)
	if v := decodeBody[catalogsView](t, w); w.Code != 200 || len(v.Catalogs) != 0 {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	w = h.do("POST", base+"/plan", map[string]any{"action": "create", "name": "pg", "images": map[string]string{"18": cl.Spec.ImageName}})
	p := decodeBody[planView](t, w)
	if w.Code != 200 || p.Kind != "catalog.create" {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/catalog/use/plan", map[string]any{"catalog": map[string]string{"name": "pg"}})
	p = decodeBody[planView](t, w)
	if w.Code != 200 || p.Kind != "cluster.catalog" || p.Confirm != "pg" {
		t.Fatalf("use: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var got cnpgv1.Cluster
	if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.ImageCatalogRef == nil || got.Spec.ImageName != "" {
		t.Fatalf("spec = %+v", got.Spec)
	}
	w = h.do("GET", base, nil)
	if v := decodeBody[catalogsView](t, w); len(v.Catalogs) != 1 || len(v.Catalogs[0].Users) != 1 {
		t.Fatalf("list: %s", w.Body)
	}
	if w := h.do("POST", base+"/plan", map[string]any{"action": "delete", "name": "pg"}); w.Code != 422 {
		t.Fatalf("delete in use: %d %s", w.Code, w.Body)
	}
}
