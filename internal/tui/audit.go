package tui

import (
	"context"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/podlog"
)

// AuditConfig turns on the admin audit screen (key A): what cnpg-admin
// changed, from the local audit log.
type AuditConfig struct {
	// Path is shown in the title; empty means the log is off.
	Path string
	Read func(f audit.Filter) ([]audit.Record, error)
}

// QueryAuditConfig turns on the query audit stage of the operations screen
// (key a there): pgaudit settings and audited statements.
type QueryAuditConfig struct {
	Settings func(ctx context.Context, kubeContext, namespace, name string) (*cluster.QueryAudit, error)
	Logs     func(ctx context.Context, kubeContext string, req podlog.AuditRequest) (*podlog.AuditResult, error)
}

// admin audit screen

type auditScreen struct {
	active  bool
	recs    []audit.Record
	err     error
	cursor  int
	offset  int
	filter  textinput.Model
	editing bool
	detail  bool
}

func (m Model) openAudit() (Model, tea.Cmd) {
	if m.cfg.Audit == nil {
		return m, nil
	}
	ti := newInput(128, "action, cluster, user or result")
	ti.Prompt = "/"
	m.as = auditScreen{active: true, filter: ti}
	m.as.load(m.cfg.Audit, "")
	return m, nil
}

// load reads the log; terms match any of action, cluster, actor or result.
func (a *auditScreen) load(cfg *AuditConfig, terms string) {
	if cfg.Read == nil {
		a.err = fmt.Errorf("the audit log is off")
		return
	}
	all, err := cfg.Read(audit.Filter{Limit: 2000})
	a.err = err
	a.recs = a.recs[:0]
	words := strings.Fields(strings.ToLower(terms))
	for _, r := range all {
		hay := strings.ToLower(strings.Join([]string{r.Action, r.Namespace + "/" + r.Cluster, r.Actor.String(), r.Actor.OSUser, r.Result, r.Interface, r.Context, r.Title}, " "))
		ok := true
		for _, w := range words {
			if !strings.Contains(hay, w) {
				ok = false
				break
			}
		}
		if ok {
			a.recs = append(a.recs, r)
		}
	}
	a.cursor = max(0, min(a.cursor, len(a.recs)-1))
}

func (m Model) auditHeight() int { return max(3, m.height-8) }

func (m Model) auditKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	a := &m.as
	if a.editing {
		switch msg.String() {
		case "esc":
			a.editing = false
			a.filter.Blur()
			a.filter.SetValue("")
			a.load(m.cfg.Audit, "")
			return m, nil
		case "enter":
			a.editing = false
			a.filter.Blur()
			return m, nil
		case "ctrl+c":
			return m, tea.Quit
		}
		var cmd tea.Cmd
		a.filter, cmd = a.filter.Update(msg)
		a.load(m.cfg.Audit, a.filter.Value())
		return m, cmd
	}
	h := m.auditHeight()
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "esc", "q":
		if a.detail {
			a.detail = false
			return m, nil
		}
		m.as = auditScreen{}
		return m, nil
	case "/":
		a.editing = true
		return m, a.filter.Focus()
	case "r":
		a.load(m.cfg.Audit, a.filter.Value())
	case "enter", "d":
		a.detail = !a.detail && len(a.recs) > 0
	case "up", "k":
		a.cursor = max(0, a.cursor-1)
	case "down", "j":
		a.cursor = max(0, min(len(a.recs)-1, a.cursor+1))
	case "pgup":
		a.cursor = max(0, a.cursor-h)
	case "pgdown":
		a.cursor = max(0, min(len(a.recs)-1, a.cursor+h))
	}
	if a.cursor < a.offset {
		a.offset = a.cursor
	}
	if a.cursor >= a.offset+h {
		a.offset = a.cursor - h + 1
	}
	return m, nil
}

func (m Model) auditView() string {
	a := m.as
	var b strings.Builder
	path := "off"
	if m.cfg.Audit != nil && m.cfg.Audit.Path != "" {
		path = m.cfg.Audit.Path
	}
	b.WriteString(titleStyle.Render("cnpg-admin audit") + "  " + dimStyle.Render("what cnpg-admin changed · "+path) + "\n")
	if a.editing || a.filter.Value() != "" {
		b.WriteString(a.filter.View())
	}
	b.WriteString("\n\n")
	if a.err != nil {
		b.WriteString(errStyle.Render("  ✗ "+a.err.Error()) + "\n")
		return b.String()
	}
	if len(a.recs) == 0 {
		b.WriteString(dimStyle.Render("  No records. Changes and password reveals from the CLI, TUI and web are recorded here."))
		return b.String()
	}
	if a.detail {
		r := a.recs[a.cursor]
		row := func(k, v string) {
			if v != "" {
				b.WriteString("  " + labelStyle.Render(k) + ansi.Truncate(v, max(10, m.width-18), "…") + "\n")
			}
		}
		b.WriteString(headStyle.Render(r.Title) + "\n\n")
		row("Time", r.Time.Local().Format("2006-01-02 15:04:05 MST"))
		row("Result", resultCell(r.Result))
		row("Error", r.Error)
		row("Action", r.Action)
		row("Kube user", r.Actor.KubeUser)
		row("Local user", strings.TrimSuffix(r.Actor.OSUser+"@"+r.Actor.Host, "@"))
		row("Browser", r.Actor.Remote)
		row("Via", r.Interface)
		row("Context", r.Context)
		if r.Cluster != "" {
			row("Cluster", r.Namespace+"/"+r.Cluster)
		}
		for _, d := range r.Details {
			row(d.Label, d.Value)
		}
		for _, s := range r.Steps {
			b.WriteString(dimStyle.Render(fmt.Sprintf("  → %s %s %s/%s", s.Verb, s.Kind, s.Namespace, s.Name)) + "\n")
		}
		row("Event", r.Event)
		row("ID", r.ID)
		return strings.TrimRight(b.String(), "\n")
	}
	w := []int{19, 22, 4, 26, 20, 9}
	head := []string{"TIME", "ACTOR", "VIA", "CLUSTER", "ACTION", "RESULT", "WHAT"}
	b.WriteString(headStyle.Render(cells(head, w)) + "\n")
	h := m.auditHeight()
	end := min(len(a.recs), a.offset+h)
	for i := a.offset; i < end; i++ {
		r := a.recs[i]
		cl := "-"
		if r.Cluster != "" {
			cl = r.Namespace + "/" + r.Cluster
		}
		l := cells([]string{r.Time.Local().Format("2006-01-02 15:04:05"), r.Actor.String(), r.Interface, cl, r.Action, r.Result, r.Title}, w)
		if i == a.cursor {
			b.WriteString(cursorStyle.Render("▌ "+l) + "\n")
		} else if r.Result == audit.Failed {
			b.WriteString(errStyle.Render("  "+l) + "\n")
		} else {
			b.WriteString("  " + l + "\n")
		}
	}
	b.WriteString(dimStyle.Render(fmt.Sprintf("  %d record(s), newest first", len(a.recs))))
	return b.String()
}

func resultCell(r string) string {
	if r == audit.Failed {
		return errStyle.Render(r)
	}
	return r
}

// cells pads each value to its width; the last one runs free.
func cells(vals []string, w []int) string {
	out := make([]string, len(vals))
	for j, c := range vals {
		if j < len(w) {
			c = ansi.Truncate(c, w[j], "…")
			c += strings.Repeat(" ", max(0, w[j]-ansi.StringWidth(c)))
		}
		out[j] = c
	}
	return strings.Join(out, "  ")
}

func (m Model) auditFooter() string {
	keys := "↑/↓ move · enter details · / filter · r reload · esc back"
	if m.as.editing {
		keys = "type to filter · enter keep · esc clear"
	}
	return dimStyle.Render(ansi.Truncate(keys, m.width, "…"))
}

// query audit stage of the operations screen

type (
	qaSettingsMsg struct {
		gen int
		q   *cluster.QueryAudit
		err error
	}
	qaLogsMsg struct {
		gen int
		res *podlog.AuditResult
		err error
	}
)

func (m Model) openQueryAudit() (Model, tea.Cmd) {
	o := &m.os
	if m.cfg.Operate.QueryAudit == nil {
		return m, nil
	}
	o.flash, o.err = "", nil
	o.stage, o.qa, o.qaLogs, o.qaErr, o.qaLogErr, o.scroll = oQueryAudit, nil, nil, nil, nil, 0
	return m.readQueryAudit()
}

func (m Model) readQueryAudit() (Model, tea.Cmd) {
	o := &m.os
	o.gen++
	o.logsBusy = true
	s, gen, qa, ctx := o.src, o.gen, m.cfg.Operate.QueryAudit, m.ctx
	return m, tea.Batch(
		func() tea.Msg {
			q, err := qa.Settings(ctx, s.Context, s.Namespace, s.Name)
			return qaSettingsMsg{gen: gen, q: q, err: err}
		},
		func() tea.Msg {
			res, err := qa.Logs(ctx, s.Context, podlog.AuditRequest{Namespace: s.Namespace, Cluster: s.Name, Limit: 500})
			return qaLogsMsg{gen: gen, res: res, err: err}
		},
	)
}

func (m Model) updateQueryAudit(msg tea.Msg) (tea.Model, tea.Cmd) {
	o := &m.os
	switch msg := msg.(type) {
	case qaSettingsMsg:
		if msg.gen == o.gen {
			o.qa, o.qaErr = msg.q, msg.err
		}
	case qaLogsMsg:
		if msg.gen == o.gen {
			o.logsBusy = false
			o.qaLogs, o.qaLogErr = msg.res, msg.err
		}
	}
	return m, nil
}

func (m Model) queryAuditKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	s := o.src
	if o.stage == oQAClasses {
		switch msg.String() {
		case "esc":
			o.stage, o.err = oQueryAudit, nil
			return m, nil
		case "enter":
			classes := strings.Split(o.qaIn.Value(), ",")
			cur := o.qa
			req := cluster.QueryAuditRequest{Namespace: s.Namespace, Cluster: s.Name, Classes: classes}
			if cur != nil && cur.Enabled {
				req.LogParameter, req.LogRelation, req.LogCatalog = cur.LogParameter, cur.LogRelation, cur.LogCatalog
			}
			o.stage = oQueryAudit
			return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
				return cluster.PlanQueryAudit(ctx, c, req)
			})
		}
		var cmd tea.Cmd
		o.qaIn, cmd = o.qaIn.Update(msg)
		return m, cmd
	}
	total := 0
	if o.qaLogs != nil {
		total = len(o.qaLogs.Entries)
	}
	h := m.qaLogHeight()
	switch msg.String() {
	case "esc", "q":
		o.stage, o.qaLogs = oMain, nil
		o.gen++
		return m, nil
	case "up", "k":
		o.scroll = max(0, o.scroll-1)
	case "down", "j":
		o.scroll = max(0, min(total-h, o.scroll+1))
	case "pgup":
		o.scroll = max(0, o.scroll-h)
	case "pgdown":
		o.scroll = max(0, min(total-h, o.scroll+h))
	case "r":
		if !o.logsBusy {
			o.flash = ""
			return m.readQueryAudit()
		}
	case "e":
		o.flash, o.err = "", nil
		o.stage = oQAClasses
		o.qaIn = newInput(128, "ddl, role")
		v := strings.Join(cluster.DefaultAuditClasses, ", ")
		if o.qa != nil && o.qa.Enabled && len(o.qa.Classes) > 0 {
			v = strings.Join(o.qa.Classes, ", ")
		}
		o.qaIn.SetValue(v)
		o.qaIn.CursorEnd()
		return m, o.qaIn.Focus()
	case "o":
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanQueryAudit(ctx, c, cluster.QueryAuditRequest{Namespace: s.Namespace, Cluster: s.Name, Off: true})
		})
	}
	return m, nil
}

func (m Model) qaLogHeight() int { return max(3, m.height-16) }

func (m Model) queryAuditView() string {
	o := m.os
	var b strings.Builder
	b.WriteString(headStyle.Render("Query audit (pgaudit)") + "\n")
	if o.flash != "" {
		b.WriteString(okStyle.Render("  "+o.flash) + "\n")
	}
	if o.err != nil {
		b.WriteString(errStyle.Render("  ✗ "+o.err.Error()) + "\n")
	}
	row := func(k, v string) { b.WriteString("  " + labelStyle.Render(k) + v + "\n") }
	switch q := o.qa; {
	case o.qaErr != nil:
		b.WriteString(errStyle.Render("  ✗ "+o.qaErr.Error()) + "\n")
	case q == nil:
		b.WriteString(dimStyle.Render("  Reading the settings…") + "\n")
	case !q.Enabled:
		row("Status", errStyle.Render("off")+dimStyle.Render(" · e to turn on (restarts PostgreSQL)"))
	default:
		classes := strings.Join(q.Classes, ", ")
		if classes == "" {
			classes = "none (loaded, logs nothing)"
		}
		row("Status", okStyle.Render("on")+dimStyle.Render(" · e to change classes · o to turn off"))
		row("Classes", classes)
		row("Options", fmt.Sprintf("log_parameter %s · log_relation %s · log_catalog %s", onOffWord(q.LogParameter), onOffWord(q.LogRelation), onOffWord(q.LogCatalog)))
	}
	if q := o.qa; q != nil && q.LogStatement != "" {
		row("log_statement", q.LogStatement)
	}
	if o.stage == oQAClasses {
		b.WriteString("\n" + headStyle.Render("Classes ") + o.qaIn.View() + dimStyle.Render("  read write function role ddl misc misc_set all, -x excludes · enter to check") + "\n")
	}
	b.WriteString("\n" + headStyle.Render("Audited statements") + dimStyle.Render(" · newest first, every instance") + "\n")
	if o.qaLogErr != nil {
		b.WriteString(errStyle.Render("  ✗ "+o.qaLogErr.Error()) + "\n")
	}
	res := o.qaLogs
	if res == nil {
		if o.qaLogErr == nil {
			b.WriteString(dimStyle.Render("  Reading the instance logs…"))
		}
		return b.String()
	}
	for _, e := range res.Errors {
		b.WriteString(errStyle.Render("  ✗ "+e) + "\n")
	}
	if len(res.Entries) == 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("  None in the last %d log line(s).", res.Scanned)))
		return b.String()
	}
	w := []int{23, 12, 20, 5, 16}
	b.WriteString(dimStyle.Render("  "+cells([]string{"TIME", "INSTANCE", "USER@DB", "CLASS", "COMMAND", "STATEMENT"}, w)) + "\n")
	h := m.qaLogHeight()
	end := min(len(res.Entries), o.scroll+h)
	for _, e := range res.Entries[o.scroll:end] {
		l := cells([]string{e.Time, e.Pod, e.User + "@" + e.Database, e.Class, e.Command, strings.Join(strings.Fields(e.Statement), " ")}, w)
		if e.Class == "ROLE" || strings.HasPrefix(e.Command, "DROP") {
			l = errStyle.Render(l)
		}
		b.WriteString("  " + l + "\n")
	}
	b.WriteString(dimStyle.Render(fmt.Sprintf("  %d-%d of %d", o.scroll+1, end, len(res.Entries))))
	return b.String()
}

func onOffWord(b bool) string {
	if b {
		return "on"
	}
	return "off"
}
