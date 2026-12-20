package tui

import (
	"context"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/database"
	"github.com/pscsmoke/cnpg-admin/internal/core/role"
)

// Builder builds a change from a client; the core's PlanCreate and PlanDrop
// functions fit it.
type Builder func(ctx context.Context, c client.Reader) (*change.Plan, error)

// ManageConfig lets the fleet view manage a cluster's databases and roles
// (key D). The functions reach the core; the view only collects input and
// shows plans.
type ManageConfig struct {
	// Load reads the declared databases and roles of one cluster.
	Load func(ctx context.Context, kubeContext, namespace, cluster string) ([]database.Summary, []role.Summary, error)
	// Plan runs build in a context and has the API server check the result
	// (dry run).
	Plan func(ctx context.Context, kubeContext string, build Builder) (*change.Plan, error)
	// Apply carries out a checked plan.
	Apply func(ctx context.Context, kubeContext string, p *change.Plan) error
}

type manageStage int

const (
	mList manageStage = iota
	mForm
	mPlanning
	mReview
	mApplying
)

type formKind int

const (
	formDatabase formKind = iota
	formRole
)

type (
	inventoryMsg struct {
		key   string
		dbs   []database.Summary
		roles []role.Summary
		err   error
	}
	changePlanMsg struct {
		plan *change.Plan
		err  error
	}
	appliedMsg struct{ err error }
)

// manageScreen is the state of the databases and roles screen.
type manageScreen struct {
	active  bool
	src     cluster.Summary
	stage   manageStage
	from    manageStage // where a plan was asked for: mList or mForm
	loading bool
	loadErr error
	dbs     []database.Summary
	roles   []role.Summary
	cursor  int // over dbs, then roles

	form    formKind
	focus   int
	name    textinput.Model
	owner   textinput.Model
	login   bool
	confirm textinput.Model

	plan  *change.Plan
	err   error
	flash string
}

func (s manageScreen) count() int { return len(s.dbs) + len(s.roles) }

func newInput(limit int, placeholder string) textinput.Model {
	ti := textinput.New()
	ti.Prompt = ""
	ti.CharLimit = limit
	ti.Placeholder = placeholder
	return ti
}

func (m Model) openManage() (Model, tea.Cmd) {
	s, ok := m.Selected()
	if !ok || m.cfg.Manage == nil {
		return m, nil
	}
	m.ms = manageScreen{active: true, src: s}
	return m.reloadManage()
}

func (m Model) reloadManage() (Model, tea.Cmd) {
	s := m.ms.src
	m.ms.loading = true
	load, ctx, k := m.cfg.Manage.Load, m.ctx, key(s)
	return m, func() tea.Msg {
		dbs, roles, err := load(ctx, s.Context, s.Namespace, s.Name)
		return inventoryMsg{key: k, dbs: dbs, roles: roles, err: err}
	}
}

func (m Model) updateManage(msg tea.Msg) (tea.Model, tea.Cmd) {
	f := &m.ms
	switch msg := msg.(type) {
	case inventoryMsg:
		if msg.key != key(f.src) {
			return m, nil
		}
		f.loading, f.loadErr = false, msg.err
		if msg.err == nil {
			f.dbs, f.roles = msg.dbs, msg.roles
		}
		f.cursor = max(0, min(f.cursor, f.count()-1))
		return m, nil
	case changePlanMsg:
		if f.stage != mPlanning {
			return m, nil
		}
		f.plan, f.err = msg.plan, msg.err
		if msg.err != nil {
			f.stage = f.back()
			return m, nil
		}
		f.stage = mReview
		if f.plan.Confirm != "" {
			f.confirm = newInput(64, "")
			return m, f.confirm.Focus()
		}
		return m, nil
	case appliedMsg:
		if msg.err != nil {
			f.stage, f.err = mReview, msg.err
			return m, nil
		}
		f.flash = "✓ " + f.plan.Title + ". The operator applies it next."
		f.stage, f.plan, f.err = mList, nil, nil
		return m.reloadManage()
	case tea.KeyPressMsg:
		return m.manageKeys(msg)
	}
	return m, nil
}

// back is where a failed or cancelled plan returns to: the form for
// creates, the list for drops.
func (f *manageScreen) back() manageStage { return f.from }

func (m Model) manageKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	f := &m.ms
	k := msg.String()
	if k == "ctrl+c" {
		return m, tea.Quit
	}
	switch f.stage {
	case mPlanning, mApplying:
		return m, nil
	case mReview:
		return m.reviewKeys(msg)
	case mForm:
		return m.formKeys(msg)
	}

	// The list.
	switch k {
	case "esc", "q":
		m.ms = manageScreen{}
		return m, nil
	case "up", "k":
		f.cursor = max(0, f.cursor-1)
	case "down", "j":
		f.cursor = max(0, min(f.count()-1, f.cursor+1))
	case "r":
		if !f.loading {
			f.flash = ""
			return m.reloadManage()
		}
	case "n":
		f.flash, f.err = "", nil
		return m, f.openForm(formDatabase)
	case "a":
		f.flash, f.err = "", nil
		return m, f.openForm(formRole)
	case "x", "K":
		if f.count() == 0 {
			return m, nil
		}
		f.flash, f.err = "", nil
		return m.planDrop(k == "K")
	}
	return m, nil
}

func (f *manageScreen) openForm(kind formKind) tea.Cmd {
	f.stage, f.form, f.focus, f.login = mForm, kind, 0, true
	f.name = newInput(63, "")
	f.owner = newInput(63, "")
	if kind == formDatabase {
		f.name.Placeholder = "database name"
		f.owner.Placeholder = "owner role"
	} else {
		f.name.Placeholder = "role name"
	}
	return f.name.Focus()
}

func (m Model) formKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	f := &m.ms
	switch msg.String() {
	case "esc":
		f.stage, f.err = mList, nil
		return m, nil
	case "tab", "down":
		return m, f.setFormFocus(f.focus + 1)
	case "shift+tab", "up":
		return m, f.setFormFocus(f.focus - 1)
	case "left", "right", "space":
		if f.form == formRole && f.focus == 1 {
			f.login = !f.login
			return m, nil
		}
	case "enter":
		if f.focus == 0 {
			return m, f.setFormFocus(1)
		}
		return m.planCreate()
	}
	var cmd tea.Cmd
	switch {
	case f.focus == 0:
		f.name, cmd = f.name.Update(msg)
	case f.form == formDatabase:
		f.owner, cmd = f.owner.Update(msg)
	}
	return m, cmd
}

func (f *manageScreen) setFormFocus(i int) tea.Cmd {
	f.focus = max(0, min(i, 1))
	f.name.Blur()
	f.owner.Blur()
	switch {
	case f.focus == 0:
		return f.name.Focus()
	case f.form == formDatabase:
		return f.owner.Focus()
	}
	return nil
}

func (m Model) planCreate() (tea.Model, tea.Cmd) {
	f := &m.ms
	s := f.src
	name, owner, login := strings.TrimSpace(f.name.Value()), strings.TrimSpace(f.owner.Value()), f.login
	var build Builder
	if f.form == formDatabase {
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return database.PlanCreate(ctx, c, database.CreateRequest{Namespace: s.Namespace, Cluster: s.Name, Name: name, Owner: owner})
		}
	} else {
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return role.PlanCreate(ctx, c, role.CreateRequest{Namespace: s.Namespace, Cluster: s.Name, Name: name, Login: login})
		}
	}
	return m.startPlan(build)
}

func (m Model) planDrop(keep bool) (tea.Model, tea.Cmd) {
	f := &m.ms
	s := f.src
	var build Builder
	if f.cursor < len(f.dbs) {
		d := f.dbs[f.cursor]
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return database.PlanDrop(ctx, c, database.DropRequest{Namespace: s.Namespace, Cluster: s.Name, Name: d.Name, KeepData: keep})
		}
	} else {
		r := f.roles[f.cursor-len(f.dbs)]
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return role.PlanDrop(ctx, c, role.DropRequest{Namespace: s.Namespace, Cluster: s.Name, Name: r.Name, Keep: keep})
		}
	}
	return m.startPlan(build)
}

func (m Model) startPlan(build Builder) (tea.Model, tea.Cmd) {
	f := &m.ms
	f.from, f.stage, f.err, f.plan = f.stage, mPlanning, nil, nil
	plan, ctx, kc := m.cfg.Manage.Plan, m.ctx, f.src.Context
	return m, func() tea.Msg {
		p, err := plan(ctx, kc, build)
		return changePlanMsg{plan: p, err: err}
	}
}

func (m Model) reviewKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	f := &m.ms
	k := msg.String()
	if k == "esc" || (f.plan.Confirm == "" && k == "n") {
		f.stage, f.err = f.back(), nil
		return m, nil
	}
	if f.plan.Confirm == "" {
		if k == "y" {
			return m.apply()
		}
		return m, nil
	}
	if k == "enter" {
		if strings.TrimSpace(f.confirm.Value()) != f.plan.Confirm {
			f.err = fmt.Errorf("type %q exactly to go ahead, or esc to cancel", f.plan.Confirm)
			return m, nil
		}
		return m.apply()
	}
	var cmd tea.Cmd
	f.confirm, cmd = f.confirm.Update(msg)
	return m, cmd
}

func (m Model) apply() (tea.Model, tea.Cmd) {
	f := &m.ms
	f.stage, f.err = mApplying, nil
	apply, ctx, kc, p := m.cfg.Manage.Apply, m.ctx, f.src.Context, f.plan
	return m, func() tea.Msg { return appliedMsg{err: apply(ctx, kc, p)} }
}

func (m Model) manageView() string {
	f := m.ms
	s := f.src
	var b strings.Builder
	b.WriteString(titleStyle.Render("cnpg-admin databases & roles") + "  " + dimStyle.Render(s.Context+" · "+s.Namespace+"/"+s.Name) + "\n\n")

	switch f.stage {
	case mForm, mPlanning:
		if f.stage == mPlanning && f.from == mList {
			b.WriteString(dimStyle.Render("Checking the change with the API server…"))
			return b.String()
		}
		return b.String() + m.formView()
	case mReview, mApplying:
		b.WriteString(m.changeView())
		b.WriteString("\n\n")
		if f.err != nil {
			b.WriteString(errStyle.Render("  ✗ "+f.err.Error()) + "\n\n")
		}
		switch {
		case f.stage == mApplying:
			b.WriteString(dimStyle.Render("Applying…"))
		case f.plan.Confirm != "":
			verb := "go ahead"
			if f.plan.Destructive {
				verb = "drop it"
			}
			b.WriteString(headStyle.Render(fmt.Sprintf("Type %q to %s: ", f.plan.Confirm, verb)) + f.confirm.View())
		default:
			b.WriteString(headStyle.Render("Apply this change? (y/n)"))
		}
		return b.String()
	}

	if f.flash != "" {
		b.WriteString(okStyle.Render("  "+f.flash) + "\n\n")
	}
	if f.err != nil {
		b.WriteString(errStyle.Render("  ✗ "+f.err.Error()) + "\n\n")
	}
	switch {
	case f.loading && f.count() == 0:
		b.WriteString(dimStyle.Render("  Reading Database and role declarations…"))
		return b.String()
	case f.loadErr != nil:
		b.WriteString(errStyle.Render("  ✗ "+f.loadErr.Error()) + "\n\n")
	}

	line := func(i int, cells []string, widths []int) string {
		out := make([]string, len(cells))
		for j, c := range cells {
			c = ansi.Truncate(c, widths[j], "…")
			out[j] = c + strings.Repeat(" ", max(0, widths[j]-ansi.StringWidth(c)))
		}
		l := strings.Join(out, "  ")
		if i == f.cursor {
			return cursorStyle.Render("▌ " + l)
		}
		return "  " + l
	}
	b.WriteString(headStyle.Render(fmt.Sprintf("Databases (%d)", len(f.dbs))) + "\n")
	if len(f.dbs) == 0 {
		b.WriteString(dimStyle.Render("  none declared as Database resources · n to create one") + "\n")
	}
	dw := []int{24, 18, 12, 30, 8}
	for i, d := range f.dbs {
		st := d.Status
		if d.Ensure == "absent" {
			st = "absent"
		}
		b.WriteString(line(i, []string{d.Name, "owner " + d.Owner, st, orDash(strings.Join(d.Extensions, ",")), d.Reclaim}, dw) + "\n")
	}
	b.WriteString("\n" + headStyle.Render(fmt.Sprintf("Roles (%d)", len(f.roles))) + "\n")
	if len(f.roles) == 0 {
		b.WriteString(dimStyle.Render("  none declared · a to add one") + "\n")
	}
	rw := []int{24, 22, 10, 32, 12}
	for i, r := range f.roles {
		attrs := strings.Join(r.Attributes, ",")
		if attrs == "" {
			attrs = "nologin"
		}
		b.WriteString(line(len(f.dbs)+i, []string{r.Name, attrs, r.Status, r.Password, r.Via}, rw) + "\n")
	}
	if c := f.selectedMessage(); c != "" {
		b.WriteString("\n" + dimStyle.Render("  "+c))
	}
	return strings.TrimRight(b.String(), "\n")
}

// selectedMessage is the operator's message for the row under the cursor.
func (f manageScreen) selectedMessage() string {
	switch i := f.cursor; {
	case i < len(f.dbs):
		return f.dbs[i].Message
	case i-len(f.dbs) < len(f.roles):
		return f.roles[i-len(f.dbs)].Message
	}
	return ""
}

func (m Model) formView() string {
	f := m.ms
	var b strings.Builder
	row := func(field int, label, value string) string {
		l := labelStyle.Render(label)
		mark := "  "
		if f.focus == field {
			mark = focusStyle.Render("▸ ")
			l = focusStyle.Width(14).Render(label)
		}
		return mark + l + value + "\n"
	}
	if f.form == formDatabase {
		b.WriteString(headStyle.Render("New database") + dimStyle.Render("  declared as a Database resource; the operator creates it") + "\n\n")
		b.WriteString(row(0, "Name", f.name.View()))
		b.WriteString(row(1, "Owner", f.owner.View()))
	} else {
		b.WriteString(headStyle.Render("New role") + dimStyle.Render("  declared as a DatabaseRole; the operator creates it") + "\n\n")
		b.WriteString(row(0, "Name", f.name.View()))
		login := "no (a group role)"
		if f.login {
			login = "yes, with a password the operator generates"
		}
		b.WriteString(row(1, "Can log in", login+dimStyle.Render("  ←/→ toggle")))
	}
	b.WriteString("\n")
	if f.err != nil {
		b.WriteString(errStyle.Render("  ✗ "+f.err.Error()) + "\n\n")
	}
	if f.stage == mPlanning {
		b.WriteString(dimStyle.Render("Checking the change with the API server…"))
	} else {
		b.WriteString(dimStyle.Render("For extensions, schemas and other options use the CLI: cnpg-admin database create --help"))
	}
	return b.String()
}

func (m Model) changeView() string {
	p := m.ms.plan
	row := func(k, v string) string { return labelStyle.Render(k) + v }
	lines := []string{headStyle.Render(p.Title) + dimStyle.Render("  checked by the API server (dry run)")}
	for _, d := range p.Details {
		lines = append(lines, row(d.Label, d.Value))
	}
	for _, s := range p.Steps {
		lines = append(lines, dimStyle.Render(fmt.Sprintf("→ %s %s %s: %s", s.Verb, s.Kind, s.Object.GetName(), s.Why)))
	}
	for _, w := range p.Warnings {
		lines = append(lines, errStyle.Render("! ")+w)
	}
	return boxStyle.Width(min(m.width, 110)).Render(strings.Join(lines, "\n"))
}

func (m Model) manageFooter() string {
	var keys string
	switch m.ms.stage {
	case mList:
		keys = "↑/↓ move · n new database · a add role · x drop · K stop managing (keep data) · r reload · esc back"
	case mForm:
		keys = "tab/↑/↓ field · enter next / check · esc cancel"
	case mReview:
		if m.ms.plan != nil && m.ms.plan.Confirm != "" {
			keys = "type the name, enter to apply · esc cancel"
		} else {
			keys = "y apply · n/esc back"
		}
	default:
		keys = "ctrl+c quit"
	}
	return dimStyle.Render(keys)
}
