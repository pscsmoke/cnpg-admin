package web

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

func TestBackupTargetsReloadAndGrants(t *testing.T) {
	h := newHarness(t, opsCluster())
	ctx := context.Background()
	apply := func(p planView, confirm string) {
		t.Helper()
		body := map[string]string{}
		if confirm != "" {
			body["confirm"] = confirm
		}
		if w := h.do("POST", "/api/plans/"+p.ID+"/apply", body); w.Code != 200 {
			t.Fatalf("apply %s: %d %s", p.Kind, w.Code, w.Body)
		}
	}
	plan := func(path string, body any) planView {
		t.Helper()
		w := h.do("POST", path, body)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return decodeBody[planView](t, w)
	}
	const c = "/api/clusters/prod/db/pg"

	// Create a store with credentials: the plan never echoes them.
	p := plan(c+"/targets/plan", map[string]any{"name": "s3-main", "destinationPath": "s3://acme/prod",
		"credentials": map[string]string{"ACCESS_KEY_ID": "AKIAWEB", "ACCESS_SECRET_KEY": "web-secret"}, "retentionPolicy": "30d"})
	if p.Kind != "objectstore.create" || strings.Contains(p.Manifest, "web-secret") || strings.Contains(p.Manifest, "AKIAWEB") || !strings.Contains(p.Manifest, "(hidden)") {
		t.Fatalf("plan = %+v", p)
	}
	apply(p, "")
	var sec corev1.Secret
	if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "s3-main-creds"}, &sec); err != nil || string(sec.Data["ACCESS_SECRET_KEY"]) != "web-secret" {
		t.Fatalf("secret: %v", err)
	}
	w := h.do("GET", c+"/targets", nil)
	tg := decodeBody[backup.Targets](t, w)
	if len(tg.Stores) != 1 || tg.Stores[0].Retention != "30d" {
		t.Fatalf("targets = %s", w.Body)
	}

	// Attach (typed confirm), edit, refuse delete while in use, detach, delete.
	p = plan(c+"/target/attach/plan", map[string]any{"store": "s3-main"})
	apply(p, "pg")
	var cl cnpgv1.Cluster
	_ = h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &cl)
	if s, _ := backup.StoreFor(&cl); s != "s3-main" {
		t.Fatalf("plugins = %+v", cl.Spec.Plugins)
	}
	p = plan(c+"/targets/s3-main/plan", map[string]any{"action": "edit", "walCompression": "zstd"})
	apply(p, "s3-main")
	if w := h.do("POST", c+"/targets/s3-main/plan", map[string]any{"action": "delete"}); w.Code != 422 || !strings.Contains(w.Body.String(), "used by pg") {
		t.Fatalf("delete in use: %d %s", w.Code, w.Body)
	}
	apply(plan(c+"/target/detach/plan", map[string]any{}), "pg")
	apply(plan(c+"/targets/s3-main/plan", map[string]any{"action": "delete"}), "s3-main")

	// Reload.
	apply(plan(c+"/reload/plan", map[string]any{}), "")
	_ = h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &cl)
	if cl.Annotations[cluster.ReloadAnnotation] == "" {
		t.Fatal("not reloaded")
	}
}
