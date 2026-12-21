package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/restore"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type fakeRestore struct {
	planned []restore.Request
	created []string
	planErr error
}

func (f *fakeRestore) config() *RestoreConfig {
	stopped := now.Add(-2 * time.Hour)
	return &RestoreConfig{
		Backups: func(_ context.Context, kc, ns, name string) ([]backup.Summary, error) {
			return []backup.Summary{
				{Name: name + "-failed", Phase: "failed"},
				{Name: name + "-nightly", Phase: "completed", Method: "plugin", Stopped: &stopped},
			}, nil
		},
		Plan: func(_ context.Context, kc string, req restore.Request) (*restore.Plan, error) {
			f.planned = append(f.planned, req)
			if f.planErr != nil {
				return nil, f.planErr
			}
			return &restore.Plan{
				Request: req,
				Cluster: &cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: req.Namespace, Name: req.Name}, Spec: cnpgv1.ClusterSpec{Instances: 3}},
				From:    "Backup " + req.Backup, Base: "base", WAL: "wal", Target: req.Target.Describe(),
				Warnings: []string{"the new cluster does not archive WAL"},
			}, nil
		},
		Create: func(_ context.Context, kc string, p *restore.Plan) error {
			f.created = append(f.created, kc+"/"+p.Cluster.Namespace+"/"+p.Cluster.Name)
			return nil
		},
	}
}

func newRestoreModel(t *testing.T, f *fakeRestore) Model {
	t.Helper()
	snap := sampleSnapshot()
	m := New(context.Background(), Config{
		Fetch:   func(context.Context, time.Time) fleet.Snapshot { return snap },
		Now:     func() time.Time { return now },
		Restore: f.config(),
	})
	m = step(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	return step(m, m.Init()())
}

func execCmd(m Model, cmd tea.Cmd) Model {
	if cmd == nil {
		return m
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			m = execCmd(m, c)
		}
		return m
	}
	switch msg.(type) {
	case backupsMsg, planMsg, createdMsg, snapshotMsg, inventoryMsg, changePlanMsg, appliedMsg,
		opsDetailMsg, opsPlanMsg, opsAppliedMsg, logsMsg, credsMsg, inspectMsg, poolersMsg, certsMsg, logicalMsg, versionsMsg, configMsg, reportMsg:
		next, cmd := m.Update(msg)
		m = next.(Model)
		if _, isSnap := msg.(snapshotMsg); isSnap {
			return m
		}
		return execCmd(m, cmd)
	}
	return m
}

func pressExec(m Model, k string) Model {
	var msg tea.KeyPressMsg
	switch k {
	case "enter":
		msg = tea.KeyPressMsg{Code: tea.KeyEnter}
	default:
		msg = tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
	}
	next, cmd := m.Update(msg)
	return execCmd(next.(Model), cmd)
}

func TestRestorePointInTimeFromBackup(t *testing.T) {
	f := &fakeRestore{}
	m := newRestoreModel(t, f)
	sel, _ := m.Selected()
	m = pressExec(m, "R")
	if !m.rs.active || m.rs.src.Name != sel.Name {
		t.Fatal("restore screen did not open on the selected cluster")
	}
	out := screen(m)
	if !strings.Contains(out, "cnpg-admin restore") || !strings.Contains(out, sel.Name+"-restore") {
		t.Fatalf("screen:\n%s", out)
	}
	if len(m.rs.backups) != 1 {
		t.Fatalf("failed backups must be hidden: %+v", m.rs.backups)
	}

	// Pick the Backup, then a target time.
	m = press(m, "tab", "right")
	if !strings.Contains(screen(m), "Backup "+sel.Name+"-nightly") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = press(m, "tab", "right")
	if targetKinds[m.rs.kind].name != "time" {
		t.Fatalf("kind = %d", m.rs.kind)
	}
	m = press(m, "tab")
	for _, r := range "2026-12-20T11:00:00Z" {
		m = press(m, string(r))
	}
	m = pressExec(m, "enter")
	if len(f.planned) != 1 {
		t.Fatalf("planned = %+v", f.planned)
	}
	req := f.planned[0]
	if req.Name != sel.Name+"-restore" || req.Backup != sel.Name+"-nightly" || req.Target.Time != "2026-12-20T11:00:00Z" || req.SourceCluster != sel.Name || req.Namespace != sel.Namespace {
		t.Fatalf("request = %+v", req)
	}
	if m.rs.stage != stageReview || !strings.Contains(screen(m), "Create this cluster?") || !strings.Contains(screen(m), "time 2026-12-20T11:00:00Z") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	if len(f.created) != 0 {
		t.Fatal("created before confirmation")
	}

	// Back to the form and forward again, then confirm.
	m = press(m, "n")
	if m.rs.stage != stageForm {
		t.Fatal("n should return to the form")
	}
	m = pressExec(m, "enter")
	m = pressExec(m, "y")
	if len(f.created) != 1 || f.created[0] != sel.Context+"/"+sel.Namespace+"/"+sel.Name+"-restore" {
		t.Fatalf("created = %v", f.created)
	}
	if !strings.Contains(screen(m), "✓ Created") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = press(m, "x")
	if m.rs.active || !strings.Contains(screen(m), "cnpg-admin fleet") {
		t.Fatal("any key should return to the fleet")
	}
}

func TestRestorePlanErrorStaysOnForm(t *testing.T) {
	f := &fakeRestore{planErr: errors.New("cluster db/x already exists")}
	m := newRestoreModel(t, f)
	m = pressExec(m, "R")
	m = press(m, "tab", "tab") // latest needs no value; enter on kind checks the plan
	m = pressExec(m, "enter")
	if m.rs.stage != stageForm || !strings.Contains(screen(m), "already exists") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	if len(f.created) != 0 {
		t.Fatal("nothing should be created")
	}
	m = press(m, "esc")
	if m.rs.active {
		t.Fatal("esc should close the restore screen")
	}
}

func TestRestoreHiddenWithoutConfig(t *testing.T) {
	m := newLoaded(t)
	m = press(m, "R")
	if m.rs.active || strings.Contains(screen(m), "R restore") {
		t.Fatal("restore must be off without a RestoreConfig")
	}
}

func TestRestoreScreenFitsNarrowTerminal(t *testing.T) {
	m := newRestoreModel(t, &fakeRestore{})
	m = pressExec(m, "R")
	m = step(m, tea.WindowSizeMsg{Width: 50, Height: 20})
	for _, l := range strings.Split(screen(m), "\n") {
		if len([]rune(l)) > 50 {
			t.Fatalf("line wider than 50: %q", l)
		}
	}
}
