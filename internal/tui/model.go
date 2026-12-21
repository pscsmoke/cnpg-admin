// Package tui is the terminal dashboard. Like the CLI it holds no Kubernetes
// logic: it asks internal/core/fleet for a snapshot and draws it.
package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
)

// FetchFunc reads the whole fleet once.
type FetchFunc func(ctx context.Context, now time.Time) fleet.Snapshot

// Config sets up a fleet view.
type Config struct {
	Fetch   FetchFunc
	Refresh time.Duration // zero turns auto-refresh off
	// Now is the clock; tests pin it. Nil means time.Now.
	Now func() time.Time
	// Restore turns on the restore screen (key R). Nil hides it.
	Restore *RestoreConfig
	// Manage turns on the databases and roles screen (key D). Nil hides it.
	Manage *ManageConfig
	// Operate turns on the operations screen (key O). Nil hides it.
	Operate *OperateConfig
	// Audit turns on the admin audit screen (key A). Nil hides it.
	Audit *AuditConfig
	// Metrics turns on the live metrics screen (key M). Nil hides it.
	Metrics *MetricsConfig
	// Create turns on the new cluster screen (key N). Nil hides it.
	Create *CreateConfig
}

// sortKey orders the table.
type sortKey int

const (
	sortHealth sortKey = iota // problems first
	sortContext
	sortName
	sortAge
	sortCount
)

func (s sortKey) String() string {
	return [...]string{"health", "context", "name", "age"}[s]
}

type (
	snapshotMsg fleet.Snapshot
	tickMsg     struct{ gen int }
)

// Model is the Bubble Tea model for the fleet view.
type Model struct {
	cfg Config
	ctx context.Context

	snap     fleet.Snapshot
	loaded   bool
	loading  bool
	tickGen  int // drops ticks from before a manual refresh
	rows     []cluster.Summary
	cursor   int
	offset   int
	sort     sortKey
	problems bool // show only clusters that are not Healthy or have backup issues
	detail   bool
	help     bool
	// notice is a one-line result shown above the table until the next key,
	// such as a deleted cluster.
	notice string

	filter    textinput.Model
	filtering bool

	rs restoreForm   // the restore screen, when active
	ms manageScreen  // the databases and roles screen, when active
	os opsScreen     // the operations screen, when active
	mt metricsScreen // the metrics screen, when active
	cs createForm    // the new cluster screen, when active
	as auditScreen   // the admin audit screen, when active

	width, height int
}

// New builds a fleet view. ctx bounds every fetch.
func New(ctx context.Context, cfg Config) Model {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	ti := textinput.New()
	ti.Prompt = "/"
	ti.Placeholder = "filter by context, namespace or name"
	ti.CharLimit = 128
	return Model{cfg: cfg, ctx: ctx, filter: ti, width: 120, height: 30, loading: true}
}

// Init starts the first fetch.
func (m Model) Init() tea.Cmd { return m.fetch() }

func (m Model) fetch() tea.Cmd {
	ctx, f, now := m.ctx, m.cfg.Fetch, m.cfg.Now
	return func() tea.Msg { return snapshotMsg(f(ctx, now())) }
}

func (m Model) tick() tea.Cmd {
	if m.cfg.Refresh <= 0 {
		return nil
	}
	gen := m.tickGen
	return tea.Tick(m.cfg.Refresh, func(time.Time) tea.Msg { return tickMsg{gen: gen} })
}

// Update handles input and fetch results.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.filter.SetWidth(max(10, m.width-4))
		m.clamp()
		return m, nil

	case snapshotMsg:
		selected := m.selectedKey()
		m.snap = fleet.Snapshot(msg)
		m.loaded, m.loading = true, false
		m.rebuild()
		m.reselect(selected)
		m.tickGen++
		return m, m.tick()

	case tickMsg:
		if msg.gen != m.tickGen || m.loading {
			return m, nil
		}
		m.loading = true
		return m, m.fetch()

	case backupsMsg, planMsg, createdMsg:
		if m.rs.active {
			return m.updateRestore(msg)
		}
		return m, nil

	case inventoryMsg, changePlanMsg, appliedMsg:
		if m.ms.active {
			return m.updateManage(msg)
		}
		return m, nil

	case opsDetailMsg, opsPlanMsg, opsAppliedMsg, logsMsg, logsTickMsg, credsMsg, inspectMsg, poolersMsg, certsMsg, logicalMsg, versionsMsg, qaSettingsMsg, qaLogsMsg, configMsg, reportMsg:
		if m.os.active {
			return m.updateOperate(msg)
		}
		return m, nil

	case metricsMsg, metricsTickMsg:
		if m.mt.active {
			return m.updateMetrics(msg)
		}
		return m, nil

	case createOptionsMsg, createPlanMsg, createAppliedMsg:
		if m.cs.active {
			return m.updateCreate(msg)
		}
		return m, nil

	case tea.KeyPressMsg:
		if m.cs.active {
			return m.updateCreate(msg)
		}
		if m.as.active {
			return m.auditKeys(msg)
		}
		if m.mt.active {
			return m.updateMetrics(msg)
		}
		if m.os.active {
			return m.updateOperate(msg)
		}
		if m.ms.active {
			return m.updateManage(msg)
		}
		if m.rs.active {
			return m.updateRestore(msg)
		}
		m.notice = ""
		if m.filtering {
			return m.updateFilter(msg)
		}
		return m.updateKeys(msg)
	}
	if m.filtering {
		var cmd tea.Cmd
		m.filter, cmd = m.filter.Update(msg)
		return m, cmd
	}
	if m.as.editing {
		var cmd tea.Cmd
		m.as.filter, cmd = m.as.filter.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m Model) updateFilter(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.filtering = false
		m.filter.Blur()
		m.filter.SetValue("")
		m.rebuild()
		return m, nil
	case "enter":
		m.filtering = false
		m.filter.Blur()
		return m, nil
	case "ctrl+c":
		return m, tea.Quit
	case "up", "down":
		m.move(map[string]int{"up": -1, "down": 1}[msg.String()])
		return m, nil
	}
	var cmd tea.Cmd
	m.filter, cmd = m.filter.Update(msg)
	m.rebuild()
	return m, cmd
}

func (m Model) updateKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.help {
		m.help = false
		if k := msg.String(); k != "q" && k != "ctrl+c" {
			return m, nil
		}
	}
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "?":
		m.help = true
	case "esc":
		if m.detail {
			m.detail = false
		} else if m.filter.Value() != "" {
			m.filter.SetValue("")
			m.rebuild()
		}
	case "r":
		if !m.loading {
			m.loading = true
			m.tickGen++ // a pending tick would fetch again right after
			return m, m.fetch()
		}
	case "/":
		m.filtering = true
		return m, m.filter.Focus()
	case "p":
		m.problems = !m.problems
		sel := m.selectedKey()
		m.rebuild()
		m.reselect(sel)
	case "s":
		m.sort = (m.sort + 1) % sortCount
		sel := m.selectedKey()
		m.rebuild()
		m.reselect(sel)
	case "R":
		return m.openRestore()
	case "D":
		return m.openManage()
	case "O":
		return m.openOperate()
	case "B":
		return m.openBackups()
	case "P":
		if m.cfg.Operate != nil && m.cfg.Operate.Read != nil {
			return m.openPoolers()
		}
	case "U":
		if m.cfg.Operate != nil && m.cfg.Operate.Read != nil {
			return m.openUpgrade()
		}
	case "L":
		if m.cfg.Operate != nil && m.cfg.Operate.Read != nil {
			return m.openLogical()
		}
	case "C":
		if m.cfg.Operate != nil && m.cfg.Operate.Read != nil {
			return m.openCerts()
		}
	case "A":
		return m.openAudit()
	case "M":
		return m.openMetrics()
	case "N":
		return m.openCreate()
	case "enter", "d":
		if len(m.rows) > 0 {
			m.detail = !m.detail
		}
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup":
		m.move(-m.tableHeight())
	case "pgdown":
		m.move(m.tableHeight())
	case "home", "g":
		m.move(-len(m.rows))
	case "end", "G":
		m.move(len(m.rows))
	}
	return m, nil
}

func (m *Model) move(delta int) {
	m.cursor += delta
	m.clamp()
}

// clamp keeps the cursor on a row and in the visible window.
func (m *Model) clamp() {
	m.cursor = max(0, min(m.cursor, len(m.rows)-1))
	h := m.tableHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+h {
		m.offset = m.cursor - h + 1
	}
	m.offset = max(0, min(m.offset, len(m.rows)-h))
}

func key(s cluster.Summary) string { return s.Context + "/" + s.Namespace + "/" + s.Name }

func (m Model) selectedKey() string {
	if m.cursor < len(m.rows) {
		return key(m.rows[m.cursor])
	}
	return ""
}

// reselect keeps the cursor on the same cluster after a refresh or re-sort.
func (m *Model) reselect(k string) {
	for i, r := range m.rows {
		if key(r) == k {
			m.cursor = i
			break
		}
	}
	m.clamp()
	if len(m.rows) == 0 {
		m.detail = false
	}
}

// rebuild applies the filter, problems toggle and sort to the snapshot.
func (m *Model) rebuild() {
	terms := strings.Fields(strings.ToLower(m.filter.Value()))
	m.rows = m.rows[:0]
	for _, c := range m.snap.Clusters() {
		if m.problems && c.Health == cluster.Healthy && !backupProblem(c) && !supportProblem(c) {
			continue
		}
		if !matches(c, terms) {
			continue
		}
		m.rows = append(m.rows, c)
	}
	less := m.less()
	sort.SliceStable(m.rows, func(i, j int) bool { return less(m.rows[i], m.rows[j]) })
	m.clamp()
}

// matches is true when every term is in the context, namespace, name or health.
func matches(c cluster.Summary, terms []string) bool {
	hay := strings.ToLower(strings.Join([]string{c.Context, c.Namespace, c.Name, string(c.Health)}, " "))
	for _, t := range terms {
		if !strings.Contains(hay, t) {
			return false
		}
	}
	return true
}

// backupRank puts critical backups first, then warnings.
func backupRank(s cluster.Summary) int {
	if s.BackupHealth == nil {
		return 3
	}
	return map[backup.Level]int{backup.Critical: 0, backup.Warning: 1, backup.OK: 2}[s.BackupHealth.Level]
}

var healthRank = map[cluster.Health]int{cluster.Degraded: 0, cluster.Working: 1, cluster.Unknown: 2, cluster.Healthy: 3}

func (m Model) less() func(a, b cluster.Summary) bool {
	byLoc := func(a, b cluster.Summary) bool { return key(a) < key(b) }
	switch m.sort {
	case sortHealth:
		return func(a, b cluster.Summary) bool {
			if ra, rb := healthRank[a.Health], healthRank[b.Health]; ra != rb {
				return ra < rb
			}
			if ra, rb := backupRank(a), backupRank(b); ra != rb {
				return ra < rb
			}
			return byLoc(a, b)
		}
	case sortName:
		return func(a, b cluster.Summary) bool {
			if a.Name != b.Name {
				return a.Name < b.Name
			}
			return byLoc(a, b)
		}
	case sortAge:
		return func(a, b cluster.Summary) bool {
			if !a.Created.Equal(b.Created) {
				return a.Created.After(b.Created) // newest first
			}
			return byLoc(a, b)
		}
	default:
		return byLoc
	}
}

// Selected returns the cluster under the cursor.
func (m Model) Selected() (cluster.Summary, bool) {
	if m.cursor < len(m.rows) {
		return m.rows[m.cursor], true
	}
	return cluster.Summary{}, false
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}
