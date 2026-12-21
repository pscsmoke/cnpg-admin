package web

import (
	"net/http"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pscsmoke/cnpg-admin/internal/core/fdw"
	"github.com/pscsmoke/cnpg-admin/internal/core/replication"
)

func TestLogicalReplicationPlans(t *testing.T) {
	src := pgCluster()
	src.Name = "src"
	h := newHarness(t, pgCluster(), src)
	apply := func(p planView, confirm string) {
		t.Helper()
		if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": confirm}); w.Code != 200 {
			t.Fatalf("apply %s: %d %s", p.Kind, w.Code, w.Body)
		}
	}

	w := h.do("POST", "/api/clusters/prod/db/src/publications/plan", map[string]any{"name": "pub", "tables": []string{"public.orders"}})
	if w.Code != 200 {
		t.Fatalf("publication: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "publication.create" || !strings.Contains(p.Manifest, "kind: Publication") {
		t.Fatalf("plan = %+v", p)
	}
	apply(p, "")

	w = h.do("POST", "/api/clusters/prod/db/pg/subscriptions/plan", map[string]any{"name": "sub", "publication": "pub", "fromCluster": "src"})
	if w.Code != 200 {
		t.Fatalf("subscription: %d %s", w.Code, w.Body)
	}
	p = decodeBody[planView](t, w)
	if len(p.Diff) != 4 || p.Diff[0].To != "src-rw.db.svc" {
		t.Fatalf("plan = %+v", p)
	}
	apply(p, "")

	o := decodeBody[replication.Overview](t, h.do("GET", "/api/clusters/prod/db/pg/logical", nil))
	if len(o.Subscriptions) != 1 || len(o.Sources) != 1 || o.WALLevel != "logical" || len(o.Databases) == 0 {
		t.Fatalf("overview = %+v", o)
	}

	// A drop only looks among the URL's cluster.
	if w := h.do("POST", "/api/clusters/prod/db/pg/publications/pub/drop/plan", map[string]any{}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("drop on other cluster: %d %s", w.Code, w.Body)
	}
	p = decodeBody[planView](t, h.do("POST", "/api/clusters/prod/db/pg/subscriptions/sub/drop/plan", map[string]any{}))
	if !p.Destructive || p.Confirm != "sub" {
		t.Fatalf("drop = %+v", p)
	}
	apply(p, "sub")
}

func TestForeignDataPlans(t *testing.T) {
	d := &cnpgv1.Database{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-shop"},
		Spec:       cnpgv1.DatabaseSpec{ClusterRef: corev1.LocalObjectReference{Name: "pg"}, Name: "shop", Owner: "app"},
	}
	h := newHarness(t, pgCluster(), d)
	plan := func(body map[string]any) planView {
		t.Helper()
		w := h.do("POST", "/api/clusters/prod/db/pg/foreign-data/plan", body)
		if w.Code != 200 {
			t.Fatalf("plan %v: %d %s", body, w.Code, w.Body)
		}
		return decodeBody[planView](t, w)
	}
	apply := func(p planView, confirm string) {
		t.Helper()
		if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": confirm}); w.Code != 200 {
			t.Fatalf("apply %s: %d %s", p.Kind, w.Code, w.Body)
		}
	}
	apply(plan(map[string]any{"action": "setFdw", "database": "shop", "name": "postgres_fdw", "grant": []string{"app"}}), "")
	apply(plan(map[string]any{"action": "setServer", "database": "shop", "name": "remote", "fdw": "postgres_fdw", "setOptions": map[string]string{"host": "h"}}), "")

	es := decodeBody[[]fdw.Entry](t, h.do("GET", "/api/clusters/prod/db/pg/foreign-data", nil))
	if len(es) != 1 || len(es[0].Wrappers) != 1 || len(es[0].Servers) != 1 || es[0].Servers[0].Options[0].Value != "h" {
		t.Fatalf("entries = %+v", es)
	}
	if w := h.do("POST", "/api/clusters/prod/db/pg/foreign-data/plan", map[string]any{"action": "setServer", "database": "shop", "name": "x", "fdw": "postgres_fdw", "owner": "a"}); w.Code != http.StatusBadRequest {
		t.Fatalf("owner on server: %d", w.Code)
	}
	if w := h.do("POST", "/api/clusters/prod/db/other/foreign-data/plan", map[string]any{"action": "removeServer", "database": "shop", "name": "remote"}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("other cluster: %d %s", w.Code, w.Body)
	}
	p := plan(map[string]any{"action": "removeServer", "database": "shop", "name": "remote"})
	if !p.Destructive || p.Confirm != "remote" {
		t.Fatalf("remove = %+v", p)
	}
	apply(p, "remote")
}
