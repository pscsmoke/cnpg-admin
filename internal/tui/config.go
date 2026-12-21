package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

// The config screen (key e on the operations screen) shows a cluster's
// parameters, resources and volume sizes, and takes edits as words, the
// same as "cnpg-admin cluster config set": work_mem=16MB -max_wal_size
// resources.requests.memory=8Gi storage.size=50Gi.

type configMsg struct {
	key string
	cfg *cluster.Config
	err error
}

func (m Model) openConfig() (Model, tea.Cmd) {
	o := &m.os
	if m.cfg.Operate.Config == nil {
		return m, nil
	}
	o.flash, o.err = "", nil
	o.stage, o.cfgCursor = oConfig, 0
	o.editIn = newInput(1024, "work_mem=16MB -max_wal_size resources.requests.memory=8Gi storage.size=50Gi")
	return m.readConfig(o.editIn.Focus())
}

func (m Model) readConfig(then tea.Cmd) (Model, tea.Cmd) {
	s := m.os.src
	m.os.cfgLoading = true
	read, ctx, k := m.cfg.Operate.Config, m.ctx, key(s)
	return m, tea.Batch(then, func() tea.Msg {
		c, err := read(ctx, s.Context, s.Namespace, s.Name)
		return configMsg{key: k, cfg: c, err: err}
	})
}

func (o opsScreen) paramNames() []string {
	if o.config == nil {
		return nil
	}
	names := make([]string, 0, len(o.config.Parameters))
	for k := range o.config.Parameters {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

func (m Model) configKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	names := o.paramNames()
	switch msg.String() {
	case "esc":
		o.stage, o.err = oMain, nil
		return m, nil
	case "up":
		o.cfgCursor = max(0, o.cfgCursor-1)
		return m, nil
	case "down":
		o.cfgCursor = max(0, min(len(names)-1, o.cfgCursor+1))
		return m, nil
	case "tab":
		// Copy the selected parameter into the edit line.
		if o.cfgCursor < len(names) {
			n := names[o.cfgCursor]
			v := strings.TrimSpace(o.editIn.Value())
			if v != "" {
				v += " "
			}
			o.editIn.SetValue(v + cluster.EditText(n, o.config.Parameters[n]))
			o.editIn.CursorEnd()
		}
		return m, nil
	case "ctrl+r":
		if !o.cfgLoading {
			return m.readConfig(nil)
		}
		return m, nil
	case "enter":
		s := o.src
		if sreq, isSync, err := cluster.ParseSyncEdits(o.editIn.Value()); isSync || err != nil {
			if err != nil {
				o.err = err
				return m, nil
			}
			sreq.Namespace, sreq.Cluster = s.Namespace, s.Name
			return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
				return cluster.PlanSync(ctx, c, sreq)
			})
		}
		req, err := cluster.ParseEdits(o.editIn.Value())
		if err != nil {
			o.err = err
			return m, nil
		}
		req.Namespace, req.Cluster = s.Namespace, s.Name
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanConfig(ctx, c, req)
		})
	}
	var cmd tea.Cmd
	o.editIn, cmd = o.editIn.Update(msg)
	return m, cmd
}

func (m Model) configView() string {
	o := m.os
	var b strings.Builder
	if o.flash != "" {
		b.WriteString(okStyle.Render("  "+o.flash) + "\n\n")
	}
	if o.cfgErr != nil {
		b.WriteString(errStyle.Render("  ✗ "+o.cfgErr.Error()) + "\n\n")
	}
	c := o.config
	if c == nil {
		b.WriteString(dimStyle.Render("  Reading the configuration…"))
		return b.String()
	}
	row := func(k, v string) string { return "  " + labelStyle.Render(k) + v + "\n" }
	or := func(s, def string) string {
		if s == "" {
			return dimStyle.Render(def)
		}
		return s
	}
	if c.MajorVersion > 0 {
		b.WriteString(row("PostgreSQL", fmt.Sprint(c.MajorVersion)))
	}
	b.WriteString(row("Requests", "cpu "+or(c.Requests.CPU, "-")+", memory "+or(c.Requests.Memory, "-")))
	b.WriteString(row("Limits", "cpu "+or(c.Limits.CPU, "-")+", memory "+or(c.Limits.Memory, "-")))
	st := or(c.StorageSize, "set by pvcTemplate")
	if c.StorageClass != "" {
		st += dimStyle.Render(" (" + c.StorageClass + ")")
	}
	b.WriteString(row("Storage", st))
	b.WriteString(row("WAL storage", or(c.WALStorageSize, "on the data volume")))
	b.WriteString(row("Primary update", c.PrimaryUpdateStrategy+", "+c.PrimaryUpdateMethod))
	b.WriteString(row("Resources update", c.ResourcesUpdateStrategy))
	if c.Sync != "" {
		b.WriteString(row("Replication", ansi.Truncate(c.Sync, max(20, m.width-22), "…")))
	}

	names := o.paramNames()
	b.WriteString("\n" + headStyle.Render("Parameters") + dimStyle.Render("  spec.postgresql.parameters, on top of the operator's defaults") + "\n")
	if len(names) == 0 {
		b.WriteString(dimStyle.Render("  none set") + "\n")
	}
	width := 0
	for _, n := range names {
		width = max(width, len(n))
	}
	// Show a window of rows around the cursor.
	room := max(3, m.height-20)
	start := max(0, min(o.cfgCursor-room/2, len(names)-room))
	for i := start; i < len(names) && i < start+room; i++ {
		n := names[i]
		l := fmt.Sprintf("%-*s  %s", width, n, o.config.Parameters[n])
		l = ansi.Truncate(l, max(20, m.width-22), "…")
		if cluster.RestartNeeded(n, c.MajorVersion) {
			l += "  " + errStyle.Render("restart")
		}
		if i == o.cfgCursor {
			b.WriteString(cursorStyle.Render("▌ ") + l + "\n")
		} else {
			b.WriteString("  " + l + "\n")
		}
	}
	b.WriteString("\n")
	if o.err != nil {
		b.WriteString(errStyle.Render("  ✗ "+o.err.Error()) + "\n")
	}
	b.WriteString(headStyle.Render("Edit ") + o.editIn.View() + "\n")
	b.WriteString(dimStyle.Render("  name=value sets · -name unsets · resources.requests.cpu= resources.limits.memory= (none removes) · storage.size= walStorage.size= · resourcesUpdateStrategy=inPlace"))
	b.WriteString("\n" + dimStyle.Render("  sync.number=1 sync.method=any|first sync.durability=required|preferred sync.failoverQuorum=true sync.podKeys=topology.kubernetes.io/zone sync.nodeKeys=none · sync=off"))
	return b.String()
}
