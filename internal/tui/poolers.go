package tui

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/pooler"
)

// The poolers screen (key P) and the upgrade screen (key U) are stages of
// the operations screen. They read through OperateConfig.Read and plan
// changes through the same dry run and confirmation as every other change.

type (
	poolersMsg struct {
		key   string
		items []pooler.Pooler
		err   error
	}
	versionsMsg struct {
		key  string
		info *cluster.VersionInfo
		err  error
	}
)

var (
	poolerTypes = []string{"rw", "ro", "r"}
	poolerModes = []string{"session", "transaction"}
)

func (m Model) openPoolers() (Model, tea.Cmd) {
	m, cmd := m.openOperate()
	if !m.os.active {
		return m, cmd
	}
	m.os.stage = oPoolers
	return m, tea.Batch(cmd, m.loadPoolers())
}

func (m Model) openUpgrade() (Model, tea.Cmd) {
	m, cmd := m.openOperate()
	if !m.os.active {
		return m, cmd
	}
	m, up := m.startUpgrade()
	return m, tea.Batch(cmd, up)
}

func (m Model) loadPoolers() tea.Cmd {
	read := m.cfg.Operate.Read
	if read == nil {
		return nil
	}
	s, ctx, k := m.os.src, m.ctx, key(m.os.src)
	now := m.cfg.Now()
	return func() tea.Msg {
		var items []pooler.Pooler
		err := read(ctx, s.Context, func(ctx context.Context, c client.Reader) error {
			var err error
			items, err = pooler.List(ctx, c, s.Context, pooler.ListOptions{Namespace: s.Namespace, Cluster: s.Name}, now)
			return err
		})
		return poolersMsg{key: k, items: items, err: err}
	}
}

func (m Model) loadVersions() tea.Cmd {
	read := m.cfg.Operate.Read
	if read == nil {
		return nil
	}
	s, ctx, k := m.os.src, m.ctx, key(m.os.src)
	return func() tea.Msg {
		var info *cluster.VersionInfo
		err := read(ctx, s.Context, func(ctx context.Context, c client.Reader) error {
			var err error
			info, _, err = cluster.Versions(ctx, c, s.Namespace, s.Name)
			return err
		})
		return versionsMsg{key: k, info: info, err: err}
	}
}

func (m Model) startUpgrade() (Model, tea.Cmd) {
	o := &m.os
	o.flash, o.err = "", nil
	o.stage = oUpgrade
	o.upField, o.upImport = 0, false
	o.upIn = newInput(200, "18 or 17.7, or a whole image")
	o.serverIn = newInput(100, "(optional) new archive server name")
	return m, tea.Batch(o.upIn.Focus(), m.loadVersions())
}

func (o opsScreen) selectedPooler() (pooler.Pooler, bool) {
	if o.poolCursor < len(o.poolers) {
		return o.poolers[o.poolCursor], true
	}
	return pooler.Pooler{}, false
}

func (m Model) poolersKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	switch msg.String() {
	case "esc", "q":
		o.stage, o.err, o.flash = oMain, nil, ""
		return m, nil
	case "up", "k":
		o.poolCursor = max(0, o.poolCursor-1)
	case "down", "j":
		o.poolCursor = max(0, min(len(o.poolers)-1, o.poolCursor+1))
	case "r":
		o.flash = ""
		return m, m.loadPoolers()
	case "n":
		o.flash, o.err = "", nil
		o.stage, o.poolType, o.poolMode = oPoolerNew, 0, 0
		o.instances = newInput(3, "")
		o.instances.SetValue("2")
		o.instances.CursorEnd()
		return m, o.instances.Focus()
	case "p":
		po, ok := o.selectedPooler()
		if !ok {
			return m, nil
		}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return pooler.PlanPause(ctx, c, po.Namespace, po.Name, !po.Paused)
		})
	case "+", "-":
		po, ok := o.selectedPooler()
		if !ok {
			return m, nil
		}
		n := po.Instances + 1
		if msg.String() == "-" {
			n = max(0, po.Instances-1)
		}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return pooler.PlanEdit(ctx, c, pooler.EditRequest{Namespace: po.Namespace, Name: po.Name, Instances: &n})
		})
	case "t":
		po, ok := o.selectedPooler()
		if !ok {
			return m, nil
		}
		mode := "transaction"
		if po.PoolMode == "transaction" {
			mode = "session"
		}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return pooler.PlanEdit(ctx, c, pooler.EditRequest{Namespace: po.Namespace, Name: po.Name, PoolMode: &mode})
		})
	case "x":
		po, ok := o.selectedPooler()
		if !ok {
			return m, nil
		}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return pooler.PlanDelete(ctx, c, po.Namespace, po.Name)
		})
	}
	return m, nil
}

func (m Model) poolerNewKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	switch msg.String() {
	case "esc":
		o.stage, o.err = oPoolers, nil
		return m, nil
	case "tab":
		o.poolType = (o.poolType + 1) % len(poolerTypes)
		return m, nil
	case "m":
		o.poolMode = (o.poolMode + 1) % len(poolerModes)
		return m, nil
	case "enter":
		n, err := strconv.Atoi(strings.TrimSpace(o.instances.Value()))
		if err != nil || n < 1 {
			o.err = fmt.Errorf("instances must be a number, 1 or more")
			return m, nil
		}
		req := pooler.CreateRequest{Namespace: o.src.Namespace, Cluster: o.src.Name, Type: poolerTypes[o.poolType], PoolMode: poolerModes[o.poolMode], Instances: int32(n)}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return pooler.PlanCreate(ctx, c, req)
		})
	}
	var cmd tea.Cmd
	o.instances, cmd = o.instances.Update(msg)
	return m, cmd
}

func (m Model) upgradeKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	switch msg.String() {
	case "esc":
		o.stage, o.err = oMain, nil
		return m, nil
	case "tab", "shift+tab":
		o.upField = (o.upField + 1) % 3
		o.upIn.Blur()
		o.serverIn.Blur()
		switch o.upField {
		case 0:
			return m, o.upIn.Focus()
		case 2:
			return m, o.serverIn.Focus()
		}
		return m, nil
	case "enter":
		return m.planUpgrade()
	}
	if o.upField == 1 {
		switch msg.String() {
		case "left", "right", "space", " ":
			o.upImport = !o.upImport
		}
		return m, nil
	}
	var cmd tea.Cmd
	if o.upField == 0 {
		o.upIn, cmd = o.upIn.Update(msg)
	} else {
		o.serverIn, cmd = o.serverIn.Update(msg)
	}
	return m, cmd
}

func (m Model) planUpgrade() (tea.Model, tea.Cmd) {
	o := &m.os
	target := strings.TrimSpace(o.upIn.Value())
	if target == "" {
		o.err = fmt.Errorf("type the new version (such as 18 or 17.7) or a whole image")
		return m, nil
	}
	s := o.src
	server := strings.TrimSpace(o.serverIn.Value())
	image, version := "", target
	if strings.ContainsAny(target, ":/@") {
		image, version = target, ""
	}
	if o.upImport {
		if server != "" {
			o.err = fmt.Errorf("a new archive server name only applies to an in-place upgrade")
			return m, nil
		}
		req := cluster.ImportUpgradeRequest{Namespace: s.Namespace, Cluster: s.Name, Image: image, Version: version}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanImportUpgrade(ctx, c, req)
		})
	}
	req := cluster.UpgradeRequest{Namespace: s.Namespace, Cluster: s.Name, Image: image, Version: version, ServerName: server}
	if o.version != nil && o.version.Catalog != "" && image == "" {
		major, err := strconv.Atoi(version)
		if err != nil {
			o.err = fmt.Errorf("cluster %s uses image catalog %s: type the major version to move to", s.Name, o.version.Catalog)
			return m, nil
		}
		req.Version, req.Major = "", major
	}
	now := m.cfg.Now()
	return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return cluster.PlanUpgrade(ctx, c, req, now)
	})
}

func (m Model) messages() string {
	o := m.os
	var b strings.Builder
	if o.flash != "" {
		b.WriteString(okStyle.Render("  "+o.flash) + "\n\n")
	}
	if o.err != nil {
		b.WriteString(errStyle.Render("  ✗ "+o.err.Error()) + "\n\n")
	}
	return b.String()
}

func (m Model) poolersView() string {
	o := m.os
	var b strings.Builder
	b.WriteString(m.messages())
	if o.poolErr != nil {
		b.WriteString(errStyle.Render("  ✗ "+o.poolErr.Error()) + "\n\n")
	}
	b.WriteString(headStyle.Render("Poolers (PgBouncer)") + "\n")
	switch {
	case o.poolers == nil && o.poolErr == nil:
		b.WriteString(dimStyle.Render("  Reading poolers…") + "\n")
	case len(o.poolers) == 0:
		b.WriteString(dimStyle.Render("  none · n to create one") + "\n")
	}
	w := []int{28, 4, 12, 6, 9, 40}
	for i, p := range o.poolers {
		params := ""
		for _, k := range sortedKeys(p.Parameters) {
			params += k + "=" + p.Parameters[k] + " "
		}
		cells := []string{p.Name, p.Type, p.PoolMode, fmt.Sprintf("%d/%d", p.Ready, p.Instances), p.State(), strings.TrimSpace(params)}
		out := make([]string, len(cells))
		for j, c := range cells {
			c = ansi.Truncate(c, w[j], "…")
			out[j] = c + strings.Repeat(" ", max(0, w[j]-ansi.StringWidth(c)))
		}
		l := strings.Join(out, "  ")
		if i == o.poolCursor && o.stage == oPoolers {
			b.WriteString(cursorStyle.Render("▌ "+l) + "\n")
		} else {
			b.WriteString("  " + l + "\n")
		}
	}
	if po, ok := o.selectedPooler(); ok && o.stage == oPoolers {
		b.WriteString("\n" + dimStyle.Render(fmt.Sprintf("  clients connect to %s.%s:5432", po.Service, po.Namespace)))
		if po.PhaseReason != "" || po.Error != "" {
			b.WriteString("\n" + errStyle.Render("  "+strings.TrimSpace(po.PhaseReason+" "+po.Error)))
		}
	}
	if o.stage == oPoolerNew {
		b.WriteString("\n" + headStyle.Render("New pooler") + "\n")
		b.WriteString("  " + labelStyle.Render("Type") + poolerTypes[o.poolType] + dimStyle.Render(" (tab: rw primary, ro replicas, r any)") + "\n")
		b.WriteString("  " + labelStyle.Render("Pool mode") + poolerModes[o.poolMode] + dimStyle.Render(" (m to change)") + "\n")
		b.WriteString("  " + labelStyle.Render("Instances") + o.instances.View() + "\n")
		b.WriteString(dimStyle.Render(fmt.Sprintf("  named %s-pooler-%s", o.src.Name, poolerTypes[o.poolType])))
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m Model) upgradeView() string {
	o := m.os
	var b strings.Builder
	b.WriteString(m.messages())
	row := func(k, v string) { b.WriteString("  " + labelStyle.Render(k) + v + "\n") }
	b.WriteString(headStyle.Render("PostgreSQL version") + "\n")
	switch {
	case o.verErr != nil:
		b.WriteString(errStyle.Render("  ✗ "+o.verErr.Error()) + "\n")
	case o.version == nil:
		b.WriteString(dimStyle.Render("  Reading the cluster…") + "\n")
	default:
		v := o.version
		row("Runs", v.Image.Version())
		row("Image", v.Image.Image)
		if v.Catalog != "" {
			var majors []string
			for _, mj := range v.CatalogMajors {
				majors = append(majors, strconv.Itoa(mj))
			}
			row("Catalog", fmt.Sprintf("%s %s, majors %s", v.CatalogKind, v.Catalog, strings.Join(majors, ", ")))
		}
		if v.DataMajor != 0 {
			row("Data", fmt.Sprintf("PostgreSQL %d", v.DataMajor))
		}
		if v.Upgrading {
			row("Upgrading", "to "+v.TargetImage)
		}
		if v.Note != "" {
			row("Note", errStyle.Render(v.Note))
		}
	}
	b.WriteString("\n" + headStyle.Render("Upgrade to") + "\n")
	mark := func(i int) string {
		if o.upField == i {
			return "▸ "
		}
		return "  "
	}
	label := "Version"
	if o.version != nil && o.version.Catalog != "" {
		label = "Major"
	}
	b.WriteString(mark(0) + labelStyle.Render(label) + o.upIn.View() + "\n")
	method := "in place (pg_upgrade for a new major, rolling update for a minor)"
	if o.upImport {
		method = "import into a new cluster (blue/green; this cluster is not changed)"
	}
	b.WriteString(mark(1) + labelStyle.Render("Method") + method + "\n")
	if !o.upImport {
		b.WriteString(mark(2) + labelStyle.Render("Archive as") + o.serverIn.View() + "\n")
	}
	b.WriteString("\n" + dimStyle.Render("  The plan lists the pre-checks and what happens; nothing changes until you confirm."))
	return b.String()
}

func sortedKeys(m map[string]string) []string { return slices.Sorted(maps.Keys(m)) }
