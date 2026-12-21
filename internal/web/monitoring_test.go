package web

import (
	"strings"
	"testing"

	"github.com/pscsmoke/cnpg-admin/internal/core/monitoring"
)

func TestMonitoringSetupAndPlan(t *testing.T) {
	h := newHarness(t, opsCluster())

	// No PodMonitor CRD is discoverable here, so the default is a scrape
	// config.
	w := h.do("POST", "/api/clusters/prod/db/pg/monitoring/setup", map[string]any{})
	if w.Code != 200 {
		t.Fatalf("setup: %d %s", w.Code, w.Body)
	}
	v := decodeBody[setupView](t, w)
	if v.Setup == nil || v.Setup.Target != monitoring.ScrapeConfig || !strings.Contains(v.Setup.Files[0].Content, "regex: db/pg") {
		t.Fatalf("setup = %+v", v)
	}

	// An OTel setup without a URL explains itself instead of failing.
	w = h.do("POST", "/api/clusters/prod/db/pg/monitoring/setup", map[string]any{"target": "otel"})
	if v := decodeBody[setupView](t, w); w.Code != 200 || !strings.Contains(v.Error, "remote-write URL") {
		t.Fatalf("otel without url: %d %+v", w.Code, v)
	}

	if w := h.do("POST", "/api/clusters/prod/db/pg/monitoring/plan", map[string]any{}); w.Code != 400 {
		t.Fatalf("plan without target: %d", w.Code)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/monitoring/plan", map[string]any{"target": "podmonitor", "labels": map[string]string{"release": "kps"}})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "monitoring.setup" || len(p.Steps) != 1 || p.Steps[0].Kind != "PodMonitor" || !strings.Contains(p.Manifest, "release: kps") {
		t.Fatalf("plan = %+v", p)
	}

	w = h.do("GET", "/api/clusters/prod/db/pg/monitoring/check", nil)
	if w.Code != 200 {
		t.Fatalf("check: %d %s", w.Code, w.Body)
	}
	r := decodeBody[monitoring.Report](t, w)
	if len(r.Instances) == 0 {
		t.Fatalf("check = %+v", r)
	}
}
