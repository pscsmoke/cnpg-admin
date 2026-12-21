package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/provision"
)

func TestCreateCluster(t *testing.T) {
	h := newHarness(t, pgCluster())
	ctx := context.Background()

	w := h.do("GET", "/api/contexts/prod/namespaces/db/create-options", nil)
	if w.Code != 200 {
		t.Fatalf("options: %d %s", w.Code, w.Body)
	}
	o := decodeBody[provision.Options](t, w)
	if len(o.Presets) != 3 || o.Namespace != "db" || len(o.Majors) == 0 {
		t.Fatalf("options = %+v", o)
	}
	if _, ok := o.Access["createCluster"]; !ok {
		t.Fatalf("access = %+v", o.Access)
	}
	if w := h.do("GET", "/api/contexts/nope/namespaces/db/create-options", nil); w.Code != http.StatusNotFound {
		t.Fatalf("unknown context: %d", w.Code)
	}

	// A taken name and unknown fields are refused.
	if w := h.do("POST", "/api/contexts/prod/namespaces/db/clusters/plan", map[string]any{"name": "pg"}); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "already exists") {
		t.Fatalf("taken: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/api/contexts/prod/namespaces/db/clusters/plan", map[string]any{"name": "x", "replicas": 3}); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d %s", w.Code, w.Body)
	}

	w = h.do("POST", "/api/contexts/prod/namespaces/db/clusters/plan", map[string]any{
		"name": "orders", "preset": "ha", "postgresMajor": 17,
		"backup": map[string]any{"method": "volumeSnapshot", "schedule": "@daily"},
	})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "cluster.create" || p.Confirm != "orders" || len(p.Steps) != 2 || !strings.Contains(p.Manifest, "kind: ScheduledBackup") ||
		!strings.Contains(p.Manifest, "imageName: ghcr.io/cloudnative-pg/postgresql:17") {
		t.Fatalf("plan = %+v", p)
	}
	var cl cnpgv1.Cluster
	if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "orders"}, &cl); err == nil {
		t.Fatal("planning created the cluster")
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "order"}); w.Code != http.StatusBadRequest {
		t.Fatalf("wrong confirm: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "orders"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "orders"}, &cl); err != nil || cl.Spec.Instances != 3 {
		t.Fatalf("cluster = %+v, %v", cl.Spec, err)
	}
	var sb cnpgv1.ScheduledBackup
	if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "orders-backup"}, &sb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.audit.String(), `kind=cluster.create "Create cluster orders in db (High availability)" applied`) {
		t.Fatalf("audit = %s", h.audit)
	}
}

func TestCreateClusterImport(t *testing.T) {
	h := newHarness(t, pgCluster())
	ctx := context.Background()
	w := h.do("POST", "/api/contexts/prod/namespaces/db/clusters/plan", map[string]any{
		"name": "moved", "postgresMajor": 18, "database": "shop",
		"import": map[string]any{"host": "db.example.com", "user": "admin", "password": "hunter2-secret", "databases": []string{"shop"}},
	})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "hunter2-secret") {
		t.Fatalf("plan shows the password: %s", w.Body)
	}
	p := decodeBody[planView](t, w)
	if len(p.Steps) != 2 || !strings.Contains(p.Manifest, "type: microservice") || !strings.Contains(p.Manifest, "(hidden)") {
		t.Fatalf("plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "moved"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var cl cnpgv1.Cluster
	if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "moved"}, &cl); err != nil || cl.Spec.Bootstrap.InitDB.Import == nil {
		t.Fatalf("cluster = %+v, %v", cl.Spec.Bootstrap, err)
	}
	if strings.Contains(h.audit.String(), "hunter2-secret") {
		t.Fatal("audit log has the password")
	}
}
