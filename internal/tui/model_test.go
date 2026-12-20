package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
)

var now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func sampleSnapshot() fleet.Snapshot {
	backup := now.Add(-3 * time.Hour)
	return fleet.Snapshot{At: now.Add(-5 * time.Second), Results: []fleet.ContextResult{
		{Context: "dev", Clusters: []cluster.Summary{
			{Context: "dev", Namespace: "apps", Name: "orders", Health: cluster.Healthy, Phase: "Cluster in healthy state", Instances: 1, ReadyInstances: 1, Primary: "orders-1", Image: "ghcr.io/cloudnative-pg/postgresql:18", LastBackup: &backup, Created: now.Add(-48 * time.Hour)},
		}},
		{Context: "edge", Err: errors.New(`context "edge": dial tcp 10.0.0.1:6443: connection refused`)},
		{Context: "prod", Clusters: []cluster.Summary{
			{Context: "prod", Namespace: "db", Name: "billing", Health: cluster.Degraded, Instances: 3, ReadyInstances: 1, Primary: "billing-2", Created: now.Add(-24 * time.Hour)},
			{Context: "prod", Namespace: "db", Name: "auth", Health: cluster.Healthy, Instances: 3, ReadyInstances: 3, Primary: "auth-1", Created: now.Add(-time.Hour)},
			{Context: "prod", Namespace: "db", Name: "search", Health: cluster.Working, Instances: 3, ReadyInstances: 2, Primary: "search-1", Created: now.Add(-2 * time.Hour)},
		}},
	}}
}

func newLoaded(t *testing.T) Model {
	t.Helper()
	snap := sampleSnapshot()
	m := New(context.Background(), Config{
		Fetch:   func(context.Context, time.Time) fleet.Snapshot { return snap },
		Refresh: 15 * time.Second,
		Now:     func() time.Time { return now },
	})
	m = step(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	return step(m, m.Init()())
}

func step(m Model, msg tea.Msg) Model {
	next, _ := m.Update(msg)
	return next.(Model)
}

func press(m Model, keys ...string) Model {
	for _, k := range keys {
		var msg tea.KeyPressMsg
		switch k {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		case "up":
			msg = tea.KeyPressMsg{Code: tea.KeyUp}
		case "tab":
			msg = tea.KeyPressMsg{Code: tea.KeyTab}
		case "left":
			msg = tea.KeyPressMsg{Code: tea.KeyLeft}
		case "backspace":
			msg = tea.KeyPressMsg{Code: tea.KeyBackspace}
		case "right":
			msg = tea.KeyPressMsg{Code: tea.KeyRight}
		default:
			r := []rune(k)[0]
			msg = tea.KeyPressMsg{Code: r, Text: k}
		}
		m = step(m, msg)
	}
	return m
}

func screen(m Model) string { return ansi.Strip(m.View().Content) }

func names(m Model) string {
	var out []string
	for _, r := range m.rows {
		out = append(out, r.Name)
	}
	return strings.Join(out, ",")
}

func TestFleetViewShowsClustersHealthAndErrors(t *testing.T) {
	m := newLoaded(t)
	s := screen(m)
	for _, want := range []string{
		"4 clusters", "2 healthy", "1 degraded", "1 working",
		"3 contexts (1 unreachable)", "updated 5s ago",
		"CONTEXT", "billing", "1/3", "● Degraded", "3h ago", "never",
		"Unreachable contexts", `context "edge": dial tcp`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("screen missing %q\n%s", want, s)
		}
	}
	if !m.View().AltScreen {
		t.Error("view should use the alternate screen")
	}
}

func TestDefaultSortPutsProblemsFirst(t *testing.T) {
	m := newLoaded(t)
	if got := names(m); got != "billing,search,orders,auth" && got != "billing,search,auth,orders" {
		t.Fatalf("rows = %s", got)
	}
	// Ties break on context/namespace/name, so dev/orders comes before prod/auth.
	if got := names(m); got != "billing,search,orders,auth" {
		t.Errorf("rows = %s", got)
	}
	m = press(m, "s") // context
	if got := names(m); got != "orders,auth,billing,search" {
		t.Errorf("sort by context: %s", got)
	}
	m = press(m, "s") // name
	if got := names(m); got != "auth,billing,orders,search" {
		t.Errorf("sort by name: %s", got)
	}
	m = press(m, "s") // age, newest first
	if got := names(m); got != "auth,search,billing,orders" {
		t.Errorf("sort by age: %s", got)
	}
}

func TestProblemsOnlyAndFilter(t *testing.T) {
	m := newLoaded(t)
	m = press(m, "p")
	if got := names(m); got != "billing,search" {
		t.Errorf("problems only: %s", got)
	}
	if !strings.Contains(screen(m), "problems only") {
		t.Error("status line should say problems only")
	}
	m = press(m, "p", "/", "p", "r", "o", "d", " ", "a", "u")
	if got := names(m); got != "auth" {
		t.Errorf("filter 'prod au': %s", got)
	}
	m = press(m, "enter")
	if m.filtering || !strings.Contains(screen(m), "filter: prod au") {
		t.Errorf("enter should keep the filter\n%s", screen(m))
	}
	m = press(m, "esc")
	if got := names(m); got != "billing,search,orders,auth" {
		t.Errorf("esc should clear the filter: %s", got)
	}
	m = press(m, "/", "z", "z", "z", "enter")
	if !strings.Contains(screen(m), "No clusters match") {
		t.Errorf("empty filter result not explained\n%s", screen(m))
	}
}

func TestDetailsFollowCursorAndSurviveRefresh(t *testing.T) {
	m := newLoaded(t)
	m = press(m, "down", "enter")
	s := screen(m)
	if !strings.Contains(s, "db/search") || !strings.Contains(s, "2 ready of 3") {
		t.Fatalf("details for search missing\n%s", s)
	}
	// A refresh with a new order keeps the same cluster selected.
	snap := sampleSnapshot()
	snap.Results[2].Clusters[0].Health = cluster.Healthy
	snap.At = now
	m = step(m, snapshotMsg(snap))
	if sel, _ := m.Selected(); sel.Name != "search" {
		t.Errorf("selection moved to %s after refresh", sel.Name)
	}
	if !strings.Contains(screen(m), "updated just now") {
		t.Error("status should show the refresh")
	}
	m = press(m, "esc")
	if m.detail {
		t.Error("esc should close details")
	}
}

func TestRefreshKeyAndStaleTicks(t *testing.T) {
	m := newLoaded(t)
	gen := m.tickGen
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	m = next.(Model)
	if cmd == nil || !m.loading {
		t.Fatal("r should start a fetch")
	}
	if !strings.Contains(screen(m), "refreshing") {
		t.Error("status should say refreshing")
	}
	// The tick scheduled before the manual refresh must not fetch again.
	if _, cmd := m.Update(tickMsg{gen: gen}); cmd != nil {
		t.Error("stale tick started a fetch")
	}
}

func TestQuit(t *testing.T) {
	m := newLoaded(t)
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	if cmd == nil {
		t.Fatal("q returned no command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("q should quit")
	}
}

func TestNarrowTerminalNeverOverflows(t *testing.T) {
	m := newLoaded(t)
	m = step(m, tea.WindowSizeMsg{Width: 60, Height: 12})
	m = press(m, "enter")
	for i, l := range strings.Split(screen(m), "\n") {
		if w := ansi.StringWidth(l); w > 60 {
			t.Errorf("line %d is %d wide: %q", i, w, l)
		}
	}
}

func TestManyClustersFitTheScreen(t *testing.T) {
	var many []cluster.Summary
	for i := range 50 {
		many = append(many, cluster.Summary{Context: "prod", Namespace: "db", Name: fmt.Sprintf("pg-%02d", i), Health: cluster.Healthy, Created: now})
	}
	snap := fleet.Snapshot{At: now, Results: []fleet.ContextResult{{Context: "prod", Clusters: many}, {Context: "edge", Err: errors.New("down")}}}
	m := New(context.Background(), Config{Fetch: func(context.Context, time.Time) fleet.Snapshot { return snap }, Now: func() time.Time { return now }})
	for _, h := range []int{14, 20, 24, 40} {
		for _, detail := range []bool{false, true} {
			if h == 14 && detail {
				continue // details alone need 16 lines
			}
			m = step(m, tea.WindowSizeMsg{Width: 100, Height: h})
			m = step(m, m.Init()())
			m.detail = detail
			m = press(m, "G")
			s := screen(m)
			if n := strings.Count(s, "\n") + 1; n > h {
				t.Errorf("height %d, details %v: %d lines", h, detail, n)
			}
			if m.compact() {
				if !strings.Contains(s, "db/pg-49") || strings.Contains(s, "NAMESPACE") {
					t.Errorf("height %d: compact mode should show only details\n%s", h, s)
				}
				continue
			}
			if !strings.Contains(s, "pg-49") || !strings.Contains(s, "row 50 of 50") {
				t.Errorf("height %d, details %v: last row not visible\n%s", h, detail, s)
			}
		}
	}
}

func TestEmptyFleet(t *testing.T) {
	m := New(context.Background(), Config{
		Fetch: func(context.Context, time.Time) fleet.Snapshot {
			return fleet.Snapshot{At: now, Results: []fleet.ContextResult{{Context: "dev"}}}
		},
		Now: func() time.Time { return now },
	})
	if !strings.Contains(screen(m), "Reading CNPG clusters") {
		t.Error("loading state missing")
	}
	m = step(m, m.Init()())
	s := screen(m)
	if !strings.Contains(s, "No CNPG clusters found in 1 context.") || !strings.Contains(s, "auto off") {
		t.Errorf("empty state wrong\n%s", s)
	}
	m = press(m, "enter", "down") // no rows: must not panic or open details
	if m.detail {
		t.Error("details opened with no rows")
	}
}
