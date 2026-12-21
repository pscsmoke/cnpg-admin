package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

// The backups screen is a stage of the operations screen: it shows the
// cluster's backup health and its ScheduledBackups, and plans schedule
// changes through the same dry run and confirmation as every other change.

func (m Model) openBackups() (Model, tea.Cmd) {
	m, cmd := m.openOperate()
	if m.os.active {
		m.os.stage = oBackups
	}
	return m, cmd
}

func (o opsScreen) health() *backup.Health {
	if o.detail == nil {
		return nil
	}
	return o.detail.BackupHealth
}

func (o opsScreen) selectedSchedule() (backup.Schedule, bool) {
	h := o.health()
	if h == nil || o.schedCursor >= len(h.Schedules) {
		return backup.Schedule{}, false
	}
	return h.Schedules[o.schedCursor], true
}

func (m Model) backupsKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	n := 0
	if h := o.health(); h != nil {
		n = len(h.Schedules)
	}
	s := o.src
	now := m.cfg.Now()
	switch msg.String() {
	case "esc", "q":
		o.stage, o.err, o.flash = oMain, nil, ""
		return m, nil
	case "up", "k":
		o.schedCursor = max(0, o.schedCursor-1)
	case "down", "j":
		o.schedCursor = max(0, min(n-1, o.schedCursor+1))
	case "r":
		if !o.loading {
			o.flash = ""
			return m.reloadOperate()
		}
	case "b":
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanCreate(ctx, c, backup.CreateRequest{Namespace: s.Namespace, Cluster: s.Name}, now)
		})
	case "n":
		if h := o.health(); h != nil && len(h.Methods) == 0 {
			o.err = fmt.Errorf("the cluster has no backup method configured; add the Barman Cloud plugin or volume snapshots first")
			return m, nil
		}
		o.flash, o.err = "", nil
		o.stage, o.methodIdx = oSchedNew, 0
		o.cronIn = newInput(64, "0 0 2 * * *")
		return m, o.cronIn.Focus()
	case "e":
		sc, ok := o.selectedSchedule()
		if !ok {
			return m, nil
		}
		o.flash, o.err = "", nil
		o.stage = oSchedEdit
		o.cronIn = newInput(64, "")
		o.cronIn.SetValue(sc.Spec)
		o.cronIn.CursorEnd()
		return m, o.cronIn.Focus()
	case "a":
		o.flash, o.err = "", nil
		o.stage = oTarget
		o.cronIn = newInput(253, "ObjectStore in "+s.Namespace)
		if h := o.health(); h != nil && h.ObjectStore != nil {
			o.cronIn.SetValue(h.ObjectStore.Name)
			o.cronIn.CursorEnd()
		}
		return m, o.cronIn.Focus()
	case "A":
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanDetach(ctx, c, backup.DetachRequest{Namespace: s.Namespace, Cluster: s.Name})
		})
	case "m":
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanMigrate(ctx, c, backup.MigrateRequest{Namespace: s.Namespace, Cluster: s.Name})
		})
	case "s":
		sc, ok := o.selectedSchedule()
		if !ok {
			return m, nil
		}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanSuspendSchedule(ctx, c, sc.Namespace, sc.Name, !sc.Suspended, now)
		})
	case "t":
		h := o.health()
		if h != nil && h.ObjectStore == nil && !slices.ContainsFunc(h.Methods, func(mt backup.Method) bool { return mt.Method == "barmanObjectStore" }) {
			o.err = fmt.Errorf("retention applies to object store backups; this cluster has none (volume snapshots have no retention policy)")
			return m, nil
		}
		o.flash, o.err = "", nil
		o.stage = oRetention
		o.cronIn = newInput(16, "30d")
		if h != nil {
			o.cronIn.SetValue(strings.Fields(h.Retention + " ")[0])
			o.cronIn.CursorEnd()
		}
		return m, o.cronIn.Focus()
	case "X":
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanDelete(ctx, c, backup.DeleteRequest{Namespace: s.Namespace, Cluster: s.Name, Failed: true}, now)
		})
	case "x":
		sc, ok := o.selectedSchedule()
		if !ok {
			return m, nil
		}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanDeleteSchedule(ctx, c, sc.Namespace, sc.Name)
		})
	}
	return m, nil
}

func (m Model) schedFormKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	s := o.src
	now := m.cfg.Now()
	switch msg.String() {
	case "esc":
		o.stage, o.err = oBackups, nil
		return m, nil
	case "tab":
		if h := o.health(); o.stage == oSchedNew && h != nil && len(h.Methods) > 0 {
			o.methodIdx = (o.methodIdx + 1) % len(h.Methods)
		}
		return m, nil
	case "enter":
		cron := strings.TrimSpace(o.cronIn.Value())
		if cron == "" {
			cron = o.cronIn.Placeholder
		}
		if _, err := backup.ParseSchedule(cron); err != nil {
			o.err = err
			return m, nil
		}
		if o.stage == oSchedEdit {
			sc, ok := o.selectedSchedule()
			if !ok {
				return m, nil
			}
			return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
				return backup.PlanEditSchedule(ctx, c, backup.ScheduleEdit{Namespace: sc.Namespace, Name: sc.Name, Schedule: &cron}, now)
			})
		}
		req := backup.ScheduleRequest{Namespace: s.Namespace, Cluster: s.Name, Schedule: cron}
		if h := o.health(); h != nil && o.methodIdx < len(h.Methods) {
			req.Method, req.Plugin = h.Methods[o.methodIdx].Method, h.Methods[o.methodIdx].Plugin
		}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanCreateSchedule(ctx, c, req, now)
		})
	}
	var cmd tea.Cmd
	o.cronIn, cmd = o.cronIn.Update(msg)
	return m, cmd
}

// targetKeys reads the ObjectStore to attach the cluster to.
func (m Model) targetKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	s := o.src
	switch msg.String() {
	case "esc":
		o.stage, o.err = oBackups, nil
		return m, nil
	case "enter":
		store := strings.TrimSpace(o.cronIn.Value())
		if store == "" {
			o.err = fmt.Errorf("type the name of an ObjectStore in %s (create one with: cnpg-admin backup target create, or in the web dashboard)", s.Namespace)
			return m, nil
		}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanAttach(ctx, c, backup.AttachRequest{Namespace: s.Namespace, Cluster: s.Name, Store: store})
		})
	}
	var cmd tea.Cmd
	o.cronIn, cmd = o.cronIn.Update(msg)
	return m, cmd
}

// retentionKeys reads the retention policy.
func (m Model) retentionKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	s := o.src
	now := m.cfg.Now()
	switch msg.String() {
	case "esc":
		o.stage, o.err = oBackups, nil
		return m, nil
	case "enter":
		v := strings.TrimSpace(o.cronIn.Value())
		req := backup.RetentionRequest{Namespace: s.Namespace, Cluster: s.Name, Policy: v}
		if v == "none" || v == "-" {
			req.Policy, req.Remove = "", true
		}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanRetention(ctx, c, req, now)
		})
	}
	var cmd tea.Cmd
	o.cronIn, cmd = o.cronIn.Update(msg)
	return m, cmd
}

func (m Model) backupsView() string {
	o := m.os
	now := m.cfg.Now()
	var b strings.Builder
	if o.flash != "" {
		b.WriteString(okStyle.Render("  "+o.flash) + "\n\n")
	}
	if o.err != nil {
		b.WriteString(errStyle.Render("  ✗ "+o.err.Error()) + "\n\n")
	}
	if o.loadErr != nil {
		b.WriteString(errStyle.Render("  ✗ "+o.loadErr.Error()) + "\n\n")
	}
	h := o.health()
	if h == nil {
		if o.detail == nil {
			b.WriteString(dimStyle.Render("  Reading the cluster…"))
		} else {
			b.WriteString(dimStyle.Render("  Backup health could not be read."))
		}
		return b.String()
	}
	row := func(k, v string) { b.WriteString("  " + labelStyle.Render(k) + v + "\n") }
	row("Backups", backupCell(h))
	var methods []string
	for _, mt := range h.Methods {
		methods = append(methods, mt.String())
	}
	row("Methods", orDash(strings.Join(methods, ", ")))
	wal := h.WAL.State
	switch h.WAL.State {
	case "ok":
		wal = backupStyles[backup.OK].Render("archiving")
	case "failing":
		wal = backupStyles[backup.Critical].Render("failing") + " " + h.WAL.Message
	}
	row("WAL", wal)
	target := dimStyle.Render("none · t to attach an ObjectStore")
	if st := h.ObjectStore; st != nil {
		target = st.Name + dimStyle.Render(" (server "+st.ServerName+")")
	}
	for _, mt := range h.Methods {
		if mt.Method == "barmanObjectStore" {
			target = backupStyles[backup.Warning].Render("in-core Barman Cloud") + dimStyle.Render(" · removed in CNPG 1.32, m to migrate to the plugin")
		}
	}
	row("Target", target)
	last := "never"
	if t := h.LastSuccessful; t != nil {
		last = t.Local().Format("2006-01-02 15:04 MST") + " (" + output.HumanDuration(now.Sub(*t)) + " ago)"
		if h.LastSuccessfulName != "" {
			last += " " + dimStyle.Render(h.LastSuccessfulName)
		}
	}
	row("Last good", last+dimStyle.Render(" · expected within "+output.HumanDuration(h.MaxAge)))
	if t := h.LastFailed; t != nil {
		failed := t.Local().Format("2006-01-02 15:04 MST")
		if h.LastFailedName != "" {
			failed += " " + h.LastFailedName
		}
		row("Last failed", errStyle.Render(failed))
	}
	if h.Running != "" {
		row("Running", h.Running)
	}
	if t := h.FirstRecoverability; t != nil {
		row("Restorable", "from "+t.Local().Format("2006-01-02 15:04 MST"))
	}
	row("Retention", orDash(h.Retention))

	if len(h.Issues) > 0 {
		b.WriteString("\n" + headStyle.Render("Findings") + "\n")
		for _, i := range h.Issues {
			mark := dimStyle.Render("·")
			if i.Level != backup.OK {
				mark = backupStyles[i.Level].Render(backupGlyphs[i.Level])
			}
			b.WriteString(ansi.Truncate("  "+mark+" "+i.Text, m.width, "…") + "\n")
		}
	}

	b.WriteString("\n" + headStyle.Render("Schedules") + "\n")
	if len(h.Schedules) == 0 {
		b.WriteString(dimStyle.Render("  none · n to create one") + "\n")
	}
	w := []int{28, 16, 22, 10, 14}
	for i, sc := range h.Schedules {
		state, next := "active", "-"
		if sc.Suspended {
			state = "suspended"
		} else if sc.NextSchedule != nil {
			next = "in " + output.HumanDuration(sc.NextSchedule.Sub(now))
		}
		if sc.Error != "" {
			state = "error"
		}
		cells := []string{sc.Name, sc.Spec, backup.Method{Method: sc.Method, Plugin: sc.Plugin}.String(), state, next}
		out := make([]string, len(cells))
		for j, c := range cells {
			c = ansi.Truncate(c, w[j], "…")
			out[j] = c + strings.Repeat(" ", max(0, w[j]-ansi.StringWidth(c)))
		}
		l := strings.Join(out, "  ")
		if i == o.schedCursor && o.stage == oBackups {
			b.WriteString(cursorStyle.Render("▌ "+l) + "\n")
		} else {
			b.WriteString("  " + l + "\n")
		}
	}
	switch o.stage {
	case oSchedNew:
		method := "-"
		if o.methodIdx < len(h.Methods) {
			method = h.Methods[o.methodIdx].String()
		}
		b.WriteString("\n" + headStyle.Render("New schedule, cron ") + o.cronIn.View() + "\n")
		b.WriteString(dimStyle.Render("  method: ") + method + dimStyle.Render(" (tab to change) · six fields, seconds first: 0 0 2 * * * is 02:00 daily"))
	case oSchedEdit:
		sc, _ := o.selectedSchedule()
		b.WriteString("\n" + headStyle.Render("New cron for "+sc.Name+" ") + o.cronIn.View())
	case oTarget:
		b.WriteString("\n" + headStyle.Render("Archive to ObjectStore ") + o.cronIn.View() + "\n")
		b.WriteString(dimStyle.Render("  the Barman Cloud plugin becomes the WAL archiver; pods are recreated one by one"))
	case oRetention:
		b.WriteString("\n" + headStyle.Render("Retention ") + o.cronIn.View() + "\n")
		b.WriteString(dimStyle.Render("  recovery window: every backup and WAL needed to restore to any point in it is kept; older ones are deleted"))
	}
	return strings.TrimRight(b.String(), "\n")
}
