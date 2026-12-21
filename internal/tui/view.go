package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
	"github.com/pscsmoke/cnpg-admin/internal/core/support"
)

var (
	titleStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FFFFFF")).Background(lipgloss.Color("#336791")).Padding(0, 1)
	dimStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	headStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("252"))
	cursorStyle = lipgloss.NewStyle().Background(lipgloss.Color("237"))
	errStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	labelStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("244")).Width(14)
	boxStyle    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("240")).Padding(0, 1)

	healthStyles = map[cluster.Health]lipgloss.Style{
		cluster.Healthy:  lipgloss.NewStyle().Foreground(lipgloss.Color("42")),
		cluster.Degraded: lipgloss.NewStyle().Foreground(lipgloss.Color("203")).Bold(true),
		cluster.Working:  lipgloss.NewStyle().Foreground(lipgloss.Color("214")),
		cluster.Unknown:  lipgloss.NewStyle().Foreground(lipgloss.Color("244")),
	}
	backupStyles = map[backup.Level]lipgloss.Style{
		backup.OK:       lipgloss.NewStyle().Foreground(lipgloss.Color("42")),
		backup.Warning:  lipgloss.NewStyle().Foreground(lipgloss.Color("214")),
		backup.Critical: lipgloss.NewStyle().Foreground(lipgloss.Color("203")).Bold(true),
	}
	backupGlyphs = map[backup.Level]string{backup.OK: "✓", backup.Warning: "!", backup.Critical: "✖"}
)

// backupText is the BACKUPS cell before styling.
func backupText(h *backup.Health) string {
	if h == nil {
		return "-"
	}
	return backupGlyphs[h.Level] + " " + string(h.Level)
}

func backupCell(h *backup.Health) string {
	if h == nil {
		return "-"
	}
	return backupStyles[h.Level].Render(backupText(h))
}

var supportStyles = map[support.Level]lipgloss.Style{
	support.OK:       lipgloss.NewStyle().Foreground(lipgloss.Color("42")),
	support.Warning:  lipgloss.NewStyle().Foreground(lipgloss.Color("214")),
	support.Critical: lipgloss.NewStyle().Foreground(lipgloss.Color("203")).Bold(true),
	support.Unknown:  lipgloss.NewStyle().Foreground(lipgloss.Color("244")),
}

// supportText is the CHECK cell (versions and certificates) before styling.
func supportText(r *support.Report) string {
	if r == nil {
		return "-"
	}
	glyph := map[support.Level]string{support.OK: "✓", support.Warning: "!", support.Critical: "✖", support.Unknown: "?"}[r.Level]
	return glyph + " " + string(r.Level)
}

func supportCell(r *support.Report) string {
	if r == nil {
		return "-"
	}
	return supportStyles[r.Level].Render(supportText(r))
}

// supportProblem is true when versions or certificates need a look.
func supportProblem(s cluster.Summary) bool {
	return s.Support != nil && (s.Support.Level == support.Warning || s.Support.Level == support.Critical)
}

// supportSummary is the detail line: PostgreSQL, operator and worst finding.
func supportSummary(r *support.Report) string {
	if r == nil {
		return "-"
	}
	v := "PostgreSQL " + orDash(r.Postgres.Version)
	if r.Operator != nil && r.Operator.Version != "" {
		v += " · operator " + r.Operator.Version
	}
	v = supportCell(r) + "  " + v
	if len(r.Findings) > 0 {
		worst := r.Findings[0]
		for _, f := range r.Findings[1:] {
			if support.Worse(worst.Level, f.Level) != worst.Level {
				worst = f
			}
		}
		v += dimStyle.Render(" · " + worst.Text)
	}
	return v
}

// certSummary is the soonest certificate expiry.
func certSummary(r *support.Report, now time.Time) string {
	if r == nil || r.NextCertExpiry == nil {
		return "-"
	}
	t := *r.NextCertExpiry
	v := t.Local().Format("2006-01-02") + " next expiry"
	if t.After(now) {
		v += " (in " + output.HumanDuration(t.Sub(now)) + ")"
	}
	return supportStyles[r.CertLevel].Render(string(r.CertLevel)) + "  " + v
}

// backupProblem is true when a cluster's backups need a look.
func backupProblem(s cluster.Summary) bool {
	return s.BackupHealth != nil && s.BackupHealth.Level != backup.OK
}

const (
	headerLines = 3 // title, status, blank
	footerLines = 2 // blank, keys
	maxErrLines = 4
	detailLines = 15
)

func healthCell(h cluster.Health) string {
	return healthStyles[h].Render("● " + string(h))
}

// View draws the screen.
func (m Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.WindowTitle = "cnpg-admin fleet"
	return v
}

func (m Model) render() string {
	if m.help {
		return m.helpView()
	}
	if m.cs.active {
		return fit(m.createView()+"\n\n"+m.createFooter(), m.width)
	}
	if m.rs.active {
		return fit(m.restoreView()+"\n\n"+m.restoreFooter(), m.width)
	}
	if m.ms.active {
		return fit(m.manageView()+"\n\n"+m.manageFooter(), m.width)
	}
	if m.mt.active {
		return fit(m.metricsView()+"\n"+m.metricsFooter(), m.width)
	}
	if m.os.active {
		return fit(m.operateView()+"\n\n"+m.operateFooter(), m.width)
	}
	if m.as.active {
		return fit(m.auditView()+"\n\n"+m.auditFooter(), m.width)
	}
	var b strings.Builder
	b.WriteString(m.titleLine() + "\n")
	b.WriteString(m.statusLine() + "\n\n")
	if m.notice != "" {
		b.WriteString(okStyle.Render("  "+m.notice) + "\n\n")
	}
	if m.compact() {
		// Too short for table and details together: details win.
		b.WriteString(m.detailView())
	} else {
		b.WriteString(m.tableView())
		if d := m.detailView(); d != "" {
			b.WriteString("\n" + d)
		}
		if e := m.errorsView(); e != "" {
			b.WriteString("\n" + e)
		}
	}
	b.WriteString("\n\n" + m.footerLine())
	return fit(b.String(), m.width)
}

// fit cuts every line to the terminal width so nothing wraps.
func fit(s string, width int) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, width, "…")
	}
	return strings.Join(lines, "\n")
}

func (m Model) titleLine() string {
	title := titleStyle.Render("cnpg-admin fleet")
	if !m.loaded {
		return title
	}
	counts := m.snap.Counts()
	parts := []string{plural(len(m.snap.Clusters()), "cluster")}
	for _, h := range []cluster.Health{cluster.Healthy, cluster.Degraded, cluster.Working, cluster.Unknown} {
		if n := counts[h]; n > 0 {
			parts = append(parts, healthStyles[h].Render(fmt.Sprintf("%d %s", n, strings.ToLower(string(h)))))
		}
	}
	bad := map[backup.Level]int{}
	for _, c := range m.snap.Clusters() {
		if backupProblem(c) {
			bad[c.BackupHealth.Level]++
		}
	}
	for _, l := range []backup.Level{backup.Critical, backup.Warning} {
		if n := bad[l]; n > 0 {
			parts = append(parts, backupStyles[l].Render(fmt.Sprintf("%s %d backup %s", backupGlyphs[l], n, map[bool]string{true: string(l), false: string(l) + "s"}[n == 1 || l == backup.Critical])))
		}
	}
	return title + "  " + strings.Join(parts, dimStyle.Render(" · "))
}

func (m Model) statusLine() string {
	var parts []string
	total, failed := len(m.snap.Results), len(m.snap.Failed())
	switch {
	case !m.loaded:
		parts = append(parts, "reading contexts…")
	case failed > 0:
		parts = append(parts, plural(total, "context")+errStyle.Render(fmt.Sprintf(" (%d unreachable)", failed)))
	default:
		parts = append(parts, plural(total, "context"))
	}
	if m.loaded {
		ago := m.cfg.Now().Sub(m.snap.At)
		upd := "updated " + output.HumanDuration(ago) + " ago"
		if ago < 0 || ago.Seconds() < 1 {
			upd = "updated just now"
		}
		if m.loading {
			upd = "refreshing…"
		}
		parts = append(parts, upd)
	}
	if m.cfg.Refresh > 0 {
		parts = append(parts, "auto "+output.HumanDuration(m.cfg.Refresh))
	} else {
		parts = append(parts, "auto off")
	}
	parts = append(parts, "sort: "+m.sort.String())
	if m.problems {
		parts = append(parts, "problems only")
	}
	line := dimStyle.Render(strings.Join(parts, " · "))
	if m.filtering {
		return m.filter.View()
	}
	if f := m.filter.Value(); f != "" {
		line += dimStyle.Render(" · filter: ") + f
	}
	return line
}

var columns = []string{"CONTEXT", "NAMESPACE", "NAME", "HEALTH", "READY", "PRIMARY", "LAST BACKUP", "BACKUPS", "CHECK", "AGE"}

// colCaps bound the wide, free-text columns so the table fits.
var colCaps = []int{24, 20, 32, 12, 7, 34, 13, 10, 10, 6}

// backupCol is the index of the BACKUPS column.
const backupCol = 7

// supportCol is the index of the CHECK column (versions and certificates).
const supportCol = 8

func (m Model) cells(s cluster.Summary) []string {
	now := m.cfg.Now()
	last := "never"
	if s.LastBackup != nil {
		last = output.HumanDuration(now.Sub(*s.LastBackup)) + " ago"
	}
	primary := s.Primary
	if primary == "" {
		primary = "-"
	}
	return []string{
		s.Context, s.Namespace, s.Name, string(s.Health),
		strconv.Itoa(s.ReadyInstances) + "/" + strconv.Itoa(s.Instances),
		primary, last, backupText(s.BackupHealth), supportText(s.Support), output.HumanDuration(now.Sub(s.Created)),
	}
}

// compact is true when details are open on a terminal too short to also
// show at least three table rows.
func (m Model) compact() bool {
	return m.detail && m.height < headerLines+footerLines+2+detailLines+3+m.errLines()
}

// errLines is how many lines the unreachable-contexts block takes.
func (m Model) errLines() int {
	if n := len(m.snap.Failed()); n > 0 {
		return min(n, maxErrLines) + 2
	}
	return 0
}

// tableHeight is how many cluster rows fit on screen.
func (m Model) tableHeight() int {
	used := headerLines + footerLines + 2 // column header, "row x of y"
	if m.detail {
		used += detailLines
	}
	used += m.errLines()
	if m.notice != "" {
		used += 2
	}
	return max(3, m.height-used)
}

func (m Model) tableView() string {
	if !m.loaded {
		return dimStyle.Render("  Reading CNPG clusters from your kubeconfig contexts…")
	}
	if len(m.rows) == 0 {
		switch {
		case m.filter.Value() != "" || m.problems:
			return dimStyle.Render("  No clusters match. Press esc to clear the filter, p to show all.")
		case len(m.snap.Failed()) == len(m.snap.Results):
			return errStyle.Render("  No context could be read. See the errors below.")
		default:
			return dimStyle.Render("  No CNPG clusters found in " + plural(len(m.snap.Results), "context") + ".")
		}
	}

	widths := make([]int, len(columns))
	for i, c := range columns {
		widths[i] = len(c)
	}
	all := make([][]string, len(m.rows))
	for r, s := range m.rows {
		all[r] = m.cells(s)
		for i, c := range all[r] {
			widths[i] = max(widths[i], min(ansi.StringWidth(c), colCaps[i]))
		}
	}
	widths[3] += 2 // health dot

	pad := func(s string, w int) string {
		s = ansi.Truncate(s, w, "…")
		return s + strings.Repeat(" ", max(0, w-ansi.StringWidth(s)))
	}
	// line pads each cell, then styles it; a selected row gets a background
	// on every cell so the health colour does not end the highlight.
	line := func(cells []string, health *cluster.Health, bh *backup.Health, sr *support.Report, selected bool) string {
		bg := lipgloss.NewStyle()
		if selected {
			bg = cursorStyle
		}
		out := make([]string, len(cells))
		for i, c := range cells {
			c = pad(c, widths[i])
			if i == 3 && health != nil {
				c = pad(ansi.Truncate("● "+string(*health), widths[i], "…"), widths[i])
				out[i] = healthStyles[*health].Inherit(bg).Render(c)
				continue
			}
			if i == backupCol && bh != nil {
				out[i] = backupStyles[bh.Level].Inherit(bg).Render(c)
				continue
			}
			if i == supportCol && sr != nil {
				out[i] = supportStyles[sr.Level].Inherit(bg).Render(c)
				continue
			}
			out[i] = bg.Render(c)
		}
		lead := "  "
		if selected {
			lead = "▌ "
		}
		return ansi.Truncate(bg.Render(lead)+strings.Join(out, bg.Render("  ")), m.width, "…")
	}

	var b strings.Builder
	b.WriteString(headStyle.Render(ansi.Strip(line(columns, nil, nil, nil, false))))
	end := min(len(m.rows), m.offset+m.tableHeight())
	for r := m.offset; r < end; r++ {
		h := m.rows[r].Health
		b.WriteString("\n" + line(all[r], &h, m.rows[r].BackupHealth, m.rows[r].Support, r == m.cursor))
	}
	if hidden := len(m.rows) - (end - m.offset); hidden > 0 {
		b.WriteString("\n" + dimStyle.Render(fmt.Sprintf("  row %d of %d", m.cursor+1, len(m.rows))))
	}
	return b.String()
}

func (m Model) detailView() string {
	s, ok := m.Selected()
	if !m.detail || !ok {
		return ""
	}
	now := m.cfg.Now()
	last := "never"
	if s.LastBackup != nil {
		last = s.LastBackup.Local().Format("2006-01-02 15:04 MST") + " (" + output.HumanDuration(now.Sub(*s.LastBackup)) + " ago)"
	}
	row := func(k, v string) string { return labelStyle.Render(k) + v }
	body := strings.Join([]string{
		headStyle.Render(s.Namespace + "/" + s.Name),
		row("Context", s.Context),
		row("Health", healthCell(s.Health)),
		row("Phase", orDash(s.Phase)),
		row("Instances", fmt.Sprintf("%d ready of %d", s.ReadyInstances, s.Instances)),
		row("Primary", orDash(s.Primary)),
		row("Image", orDash(s.Image)),
		row("Last backup", last),
		row("Backups", backupSummary(s.BackupHealth)),
		row("Versions", supportSummary(s.Support)),
		row("Certificates", certSummary(s.Support, now)),
		row("Replication", replicationSummary(s.Replication)),
		row("Created", s.Created.Local().Format("2006-01-02 15:04 MST")+" ("+output.HumanDuration(now.Sub(s.Created))+" ago)"),
	}, "\n")
	return boxStyle.Width(min(m.width, 100)).Render(body)
}

func backupSummary(h *backup.Health) string {
	if h == nil {
		return "-"
	}
	if h.Level == backup.OK {
		return backupCell(h)
	}
	return backupCell(h) + "  " + h.Headline() + dimStyle.Render(" · B for details")
}

// replicationSummary is the detail line for diverged instances and the
// failover quorum.
func replicationSummary(r *cluster.Replication) string {
	if r == nil {
		return "-"
	}
	lvl := support.OK
	switch r.Level {
	case cluster.ReplWarning:
		lvl = support.Warning
	case cluster.ReplCritical:
		lvl = support.Critical
	}
	v := supportStyles[lvl].Render(r.Level) + "  quorum " + r.Quorum.Headline()
	if n := len(r.Diverged); n > 0 {
		names := make([]string, n)
		for i, d := range r.Diverged {
			names[i] = d.Instance
		}
		v += " · diverged " + strings.Join(names, ", ")
	}
	if len(r.Problems) > 0 && r.Level == cluster.ReplCritical {
		v += dimStyle.Render(" · " + r.Problems[0])
	}
	return v
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func (m Model) errorsView() string {
	failed := m.snap.Failed()
	if len(failed) == 0 {
		return ""
	}
	lines := []string{errStyle.Render("Unreachable contexts")}
	for i, r := range failed {
		if i == maxErrLines-1 && len(failed) > maxErrLines {
			lines = append(lines, dimStyle.Render(fmt.Sprintf("  …and %d more", len(failed)-i)))
			break
		}
		lines = append(lines, ansi.Truncate("  ✗ "+r.Err.Error(), m.width, "…"))
	}
	return "\n" + strings.Join(lines, "\n")
}

func (m Model) footerLine() string {
	if m.filtering {
		return dimStyle.Render("enter keep filter · esc clear · ↑/↓ move")
	}
	keys := "↑/↓ move · enter details · / filter · p problems · s sort · r refresh · ? help · q quit"
	if m.cfg.Metrics != nil {
		keys = strings.Replace(keys, "enter details", "enter details · M metrics", 1)
	}
	if m.cfg.Operate != nil {
		keys = strings.Replace(keys, "enter details", "enter details · O operate · B backups", 1)
		if m.cfg.Operate.Read != nil {
			keys = strings.Replace(keys, "B backups", "B backups · P poolers · C certs · L logical/FDW · U upgrade", 1)
		}
	}
	if m.cfg.Manage != nil {
		keys = strings.Replace(keys, "enter details", "enter details · D dbs & roles", 1)
	}
	if m.cfg.Restore != nil {
		keys = strings.Replace(keys, "enter details", "enter details · R restore", 1)
	}
	if m.cfg.Create != nil {
		keys = strings.Replace(keys, "enter details", "enter details · N new", 1)
	}
	if m.cfg.Audit != nil {
		keys = strings.Replace(keys, "r refresh", "A audit · r refresh", 1)
	}
	return dimStyle.Render(ansi.Truncate(keys, m.width, "…"))
}

func (m Model) helpView() string {
	rows := [][2]string{
		{"↑/k  ↓/j", "move"},
		{"pgup pgdn", "page"},
		{"g  G", "first, last"},
		{"enter  d", "show or hide cluster details"},
		{"/", "filter by context, namespace, name or health"},
		{"esc", "close details, clear filter"},
		{"p", "show only clusters that are not Healthy, or have backup, version or certificate warnings"},
		{"s", "sort by health, context, name or age"},
		{"N", "create a new cluster from a preset (dev, ha, ha-sync), with optional scheduled backups"},
		{"R", "restore the selected cluster into a new one (point in time optional)"},
		{"D", "databases and roles of the selected cluster: create, drop"},
		{"O", "operate the selected cluster: back up now, switch over, scale, logs, credentials, report, delete"},
		{"B", "backups of the selected cluster: health, schedules (create, edit, suspend, delete)"},
		{"P", "PgBouncer poolers of the selected cluster: create, scale, pause, pool mode, delete"},
		{"L", "logical replication and foreign data of the selected cluster: publications, subscriptions, FDWs, foreign servers"},
		{"C", "TLS client certificates of the selected cluster: issue, operator issuance, renew, revoke, pg_hba check"},
		{"U", "upgrade PostgreSQL of the selected cluster: minor, major in place, or by import"},
		{"A", "admin audit log: every change and password reveal made with cnpg-admin"},
		{"O then a", "query audit of the selected cluster: pgaudit settings and audited statements"},
		{"M", "live metrics of the selected cluster: lag, connections, TPS, WAL archiving, slots"},
		{"r", "refresh now"},
		{"q", "quit"},
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render("cnpg-admin fleet · keys") + "\n\n")
	for _, r := range rows {
		b.WriteString("  " + lipgloss.NewStyle().Width(12).Bold(true).Render(r[0]) + r[1] + "\n")
	}
	b.WriteString("\n" + headStyle.Render("Health") + "\n")
	for _, h := range [][2]string{
		{string(cluster.Healthy), "operator reports healthy and every instance is ready"},
		{string(cluster.Degraded), "some instances are not ready, a replica diverged, or failover is blocked"},
		{string(cluster.Working), "operator is acting: switchover, upgrade, new replica"},
		{string(cluster.Unknown), "operator has not reported status yet"},
	} {
		b.WriteString("  " + lipgloss.NewStyle().Width(12).Render(healthCell(cluster.Health(h[0]))) + h[1] + "\n")
	}
	b.WriteString("\n" + headStyle.Render("Backups") + "\n")
	for _, l := range [][2]string{
		{string(backup.OK), "recent backup, WAL archiving works, a schedule runs"},
		{string(backup.Warning), "backup older than expected, latest failed, no schedule or no WAL archive"},
		{string(backup.Critical), "WAL archiving failing, no successful backup, or far too old"},
	} {
		b.WriteString("  " + lipgloss.NewStyle().Width(12).Render(backupCell(&backup.Health{Level: backup.Level(l[0])})) + l[1] + "\n")
	}
	b.WriteString("\n" + headStyle.Render("Check (versions and certificates)") + "\n")
	for _, l := range [][2]string{
		{string(support.OK), "supported PostgreSQL and operator, latest patch, certificates fine"},
		{string(support.Warning), "end of life within 90 days, a patch behind, or a certificate expiring"},
		{string(support.Critical), "PostgreSQL or operator past end of life, or a certificate expired or about to"},
		{string(support.Unknown), "version newer than cnpg-admin's release table (" + support.TableDate + ")"},
	} {
		b.WriteString("  " + lipgloss.NewStyle().Width(12).Render(supportCell(&support.Report{Level: support.Level(l[0])})) + l[1] + "\n")
	}
	b.WriteString("\n" + dimStyle.Render("Press any key to go back."))
	return b.String()
}
