package inspect

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

// QueryTextLimit is how much of each statement's text is read.
const QueryTextLimit = 2000

// sessionsQuery lists client sessions on one instance, with what blocks
// them. Run it in database "postgres".
const sessionsQuery = `SELECT json_build_object(
 'inRecovery', pg_is_in_recovery(),
 'sessions', coalesce((SELECT json_agg(x) FROM (
   SELECT pid,
     coalesce(usename, '') AS "user",
     coalesce(datname, '') AS "database",
     coalesce(application_name, '') AS "application",
     coalesce(host(client_addr), 'local') AS "client",
     coalesce(state, '') AS "state",
     coalesce(wait_event_type, '') AS "waitType",
     coalesce(wait_event, '') AS "wait",
     extract(epoch FROM now() - xact_start)::float8 AS "xactSeconds",
     extract(epoch FROM now() - query_start)::float8 AS "querySeconds",
     extract(epoch FROM now() - state_change)::float8 AS "stateSeconds",
     pg_blocking_pids(pid) AS "blockedBy",
     left(query, ` + "2000" + `) AS "query"
   FROM pg_stat_activity
   WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()) x), '[]'::json))`

// statementsCheckQuery says whether pg_stat_statements can be read in the
// database it runs in.
const statementsCheckQuery = `SELECT json_build_object(
 'installed', EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_stat_statements'),
 'preloaded', current_setting('shared_preload_libraries') ~ 'pg_stat_statements')`

// StatementOrders are the orders TopStatements accepts, with their SQL.
// The order is picked from this fixed list, never taken from input.
var StatementOrders = map[string]string{
	"total": "s.total_exec_time",
	"mean":  "s.mean_exec_time",
	"calls": "s.calls",
	"io":    "s.shared_blks_read + s.temp_blks_read + s.temp_blks_written",
	"rows":  "s.rows",
}

func statementsQuery(order string, limit int) string {
	return fmt.Sprintf(`SELECT json_build_object('statements', coalesce((SELECT json_agg(x) FROM (
 SELECT s.queryid::text AS "queryId",
   coalesce(r.rolname, '') AS "user",
   coalesce(d.datname, '') AS "database",
   s.calls,
   s.total_exec_time AS "totalMs",
   s.mean_exec_time AS "meanMs",
   s.rows,
   s.shared_blks_hit AS "blocksHit",
   s.shared_blks_read AS "blocksRead",
   s.temp_blks_written AS "tempBlocksWritten",
   left(s.query, %d) AS "query"
 FROM pg_stat_statements s
 LEFT JOIN pg_roles r ON r.oid = s.userid
 LEFT JOIN pg_database d ON d.oid = s.dbid
 ORDER BY %s DESC NULLS LAST
 LIMIT %d) x), '[]'::json))`, QueryTextLimit, StatementOrders[order], limit)
}

// Session is one client connection.
type Session struct {
	Instance     string   `json:"instance"`
	PID          int      `json:"pid"`
	User         string   `json:"user"`
	Database     string   `json:"database"`
	Application  string   `json:"application"`
	Client       string   `json:"client"`
	State        string   `json:"state"`
	WaitType     string   `json:"waitType,omitempty"`
	Wait         string   `json:"wait,omitempty"`
	XactSeconds  *float64 `json:"xactSeconds,omitempty"`
	QuerySeconds *float64 `json:"querySeconds,omitempty"`
	StateSeconds *float64 `json:"stateSeconds,omitempty"`
	// BlockedBy are the PIDs holding locks this session waits for.
	BlockedBy []int `json:"blockedBy,omitempty"`
	// Blocking counts the sessions waiting on this one, directly or not.
	Blocking int    `json:"blocking,omitempty"`
	Query    string `json:"query"`
}

// SessionOptions picks what ReadSessions reads.
type SessionOptions struct {
	Options
	// AllInstances reads every running instance, not only Instance (or the
	// primary).
	AllInstances bool
	// Idle keeps idle sessions (not in a transaction).
	Idle bool
	// MinSeconds keeps sessions whose transaction, or query, has run at
	// least this long. Blockers and blocked sessions are always kept.
	MinSeconds float64
}

// SessionReport is what ReadSessions read.
type SessionReport struct {
	Namespace   string    `json:"namespace"`
	Cluster     string    `json:"cluster"`
	Instances   []string  `json:"instances"`
	CollectedAt time.Time `json:"collectedAt"`
	Sessions    []Session `json:"sessions"`
	// Total is every client session read, before filtering.
	Total int `json:"total"`
	// Blocked counts sessions waiting on another's lock; Blockers lists the
	// sessions at the head of each wait chain.
	Blocked  int      `json:"blocked"`
	Blockers []string `json:"blockers,omitempty"`
	// LongestXactSeconds is the oldest open transaction.
	LongestXactSeconds float64  `json:"longestXactSeconds"`
	Warnings           []string `json:"warnings,omitempty"`
}

// ReadSessions reads pg_stat_activity: who is connected, what runs, what waits
// on what. It is read-only, like everything in this package: cancelling or
// terminating a session would be a write and is left to PostgreSQL tools.
func ReadSessions(ctx context.Context, c client.Reader, run Runner, opts SessionOptions) (*SessionReport, error) {
	t, err := resolve(ctx, c, run, opts.Options)
	if err != nil {
		return nil, err
	}
	pods := []string{t.pod}
	if opts.AllInstances {
		pods = t.running
	}
	rep := &SessionReport{Namespace: t.cluster.Namespace, Cluster: t.cluster.Name, Instances: pods, CollectedAt: t.collects.UTC(), Sessions: []Session{}}
	type result struct {
		rows []Session
		err  error
	}
	res := make([]result, len(pods))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, pod := range pods {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var a struct {
				Sessions []Session `json:"sessions"`
			}
			if err := t.query(ctx, pod, "postgres", sessionsQuery, &a); err != nil {
				res[i].err = err
				return
			}
			for j := range a.Sessions {
				a.Sessions[j].Instance = pod
			}
			res[i].rows = a.Sessions
		}()
	}
	wg.Wait()
	var all []Session
	for i, r := range res {
		if r.err != nil {
			if len(pods) == 1 {
				return nil, r.err
			}
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("%s: %v", pods[i], r.err))
			continue
		}
		all = append(all, r.rows...)
	}
	rep.Total = len(all)
	markBlocking(all)
	for _, s := range all {
		if s.XactSeconds != nil && *s.XactSeconds > rep.LongestXactSeconds {
			rep.LongestXactSeconds = *s.XactSeconds
		}
		if len(s.BlockedBy) > 0 {
			rep.Blocked++
		} else if s.Blocking > 0 {
			rep.Blockers = append(rep.Blockers, fmt.Sprintf("%s pid %d (%s, blocks %d)", s.Instance, s.PID, s.User, s.Blocking))
		}
		if keepSession(s, opts) {
			rep.Sessions = append(rep.Sessions, s)
		}
	}
	sort.SliceStable(rep.Sessions, func(i, j int) bool {
		a, b := rep.Sessions[i], rep.Sessions[j]
		if a.Blocking != b.Blocking {
			return a.Blocking > b.Blocking
		}
		return age(a) > age(b)
	})
	return rep, nil
}

func age(s Session) float64 {
	if s.XactSeconds != nil {
		return *s.XactSeconds
	}
	if s.QuerySeconds != nil && s.State == "active" {
		return *s.QuerySeconds
	}
	return 0
}

func keepSession(s Session, opts SessionOptions) bool {
	if len(s.BlockedBy) > 0 || s.Blocking > 0 {
		return true
	}
	if s.State == "idle" && !opts.Idle {
		return false
	}
	return age(s) >= opts.MinSeconds
}

// markBlocking counts, for each session, the sessions on the same
// instance that wait on it, directly or through others.
func markBlocking(all []Session) {
	type key struct {
		pod string
		pid int
	}
	waiters := map[key][]key{}
	for _, s := range all {
		for _, b := range s.BlockedBy {
			k := key{s.Instance, b}
			waiters[k] = append(waiters[k], key{s.Instance, s.PID})
		}
	}
	for i := range all {
		seen := map[key]bool{}
		stack := []key{{all[i].Instance, all[i].PID}}
		for len(stack) > 0 {
			k := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			for _, w := range waiters[k] {
				if !seen[w] {
					seen[w] = true
					stack = append(stack, w)
				}
			}
		}
		delete(seen, key{all[i].Instance, all[i].PID})
		all[i].Blocking = len(seen)
	}
}

// Statement is one normalized statement from pg_stat_statements.
type Statement struct {
	QueryID           string  `json:"queryId"`
	User              string  `json:"user"`
	Database          string  `json:"database"`
	Calls             int64   `json:"calls"`
	TotalMs           float64 `json:"totalMs"`
	MeanMs            float64 `json:"meanMs"`
	Rows              int64   `json:"rows"`
	BlocksHit         int64   `json:"blocksHit"`
	BlocksRead        int64   `json:"blocksRead"`
	TempBlocksWritten int64   `json:"tempBlocksWritten"`
	Query             string  `json:"query"`
	// SharePct is this statement's share of the total time of the
	// statements listed.
	SharePct float64 `json:"sharePct"`
}

// StatementOptions picks what TopStatements reads.
type StatementOptions struct {
	Options
	// Database is where pg_stat_statements is installed; empty tries
	// "postgres", then the bootstrap database. The statistics cover every
	// database either way.
	Database string
	// Order is a key of StatementOrders; default "total".
	Order string
	// Limit is how many statements; default 20, at most 200.
	Limit int
}

// StatementReport is what TopStatements read.
type StatementReport struct {
	Namespace   string      `json:"namespace"`
	Cluster     string      `json:"cluster"`
	Instance    string      `json:"instance"`
	Database    string      `json:"database,omitempty"`
	Order       string      `json:"order"`
	CollectedAt time.Time   `json:"collectedAt"`
	Available   bool        `json:"available"`
	Hint        string      `json:"hint,omitempty"`
	Statements  []Statement `json:"statements"`
}

// EnableHint says how to turn pg_stat_statements on with CloudNativePG.
const EnableHint = "pg_stat_statements is not set up. CloudNativePG preloads it and runs CREATE EXTENSION for you once any pg_stat_statements.* parameter is set, for example: cnpg-admin cluster config set CLUSTER pg_stat_statements.max=10000 (a restart)."

// TopStatements reads the heaviest statements from pg_stat_statements.
func TopStatements(ctx context.Context, c client.Reader, run Runner, opts StatementOptions) (*StatementReport, error) {
	if opts.Order == "" {
		opts.Order = "total"
	}
	if _, ok := StatementOrders[opts.Order]; !ok {
		keys := make([]string, 0, len(StatementOrders))
		for k := range StatementOrders {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return nil, fmt.Errorf("order %q: use one of %v", opts.Order, keys)
	}
	switch {
	case opts.Limit <= 0:
		opts.Limit = 20
	case opts.Limit > 200:
		opts.Limit = 200
	}
	t, err := resolve(ctx, c, run, opts.Options)
	if err != nil {
		return nil, err
	}
	rep := &StatementReport{Namespace: t.cluster.Namespace, Cluster: t.cluster.Name, Instance: t.pod, Order: opts.Order, CollectedAt: t.collects.UTC(), Statements: []Statement{}}
	candidates := []string{opts.Database}
	if opts.Database == "" {
		candidates = []string{"postgres"}
		if b := t.cluster.Spec.Bootstrap; b != nil && b.InitDB != nil {
			candidates = append(candidates, orApp(b.InitDB.Database))
		} else {
			candidates = append(candidates, "app")
		}
		candidates = slices.Compact(candidates)
	}
	preloaded := false
	for _, db := range candidates {
		var chk struct {
			Installed bool `json:"installed"`
			Preloaded bool `json:"preloaded"`
		}
		if err := t.query(ctx, t.pod, db, statementsCheckQuery, &chk); err != nil {
			if opts.Database != "" {
				return nil, err
			}
			continue
		}
		preloaded = preloaded || chk.Preloaded
		if chk.Installed && chk.Preloaded {
			rep.Database = db
			break
		}
	}
	if rep.Database == "" {
		rep.Hint = EnableHint
		if preloaded {
			rep.Hint = fmt.Sprintf("pg_stat_statements is preloaded but the extension is not created in %v. Create it in one database (a Database object with extension pg_stat_statements), or set a pg_stat_statements.* parameter so CloudNativePG does.", candidates)
		}
		return rep, nil
	}
	rep.Available = true
	var out struct {
		Statements []Statement `json:"statements"`
	}
	if err := t.query(ctx, t.pod, rep.Database, statementsQuery(opts.Order, opts.Limit), &out); err != nil {
		return nil, err
	}
	var total float64
	for _, s := range out.Statements {
		total += s.TotalMs
	}
	for i := range out.Statements {
		if total > 0 {
			out.Statements[i].SharePct = 100 * out.Statements[i].TotalMs / total
		}
	}
	rep.Statements = append(rep.Statements, out.Statements...)
	return rep, nil
}

func orApp(s string) string {
	if s == "" {
		return "app"
	}
	return s
}
