package tui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/clientcert"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/credentials"
	"github.com/pscsmoke/cnpg-admin/internal/core/inspect"
	"github.com/pscsmoke/cnpg-admin/internal/core/podlog"
	"github.com/pscsmoke/cnpg-admin/internal/core/pooler"
	"github.com/pscsmoke/cnpg-admin/internal/core/support"
)

// OperateConfig turns on the operations screen (key O): back up now,
// switchover, scale, hibernation, fencing, restarts, destroying an
// instance, the node maintenance window, replica cluster
// promotion, instance logs and credentials. The functions reach the
// core; the screen collects input and shows plans, as the other screens do.
type OperateConfig struct {
	// Detail reads one cluster with its instances.
	Detail func(ctx context.Context, kubeContext, namespace, name string) (*cluster.Detail, error)
	// Plan builds a change and has the API server check it (dry run).
	Plan func(ctx context.Context, kubeContext string, build Builder) (*change.Plan, error)
	// Apply carries out a checked plan.
	Apply func(ctx context.Context, kubeContext string, p *change.Plan) error
	// Logs reads the tail of one instance's log.
	Logs func(ctx context.Context, kubeContext string, req podlog.Request) (*podlog.Result, error)
	// Credentials reads the app or superuser credentials, masked unless
	// reveal is true.
	Credentials func(ctx context.Context, kubeContext, namespace, name string, u credentials.User, reveal bool) (*credentials.Credentials, error)
	// LogsAll reads the tail of every instance's log, merged by time. Nil
	// hides the all-instances view.
	LogsAll func(ctx context.Context, kubeContext string, req podlog.Request) (*podlog.AllResult, error)
	// Report writes a diagnostics report of the cluster and returns where.
	// Nil hides the key.
	Report func(ctx context.Context, kubeContext, namespace, name string) (string, error)
	// Read runs a read against one context, for the poolers and upgrade
	// screens; nil hides them.
	Read func(ctx context.Context, kubeContext string, read func(context.Context, client.Reader) error) error
	// Config reads a cluster's parameters, resources and volume sizes for
	// the config screen (key e). Nil hides it.
	Config func(ctx context.Context, kubeContext, namespace, name string) (*cluster.Config, error)
	// Inspect reads PostgreSQL read-only for the inspect stage (key I):
	// databases, sizes, connections and drift. Nil hides it.
	Inspect func(ctx context.Context, kubeContext, namespace, name string) (*inspect.Report, error)
	// QueryAudit turns on the query audit stage (key a). Nil hides it.
	QueryAudit *QueryAuditConfig
	// LogRefresh is how often a followed log is read again; zero means 3s.
	LogRefresh time.Duration
}

type opsStage int

const (
	oMain opsStage = iota
	oScale
	oReplica
	oPlanning
	oReview
	oApplying
	oLogs
	oCreds
	oBackups
	oSchedNew
	oSchedEdit
	oTarget
	oRetention
	oPoolers
	oPoolerNew
	oUpgrade
	oConfig
	oQueryAudit
	oQAClasses
	oLogical
	oInspect
	oCerts
	oCertNew
)

type (
	opsDetailMsg struct {
		key string
		d   *cluster.Detail
		err error
	}
	opsPlanMsg struct {
		plan *change.Plan
		err  error
	}
	opsAppliedMsg struct{ err error }
	logsMsg       struct {
		gen int
		res *podlog.Result
		err error
	}
	logsTickMsg struct{ gen int }
	reportMsg   struct {
		path string
		err  error
	}
	credsMsg struct {
		gen int
		c   *credentials.Credentials
		err error
	}
)

// opsScreen is the state of the operations screen.
type opsScreen struct {
	active  bool
	src     cluster.Summary
	stage   opsStage
	from    opsStage
	loading bool
	detail  *cluster.Detail
	loadErr error
	cursor  int // over detail.Instances

	instances textinput.Model // scale target
	// replica cluster promotion (token) or demotion (target cluster)
	replicaIn    textinput.Model
	demote       bool
	withoutToken bool
	confirm      textinput.Model
	plan         *change.Plan
	err          error
	flash        string

	// logs
	gen       int // drops answers for a log or secret no longer shown
	logPod    string
	logs      *podlog.Result
	logErr    error
	scroll    int // lines up from the bottom
	follow    bool
	logsBusy  bool
	logAll    bool // every instance, merged by time
	reporting bool

	// backups: schedule cursor, cron input and method choice
	schedCursor int
	cronIn      textinput.Model
	methodIdx   int

	// poolers
	poolers    []pooler.Pooler
	poolErr    error
	poolCursor int
	poolType   int
	poolMode   int

	// client certificates
	certs      *clientcert.Inventory
	certErr    error
	certCursor int
	certIn     textinput.Model
	daysIn     textinput.Model
	certField  int
	certAuto   bool
	certHBA    bool

	// upgrade: target, method (in place or import), archive server name
	version  *cluster.VersionInfo
	verErr   error
	upIn     textinput.Model
	serverIn textinput.Model
	upField  int
	upImport bool
	// config editing
	config     *cluster.Config
	cfgErr     error
	cfgLoading bool
	cfgCursor  int
	editIn     textinput.Model
	// query audit
	qa       *cluster.QueryAudit
	qaErr    error
	qaLogs   *podlog.AuditResult
	qaLogErr error
	qaIn     textinput.Model

	// logical replication and foreign data (key L)
	lg logicalState
	// inspection
	insp          *inspect.Report
	inspErr       error
	inspScroll    int
	inspUnmanaged bool

	// credentials
	user   credentials.User
	reveal bool
	creds  *credentials.Credentials
	crErr  error
}

func (m Model) openOperate() (Model, tea.Cmd) {
	s, ok := m.Selected()
	if !ok || m.cfg.Operate == nil {
		return m, nil
	}
	m.os = opsScreen{active: true, src: s}
	return m.reloadOperate()
}

func (m Model) reloadOperate() (Model, tea.Cmd) {
	s := m.os.src
	m.os.loading = true
	detail, ctx, k := m.cfg.Operate.Detail, m.ctx, key(s)
	return m, func() tea.Msg {
		d, err := detail(ctx, s.Context, s.Namespace, s.Name)
		return opsDetailMsg{key: k, d: d, err: err}
	}
}

func (o opsScreen) selectedInstance() string {
	if o.detail != nil && o.cursor < len(o.detail.Instances) {
		return o.detail.Instances[o.cursor].Name
	}
	return ""
}

func (m Model) updateOperate(msg tea.Msg) (tea.Model, tea.Cmd) {
	o := &m.os
	switch msg := msg.(type) {
	case opsDetailMsg:
		if msg.key != key(o.src) {
			return m, nil
		}
		o.loading, o.loadErr = false, msg.err
		if msg.err == nil {
			o.detail = msg.d
			o.cursor = max(0, min(o.cursor, len(o.detail.Instances)-1))
		}
		return m, nil
	case poolersMsg:
		if msg.key != key(o.src) {
			return m, nil
		}
		o.poolErr = msg.err
		if msg.err == nil {
			o.poolers = msg.items
			if o.poolers == nil {
				o.poolers = []pooler.Pooler{}
			}
			o.poolCursor = max(0, min(o.poolCursor, len(o.poolers)-1))
		}
		return m, nil
	case certsMsg:
		if msg.key != key(o.src) {
			return m, nil
		}
		o.certErr = msg.err
		if msg.err == nil {
			o.certs = msg.inv
			o.certCursor = max(0, min(o.certCursor, len(o.certs.Certs)-1))
		}
		return m, nil
	case versionsMsg:
		if msg.key != key(o.src) {
			return m, nil
		}
		o.version, o.verErr = msg.info, msg.err
		if msg.err == nil && msg.info.Catalog != "" {
			o.upIn.Placeholder = "major version, such as 18"
		}
		return m, nil
	case opsPlanMsg:
		if o.stage != oPlanning {
			return m, nil
		}
		o.plan, o.err = msg.plan, msg.err
		if msg.err != nil {
			o.stage = o.from
			return m, nil
		}
		o.stage = oReview
		if o.plan.Confirm != "" {
			o.confirm = newInput(64, "")
			return m, o.confirm.Focus()
		}
		return m, nil
	case opsAppliedMsg:
		if msg.err != nil {
			o.stage, o.err = oReview, msg.err
			return m, nil
		}
		if o.plan.Steps[0].Verb == change.Delete && o.plan.Steps[0].Kind == "Cluster" {
			title := o.plan.Title
			m.os = opsScreen{}
			m.notice = "✓ " + title + ". Kubernetes removes its pods and volumes next."
			m.loading = true
			m.tickGen++
			return m, m.fetch()
		}
		o.flash = "✓ " + o.plan.Title + ". The operator carries it out next."
		back := oMain
		switch o.from {
		case oBackups, oSchedNew, oSchedEdit, oTarget, oRetention:
			back = oBackups
		case oPoolers, oPoolerNew:
			back = oPoolers
		case oLogical:
			back = oLogical
		case oCerts, oCertNew:
			back = oCerts
		}
		if o.from == oConfig {
			o.stage, o.plan, o.err = oConfig, nil, nil
			o.editIn.SetValue("")
			m, cmd := m.readConfig(nil)
			m, cmd2 := m.reloadOperate()
			return m, tea.Batch(cmd, cmd2)
		}
		o.stage, o.plan, o.err = back, nil, nil
		if o.from == oQueryAudit {
			o.stage = oQueryAudit
			m2, cmd := m.reloadOperate()
			m3, cmd2 := m2.readQueryAudit()
			return m3, tea.Batch(cmd, cmd2)
		}
		if back == oPoolers {
			m2, cmd := m.reloadOperate()
			return m2, tea.Batch(cmd, m2.loadPoolers())
		}
		if back == oLogical {
			o.lg.form = nil
			return m, m.loadLogical()
		}
		if back == oCerts {
			m2, cmd := m.reloadOperate()
			return m2, tea.Batch(cmd, m2.loadCerts())
		}
		return m.reloadOperate()
	case configMsg:
		if msg.key != key(o.src) {
			return m, nil
		}
		o.cfgLoading, o.cfgErr = false, msg.err
		if msg.err == nil {
			o.config = msg.cfg
			o.cfgCursor = max(0, min(o.cfgCursor, len(msg.cfg.Parameters)-1))
		}
		return m, nil
	case logsMsg:
		if msg.gen != o.gen || o.stage != oLogs {
			return m, nil
		}
		o.logsBusy = false
		o.logErr = msg.err
		if msg.res != nil {
			o.logs = msg.res
			o.logPod = msg.res.Pod
		}
		if o.follow {
			return m, m.logsTick()
		}
		return m, nil
	case logsTickMsg:
		if msg.gen != o.gen || o.stage != oLogs || !o.follow || o.logsBusy {
			return m, nil
		}
		return m.readLogs()
	case reportMsg:
		o.reporting = false
		if msg.err != nil {
			o.flash, o.err = "", fmt.Errorf("diagnostics report: %w", msg.err)
		} else {
			o.flash, o.err = "✓ Diagnostics report written to "+msg.path, nil
		}
		return m, nil
	case logicalMsg:
		return m.updateLogical(msg)
	case qaSettingsMsg, qaLogsMsg:
		return m.updateQueryAudit(msg)
	case inspectMsg:
		if msg.gen != o.gen || o.stage != oInspect {
			return m, nil
		}
		o.insp, o.inspErr = msg.rep, msg.err
		return m, nil
	case credsMsg:
		if msg.gen != o.gen || o.stage != oCreds {
			return m, nil
		}
		o.creds, o.crErr = msg.c, msg.err
		return m, nil
	case tea.KeyPressMsg:
		return m.operateKeys(msg)
	}
	return m, nil
}

func (m Model) operateKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	k := msg.String()
	if k == "ctrl+c" {
		return m, tea.Quit
	}
	switch o.stage {
	case oPlanning, oApplying:
		return m, nil
	case oReview:
		return m.opsReviewKeys(msg)
	case oScale:
		return m.scaleKeys(msg)
	case oReplica:
		return m.replicaKeys(msg)
	case oLogs:
		return m.logsKeys(msg)
	case oCreds:
		return m.credsKeys(msg)
	case oInspect:
		return m.inspectKeys(msg)
	case oBackups:
		return m.backupsKeys(msg)
	case oSchedNew, oSchedEdit:
		return m.schedFormKeys(msg)
	case oTarget:
		return m.targetKeys(msg)
	case oRetention:
		return m.retentionKeys(msg)
	case oPoolers:
		return m.poolersKeys(msg)
	case oPoolerNew:
		return m.poolerNewKeys(msg)
	case oLogical:
		return m.logicalKeys(msg)
	case oCerts:
		return m.certsKeys(msg)
	case oCertNew:
		return m.certNewKeys(msg)
	case oUpgrade:
		return m.upgradeKeys(msg)
	case oConfig:
		return m.configKeys(msg)
	case oQueryAudit, oQAClasses:
		return m.queryAuditKeys(msg)
	}
	n := 0
	if o.detail != nil {
		n = len(o.detail.Instances)
	}
	switch k {
	case "esc", "q":
		m.os = opsScreen{}
		return m, nil
	case "up", "k":
		o.cursor = max(0, o.cursor-1)
	case "down", "j":
		o.cursor = max(0, min(n-1, o.cursor+1))
	case "r":
		if !o.loading {
			o.flash = ""
			return m.reloadOperate()
		}
	case "B":
		o.flash, o.err = "", nil
		o.stage = oBackups
		return m, nil
	case "P":
		if m.cfg.Operate.Read == nil {
			return m, nil
		}
		o.flash, o.err = "", nil
		o.stage = oPoolers
		return m, m.loadPoolers()
	case "u":
		if m.cfg.Operate.Read == nil {
			return m, nil
		}
		return m.startUpgrade()
	case "L":
		if m.cfg.Operate.Read == nil {
			return m, nil
		}
		return m.startLogical()
	case "C":
		if m.cfg.Operate.Read == nil {
			return m, nil
		}
		o.flash, o.err = "", nil
		o.stage = oCerts
		return m, m.loadCerts()
	case "e":
		return m.openConfig()
	case "R":
		s := o.src
		now := m.cfg.Now()
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanReload(ctx, c, cluster.ReloadRequest{Namespace: s.Namespace, Cluster: s.Name}, now)
		})
	case "b":
		s := o.src
		now := m.cfg.Now()
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanCreate(ctx, c, backup.CreateRequest{Namespace: s.Namespace, Cluster: s.Name}, now)
		})
	case "w":
		target := o.selectedInstance()
		if target == "" {
			return m, nil
		}
		s := o.src
		now := m.cfg.Now()
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanSwitchover(ctx, c, cluster.SwitchoverRequest{Namespace: s.Namespace, Cluster: s.Name, Target: target}, now)
		})
	case "i":
		o.flash, o.err = "", nil
		o.stage = oScale
		o.instances = newInput(3, "")
		o.instances.SetValue(strconv.Itoa(o.src.Instances))
		o.instances.CursorEnd()
		return m, o.instances.Focus()
	case "h":
		if o.detail == nil {
			return m, nil
		}
		s, on := o.src, o.detail.Hibernation != "on"
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanHibernate(ctx, c, cluster.HibernateRequest{Namespace: s.Namespace, Cluster: s.Name, On: on})
		})
	case "f", "F":
		if o.detail == nil {
			return m, nil
		}
		target, on := o.selectedInstance(), true
		if k == "F" {
			target = cluster.FenceAll
			on = !slices.Contains(o.detail.Fenced, cluster.FenceAll)
		} else if o.cursor < len(o.detail.Instances) {
			on = !o.detail.Instances[o.cursor].Fenced
		}
		if target == "" {
			return m, nil
		}
		s := o.src
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanFence(ctx, c, cluster.FenceRequest{Namespace: s.Namespace, Cluster: s.Name, Instance: target, On: on})
		})
	case "x", "X":
		target := ""
		if k == "x" {
			if target = o.selectedInstance(); target == "" {
				return m, nil
			}
		}
		s := o.src
		now := m.cfg.Now()
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanRestart(ctx, c, cluster.RestartRequest{Namespace: s.Namespace, Cluster: s.Name, Instance: target}, now)
		})
	case "z", "Z":
		// Destroy the selected instance: z keeps its volumes, Z deletes them.
		target := o.selectedInstance()
		if target == "" {
			return m, nil
		}
		s, keep := o.src, k == "z"
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanDestroy(ctx, c, cluster.DestroyRequest{Namespace: s.Namespace, Cluster: s.Name, Instance: target, KeepPVC: keep})
		})
	case "m", "M":
		// m opens or closes the node maintenance window; M opens it with
		// reusePVC off, or flips reusePVC while it is open.
		if o.detail == nil {
			return m, nil
		}
		s, cur := o.src, o.detail.Maintenance
		req := cluster.MaintenanceRequest{Namespace: s.Namespace, Cluster: s.Name, InProgress: !cur.InProgress}
		if k == "M" {
			reuse := false
			if cur.InProgress {
				reuse = !cur.ReusePVC
			}
			req.InProgress, req.ReusePVC = true, &reuse
		}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanMaintenance(ctx, c, req)
		})
	case "p":
		if o.detail == nil {
			return m, nil
		}
		t := o.detail.Topology
		if !t.Replica && !t.Distributed {
			o.flash, o.err = "", fmt.Errorf("%s is not part of a replica cluster setup, so there is nothing to promote or demote", o.src.Name)
			return m, nil
		}
		o.flash, o.err = "", nil
		o.stage, o.demote, o.withoutToken = oReplica, !t.Replica, false
		if o.demote {
			o.replicaIn = newInput(253, "cluster to make the primary")
		} else {
			o.replicaIn = newInput(4096, "empty: read it from "+t.Primary+" in this namespace")
		}
		return m, o.replicaIn.Focus()
	case "l", "enter":
		if m.cfg.Operate.Logs == nil {
			return m, nil
		}
		o.flash, o.err = "", nil
		o.stage, o.logs, o.logErr, o.scroll, o.follow, o.logAll = oLogs, nil, nil, 0, false, false
		o.logPod = o.selectedInstance()
		return m.readLogs()
	case "d":
		s := o.src
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanDelete(ctx, c, cluster.DeleteRequest{Namespace: s.Namespace, Cluster: s.Name})
		})
	case "D":
		if m.cfg.Operate.Report == nil || o.reporting {
			return m, nil
		}
		o.reporting, o.err = true, nil
		o.flash = "Writing the diagnostics report…"
		s, write, ctx := o.src, m.cfg.Operate.Report, m.ctx
		return m, func() tea.Msg {
			path, err := write(ctx, s.Context, s.Namespace, s.Name)
			return reportMsg{path: path, err: err}
		}
	case "a":
		return m.openQueryAudit()
	case "I":
		return m.openInspect()
	case "c":
		if m.cfg.Operate.Credentials == nil {
			return m, nil
		}
		o.flash, o.err = "", nil
		o.stage, o.user, o.reveal = oCreds, credentials.App, false
		return m.readCreds()
	}
	return m, nil
}

func (m Model) opsPlan(build Builder) (tea.Model, tea.Cmd) {
	o := &m.os
	o.flash = ""
	o.from, o.stage, o.err, o.plan = o.stage, oPlanning, nil, nil
	plan, ctx, kc := m.cfg.Operate.Plan, m.ctx, o.src.Context
	return m, func() tea.Msg {
		p, err := plan(ctx, kc, build)
		return opsPlanMsg{plan: p, err: err}
	}
}

func (m Model) scaleKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	switch msg.String() {
	case "esc":
		o.stage, o.err = oMain, nil
		return m, nil
	case "+", "up":
		n, _ := strconv.Atoi(o.instances.Value())
		o.instances.SetValue(strconv.Itoa(n + 1))
		o.instances.CursorEnd()
		return m, nil
	case "-", "down":
		n, _ := strconv.Atoi(o.instances.Value())
		o.instances.SetValue(strconv.Itoa(max(1, n-1)))
		o.instances.CursorEnd()
		return m, nil
	case "enter":
		n, err := strconv.Atoi(strings.TrimSpace(o.instances.Value()))
		if err != nil {
			o.err = fmt.Errorf("type a number of instances")
			return m, nil
		}
		s := o.src
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanScale(ctx, c, cluster.ScaleRequest{Namespace: s.Namespace, Cluster: s.Name, Instances: n})
		})
	}
	var cmd tea.Cmd
	o.instances, cmd = o.instances.Update(msg)
	return m, cmd
}

func (m Model) replicaKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	switch msg.String() {
	case "esc":
		o.stage, o.err = oMain, nil
		return m, nil
	case "tab":
		if !o.demote {
			o.withoutToken = !o.withoutToken
		}
		return m, nil
	case "enter":
		s, v := o.src, strings.TrimSpace(o.replicaIn.Value())
		if o.demote {
			return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
				return cluster.PlanDemote(ctx, c, cluster.DemoteRequest{Namespace: s.Namespace, Cluster: s.Name, To: v})
			})
		}
		req := cluster.PromoteRequest{Namespace: s.Namespace, Cluster: s.Name, Token: v, WithoutToken: o.withoutToken}
		if o.withoutToken {
			req.Token = ""
		}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanPromote(ctx, c, req)
		})
	}
	var cmd tea.Cmd
	o.replicaIn, cmd = o.replicaIn.Update(msg)
	return m, cmd
}

func (m Model) opsReviewKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	k := msg.String()
	if k == "esc" || (o.plan.Confirm == "" && k == "n") {
		o.stage, o.err = o.from, nil
		return m, nil
	}
	if o.plan.Confirm == "" {
		if k == "y" {
			return m.opsApply()
		}
		return m, nil
	}
	if k == "enter" {
		if strings.TrimSpace(o.confirm.Value()) != o.plan.Confirm {
			o.err = fmt.Errorf("type %q exactly to go ahead, or esc to cancel", o.plan.Confirm)
			return m, nil
		}
		return m.opsApply()
	}
	var cmd tea.Cmd
	o.confirm, cmd = o.confirm.Update(msg)
	return m, cmd
}

func (m Model) opsApply() (tea.Model, tea.Cmd) {
	o := &m.os
	o.stage, o.err = oApplying, nil
	apply, ctx, kc, p := m.cfg.Operate.Apply, m.ctx, o.src.Context, o.plan
	return m, func() tea.Msg { return opsAppliedMsg{err: apply(ctx, kc, p)} }
}

// logs

func (m Model) logRefresh() time.Duration {
	if d := m.cfg.Operate.LogRefresh; d > 0 {
		return d
	}
	return 3 * time.Second
}

func (m Model) logsTick() tea.Cmd {
	gen := m.os.gen
	return tea.Tick(m.logRefresh(), func(time.Time) tea.Msg { return logsTickMsg{gen: gen} })
}

func (m Model) readLogs() (tea.Model, tea.Cmd) {
	o := &m.os
	o.gen++
	o.logsBusy = true
	s, gen, pod := o.src, o.gen, o.logPod
	logs, all, ctx := m.cfg.Operate.Logs, m.cfg.Operate.LogsAll, m.ctx
	if o.logAll && all != nil {
		return m, func() tea.Msg {
			res, err := all(ctx, s.Context, podlog.Request{Namespace: s.Namespace, Cluster: s.Name, Tail: 200})
			if err != nil {
				return logsMsg{gen: gen, err: err}
			}
			// Shown like one log; each line carries its pod. The pod to
			// go back to stays as it was.
			return logsMsg{gen: gen, res: &podlog.Result{Pod: pod, Instances: res.Instances, Lines: res.Lines, At: res.At}, err: allErr(res)}
		}
	}
	return m, func() tea.Msg {
		res, err := logs(ctx, s.Context, podlog.Request{Namespace: s.Namespace, Cluster: s.Name, Instance: pod, Tail: 500})
		return logsMsg{gen: gen, res: res, err: err}
	}
}

// allErr names the instances whose log could not be read, if any.
func allErr(res *podlog.AllResult) error {
	if len(res.Errors) == 0 {
		return nil
	}
	pods := make([]string, 0, len(res.Errors))
	for p := range res.Errors {
		pods = append(pods, p)
	}
	slices.Sort(pods)
	return fmt.Errorf("could not read %s: %s", strings.Join(pods, ", "), res.Errors[pods[0]])
}

func (m Model) logHeight() int { return max(3, m.height-8) }

func (m Model) logsKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	total := 0
	if o.logs != nil {
		total = len(o.logs.Lines)
	}
	maxScroll := max(0, total-m.logHeight())
	switch msg.String() {
	case "esc", "q":
		o.stage, o.logs, o.follow = oMain, nil, false
		o.gen++
		return m, nil
	case "up", "k":
		o.scroll = min(maxScroll, o.scroll+1)
	case "down", "j":
		o.scroll = max(0, o.scroll-1)
	case "pgup":
		o.scroll = min(maxScroll, o.scroll+m.logHeight())
	case "pgdown":
		o.scroll = max(0, o.scroll-m.logHeight())
	case "g", "home":
		o.scroll = maxScroll
	case "G", "end":
		o.scroll = 0
	case "r":
		if !o.logsBusy {
			return m.readLogs()
		}
	case "f":
		o.follow = !o.follow
		if o.follow {
			o.scroll = 0
			if !o.logsBusy {
				return m.readLogs()
			}
		}
	case "a":
		if m.cfg.Operate.LogsAll == nil {
			return m, nil
		}
		o.logAll = !o.logAll
		o.scroll = 0
		return m.readLogs()
	case "tab", "right", "left", "shift+tab":
		if o.logs == nil || len(o.logs.Instances) < 2 || o.logAll {
			return m, nil
		}
		names := o.logs.Instances
		i := 0
		for j, n := range names {
			if n == o.logPod {
				i = j
			}
		}
		d := 1
		if k := msg.String(); k == "left" || k == "shift+tab" {
			d = len(names) - 1
		}
		o.logPod = names[(i+d)%len(names)]
		o.scroll = 0
		return m.readLogs()
	}
	return m, nil
}

// credentials

func (m Model) readCreds() (tea.Model, tea.Cmd) {
	o := &m.os
	o.gen++
	o.creds, o.crErr = nil, nil
	s, gen, u, reveal := o.src, o.gen, o.user, o.reveal
	get, ctx := m.cfg.Operate.Credentials, m.ctx
	return m, func() tea.Msg {
		c, err := get(ctx, s.Context, s.Namespace, s.Name, u, reveal)
		return credsMsg{gen: gen, c: c, err: err}
	}
}

func (m Model) credsKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	switch msg.String() {
	case "esc", "q":
		// Forget the secret as soon as it is off screen.
		o.stage, o.creds, o.reveal = oMain, nil, false
		o.gen++
		return m, nil
	case "v":
		o.reveal = !o.reveal
		return m.readCreds()
	case "s", "tab":
		if o.user == credentials.App {
			o.user = credentials.Superuser
		} else {
			o.user = credentials.App
		}
		o.reveal = false
		return m.readCreds()
	}
	return m, nil
}

// views

func (m Model) operateView() string {
	o := m.os
	s := o.src
	var b strings.Builder
	b.WriteString(titleStyle.Render("cnpg-admin operate") + "  " + dimStyle.Render(s.Context+" · "+s.Namespace+"/"+s.Name) + "\n\n")

	switch o.stage {
	case oLogs:
		return b.String() + m.logsView()
	case oCreds:
		return b.String() + m.credsView()
	case oInspect:
		return b.String() + m.inspectView()
	case oBackups, oSchedNew, oSchedEdit, oTarget, oRetention:
		return b.String() + m.backupsView()
	case oPoolers, oPoolerNew:
		return b.String() + m.poolersView()
	case oLogical:
		return b.String() + m.logicalView()
	case oCerts, oCertNew:
		return b.String() + m.certsView()
	case oUpgrade:
		return b.String() + m.upgradeView()
	case oConfig:
		return b.String() + m.configView()
	case oQueryAudit, oQAClasses:
		return b.String() + m.queryAuditView()
	case oPlanning:
		b.WriteString(dimStyle.Render("Checking the change with the API server…"))
		return b.String()
	case oReview, oApplying:
		b.WriteString(m.opsChangeView() + "\n\n")
		if o.err != nil {
			b.WriteString(errStyle.Render("  ✗ "+o.err.Error()) + "\n\n")
		}
		switch {
		case o.stage == oApplying:
			b.WriteString(dimStyle.Render("Applying…"))
		case o.plan.Confirm != "":
			b.WriteString(headStyle.Render(fmt.Sprintf("Type %q to go ahead: ", o.plan.Confirm)) + o.confirm.View())
		default:
			b.WriteString(headStyle.Render("Apply this change? (y/n)"))
		}
		return b.String()
	}

	if o.flash != "" {
		b.WriteString(okStyle.Render("  "+o.flash) + "\n\n")
	}
	if o.err != nil {
		b.WriteString(errStyle.Render("  ✗ "+o.err.Error()) + "\n\n")
	}
	if o.loadErr != nil {
		b.WriteString(errStyle.Render("  ✗ "+o.loadErr.Error()) + "\n\n")
	}
	d := o.detail
	if d == nil {
		b.WriteString(dimStyle.Render("  Reading the cluster…"))
		return b.String()
	}
	row := func(k, v string) string { return "  " + labelStyle.Render(k) + v + "\n" }
	b.WriteString(row("Health", healthCell(d.Health)+"  "+dimStyle.Render(d.Phase)))
	b.WriteString(row("Instances", fmt.Sprintf("%d/%d ready", d.ReadyInstances, d.Summary.Instances)))
	if d.TargetPrimary != "" && d.TargetPrimary != d.Primary {
		b.WriteString(row("Switching to", d.TargetPrimary))
	}
	b.WriteString(row("Backups", d.Backup))
	if r := d.Support; r != nil {
		b.WriteString(row("Versions", supportSummary(r)))
		b.WriteString(row("Certificates", certSummary(r, m.cfg.Now())))
		for _, f := range r.Findings {
			if f.Level == support.Warning || f.Level == support.Critical {
				b.WriteString("  " + labelStyle.Render("") + supportStyles[f.Level].Render("! ") + ansi.Truncate(f.Text, max(20, m.width-20), "…") + "\n")
			}
		}
	}
	switch {
	case d.Hibernated:
		b.WriteString(row("Hibernation", errStyle.Render("hibernated")+dimStyle.Render(" · h to wake up")))
	case d.Hibernation == "on":
		b.WriteString(row("Hibernation", errStyle.Render("hibernating…")))
	}
	if len(d.Fenced) > 0 {
		f := strings.Join(d.Fenced, ", ")
		if slices.Contains(d.Fenced, cluster.FenceAll) {
			f = "every instance"
		}
		b.WriteString(row("Fenced", errStyle.Render(f)))
	}
	if d.FencedError != "" {
		b.WriteString(row("Fenced", errStyle.Render(d.FencedError)))
	}
	if mw := d.Maintenance; mw.InProgress {
		v := "node maintenance window open, reusePVC on: drained instances wait for their node"
		if !mw.ReusePVC {
			v = "node maintenance window open, reusePVC off: drained instances are rebuilt elsewhere"
		}
		b.WriteString(row("Maintenance", errStyle.Render(v)+dimStyle.Render(" · m to end it")))
	}
	if t := d.Topology; t.Replica || t.Distributed {
		b.WriteString(row("Replica setup", replicaWords(t)))
	}
	b.WriteString("\n" + headStyle.Render("Instances") + "\n")
	if len(d.Instances) == 0 {
		b.WriteString(dimStyle.Render("  none reported yet") + "\n")
	}
	w := []int{28, 10, 14, 10, 16}
	for i, in := range d.Instances {
		tl := "-"
		if in.Timeline > 0 {
			tl = "TL " + strconv.Itoa(in.Timeline)
		}
		status := in.Status
		if in.Fenced {
			status = "fenced"
		}
		cells := []string{in.Name, in.Role, status, tl, orDash(in.IP)}
		out := make([]string, len(cells))
		for j, c := range cells {
			c = ansi.Truncate(c, w[j], "…")
			out[j] = c + strings.Repeat(" ", max(0, w[j]-ansi.StringWidth(c)))
		}
		l := strings.Join(out, "  ")
		if i == o.cursor {
			b.WriteString(cursorStyle.Render("▌ "+l) + "\n")
		} else {
			b.WriteString("  " + l + "\n")
		}
	}
	if o.stage == oReplica {
		b.WriteString("\n")
		switch {
		case o.demote:
			b.WriteString(headStyle.Render("Demote to a replica of ") + o.replicaIn.View() + dimStyle.Render("  enter to check"))
		case o.withoutToken:
			b.WriteString(headStyle.Render("Promote without a token ") + errStyle.Render("(failover: the former primary cluster must be rebuilt)") + dimStyle.Render("  enter to check · tab to use a token"))
		default:
			b.WriteString(headStyle.Render("Promotion token ") + o.replicaIn.View() + dimStyle.Render("  enter to check · tab to promote without a token"))
		}
	}
	if o.stage == oScale {
		b.WriteString("\n" + headStyle.Render("Scale to ") + o.instances.View() + dimStyle.Render(fmt.Sprintf("  instances (now %d) · +/- or type, enter to check", s.Instances)))
	}
	return strings.TrimRight(b.String(), "\n")
}

func replicaWords(t cluster.Topology) string {
	switch {
	case !t.Distributed:
		return "standalone replica cluster of " + orDash(t.Source) + dimStyle.Render(" · p to promote")
	case t.Replica:
		s := "replica cluster; primary cluster is " + t.Primary
		if t.Source != "" && t.Source != t.Primary {
			s += ", replicating from " + t.Source
		}
		return s + dimStyle.Render(" · p to promote")
	default:
		s := "primary cluster of a distributed topology"
		if t.DemotionToken != "" {
			s += " (demotion token present)"
		}
		return s + dimStyle.Render(" · p to demote")
	}
}

func (m Model) opsChangeView() string {
	p := m.os.plan
	row := func(k, v string) string { return labelStyle.Render(k) + v }
	lines := []string{headStyle.Render(p.Title) + dimStyle.Render("  checked by the API server (dry run)")}
	for _, d := range p.Details {
		lines = append(lines, row(d.Label, d.Value))
	}
	if len(p.Diff) > 0 {
		lines = append(lines, diffLines(p.Diff)...)
	}
	for _, s := range p.Steps {
		lines = append(lines, dimStyle.Render(fmt.Sprintf("→ %s %s %s: %s", s.Verb, s.Kind, s.Object.GetName(), s.Why)))
	}
	for _, w := range p.Warnings {
		lines = append(lines, errStyle.Render("! ")+w)
	}
	return boxStyle.Width(min(m.width, 110)).Render(strings.Join(lines, "\n"))
}

func (m Model) logsView() string {
	o := m.os
	var b strings.Builder
	head := "Log of " + orDash(o.logPod)
	if o.logPod == "" {
		head = "Log of the primary"
	}
	if o.logAll {
		head = "Logs of every instance, merged by time"
		if o.logs != nil {
			head += " (" + strings.Join(o.logs.Instances, ", ") + ")"
		}
	}
	state := ""
	switch {
	case o.follow:
		state = " · following"
	case o.logsBusy:
		state = " · reading…"
	}
	b.WriteString(headStyle.Render(head) + dimStyle.Render(state) + "\n")
	if o.logErr != nil {
		b.WriteString(errStyle.Render("  ✗ "+o.logErr.Error()) + "\n")
	}
	if o.logs == nil {
		if o.logErr == nil {
			b.WriteString(dimStyle.Render("  Reading the log…"))
		}
		return b.String()
	}
	lines := o.logs.Lines
	if len(lines) == 0 {
		b.WriteString(dimStyle.Render("  The log is empty."))
		return b.String()
	}
	h := m.logHeight()
	end := max(0, len(lines)-o.scroll)
	start := max(0, end-h)
	for _, l := range lines[start:end] {
		text := l.String()
		if o.logAll && l.Pod != "" {
			text = l.Pod + " │ " + text
		}
		switch strings.ToUpper(l.Level) {
		case "ERROR", "FATAL", "PANIC":
			text = errStyle.Render(ansi.Truncate(text, m.width, "…"))
		default:
			text = ansi.Truncate(text, m.width, "…")
		}
		b.WriteString(text + "\n")
	}
	if o.scroll > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("  ↓ %d newer lines", o.scroll)))
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m Model) credsView() string {
	o := m.os
	var b strings.Builder
	who := "Application owner"
	if o.user == credentials.Superuser {
		who = "Superuser (postgres)"
	}
	b.WriteString(headStyle.Render(who+" credentials") + "\n\n")
	if o.crErr != nil {
		b.WriteString(errStyle.Render("  ✗ " + o.crErr.Error()))
		return b.String()
	}
	c := o.creds
	if c == nil {
		b.WriteString(dimStyle.Render("  Reading the secret…"))
		return b.String()
	}
	row := func(k, v string) {
		if v != "" {
			b.WriteString("  " + labelStyle.Render(k) + ansi.Truncate(v, max(10, m.width-18), "…") + "\n")
		}
	}
	row("Secret", c.Secret)
	row("Username", c.Username)
	row("Password", c.Password)
	row("Host", c.Host)
	row("Port", c.Port)
	row("Database", c.Database)
	row("URI", c.URI)
	if !c.Revealed {
		b.WriteString("\n" + dimStyle.Render("  Password masked · v to show it"))
	} else {
		b.WriteString("\n" + errStyle.Render("  Password shown · v to hide it; it is forgotten when you leave this screen"))
	}
	return b.String()
}

func (m Model) operateFooter() string {
	var keys string
	switch m.os.stage {
	case oMain:
		return dimStyle.Render(ansi.Truncate("↑/↓ instance · b back up now · B backups · w switch over · i scale · l logs · a query audit · c credentials · D report · r refresh · R reload · esc back", m.width, "…")) + "\n" +
			dimStyle.Render(ansi.Truncate("e config · x/X restart one/all · f/F fence one/all · h hibernate · p promote/demote · P poolers · C certs · u upgrade · d delete cluster", m.width, "…")) + "\n" +
			dimStyle.Render(ansi.Truncate("z/Z destroy instance, keep/delete its volumes · m start/end node maintenance window · M with reusePVC off/flip reusePVC · I inspect", m.width, "…")) + "\n" +
			dimStyle.Render(ansi.Truncate("L logical replication & foreign data", m.width, "…"))
	case oScale:
		keys = "+/- or type · enter check · esc cancel"
	case oReplica:
		keys = "type or paste · enter check · tab token/no token · esc cancel"
	case oReview:
		if m.os.plan != nil && m.os.plan.Confirm != "" {
			keys = "type " + strconv.Quote(m.os.plan.Confirm) + ", enter to apply · esc cancel"
		} else {
			keys = "y apply · n/esc back"
		}
	case oLogs:
		keys = "↑/↓ pgup/pgdn scroll · g/G oldest/newest · tab next instance · a all instances · f follow · r reload · esc back"
	case oCreds:
		keys = "v show/hide password · s app/superuser · esc back"
	case oInspect:
		keys = "↑/↓ pgup/pgdn scroll · u unmanaged only · r reload · esc back"
	case oBackups:
		keys = "↑/↓ schedule · n new schedule · e edit cron · s suspend/resume · x delete · b back up now · t retention · X delete failed backups · a backup target · A stop archiving · m migrate in-core · r reload · esc back"
	case oSchedNew:
		keys = "type the cron (6 fields, seconds first, or @daily) · tab method · enter check · esc cancel"
	case oSchedEdit:
		keys = "type the new cron · enter check · esc cancel"
	case oTarget:
		keys = "type the ObjectStore name · enter check · esc cancel"
	case oRetention:
		keys = "type a recovery window such as 30d, 4w or 6m, or none to remove it · enter check · esc cancel"
	case oPoolers:
		keys = "↑/↓ pooler · n new · p pause/resume · +/- instances · t session/transaction · x delete · r reload · esc back"
	case oCerts:
		keys = "↑/↓ certificate · n new · R renew · x revoke · X revoke and remove the user's cert rule · r reload · esc back"
	case oCertNew:
		keys = "type the user and days · tab next field · ←/→ change issuer or pg_hba · enter check · esc cancel"
	case oPoolerNew:
		keys = "type instances · tab type · m pool mode · enter check · esc cancel"
	case oLogical:
		if m.os.lg.form != nil {
			keys = "type · tab/↑/↓ field · enter check · esc cancel"
		} else {
			keys = "↑/↓ select · n publication · s subscription · f wrapper · v server · x drop · K drop resource, keep object · r reload · esc back"
		}
	case oUpgrade:
		keys = "tab next field · ←/→ method · enter check · esc back"
	case oConfig:
		keys = "type edits · ↑/↓ parameter · tab copy it to the edit line · enter check · ctrl+r reload · esc back"
	case oQueryAudit:
		keys = "↑/↓ pgup/pgdn scroll · e turn on/change classes · o turn off · r reload · esc back"
	case oQAClasses:
		keys = "type classes, comma-separated · enter check · esc cancel"
	default:
		keys = "ctrl+c quit"
	}
	return dimStyle.Render(ansi.Truncate(keys, m.width, "…"))
}

// diffLines shows a plan's diff, old values in red and new in green, each
// with what it takes to apply.
func diffLines(diff []change.FieldChange) []string {
	width := 0
	for _, d := range diff {
		width = max(width, len(d.Field))
	}
	var out []string
	for _, d := range diff {
		tag := ""
		switch d.Effect {
		case change.Restart, change.Rolling:
			tag = "  " + errStyle.Render("["+string(d.Effect)+"]")
		case change.None:
		default:
			tag = "  " + dimStyle.Render("["+string(d.Effect)+"]")
		}
		switch {
		case d.Removed:
			out = append(out, errStyle.Render(fmt.Sprintf("- %-*s %s", width, d.Field, d.From))+dimStyle.Render("  (unset)")+tag)
		case d.From != "":
			out = append(out, errStyle.Render(fmt.Sprintf("- %-*s %s", width, d.Field, d.From)))
			fallthrough
		default:
			out = append(out, okStyle.Render(fmt.Sprintf("+ %-*s %s", width, d.Field, d.To))+tag)
		}
	}
	return out
}
