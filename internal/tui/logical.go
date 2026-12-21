package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/fdw"
	"github.com/pscsmoke/cnpg-admin/internal/core/replication"
)

// The logical replication and foreign data screen (key L) is a stage of the
// operations screen. It lists the cluster's publications, subscriptions,
// foreign data wrappers and foreign servers in one list, plans drops of the
// selected one, and has short forms to add each kind.

type logicalMsg struct {
	key  string
	over *replication.Overview
	fd   []fdw.Entry
	err  error
}

// lgRow is one line of the list.
type lgRow struct {
	kind     string // publication, subscription, fdw, server
	name     string
	database string
	resource string
	detail   string
	status   string
	absent   bool
}

// lgForm is a short form of text fields.
type lgForm struct {
	kind   string // publication, subscription, fdw, server
	labels []string
	hints  []string
	in     []textinput.Model
	field  int
}

type logicalState struct {
	over   *replication.Overview
	fd     []fdw.Entry
	err    error
	rows   []lgRow
	cursor int
	form   *lgForm
}

func (m Model) openLogical() (Model, tea.Cmd) {
	m, cmd := m.openOperate()
	if !m.os.active {
		return m, cmd
	}
	m, cmd2 := m.startLogical()
	return m, tea.Batch(cmd, cmd2)
}

func (m Model) startLogical() (Model, tea.Cmd) {
	o := &m.os
	o.flash, o.err = "", nil
	o.stage = oLogical
	o.lg.form = nil
	return m, m.loadLogical()
}

func (m Model) loadLogical() tea.Cmd {
	read := m.cfg.Operate.Read
	if read == nil {
		return nil
	}
	s, ctx, k := m.os.src, m.ctx, key(m.os.src)
	return func() tea.Msg {
		var over *replication.Overview
		var fd []fdw.Entry
		err := read(ctx, s.Context, func(ctx context.Context, c client.Reader) error {
			var err error
			if over, err = replication.Get(ctx, c, s.Context, s.Namespace, s.Name); err != nil {
				return err
			}
			fd, err = fdw.List(ctx, c, s.Context, fdw.ListOptions{Namespace: s.Namespace, Cluster: s.Name})
			return err
		})
		return logicalMsg{key: k, over: over, fd: fd, err: err}
	}
}

func (m Model) updateLogical(msg logicalMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	if msg.key != key(o.src) {
		return m, nil
	}
	o.lg.err = msg.err
	if msg.err == nil {
		o.lg.over, o.lg.fd = msg.over, msg.fd
		o.lg.rows = logicalRows(msg.over, msg.fd)
		o.lg.cursor = max(0, min(o.lg.cursor, len(o.lg.rows)-1))
	}
	return m, nil
}

func logicalRows(over *replication.Overview, fd []fdw.Entry) []lgRow {
	var rows []lgRow
	if over != nil {
		for _, p := range over.Publications {
			rows = append(rows, lgRow{kind: "publication", name: p.Name, database: p.Database, resource: p.Resource, detail: p.Target(), status: p.Status})
		}
		for _, s := range over.Subscriptions {
			from := s.Source
			if s.SourceHost != "" {
				from += " (" + s.SourceHost + ")"
			}
			rows = append(rows, lgRow{kind: "subscription", name: s.Name, database: s.Database, resource: s.Resource, detail: s.Publication + " from " + from, status: s.Status})
		}
	}
	for _, e := range fd {
		for _, w := range e.Wrappers {
			rows = append(rows, lgRow{kind: "fdw", name: w.Name, database: e.Database, resource: e.Resource, detail: usageText(w.Usage), status: w.Status, absent: w.Ensure == "absent"})
		}
		for _, s := range e.Servers {
			var opts []string
			for _, op := range s.Options {
				if !op.Absent {
					opts = append(opts, op.Name+"="+op.Value)
				}
			}
			d := "via " + s.Wrapper
			if len(opts) > 0 {
				d += " · " + strings.Join(opts, " ")
			}
			if u := usageText(s.Usage); u != "" {
				d += " · " + u
			}
			rows = append(rows, lgRow{kind: "server", name: s.Name, database: e.Database, resource: e.Resource, detail: d, status: s.Status, absent: s.Ensure == "absent"})
		}
	}
	return rows
}

func usageText(us []fdw.Usage) string {
	var parts []string
	for _, u := range us {
		if u.Type == "revoke" {
			parts = append(parts, "-"+u.Role)
		} else {
			parts = append(parts, "+"+u.Role)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "usage " + strings.Join(parts, " ")
}

func newLgForm(kind string, labels, hints, values []string) *lgForm {
	f := &lgForm{kind: kind, labels: labels, hints: hints}
	for i := range labels {
		in := newInput(300, hints[i])
		if i < len(values) && values[i] != "" {
			in.SetValue(values[i])
			in.CursorEnd()
		}
		f.in = append(f.in, in)
	}
	return f
}

func (f *lgForm) value(i int) string { return strings.TrimSpace(f.in[i].Value()) }

func (o opsScreen) defaultDatabase() string {
	if o.lg.over != nil && len(o.lg.over.Databases) > 0 {
		return o.lg.over.Databases[0]
	}
	return ""
}

func (m Model) logicalKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	if o.lg.form != nil {
		return m.logicalFormKeys(msg)
	}
	sel := func() (lgRow, bool) {
		if o.lg.cursor < len(o.lg.rows) {
			return o.lg.rows[o.lg.cursor], true
		}
		return lgRow{}, false
	}
	s := o.src
	switch msg.String() {
	case "esc", "q":
		o.stage, o.err, o.flash = oMain, nil, ""
		return m, nil
	case "up", "k":
		o.lg.cursor = max(0, o.lg.cursor-1)
	case "down", "j":
		o.lg.cursor = max(0, min(len(o.lg.rows)-1, o.lg.cursor+1))
	case "r":
		o.flash = ""
		return m, m.loadLogical()
	case "n":
		o.flash, o.err = "", nil
		o.lg.form = newLgForm("publication",
			[]string{"Name", "Database", "Tables", "Schemas"},
			[]string{"publication name", "default: bootstrap database", "schema.table, … or * for all tables", "(optional) schemas, comma-separated"},
			[]string{"", o.defaultDatabase()})
		return m, o.lg.form.in[0].Focus()
	case "s":
		o.flash, o.err = "", nil
		from := ""
		if o.lg.over != nil && len(o.lg.over.Sources) > 0 {
			from = o.lg.over.Sources[0].Name
		}
		o.lg.form = newLgForm("subscription",
			[]string{"Name", "Database", "Publication", "From"},
			[]string{"subscription name", "default: bootstrap database", "publication name on the publisher", "a source of this cluster, or a CNPG cluster (NAME or NS/NAME)"},
			[]string{"", o.defaultDatabase(), "", from})
		return m, o.lg.form.in[0].Focus()
	case "f":
		o.flash, o.err = "", nil
		o.lg.form = newLgForm("fdw",
			[]string{"Database", "Wrapper", "Grant usage"},
			[]string{"a database declared by a Database resource", "such as postgres_fdw", "(optional) roles, comma-separated"},
			[]string{o.defaultFDWDatabase(), "postgres_fdw"})
		return m, o.lg.form.in[0].Focus()
	case "v":
		o.flash, o.err = "", nil
		o.lg.form = newLgForm("server",
			[]string{"Database", "Server", "Wrapper", "Options", "Grant usage"},
			[]string{"a database declared by a Database resource", "server name", "such as postgres_fdw", "host=… port=5432 dbname=… (no credentials)", "(optional) roles, comma-separated"},
			[]string{o.defaultFDWDatabase(), "", "postgres_fdw"})
		return m, o.lg.form.in[0].Focus()
	case "x", "K":
		row, ok := sel()
		if !ok || row.absent {
			return m, nil
		}
		keep := msg.String() == "K"
		switch row.kind {
		case "publication", "subscription":
			req := replication.DropRequest{Namespace: s.Namespace, Cluster: s.Name, Name: row.resource, KeepData: keep}
			pub := row.kind == "publication"
			return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
				if pub {
					return replication.PlanDropPublication(ctx, c, req)
				}
				return replication.PlanDropSubscription(ctx, c, req)
			})
		case "fdw", "server":
			if keep {
				return m, nil
			}
			req := fdw.RemoveRequest{Namespace: s.Namespace, Cluster: s.Name, Database: row.resource, Name: row.name}
			srv := row.kind == "server"
			return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
				if srv {
					return fdw.PlanRemoveServer(ctx, c, req)
				}
				return fdw.PlanRemoveWrapper(ctx, c, req)
			})
		}
	}
	return m, nil
}

func (o opsScreen) defaultFDWDatabase() string {
	if row := o.lg.cursor; row < len(o.lg.rows) && (o.lg.rows[row].kind == "fdw" || o.lg.rows[row].kind == "server") {
		return o.lg.rows[row].database
	}
	if len(o.lg.fd) > 0 {
		return o.lg.fd[0].Database
	}
	return ""
}

func (m Model) logicalFormKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	f := o.lg.form
	switch msg.String() {
	case "esc":
		o.lg.form, o.err = nil, nil
		return m, nil
	case "tab", "down", "shift+tab", "up":
		f.in[f.field].Blur()
		if msg.String() == "tab" || msg.String() == "down" {
			f.field = (f.field + 1) % len(f.in)
		} else {
			f.field = (f.field + len(f.in) - 1) % len(f.in)
		}
		return m, f.in[f.field].Focus()
	case "enter":
		build, err := o.lgBuild()
		if err != nil {
			o.err = err
			return m, nil
		}
		return m.opsPlan(build)
	}
	var cmd tea.Cmd
	f.in[f.field], cmd = f.in[f.field].Update(msg)
	return m, cmd
}

func splitComma(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// lgBuild turns the form into a plan builder.
func (o opsScreen) lgBuild() (Builder, error) {
	f, s := o.lg.form, o.src
	switch f.kind {
	case "publication":
		req := replication.PublicationRequest{Namespace: s.Namespace, Cluster: s.Name, Name: f.value(0), Database: f.value(1), Schemas: splitComma(f.value(3))}
		if t := f.value(2); t == "*" {
			req.AllTables = true
		} else {
			req.Tables = splitTables(t)
		}
		return func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return replication.PlanPublication(ctx, c, req)
		}, nil
	case "subscription":
		req := replication.SubscriptionRequest{Namespace: s.Namespace, Cluster: s.Name, Name: f.value(0), Database: f.value(1), Publication: f.value(2)}
		from := f.value(3)
		known := o.lg.over != nil && slices.ContainsFunc(o.lg.over.Sources, func(x replication.Source) bool { return x.Name == from })
		if known {
			req.Source = from
		} else {
			req.FromCluster = from
		}
		return func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return replication.PlanSubscription(ctx, c, req)
		}, nil
	case "fdw":
		req := fdw.WrapperRequest{Namespace: s.Namespace, Cluster: s.Name, Database: f.value(0), Name: f.value(1), Change: fdw.Change{Grant: splitComma(f.value(2))}}
		return func(ctx context.Context, c client.Reader) (*change.Plan, error) { return fdw.PlanWrapper(ctx, c, req) }, nil
	case "server":
		opts := map[string]string{}
		for _, kv := range strings.Fields(f.value(3)) {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return nil, fmt.Errorf("option %q is not NAME=VALUE", kv)
			}
			opts[k] = v
		}
		req := fdw.ServerRequest{Namespace: s.Namespace, Cluster: s.Name, Database: f.value(0), Name: f.value(1), Wrapper: f.value(2), Change: fdw.Change{SetOptions: opts, Grant: splitComma(f.value(4))}}
		return func(ctx context.Context, c client.Reader) (*change.Plan, error) { return fdw.PlanServer(ctx, c, req) }, nil
	}
	return nil, fmt.Errorf("unknown form %s", f.kind)
}

// splitTables splits on commas outside a column list.
func splitTables(s string) []string {
	var out []string
	depth, start := 0, 0
	for i, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	var tables []string
	for _, t := range out {
		if t = strings.TrimSpace(t); t != "" {
			tables = append(tables, t)
		}
	}
	return tables
}

func (m Model) logicalView() string {
	o := m.os
	var b strings.Builder
	b.WriteString(m.messages())
	if o.lg.err != nil {
		b.WriteString(errStyle.Render("  ✗ "+o.lg.err.Error()) + "\n\n")
	}
	b.WriteString(headStyle.Render("Logical replication and foreign data") + "\n")
	if ov := o.lg.over; ov != nil {
		line := "wal_level " + ov.WALLevel
		if ov.SlotSync {
			line += " · logical slots synced to replicas"
		}
		if ov.Replica {
			line += " · replica cluster (read-only)"
		}
		b.WriteString(dimStyle.Render("  "+line) + "\n")
	}
	switch {
	case o.lg.over == nil && o.lg.err == nil:
		b.WriteString(dimStyle.Render("  Reading…") + "\n")
	case len(o.lg.rows) == 0 && o.lg.err == nil:
		b.WriteString(dimStyle.Render("  none · n publication · s subscription · f wrapper · v server") + "\n")
	}
	w := []int{12, 24, 14, 9, max(20, m.width-70)}
	for i, r := range o.lg.rows {
		st := r.status
		if r.absent {
			st = "absent"
		}
		cells := []string{r.kind, r.name, r.database, st, r.detail}
		out := make([]string, len(cells))
		for j, c := range cells {
			c = ansi.Truncate(c, w[j], "…")
			out[j] = c + strings.Repeat(" ", max(0, w[j]-ansi.StringWidth(c)))
		}
		l := strings.TrimRight(strings.Join(out, "  "), " ")
		if i == o.lg.cursor && o.lg.form == nil {
			b.WriteString(cursorStyle.Render("▌ "+l) + "\n")
		} else {
			b.WriteString("  " + l + "\n")
		}
	}
	if f := o.lg.form; f != nil {
		title := map[string]string{"publication": "New publication", "subscription": "New subscription", "fdw": "Add foreign data wrapper", "server": "Add foreign server"}[f.kind]
		b.WriteString("\n" + headStyle.Render(title) + "\n")
		for i, l := range f.labels {
			mark := "  "
			if i == f.field {
				mark = "▸ "
			}
			b.WriteString(mark + labelStyle.Render(l) + f.in[i].View() + "\n")
		}
		switch f.kind {
		case "subscription":
			b.WriteString(dimStyle.Render("  A CNPG cluster that is not yet a source is added to externalClusters, connecting as postgres.") + "\n")
		case "server":
			b.WriteString(dimStyle.Render("  Credentials go in a user mapping (SQL); CNPG does not manage those.") + "\n")
		}
	} else if ov := o.lg.over; ov != nil {
		for _, n := range ov.Notes {
			b.WriteString("\n" + dimStyle.Render(ansi.Truncate("  "+n, m.width, "…")))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}
