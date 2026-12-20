package tui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

// MetricsConfig connects the metrics screen (key M) to the core.
type MetricsConfig struct {
	// Collect reads one cluster now, or returns a reading from the last
	// few seconds, and adds it to the history.
	Collect func(ctx context.Context, kubeContext, namespace, name string, now time.Time) (*metrics.Snapshot, error)
	// History returns the readings of a cluster since t, oldest first.
	History func(kubeContext, namespace, name string, since time.Time) []*metrics.Snapshot
	// Interval is the time between readings; 0 means 15 seconds.
	Interval time.Duration
}

type (
	metricsMsg struct {
		key  string
		snap *metrics.Snapshot
		err  error
	}
	metricsTickMsg struct {
		key string
		gen int
	}
)

type metricsScreen struct {
	active  bool
	src     cluster.Summary
	snap    *metrics.Snapshot
	err     error
	loading bool
	gen     int
}

func (m Model) openMetrics() (Model, tea.Cmd) {
	s, ok := m.Selected()
	if !ok || m.cfg.Metrics == nil {
		return m, nil
	}
	m.mt = metricsScreen{active: true, src: s}
	return m.readMetrics()
}

func (m Model) readMetrics() (Model, tea.Cmd) {
	s := m.mt.src
	m.mt.loading = true
	m.mt.gen++
	collect, ctx, k, now := m.cfg.Metrics.Collect, m.ctx, key(s), m.cfg.Now()
	return m, func() tea.Msg {
		snap, err := collect(ctx, s.Context, s.Namespace, s.Name, now)
		return metricsMsg{key: k, snap: snap, err: err}
	}
}

func (m Model) metricsInterval() time.Duration {
	if m.cfg.Metrics.Interval > 0 {
		return m.cfg.Metrics.Interval
	}
	return 15 * time.Second
}

func (m Model) updateMetrics(msg tea.Msg) (tea.Model, tea.Cmd) {
	t := &m.mt
	switch msg := msg.(type) {
	case metricsMsg:
		if msg.key != key(t.src) {
			return m, nil
		}
		t.loading = false
		if msg.err != nil {
			t.err = msg.err
		} else {
			t.snap, t.err = msg.snap, nil
		}
		k, gen := msg.key, t.gen
		return m, tea.Tick(m.metricsInterval(), func(time.Time) tea.Msg { return metricsTickMsg{key: k, gen: gen} })
	case metricsTickMsg:
		if msg.key != key(t.src) || msg.gen != t.gen || t.loading {
			return m, nil
		}
		return m.readMetrics()
	case tea.KeyPressMsg:
		switch msg.String() {
		case "esc", "q", "M":
			m.mt = metricsScreen{}
		case "ctrl+c":
			return m, tea.Quit
		case "r":
			if !t.loading {
				return m.readMetrics()
			}
		}
	}
	return m, nil
}

var levelStyles = map[metrics.Level]lipgloss.Style{
	metrics.OK:       lipgloss.NewStyle().Foreground(lipgloss.Color("42")),
	metrics.Warning:  lipgloss.NewStyle().Foreground(lipgloss.Color("214")),
	metrics.Critical: lipgloss.NewStyle().Foreground(lipgloss.Color("203")).Bold(true),
}

func levelText(l metrics.Level) string {
	if l == metrics.Unknown {
		return dimStyle.Render("unknown")
	}
	return levelStyles[l].Render(strings.ToUpper(string(l)))
}

// sparkWidth is the number of readings a sparkline shows: 10 minutes at 15s.
const sparkWidth = 40

func (m Model) metricsView() string {
	t := m.mt
	s := t.src
	var b strings.Builder
	b.WriteString(titleStyle.Render("Metrics · "+s.Namespace+"/"+s.Name) + "  " + dimStyle.Render(s.Context) + "\n")
	switch {
	case t.snap == nil && t.err != nil:
		b.WriteString("\n" + errStyle.Render(metricsErrText(t.err)) + "\n")
		return b.String()
	case t.snap == nil:
		b.WriteString("\n" + dimStyle.Render("Reading the exporters…") + "\n")
		return b.String()
	}
	snap := t.snap
	status := "Status " + levelText(snap.Level) + dimStyle.Render(fmt.Sprintf("  · read %s · every %s", snap.At.Local().Format("15:04:05"), m.metricsInterval().String()))
	if t.loading {
		status += dimStyle.Render(" · reading…")
	}
	b.WriteString(status + "\n")
	if t.err != nil {
		b.WriteString(errStyle.Render("Could not refresh: "+metricsErrText(t.err)) + "\n")
	}
	b.WriteString("\n")

	hist := m.cfg.Metrics.History(s.Context, s.Namespace, s.Name, time.Time{})
	cols := []string{"SIGNAL", "CLUSTER"}
	for _, in := range snap.Instances {
		name := in.Pod
		if in.Role == "primary" {
			name += "*"
		}
		cols = append(cols, name)
	}
	cols = append(cols, "LAST 10 MIN")
	rows := [][]string{}
	for _, d := range metrics.Definitions {
		seen := false
		row := []string{d.Title, cell(d, snap.Values, metrics.Unknown)}
		for _, in := range snap.Instances {
			if in.Error != "" {
				row = append(row, errStyle.Render("unreadable"))
				continue
			}
			if _, ok := in.Values[d.Signal]; ok {
				seen = true
			}
			row = append(row, cell(d, in.Values, in.Levels[d.Signal]))
		}
		if !seen && !d.Rate {
			continue
		}
		row = append(row, sparkline(hist, d.Signal, sparkWidth))
		rows = append(rows, row)
	}
	b.WriteString(table(cols, rows))
	if len(snap.Findings) > 0 {
		b.WriteString("\n" + headStyle.Render("Findings") + "\n")
		for _, f := range snap.Findings {
			b.WriteString("  " + levelText(f.Level) + " " + f.Pod + ": " + f.Message + "\n")
		}
	}
	if len(hist) < 3 {
		b.WriteString("\n" + dimStyle.Render("Rates (TPS, cache hit ratio, deadlocks, temp writes) appear once two readings are 30s apart.") + "\n")
	}
	b.WriteString(dimStyle.Render("* primary") + "\n")
	return b.String()
}

func (m Model) metricsFooter() string {
	return dimStyle.Render("r read now · esc back")
}

func metricsErrText(err error) string {
	if errors.Is(err, metrics.ErrDenied) {
		return "Reading metrics needs \"get\" on pods/proxy in this namespace (cnpg-admin reads port 9187 through the API server)."
	}
	return err.Error()
}

func cell(d metrics.Definition, vals map[metrics.Signal]float64, l metrics.Level) string {
	v, ok := vals[d.Signal]
	if !ok {
		return dimStyle.Render("-")
	}
	s := metrics.Format(d.Unit, v)
	if st, ok := levelStyles[l]; ok && (l == metrics.Warning || l == metrics.Critical) {
		return st.Render(s + " !")
	}
	return s
}

// table lays out styled cells in columns, measuring printed width.
func table(cols []string, rows [][]string) string {
	w := make([]int, len(cols))
	for i, c := range cols {
		w[i] = lipgloss.Width(c)
	}
	for _, r := range rows {
		for i, c := range r {
			w[i] = max(w[i], lipgloss.Width(c))
		}
	}
	pad := func(s string, n int) string { return s + strings.Repeat(" ", max(0, n-lipgloss.Width(s))) }
	var b strings.Builder
	line := make([]string, len(cols))
	for i, c := range cols {
		line[i] = pad(headStyle.Render(c), w[i])
	}
	b.WriteString(strings.Join(line, "  ") + "\n")
	for _, r := range rows {
		for i, c := range r {
			line[i] = pad(c, w[i])
		}
		b.WriteString(strings.Join(line, "  ") + "\n")
	}
	return b.String()
}

var bars = []rune("▁▂▃▄▅▆▇█")

// sparkline draws the cluster-wide value of a signal over the last n
// readings, scaled to its own range; a gap is a reading without it.
func sparkline(hist []*metrics.Snapshot, sig metrics.Signal, n int) string {
	if len(hist) > n {
		hist = hist[len(hist)-n:]
	}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, h := range hist {
		if v, ok := h.Values[sig]; ok {
			lo, hi = math.Min(lo, v), math.Max(hi, v)
		}
	}
	if math.IsInf(lo, 1) {
		return ""
	}
	var b strings.Builder
	for _, h := range hist {
		v, ok := h.Values[sig]
		switch {
		case !ok:
			b.WriteRune(' ')
		case hi == lo:
			b.WriteRune(bars[0])
		default:
			b.WriteRune(bars[int((v-lo)/(hi-lo)*float64(len(bars)-1)+0.5)])
		}
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color("75")).Render(b.String())
}
