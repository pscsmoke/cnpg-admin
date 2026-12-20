package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
)

func TestSchedulesAndBackupHealth(t *testing.T) {
	h := newHarness(t, opsCluster())
	ctx := context.Background()
	get := func(name string) (*cnpgv1.ScheduledBackup, error) {
		var sb cnpgv1.ScheduledBackup
		err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: name}, &sb)
		return &sb, err
	}

	// Health without a schedule warns, and the fleet carries it too.
	w := h.do("GET", "/api/clusters/prod/db/pg/backup-health", nil)
	if w.Code != 200 {
		t.Fatalf("health: %d %s", w.Code, w.Body)
	}
	hl := decodeBody[backup.Health](t, w)
	if hl.Level == backup.OK || !strings.Contains(w.Body.String(), "No ScheduledBackup") {
		t.Fatalf("health = %s", w.Body)
	}
	if w := h.do("GET", "/api/fleet", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"backupHealth"`) {
		t.Fatalf("fleet: %d %s", w.Code, w.Body)
	}

	// Five fields are refused before anything is stored.
	if w := h.do("POST", "/api/clusters/prod/db/pg/schedules/plan", map[string]any{"schedule": "0 2 * * *"}); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "5 fields") {
		t.Fatalf("five fields: %d %s", w.Code, w.Body)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/schedules/plan", map[string]any{"schedule": "0 0 2 * * *", "backupOwnerReference": "self"})
	if w.Code != 200 {
		t.Fatalf("create plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "schedule.create" || p.Confirm != "" || !strings.Contains(p.Manifest, "schedule: 0 0 2 * * *") {
		t.Fatalf("plan = %+v", p)
	}
	if _, err := get("pg-backup"); err == nil {
		t.Fatal("planning created the schedule")
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	if sb, err := get("pg-backup"); err != nil || sb.Spec.BackupOwnerReference != "self" {
		t.Fatalf("schedule = %+v, %v", sb, err)
	}

	// Edit, then suspend (needs the name), then delete.
	w = h.do("POST", "/api/clusters/prod/db/pg/schedules/pg-backup/plan", map[string]any{"action": "edit", "schedule": "0 15 3 * * *", "target": "primary"})
	if w.Code != 200 {
		t.Fatalf("edit plan: %d %s", w.Code, w.Body)
	}
	p = decodeBody[planView](t, w)
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != 200 {
		t.Fatalf("edit apply: %d %s", w.Code, w.Body)
	}
	if sb, _ := get("pg-backup"); sb.Spec.Schedule != "0 15 3 * * *" || sb.Spec.Target != "primary" {
		t.Fatalf("after edit = %+v", sb.Spec)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/schedules/pg-backup/plan", map[string]any{"action": "suspend"})
	p = decodeBody[planView](t, w)
	if p.Confirm != "pg-backup" || p.Kind != "schedule.suspend" {
		t.Fatalf("suspend plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg-backup"}); w.Code != 200 {
		t.Fatalf("suspend apply: %d %s", w.Code, w.Body)
	}
	if sb, _ := get("pg-backup"); sb.Spec.Suspend == nil || !*sb.Spec.Suspend {
		t.Fatal("not suspended")
	}

	// A schedule of another cluster, or an unknown action, is refused.
	if w := h.do("POST", "/api/clusters/prod/db/other/schedules/pg-backup/plan", map[string]any{"action": "delete"}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("other cluster: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/api/clusters/prod/db/pg/schedules/pg-backup/plan", map[string]any{"action": "explode"}); w.Code != http.StatusBadRequest {
		t.Fatalf("bad action: %d %s", w.Code, w.Body)
	}

	w = h.do("POST", "/api/clusters/prod/db/pg/schedules/pg-backup/plan", map[string]any{"action": "delete"})
	p = decodeBody[planView](t, w)
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg-backup"}); w.Code != 200 {
		t.Fatalf("delete apply: %d %s", w.Code, w.Body)
	}
	if _, err := get("pg-backup"); err == nil {
		t.Fatal("schedule still exists")
	}
}
