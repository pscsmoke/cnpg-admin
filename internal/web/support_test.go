package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/podlog"
)

func TestDeleteCluster(t *testing.T) {
	h := newHarness(t, pgCluster())
	w := h.do("POST", "/api/clusters/prod/db/pg/delete/plan", map[string]string{})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "cluster.delete" || p.Confirm != "db/pg" || !p.Destructive || p.Steps[0].Verb != "delete" {
		t.Fatalf("plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg"}); w.Code != http.StatusBadRequest {
		t.Fatalf("apply with the bare name: %d", w.Code)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "db/pg"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var cl cnpgv1.Cluster
	if err := h.c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: "pg"}, &cl); !apierrors.IsNotFound(err) {
		t.Fatalf("cluster still there: %v", err)
	}
	if !strings.Contains(h.audit.String(), "kind=cluster.delete") || !strings.Contains(h.audit.String(), "applied") {
		t.Fatalf("audit = %s", h.audit)
	}
}

func TestDetailHasSupportCheckAndReport(t *testing.T) {
	cl := pgCluster()
	cl.Status.Image = "ghcr.io/cloudnative-pg/postgresql:14.25"
	pod := func(name string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, Labels: map[string]string{"cnpg.io/cluster": "pg", "cnpg.io/podRole": "instance"}}}
	}
	h := newHarness(t, cl, pod("pg-1"), pod("pg-2"))
	w := h.do("GET", "/api/clusters/prod/db/pg", nil)
	d := decodeBody[cluster.Detail](t, w)
	if d.Support == nil || d.Support.Level != "critical" || d.Support.Postgres.Version != "14.25" {
		t.Fatalf("support = %+v", d.Support)
	}
	w = h.do("GET", "/api/fleet", nil)
	if !strings.Contains(w.Body.String(), `"support"`) {
		t.Fatalf("fleet lacks support: %s", w.Body)
	}

	w = h.do("GET", "/api/clusters/prod/db/pg/logs?all=true", nil)
	all := decodeBody[podlog.AllResult](t, w)
	if w.Code != 200 || len(all.Instances) != 2 || len(all.Lines) != 2 || all.Lines[0].Pod == "" {
		t.Fatalf("all logs: %d %+v", w.Code, all)
	}
	if w := h.do("GET", "/api/clusters/prod/db/pg/logs?all=true&instance=pg-1", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("all with instance: %d", w.Code)
	}

	w = h.do("GET", "/api/clusters/prod/db/pg/report", nil)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/markdown") ||
		!strings.Contains(w.Header().Get("Content-Disposition"), "cnpg-report-db-pg-") || !strings.Contains(w.Body.String(), "# Diagnostics report: cluster db/pg") {
		t.Fatalf("report: %d %v\n%s", w.Code, w.Header(), w.Body)
	}
	w = h.do("GET", "/api/clusters/prod/db/pg/report?format=json&logs=false", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), `"logs"`) || !strings.Contains(w.Header().Get("Content-Disposition"), ".json") {
		t.Fatalf("json report: %d %s", w.Code, w.Body)
	}
	if w := h.do("GET", "/api/clusters/prod/db/pg/report?format=pdf", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("bad format: %d", w.Code)
	}
}
