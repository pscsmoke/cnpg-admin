package inspect

import (
	"context"
	"strings"
	"testing"
)

func sess(pid int, user, state string, xact float64, blockedBy ...int) map[string]any {
	m := map[string]any{"pid": pid, "user": user, "database": "orders", "application": "api", "client": "10.0.0.1", "state": state, "query": "SELECT 1", "blockedBy": blockedBy}
	if xact > 0 {
		m["xactSeconds"] = xact
		m["querySeconds"] = xact
	}
	return m
}

func TestReadSessions(t *testing.T) {
	r := runner()
	r.sessions = map[string]any{
		"pg-1": map[string]any{"sessions": []any{
			sess(10, "batch", "idle in transaction", 4000),
			sess(11, "orders_app", "active", 30, 10),
			sess(12, "orders_app", "active", 5, 11),
			sess(13, "app", "idle", 0),
			sess(14, "app", "active", 0.2),
		}},
		"pg-2": map[string]any{"sessions": []any{sess(20, "reporting", "active", 90)}},
	}
	c := fixture(t)
	ctx := context.Background()
	rep, err := ReadSessions(ctx, c, r, SessionOptions{Options: Options{Namespace: "db", Cluster: "pg"}, MinSeconds: 1})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 5 || rep.Blocked != 2 || len(rep.Blockers) != 1 || !strings.Contains(rep.Blockers[0], "pid 10") || rep.LongestXactSeconds != 4000 {
		t.Fatalf("report = %+v", rep)
	}
	// Blockers first, the idle and the sub-second ones left out.
	if len(rep.Sessions) != 3 || rep.Sessions[0].PID != 10 || rep.Sessions[0].Blocking != 2 || rep.Sessions[1].PID != 11 {
		t.Fatalf("sessions = %+v", rep.Sessions)
	}
	rep, err = ReadSessions(ctx, c, r, SessionOptions{Options: Options{Namespace: "db", Cluster: "pg"}, AllInstances: true, Idle: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Sessions) != 6 || len(rep.Instances) != 2 {
		t.Fatalf("all = %+v", rep.Sessions)
	}
}

func TestTopStatements(t *testing.T) {
	r := runner()
	c := fixture(t)
	ctx := context.Background()
	opts := StatementOptions{Options: Options{Namespace: "db", Cluster: "pg"}}

	r.stmtCheck = map[string]any{"postgres": map[string]any{"installed": false, "preloaded": false}, "app": map[string]any{"installed": false, "preloaded": false}}
	rep, err := TopStatements(ctx, c, r, opts)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Available || rep.Hint != EnableHint {
		t.Fatalf("not set up: %+v", rep)
	}

	r.stmtCheck["app"] = map[string]any{"installed": true, "preloaded": true}
	r.statements = map[string]any{"statements": []any{
		map[string]any{"queryId": "1", "user": "app", "database": "app", "calls": 10, "totalMs": 300.0, "meanMs": 30.0, "query": "SELECT $1"},
		map[string]any{"queryId": "2", "user": "app", "database": "app", "calls": 5, "totalMs": 100.0, "meanMs": 20.0, "query": "UPDATE t SET x = $1"},
	}}
	rep, err = TopStatements(ctx, c, r, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Available || rep.Database != "app" || len(rep.Statements) != 2 || rep.Statements[0].SharePct != 75 {
		t.Fatalf("statements = %+v", rep)
	}
	if _, err := TopStatements(ctx, c, r, StatementOptions{Options: opts.Options, Order: "drop table"}); err == nil {
		t.Fatal("bad order accepted")
	}
	if q := statementsQuery("io", 5); !strings.Contains(q, "LIMIT 5") || !strings.Contains(q, "temp_blks_written DESC") {
		t.Fatalf("query = %s", q)
	}
}
