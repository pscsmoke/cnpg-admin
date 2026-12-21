package tui

import (
	"fmt"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/pscsmoke/cnpg-admin/internal/core/inspect"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

// The inspect screen (key I on the operations screen) reads PostgreSQL
// directly and read-only: every database with its size and connections,
// which ones no resource declares, and drift. It changes nothing.

type inspectMsg struct {
	gen int
	rep *inspect.Report
	err error
}

func (m Model) openInspect() (tea.Model, tea.Cmd) {
	if m.cfg.Operate.Inspect == nil {
		return m, nil
	}
	o := &m.os
	o.flash, o.err = "", nil
	o.stage, o.inspScroll = oInspect, 0
	return m.readInspect()
}

func (m Model) readInspect() (tea.Model, tea.Cmd) {
	o := &m.os
	o.gen++
	o.insp, o.inspErr = nil, nil
	s, gen, read, ctx := o.src, o.gen, m.cfg.Operate.Inspect, m.ctx
	return m, func() tea.Msg {
		r, err := read(ctx, s.Context, s.Namespace, s.Name)
		return inspectMsg{gen: gen, rep: r, err: err}
	}
}

func (m Model) inspectKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	switch msg.String() {
	case "esc", "q":
		o.stage = oMain
		o.gen++
	case "r":
		return m.readInspect()
	case "u":
		o.inspUnmanaged = !o.inspUnmanaged
		o.inspScroll = 0
	case "up", "k":
		o.inspScroll = max(0, o.inspScroll-1)
	case "down", "j":
		o.inspScroll++
	case "pgup":
		o.inspScroll = max(0, o.inspScroll-10)
	case "pgdown":
		o.inspScroll += 10
	case "g", "home":
		o.inspScroll = 0
	}
	return m, nil
}

func (m Model) inspectLines() []string {
	o := m.os
	r := o.insp
	var l []string
	if o.inspErr != nil {
		return []string{errStyle.Render("  ✗ " + o.inspErr.Error())}
	}
	if r == nil {
		return []string{dimStyle.Render("  Reading PostgreSQL (read-only)…")}
	}
	role := "primary"
	if !r.Primary {
		role = "replica"
	}
	l = append(l, dimStyle.Render(fmt.Sprintf("  PostgreSQL %s, read from %s (%s)", r.Version, r.Instance, role)))
	var conns []string
	for _, in := range r.Instances {
		if in.Error != "" {
			conns = append(conns, in.Pod+" unreadable")
		} else {
			conns = append(conns, fmt.Sprintf("%s %d", in.Pod, in.Connections))
		}
	}
	l = append(l, dimStyle.Render(fmt.Sprintf("  Connections: %s (max %d each)", strings.Join(conns, ", "), r.MaxConnections)), "")
	l = append(l, headStyle.Render(fmt.Sprintf("  %-24s %-14s %10s %7s %12s  %s", "DATABASE", "OWNER", "SIZE", "CONNS", "XID AGE", "MANAGED BY")))
	dbs := r.Databases
	if o.inspUnmanaged {
		dbs = r.Unmanaged()
	}
	for _, d := range dbs {
		by := d.ManagedBy
		switch by {
		case inspect.ManagedDatabase:
			by = "Database " + d.Resource
		case inspect.ManagedNone:
			by = "UNMANAGED"
		}
		size, conns, xid := "-", "-", "-"
		if d.Exists {
			if d.SizeBytes != nil {
				size = output.HumanBytes(*d.SizeBytes)
			}
			conns, xid = strconv.Itoa(d.Connections.Total), strconv.FormatInt(d.XIDAge, 10)
		} else {
			size = "MISSING"
		}
		line := fmt.Sprintf("  %-24s %-14s %10s %7s %12s  %s", ansi.Truncate(d.Name, 24, "…"), ansi.Truncate(d.Owner, 14, "…"), size, conns, xid, by)
		switch {
		case !d.Exists || d.Drift > 0:
			line = errStyle.Render(line)
		case d.ManagedBy == inspect.ManagedNone:
			line = warnStyle.Render(line)
		}
		l = append(l, line)
	}
	if len(dbs) == 0 {
		l = append(l, dimStyle.Render("  No databases to show."))
	}
	l = append(l, "")
	if len(r.Drift) == 0 {
		l = append(l, okStyle.Render("  ✓ No drift: PostgreSQL matches the resources."))
	} else {
		l = append(l, headStyle.Render(fmt.Sprintf("  Drift (%d)", len(r.Drift))))
		for _, d := range r.Drift {
			l = append(l, errStyle.Render("  ✗ ")+d.String()+dimStyle.Render("  ("+d.Resource+")"))
		}
	}
	for _, w := range r.Warnings {
		l = append(l, warnStyle.Render("  ! "+w))
	}
	return l
}

func (m Model) inspectView() string {
	var b strings.Builder
	b.WriteString(headStyle.Render("Databases in PostgreSQL (read-only)") + "\n\n")
	lines := m.inspectLines()
	h := max(5, m.height-8)
	start := min(m.os.inspScroll, max(0, len(lines)-h))
	end := min(len(lines), start+h)
	for _, l := range lines[start:end] {
		b.WriteString(ansi.Truncate(l, m.width, "…") + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

var warnStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
