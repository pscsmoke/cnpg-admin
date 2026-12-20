package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/podlog"
)

func TestQueryAuditAndAdminAudit(t *testing.T) {
	h := newHarness(t, pgCluster())

	w := h.do("GET", "/api/clusters/prod/db/pg/query-audit", nil)
	if w.Code != 200 {
		t.Fatalf("settings: %d %s", w.Code, w.Body)
	}
	st := decodeBody[struct {
		Settings cluster.QueryAudit `json:"settings"`
		Classes  []string           `json:"classes"`
	}](t, w)
	if st.Settings.Enabled || len(st.Classes) == 0 {
		t.Fatalf("settings = %+v", st)
	}

	if w := h.do("POST", "/api/clusters/prod/db/pg/query-audit/plan", map[string]any{"classes": []string{"nope"}}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad class: %d %s", w.Code, w.Body)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/query-audit/plan", map[string]any{"classes": []string{"ddl", "role"}, "logParameter": true})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Confirm != "pg" || p.Kind != "cluster.query-audit" {
		t.Fatalf("plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	w = h.do("GET", "/api/clusters/prod/db/pg/query-audit", nil)
	if !strings.Contains(w.Body.String(), `"pgaudit.log":"ddl, role"`) {
		t.Fatalf("after apply: %s", w.Body)
	}

	// Logs: the fake clientset has no pgaudit lines, but the read works.
	w = h.do("GET", "/api/clusters/prod/db/pg/query-audit/logs?class=DDL&since=1h", nil)
	if w.Code != 200 {
		t.Fatalf("logs: %d %s", w.Code, w.Body)
	}
	if res := decodeBody[podlog.AuditResult](t, w); len(res.Entries) != 0 || res.Scanned == 0 {
		t.Fatalf("logs = %+v", res)
	}
	if w := h.do("GET", "/api/clusters/prod/db/pg/query-audit/logs?since=soon", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("bad since: %d", w.Code)
	}

	// The apply is in the admin audit log, with the browser's address.
	w = h.do("GET", "/api/audit?action=cluster", nil)
	if w.Code != 200 {
		t.Fatalf("audit: %d %s", w.Code, w.Body)
	}
	log := decodeBody[struct {
		Path    string         `json:"path"`
		Records []audit.Record `json:"records"`
	}](t, w)
	if log.Path != h.log || len(log.Records) != 1 {
		t.Fatalf("audit = %+v", log)
	}
	r := log.Records[0]
	if r.Action != "cluster.query-audit" || r.Result != audit.Applied || r.Interface != audit.Web || r.Actor.Remote == "" || r.Context != "prod" || r.Event != "written" {
		t.Fatalf("record = %+v", r)
	}
	if w := h.do("GET", "/api/audit?action=database", nil); !strings.Contains(w.Body.String(), `"records":[]`) {
		t.Fatalf("filtered: %s", w.Body)
	}
	w = h.do("GET", "/api/audit/verify", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"problems":[]`) {
		t.Fatalf("verify: %d %s", w.Code, w.Body)
	}
	if w := h.do("GET", "/api/contexts/prod/audit-events", nil); w.Code != 200 {
		t.Fatalf("events: %d %s", w.Code, w.Body)
	}
	if w := h.do("GET", "/api/session", nil); !strings.Contains(w.Body.String(), h.log) {
		t.Fatalf("session: %s", w.Body)
	}
}
