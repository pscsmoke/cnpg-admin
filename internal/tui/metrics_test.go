package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

func TestMetricsScreen(t *testing.T) {
	snap := sampleSnapshot()
	reading := &metrics.Snapshot{
		At:     now,
		Level:  metrics.Warning,
		Values: map[metrics.Signal]float64{metrics.LagSeconds: 45, metrics.Connections: 44},
		Instances: []metrics.Instance{
			{Pod: "pg-1", Role: "primary", Values: map[metrics.Signal]float64{metrics.Connections: 41}, Levels: map[metrics.Signal]metrics.Level{}},
			{Pod: "pg-2", Role: "replica", Values: map[metrics.Signal]float64{metrics.Connections: 3, metrics.LagSeconds: 45},
				Levels: map[metrics.Signal]metrics.Level{metrics.LagSeconds: metrics.Warning}},
		},
		Findings: []metrics.Finding{{Signal: metrics.LagSeconds, Pod: "pg-2", Level: metrics.Warning, Message: "Replication lag 45s"}},
	}
	var asked []string
	m := New(context.Background(), Config{
		Fetch: func(context.Context, time.Time) fleet.Snapshot { return snap },
		Now:   func() time.Time { return now },
		Metrics: &MetricsConfig{
			Collect: func(_ context.Context, kc, ns, name string, _ time.Time) (*metrics.Snapshot, error) {
				asked = append(asked, kc+"/"+ns+"/"+name)
				return reading, nil
			},
			History: func(context.Context, string, string, string, time.Time) ([]*metrics.Snapshot, error) {
				return []*metrics.Snapshot{reading, reading}, nil
			},
		},
	})
	m = step(m, m.Init()())
	m = step(m, tea.WindowSizeMsg{Width: 160, Height: 40})
	if !strings.Contains(screen(m), "M metrics") {
		t.Fatalf("footer should offer M:\n%s", screen(m))
	}
	sel, _ := m.Selected()
	m, cmd := m.openMetrics()
	if !m.mt.active || cmd == nil {
		t.Fatal("M opens the metrics screen")
	}
	m = step(m, cmd())
	if len(asked) != 1 || asked[0] != key(sel) {
		t.Fatalf("collected %v, want %s", asked, key(sel))
	}
	out := screen(m)
	for _, want := range []string{"Metrics · ", "WARNING", "Replication lag", "45s !", "pg-1*", "Findings", "pg-2: Replication lag 45s"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	// A tick from an older reading is ignored; the current one reads again.
	if _, c := m.updateMetrics(metricsTickMsg{key: key(sel), gen: m.mt.gen - 1}); c != nil {
		t.Error("stale tick read again")
	}
	m = press(m, "esc")
	if m.mt.active {
		t.Error("esc closes the screen")
	}
}
