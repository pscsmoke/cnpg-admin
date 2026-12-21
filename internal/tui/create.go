package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/provision"
)

// CreateConfig lets the fleet view create clusters (key N). The functions
// reach the core; the view only collects input and shows the plan.
type CreateConfig struct {
	// Options reads what the form can offer in one namespace: storage and
	// snapshot classes, object stores, and whether RBAC allows creating.
	Options func(ctx context.Context, kubeContext, namespace string) (provision.Options, error)
	// Plan runs build in a context and has the API server check it (dry run).
	Plan func(ctx context.Context, kubeContext string, build Builder) (*change.Plan, error)
	// Apply carries out a checked plan.
	Apply func(ctx context.Context, kubeContext string, p *change.Plan) error
}

type createStage int

const (
	cForm createStage = iota
	cPlanning
	cReview
	cApplying
	cDone
)

// Create form fields, in tab order. Backup fields show only with a method.
const (
	cfContext = iota
	cfNamespace
	cfName
	cfPreset
	cfInstances
	cfStorage
	cfStorageClass
	cfVersion
	cfBackup
	cfTarget // object store or snapshot class
	cfSchedule
	cfImmediate
	cfCount
)

var backupChoices = []string{"", provision.MethodPlugin, provision.MethodSnapshot}

type (
	createOptionsMsg struct {
		key  string
		opts provision.Options
		err  error
	}
	createPlanMsg struct {
		plan *change.Plan
		err  error
	}
	createAppliedMsg struct{ err error }
)

// createForm is the state of the new cluster screen.
type createForm struct {
	active bool
	stage  createStage
	focus  int

	contexts []string
	ctxIdx   int
	ns       textinput.Model
	name     textinput.Model
	preset   int
	inst     textinput.Model
	storage  textinput.Model
	schedule textinput.Model
	confirm  textinput.Model

	storageClass int // 0 = default, i = opts.StorageClasses[i-1]
	version      int // 0 = operator default, i = opts.Majors[i-1]
	backup       int // index in backupChoices
	target       int // object store index, or 0 = default snapshot class
	immediate    bool

	optsKey     string
	opts        provision.Options
	optsErr     error
	loadingOpts bool

	plan *change.Plan
	err  error
}

func (f createForm) kubeContext() string {
	if len(f.contexts) == 0 {
		return ""
	}
	return f.contexts[f.ctxIdx]
}

func (f createForm) namespace() string { return strings.TrimSpace(f.ns.Value()) }

func (f createForm) scope() string { return f.kubeContext() + "/" + f.namespace() }

func (f createForm) method() string { return backupChoices[f.backup] }

// targets are the choices for the object store or snapshot class field.
func (f createForm) targets() []string {
	switch f.method() {
	case provision.MethodPlugin:
		out := make([]string, len(f.opts.ObjectStores))
		for i, s := range f.opts.ObjectStores {
			out[i] = s.Name
		}
		return out
	case provision.MethodSnapshot:
		out := []string{""}
		for _, s := range f.opts.SnapshotClasses {
			out = append(out, s.Name)
		}
		return out
	}
	return nil
}

func (f createForm) lastField() int {
	if f.method() == "" {
		return cfBackup
	}
	return cfImmediate
}

func (f createForm) request() (provision.Request, error) {
	req := provision.Request{
		Namespace:   f.namespace(),
		Name:        strings.TrimSpace(f.name.Value()),
		Preset:      provision.Presets[f.preset].Name,
		StorageSize: strings.TrimSpace(f.storage.Value()),
	}
	if v := strings.TrimSpace(f.inst.Value()); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return req, fmt.Errorf("instances must be a number, 1 or more")
		}
		req.Instances = n
	}
	if f.storageClass > 0 && f.storageClass <= len(f.opts.StorageClasses) {
		req.StorageClass = f.opts.StorageClasses[f.storageClass-1].Name
	}
	if f.version > 0 && f.version <= len(f.opts.Majors) {
		req.PostgresMajor = f.opts.Majors[f.version-1]
	}
	req.Backup.Method = f.method()
	if req.Backup.Method == "" {
		return req, nil
	}
	t := f.targets()
	switch {
	case req.Backup.Method == provision.MethodPlugin && len(t) == 0:
		return req, fmt.Errorf("no Barman Cloud ObjectStore in namespace %s; create one first, or use volume snapshots", req.Namespace)
	case req.Backup.Method == provision.MethodPlugin:
		req.Backup.ObjectStore = t[f.target]
	case f.target < len(t):
		req.Backup.SnapshotClass = t[f.target]
	}
	req.Backup.Schedule = strings.TrimSpace(f.schedule.Value())
	req.Backup.Immediate = f.immediate && req.Backup.Schedule != ""
	return req, nil
}

// openCreate starts the new cluster screen in the selected cluster's
// context and namespace.
func (m Model) openCreate() (Model, tea.Cmd) {
	if m.cfg.Create == nil {
		return m, nil
	}
	f := createForm{active: true}
	for _, r := range m.snap.Results {
		f.contexts = append(f.contexts, r.Context)
	}
	ns := "default"
	if s, ok := m.Selected(); ok {
		ns = s.Namespace
		for i, c := range f.contexts {
			if c == s.Context {
				f.ctxIdx = i
			}
		}
	}
	f.ns = newInput(63, "namespace")
	f.ns.SetValue(ns)
	f.name = newInput(50, "lowercase letters, digits and -")
	f.inst = newInput(2, "")
	f.storage = newInput(16, "")
	f.schedule = newInput(64, "empty for no schedule")
	f.schedule.SetValue(provision.DefaultSchedule)
	f.confirm = newInput(50, "")
	f.applyPreset()
	m.cs = f
	focus := m.cs.setFocus(cfName)
	m2, load := m.loadCreateOptions()
	return m2, tea.Batch(focus, load)
}

// applyPreset shows the preset's values as placeholders.
func (f *createForm) applyPreset() {
	p := provision.Presets[f.preset]
	f.inst.Placeholder = strconv.Itoa(p.Instances)
	f.storage.Placeholder = p.StorageSize
}

func (m Model) loadCreateOptions() (Model, tea.Cmd) {
	f := &m.cs
	if f.kubeContext() == "" || f.namespace() == "" || f.scope() == f.optsKey {
		return m, nil
	}
	f.optsKey, f.loadingOpts, f.optsErr = f.scope(), true, nil
	f.storageClass, f.target = 0, 0
	load, ctx, kc, ns, k := m.cfg.Create.Options, m.ctx, f.kubeContext(), f.namespace(), f.scope()
	return m, func() tea.Msg {
		o, err := load(ctx, kc, ns)
		return createOptionsMsg{key: k, opts: o, err: err}
	}
}

func (m Model) updateCreate(msg tea.Msg) (tea.Model, tea.Cmd) {
	f := &m.cs
	switch msg := msg.(type) {
	case createOptionsMsg:
		if msg.key != f.optsKey {
			return m, nil
		}
		f.loadingOpts, f.opts, f.optsErr = false, msg.opts, msg.err
		f.version = 0
		return m, nil
	case createPlanMsg:
		if f.stage != cPlanning {
			return m, nil
		}
		f.plan, f.err = msg.plan, msg.err
		if msg.err != nil {
			f.stage = cForm
			return m, nil
		}
		f.stage = cReview
		f.confirm.SetValue("")
		return m, f.confirm.Focus()
	case createAppliedMsg:
		f.err = msg.err
		if msg.err != nil {
			f.stage = cReview
			return m, nil
		}
		f.stage = cDone
		m.loading = true
		m.tickGen++
		return m, m.fetch()
	case tea.KeyPressMsg:
		return m.createKeys(msg)
	}
	return m, nil
}

func (m Model) createKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	f := &m.cs
	k := msg.String()
	if k == "ctrl+c" {
		return m, tea.Quit
	}
	switch f.stage {
	case cPlanning, cApplying:
		return m, nil
	case cDone:
		m.cs = createForm{}
		return m, nil
	case cReview:
		switch k {
		case "esc":
			f.stage, f.err = cForm, nil
			return m, f.setFocus(f.focus)
		case "enter":
			if strings.TrimSpace(f.confirm.Value()) != f.plan.Confirm {
				f.err = fmt.Errorf("type %q exactly to create it, or esc to go back", f.plan.Confirm)
				return m, nil
			}
			f.stage, f.err = cApplying, nil
			apply, ctx, kc, p := m.cfg.Create.Apply, m.ctx, f.kubeContext(), f.plan
			return m, func() tea.Msg { return createAppliedMsg{err: apply(ctx, kc, p)} }
		}
		var cmd tea.Cmd
		f.confirm, cmd = f.confirm.Update(msg)
		return m, cmd
	}

	// The form.
	switch k {
	case "esc":
		m.cs = createForm{}
		return m, nil
	case "tab", "down", "shift+tab", "up":
		next := f.focus + 1
		if k == "shift+tab" || k == "up" {
			next = f.focus - 1
		}
		cmd := f.setFocus(next)
		m2, load := m.loadCreateOptions() // the namespace may have changed
		return m2, tea.Batch(cmd, load)
	case "left", "right":
		d := 1
		if k == "left" {
			d = -1
		}
		switch f.focus {
		case cfContext:
			f.ctxIdx = wrap(f.ctxIdx+d, len(f.contexts))
			return m.loadCreateOptions()
		case cfPreset:
			f.preset = wrap(f.preset+d, len(provision.Presets))
			f.applyPreset()
			return m, nil
		case cfStorageClass:
			f.storageClass = wrap(f.storageClass+d, len(f.opts.StorageClasses)+1)
			return m, nil
		case cfVersion:
			f.version = wrap(f.version+d, len(f.opts.Majors)+1)
			return m, nil
		case cfBackup:
			f.backup = wrap(f.backup+d, len(backupChoices))
			f.target = 0
			return m, nil
		case cfTarget:
			f.target = wrap(f.target+d, len(f.targets()))
			return m, nil
		case cfImmediate:
			f.immediate = !f.immediate
			return m, nil
		}
	case "space":
		if f.focus == cfImmediate {
			f.immediate = !f.immediate
			return m, nil
		}
	case "enter":
		if f.focus < f.lastField() {
			cmd := f.setFocus(f.focus + 1)
			m2, load := m.loadCreateOptions()
			return m2, tea.Batch(cmd, load)
		}
		return m.planCreateCluster()
	case "ctrl+s":
		return m.planCreateCluster()
	}
	var cmd tea.Cmd
	switch f.focus {
	case cfNamespace:
		f.ns, cmd = f.ns.Update(msg)
	case cfName:
		f.name, cmd = f.name.Update(msg)
	case cfInstances:
		f.inst, cmd = f.inst.Update(msg)
	case cfStorage:
		f.storage, cmd = f.storage.Update(msg)
	case cfSchedule:
		f.schedule, cmd = f.schedule.Update(msg)
	}
	return m, cmd
}

// allowed reports whether RBAC lets the person create the cluster (and the
// schedule, if one is set). An access review that could not be asked does
// not block: the API server still decides.
func (f createForm) allowed(withSchedule bool) error {
	for _, key := range []string{"createCluster", "createSchedule"} {
		if key == "createSchedule" && !withSchedule {
			continue
		}
		r, ok := f.opts.Access[key]
		if ok && !r.Allowed && !strings.HasPrefix(r.Reason, "could not ask") {
			what := map[string]string{"createCluster": "clusters", "createSchedule": "scheduled backups"}[key]
			return fmt.Errorf("Kubernetes RBAC does not let you create %s in namespace %s", what, f.namespace())
		}
	}
	return nil
}

func (m Model) planCreateCluster() (tea.Model, tea.Cmd) {
	f := &m.cs
	if f.loadingOpts {
		f.err = fmt.Errorf("still reading the namespace; try again in a moment")
		return m, nil
	}
	req, err := f.request()
	if err == nil && f.optsKey == f.scope() {
		err = f.allowed(req.Backup.Schedule != "")
	}
	if err != nil {
		f.err = err
		return m, nil
	}
	f.stage, f.err, f.plan = cPlanning, nil, nil
	plan, ctx, kc, now := m.cfg.Create.Plan, m.ctx, f.kubeContext(), m.cfg.Now()
	return m, func() tea.Msg {
		p, err := plan(ctx, kc, func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return provision.Build(ctx, c, req, now)
		})
		return createPlanMsg{plan: p, err: err}
	}
}

func (f *createForm) setFocus(i int) tea.Cmd {
	f.focus = max(0, min(i, f.lastField()))
	for _, in := range []*textinput.Model{&f.ns, &f.name, &f.inst, &f.storage, &f.schedule} {
		in.Blur()
	}
	switch f.focus {
	case cfNamespace:
		return f.ns.Focus()
	case cfName:
		return f.name.Focus()
	case cfInstances:
		return f.inst.Focus()
	case cfStorage:
		return f.storage.Focus()
	case cfSchedule:
		return f.schedule.Focus()
	}
	return nil
}

func (m Model) createView() string {
	f := m.cs
	var b strings.Builder
	b.WriteString(titleStyle.Render("cnpg-admin new cluster") + "  " + dimStyle.Render("from a preset, checked by the API server before anything is created") + "\n\n")

	switch f.stage {
	case cDone:
		b.WriteString(okStyle.Render(fmt.Sprintf("  ✓ Created %s/%s in %s.", f.namespace(), f.plan.Confirm, f.kubeContext())) + "\n")
		b.WriteString(dimStyle.Render("  The operator is creating the instances now; the cluster appears in the fleet as it starts.") + "\n\n")
		b.WriteString(dimStyle.Render("Press any key to go back to the fleet."))
		return b.String()
	case cReview, cApplying:
		b.WriteString(planBox(m, f.plan) + "\n\n")
		if f.err != nil {
			b.WriteString(errStyle.Render("  ✗ "+f.err.Error()) + "\n\n")
		}
		if f.stage == cApplying {
			b.WriteString(dimStyle.Render("Creating…"))
		} else {
			b.WriteString(headStyle.Render(fmt.Sprintf("Type %q to create it: ", f.plan.Confirm)) + f.confirm.View())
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
	choose := func(v string) string { return v + dimStyle.Render("  ←/→") }
	b.WriteString(row(cfContext, "Context", choose(orDash(f.kubeContext()))))
	b.WriteString(row(cfNamespace, "Namespace", f.ns.View()))
	b.WriteString(row(cfName, "Name", f.name.View()))
	p := provision.Presets[f.preset]
	b.WriteString(row(cfPreset, "Preset", choose(p.Name+" · "+p.Title)))
	b.WriteString("    " + dimStyle.Render(p.Description) + "\n")
	b.WriteString(row(cfInstances, "Instances", f.inst.View()))
	b.WriteString(row(cfStorage, "Storage", f.storage.View()+dimStyle.Render("  per instance")))
	sc := "cluster default"
	if f.storageClass > 0 && f.storageClass <= len(f.opts.StorageClasses) {
		c := f.opts.StorageClasses[f.storageClass-1]
		sc = c.Name + dimStyle.Render(" ("+c.Detail+")")
	}
	b.WriteString(row(cfStorageClass, "Storage class", choose(sc)))
	ver := "operator default image"
	if f.version > 0 && f.version <= len(f.opts.Majors) {
		ver = fmt.Sprintf("PostgreSQL %d", f.opts.Majors[f.version-1])
	}
	b.WriteString(row(cfVersion, "Version", choose(ver)))
	bk := map[string]string{"": "none", provision.MethodPlugin: "Barman Cloud plugin (WAL archive + base backups)", provision.MethodSnapshot: "volume snapshots"}[f.method()]
	b.WriteString(row(cfBackup, "Backups", choose(bk)))
	if f.method() != "" {
		t := f.targets()
		label, val := "Object store", ""
		switch {
		case f.method() == provision.MethodSnapshot:
			label = "Snapshot class"
			val = orElse(t[f.target], "driver default")
		case len(t) == 0:
			val = errStyle.Render("none in this namespace: create an ObjectStore first")
		default:
			val = t[f.target]
		}
		b.WriteString(row(cfTarget, label, choose(val)))
		b.WriteString(row(cfSchedule, "Schedule", f.schedule.View()+dimStyle.Render("  six fields, seconds first")))
		imm := "no"
		if f.immediate {
			imm = "yes, once the cluster is ready"
		}
		b.WriteString(row(cfImmediate, "First backup", choose(imm)))
	}
	b.WriteString("\n")
	switch {
	case f.loadingOpts:
		b.WriteString(dimStyle.Render("  Reading storage classes and object stores…") + "\n")
	case f.optsErr != nil:
		b.WriteString(errStyle.Render("  Could not read the namespace: "+f.optsErr.Error()) + "\n")
	default:
		for _, n := range f.opts.Notes {
			b.WriteString(dimStyle.Render("  "+n) + "\n")
		}
		if err := f.allowed(false); err != nil {
			b.WriteString(errStyle.Render("  ✗ "+err.Error()) + "\n")
		}
	}
	if f.err != nil {
		b.WriteString(errStyle.Render("  ✗ "+f.err.Error()) + "\n")
	}
	if f.stage == cPlanning {
		b.WriteString("\n" + dimStyle.Render("Checking the plan with the API server…"))
	}
	return b.String()
}

// planBox draws a change plan: details, API calls and warnings.
func planBox(m Model, p *change.Plan) string {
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

func (m Model) createFooter() string {
	var keys string
	switch m.cs.stage {
	case cForm:
		keys = "tab/↑/↓ field · ←/→ choose · enter next / check plan · ctrl+s check plan · esc cancel"
	case cReview:
		keys = "type the name, enter create · esc back · ctrl+c quit"
	default:
		keys = "ctrl+c quit"
	}
	return dimStyle.Render(keys)
}

func orElse(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
