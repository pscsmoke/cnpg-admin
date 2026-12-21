package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
)

func TestFleetShowsBackupHealth(t *testing.T) {
	snap := sampleSnapshot()
	auth := &snap.Results[2].Clusters[1] // Healthy
	auth.BackupHealth = &backup.Health{Level: backup.Critical, Issues: []backup.Issue{{Level: backup.Critical, Text: "WAL archiving is failing (access denied)."}}}
	snap.Results[0].Clusters[0].BackupHealth = &backup.Health{Level: backup.OK}
	m := New(context.Background(), Config{
		Fetch: func(context.Context, time.Time) fleet.Snapshot { return snap },
		Now:   func() time.Time { return now },
	})
	m = step(m, m.Init()())
	m = step(m, tea.WindowSizeMsg{Width: 160, Height: 40})
	out := screen(m)
	if !strings.Contains(out, "BACKUPS") || !strings.Contains(out, "✖ critical") || !strings.Contains(out, "✓ ok") || !strings.Contains(out, "1 backup critical") {
		t.Fatalf("screen:\n%s", out)
	}
	for i, r := range m.rows {
		if r.Name == "auth" {
			m.cursor = i
		}
	}
	m = press(m, "enter")
	if !strings.Contains(screen(m), "WAL archiving is failing") {
		t.Fatalf("details should show the headline:\n%s", screen(m))
	}

	// "problems only" keeps a Healthy cluster whose backups are critical.
	m = press(m, "esc")
	m = press(m, "p")
	names := []string{}
	for _, c := range m.rows {
		if c.Health == cluster.Healthy && !backupProblem(c) {
			t.Fatalf("problems view kept %s", c.Name)
		}
		names = append(names, c.Name)
	}
	if !strings.Contains(strings.Join(names, ","), "auth") {
		t.Fatalf("problems view dropped auth: %v", names)
	}
}

func TestBackupsScreenSchedules(t *testing.T) {
	m, c, _ := newOperateModel(t)
	sel, _ := m.Selected()
	m = pressExec(m, "B")
	if !m.os.active || m.os.stage != oBackups {
		t.Fatalf("B should open the backups screen: %+v", m.os.stage)
	}
	out := screen(m)
	if !strings.Contains(out, "No ScheduledBackup") || !strings.Contains(out, "none · n to create one") {
		t.Fatalf("screen:\n%s", out)
	}

	// A five-field cron is refused before planning.
	m = pressExec(m, "n")
	m = typeText(m, "0 2 * * *")
	m = pressExec(m, "enter")
	if m.os.stage != oSchedNew || !strings.Contains(screen(m), "5 fields") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = press(m, "esc")
	m = pressExec(m, "n")
	m = typeText(m, "0 0 3 * * *")
	m = pressExec(m, "enter")
	if m.os.stage != oReview || !strings.Contains(screen(m), "Schedule backups of cluster "+sel.Name) {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "y")
	if m.os.stage != oBackups || !strings.Contains(screen(m), sel.Name+"-backup") {
		t.Fatalf("after create:\n%s", screen(m))
	}
	var sb cnpgv1.ScheduledBackup
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name + "-backup"}, &sb); err != nil || sb.Spec.Schedule != "0 0 3 * * *" || sb.Spec.Method != cnpgv1.BackupMethodPlugin {
		t.Fatalf("schedule = %+v, %v", sb.Spec, err)
	}

	// Edit the cron.
	m = pressExec(m, "e")
	for range "0 0 3 * * *" {
		m = press(m, "backspace")
	}
	m = typeText(m, "0 30 1 * * *")
	m = pressExec(m, "enter")
	m = pressExec(m, "y")
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name + "-backup"}, &sb); err != nil || sb.Spec.Schedule != "0 30 1 * * *" {
		t.Fatalf("after edit = %+v, %v", sb.Spec, err)
	}

	// Suspend needs the name typed.
	m = pressExec(m, "s")
	if m.os.stage != oReview || m.os.plan.Confirm != sel.Name+"-backup" {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = typeText(m, sel.Name+"-backup")
	m = pressExec(m, "enter")
	if !strings.Contains(screen(m), "suspended") {
		t.Fatalf("after suspend:\n%s", screen(m))
	}

	// Delete, then esc goes back to the operations screen.
	m = pressExec(m, "x")
	m = typeText(m, sel.Name+"-backup")
	m = pressExec(m, "enter")
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name + "-backup"}, &sb); err == nil {
		t.Fatal("schedule still exists")
	}
	m = press(m, "esc")
	if m.os.stage != oMain {
		t.Fatalf("esc should go back: %v", m.os.stage)
	}
}

func TestBackupTargetKeysAndReload(t *testing.T) {
	m, c, _ := newOperateModel(t)
	sel, _ := m.Selected()
	m = pressExec(m, "O")
	m = pressExec(m, "R")
	if m.os.stage != oReview || !strings.Contains(screen(m), "Reload cluster "+sel.Name) {
		t.Fatalf("R should plan a reload:\n%s", screen(m))
	}
	m = pressExec(m, "y")
	var cl cnpgv1.Cluster
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name}, &cl); err != nil || cl.Annotations[cluster.ReloadAnnotation] == "" {
		t.Fatalf("annotations = %v, %v", cl.Annotations, err)
	}

	m = pressExec(m, "B")
	if !strings.Contains(screen(m), "Target") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "t")
	if m.os.stage != oTarget {
		t.Fatalf("t should ask for a store: %v", m.os.stage)
	}
	for range 40 {
		m = press(m, "backspace")
	}
	m = typeText(m, "nope")
	m = pressExec(m, "enter")
	if !strings.Contains(screen(m), "nope") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = press(m, "esc")
	m = pressExec(m, "m")
	if !strings.Contains(screen(m), "does not use in-core Barman Cloud") {
		t.Fatalf("screen:\n%s", screen(m))
	}
}
