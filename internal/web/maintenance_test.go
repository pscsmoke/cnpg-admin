package web

import (
	"context"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

func TestDBMaintenanceAPI(t *testing.T) {
	cl := opsCluster()
	cl.Spec.EnableSuperuserAccess = ptr.To(true)
	cl.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:17.5"
	h := newHarness(t, cl)
	if w := h.do("GET", "/api/clusters/prod/db/pg/db-maintenance", nil); w.Code != 200 {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	w := h.do("POST", "/api/clusters/prod/db/pg/db-maintenance/plan", map[string]any{"task": "vacuum", "name": "pg-vac", "schedule": "@weekly"})
	p := decodeBody[planView](t, w)
	if w.Code != 200 || p.Confirm != "pg" {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var cj batchv1.CronJob
	if err := h.c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: "pg-vac"}, &cj); err != nil || cj.Spec.Schedule != "@weekly" {
		t.Fatalf("cronjob = %+v, %v", cj.Spec, err)
	}
	w = h.do("GET", "/api/clusters/prod/db/pg/db-maintenance", nil)
	if l := decodeBody[struct{ Runs []struct{ Name string } }](t, w); len(l.Runs) != 1 || l.Runs[0].Name != "pg-vac" {
		t.Fatalf("list: %s", w.Body)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/db-maintenance/delete/plan", map[string]any{"name": "pg-vac"})
	if p := decodeBody[planView](t, w); w.Code != 200 || p.Kind != "maintenance.delete" {
		t.Fatalf("delete plan: %d %s", w.Code, w.Body)
	}
}
