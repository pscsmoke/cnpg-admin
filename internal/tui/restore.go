package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
	"github.com/pscsmoke/cnpg-admin/internal/core/restore"
)

// RestoreConfig lets the fleet view restore a cluster. The functions reach
// the core; the view only collects input and shows results.
type RestoreConfig struct {
	// Backups lists the Backups of one cluster, newest first.
	Backups func(ctx context.Context, kubeContext, namespace, cluster string) ([]backup.Summary, error)
	// Plan builds the restore and has the API server check it (dry run).
	Plan func(ctx context.Context, kubeContext string, req restore.Request) (*restore.Plan, error)
	// Create creates the planned cluster.
	Create func(ctx context.Context, kubeContext string, p *restore.Plan) error
}

type restoreStage int

const (
	stageForm restoreStage = iota
	stagePlanning
	stageReview
	stageCreating
	stageDone
)

// Form fields, in tab order.
const (
	fieldName = iota
	fieldSource
	fieldKind
	fieldValue
	fieldCount
)

var targetKinds = []struct{ name, hint string }{
	{"latest", "replay every archived WAL file"},
	{"time", "RFC 3339, such as 2026-12-20T14:30:00Z; no zone means UTC"},
	{"lsn", "WAL location, such as 0/3000060"},
	{"xid", "transaction ID; needs a Backup"},
	{"name", "restore point from pg_create_restore_point(); needs a Backup"},
	{"immediate", "stop when the backup is consistent; needs a Backup"},
}

type (
	backupsMsg struct {
		key   string
		items []backup.Summary
		err   error
	}
	planMsg struct {
		plan *restore.Plan
		err  error
	}
	createdMsg struct{ err error }
)

// restoreForm is the state of the restore screen.
type restoreForm struct {
	active bool
	src    cluster.Summary
	stage  restoreStage
	focus  int

	name  textinput.Model
	value textinput.Model

	backups    []backup.Summary // completed only
	backupsErr error
	loadingBk  bool
	source     int // 0 = the WAL archive, i = backups[i-1]
	kind       int

	plan *restore.Plan
	err  error
}

func (f restoreForm) request() restore.Request {
	req := restore.Request{Namespace: f.src.Namespace, Name: strings.TrimSpace(f.name.Value()), SourceCluster: f.src.Name}
	if f.source > 0 {
		req.Backup = f.backups[f.source-1].Name
	}
	v := strings.TrimSpace(f.value.Value())
	switch targetKinds[f.kind].name {
	case "time":
		req.Target.Time = v
	case "lsn":
		req.Target.LSN = v
	case "xid":
		req.Target.XID = v
	case "name":
		req.Target.Name = v
	case "immediate":
		req.Target.Immediate = true
	}
	return req
}

func (f restoreForm) needsValue() bool {
	k := targetKinds[f.kind].name
	return k != "latest" && k != "immediate"
}

// openRestore starts the restore screen for the selected cluster.
func (m Model) openRestore() (Model, tea.Cmd) {
	s, ok := m.Selected()
	if !ok || m.cfg.Restore == nil {
		return m, nil
	}
	name := textinput.New()
	name.Prompt = ""
	name.CharLimit = 50
	name.SetValue(s.Name + "-restore")
	value := textinput.New()
	value.Prompt = ""
	value.CharLimit = 64
	m.rs = restoreForm{active: true, src: s, name: name, value: value, loadingBk: true}
	cmd := m.rs.name.Focus()
	list, ctx := m.cfg.Restore.Backups, m.ctx
	k := key(s)
	load := func() tea.Msg {
		items, err := list(ctx, s.Context, s.Namespace, s.Name)
		return backupsMsg{key: k, items: items, err: err}
	}
	return m, tea.Batch(cmd, load)
}

func (m Model) updateRestore(msg tea.Msg) (tea.Model, tea.Cmd) {
	f := &m.rs
	switch msg := msg.(type) {
	case backupsMsg:
		if msg.key != key(f.src) {
			return m, nil
		}
		f.loadingBk, f.backupsErr = false, msg.err
		f.backups = f.backups[:0]
		for _, b := range msg.items {
			if b.Completed() {
				f.backups = append(f.backups, b)
			}
		}
		return m, nil
	case planMsg:
		if f.stage != stagePlanning {
			return m, nil
		}
		f.plan, f.err = msg.plan, msg.err
		if msg.err != nil {
			f.stage = stageForm
		} else {
			f.stage = stageReview
		}
		return m, nil
	case createdMsg:
		f.err = msg.err
		if msg.err != nil {
			f.stage = stageReview
			return m, nil
		}
		f.stage = stageDone
		m.loading = true
		m.tickGen++
		return m, m.fetch()
	case tea.KeyPressMsg:
		return m.restoreKeys(msg)
	}
	var cmd tea.Cmd
	f.name, cmd = f.name.Update(msg)
	return m, cmd
}

func (m Model) restoreKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	f := &m.rs
	k := msg.String()
	if k == "ctrl+c" {
		return m, tea.Quit
	}
	switch f.stage {
	case stagePlanning, stageCreating:
		return m, nil
	case stageDone:
		m.rs = restoreForm{}
		return m, nil
	case stageReview:
		switch k {
		case "y":
			f.stage, f.err = stageCreating, nil
			create, ctx, kc, plan := m.cfg.Restore.Create, m.ctx, f.src.Context, f.plan
			return m, func() tea.Msg { return createdMsg{err: create(ctx, kc, plan)} }
		case "n", "esc":
			f.stage, f.err = stageForm, nil
		}
		return m, nil
	}

	// The form.
	switch k {
	case "esc":
		m.rs = restoreForm{}
		return m, nil
	case "tab", "down":
		return m, f.setFocus(f.focus + 1)
	case "shift+tab", "up":
		return m, f.setFocus(f.focus - 1)
	case "left", "right":
		d := 1
		if k == "left" {
			d = -1
		}
		switch f.focus {
		case fieldSource:
			f.source = wrap(f.source+d, len(f.backups)+1)
			return m, nil
		case fieldKind:
			f.kind = wrap(f.kind+d, len(targetKinds))
			if !f.needsValue() {
				f.value.SetValue("")
			} else if targetKinds[f.kind].name == "time" && f.value.Value() == "" {
				f.value.Placeholder = m.cfg.Now().UTC().Add(-time.Hour).Truncate(time.Minute).Format(time.RFC3339)
			} else {
				f.value.Placeholder = ""
			}
			return m, nil
		}
	case "enter":
		if f.focus < fieldValue && !(f.focus == fieldKind && !f.needsValue()) {
			return m, f.setFocus(f.focus + 1)
		}
		f.stage, f.err, f.plan = stagePlanning, nil, nil
		plan, ctx, kc, req := m.cfg.Restore.Plan, m.ctx, f.src.Context, f.request()
		return m, func() tea.Msg {
			p, err := plan(ctx, kc, req)
			return planMsg{plan: p, err: err}
		}
	}
	var cmd tea.Cmd
	switch f.focus {
	case fieldName:
		f.name, cmd = f.name.Update(msg)
	case fieldValue:
		if f.needsValue() {
			f.value, cmd = f.value.Update(msg)
		}
	}
	return m, cmd
}

func (f *restoreForm) setFocus(i int) tea.Cmd {
	last := fieldValue
	if !f.needsValue() {
		last = fieldKind
	}
	f.focus = max(0, min(i, last))
	f.name.Blur()
	f.value.Blur()
	switch f.focus {
	case fieldName:
		return f.name.Focus()
	case fieldValue:
		return f.value.Focus()
	}
	return nil
}

func wrap(i, n int) int {
	if n <= 0 {
		return 0
	}
	return ((i % n) + n) % n
}

var (
	focusStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#FFFFFF")).Bold(true)
	okStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
)

func (m Model) restoreView() string {
	f := m.rs
	s := f.src
	var b strings.Builder
	b.WriteString(titleStyle.Render("cnpg-admin restore") + "  " + dimStyle.Render("new cluster from a backup of "+s.Context+" · "+s.Namespace+"/"+s.Name) + "\n\n")

	switch f.stage {
	case stageDone:
		b.WriteString(okStyle.Render(fmt.Sprintf("  ✓ Created %s/%s in %s.", f.plan.Cluster.Namespace, f.plan.Cluster.Name, s.Context)) + "\n")
		b.WriteString(dimStyle.Render("  The operator is restoring it now; it appears in the fleet as it starts.") + "\n\n")
		b.WriteString(dimStyle.Render("Press any key to go back to the fleet."))
		return b.String()
	case stageReview, stageCreating:
		b.WriteString(m.planView())
		b.WriteString("\n\n")
		if f.err != nil {
			b.WriteString(errStyle.Render("  ✗ "+f.err.Error()) + "\n\n")
		}
		if f.stage == stageCreating {
			b.WriteString(dimStyle.Render("Creating…"))
		} else {
			b.WriteString(headStyle.Render("Create this cluster? (y/n)"))
		}
		return b.String()
	}

	row := func(field int, label, value string) string {
		l := labelStyle.Render(label)
		mark := "  "
		if f.focus == field {
			mark = focusStyle.Render("▸ ")
			l = focusStyle.Width(14).Render(label)
		}
		return mark + l + value + "\n"
	}
	b.WriteString(row(fieldName, "New name", f.name.View()))

	src := "WAL archive of " + s.Name + " (operator picks the base backup)"
	if f.source > 0 {
		bk := f.backups[f.source-1]
		src = "Backup " + bk.Name
		if bk.Stopped != nil {
			src += fmt.Sprintf(" · finished %s (%s ago)", bk.Stopped.UTC().Format("2006-01-02 15:04 UTC"), output.HumanDuration(m.cfg.Now().Sub(*bk.Stopped)))
		}
		src += " · " + bk.Method
	}
	switch {
	case f.loadingBk:
		src += dimStyle.Render("  (reading backups…)")
	case f.backupsErr != nil:
		src += errStyle.Render("  (backups: " + f.backupsErr.Error() + ")")
	default:
		src += dimStyle.Render(fmt.Sprintf("  ←/→ %d of %d", f.source+1, len(f.backups)+1))
	}
	b.WriteString(row(fieldSource, "Restore from", src))
	b.WriteString(row(fieldKind, "Stop at", targetKinds[f.kind].name+dimStyle.Render("  ←/→ · "+targetKinds[f.kind].hint)))
	if f.needsValue() {
		b.WriteString(row(fieldValue, "Target", f.value.View()))
	} else {
		b.WriteString("\n")
	}
	b.WriteString("\n")
	if f.err != nil {
		b.WriteString(errStyle.Render("  ✗ "+f.err.Error()) + "\n\n")
	}
	if f.stage == stagePlanning {
		b.WriteString(dimStyle.Render("Checking the plan with the API server…"))
	} else {
		b.WriteString(dimStyle.Render("Restore only creates a new cluster; the source is never changed. You review the plan before anything is created."))
	}
	return b.String()
}

func (m Model) planView() string {
	p := m.rs.plan
	cl := p.Cluster
	row := func(k, v string) string { return labelStyle.Render(k) + v }
	lines := []string{
		headStyle.Render("Restore plan") + dimStyle.Render("  checked by the API server (dry run)"),
		row("New cluster", fmt.Sprintf("%s/%s, %d instance(s), %s storage", cl.Namespace, cl.Name, cl.Spec.Instances, orDash(cl.Spec.StorageConfiguration.Size))),
		row("Context", m.rs.src.Context),
		row("From", p.From),
		row("Base backup", p.Base),
		row("WAL replay", orDash(p.WAL)),
		row("Stop at", p.Target),
	}
	for _, w := range p.Warnings {
		lines = append(lines, dimStyle.Render("• "+w))
	}
	return boxStyle.Width(min(m.width, 110)).Render(strings.Join(lines, "\n"))
}

func (m Model) restoreFooter() string {
	var keys string
	switch m.rs.stage {
	case stageForm:
		keys = "tab/↑/↓ field · ←/→ choose · enter next / check plan · esc cancel"
	case stageReview:
		keys = "y create · n/esc back · ctrl+c quit"
	default:
		keys = "ctrl+c quit"
	}
	return dimStyle.Render(keys)
}
