//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

// TestDatabases covers databases, roles, the read-only console, drift and a
// pooler against a real PostgreSQL.
func TestDatabases(t *testing.T) {
	e := newEnv(t)
	e.run("cluster", "create", "pg", "--yes")
	pod := e.waitHealthy("pg", 1, readyWait).Status.CurrentPrimary
	const (
		dbExists   = "SELECT count(*) FROM pg_database WHERE datname = 'orders'"
		roleExists = "SELECT count(*) FROM pg_roles WHERE rolname = 'orders_app'"
	)

	e.createLogin("pg", "orders_app")
	e.eventuallySQL(pod, "postgres", roleExists, "1")
	e.run("database", "create", "orders", "--cluster", "pg", "--owner", "orders_app", "--extension", "pg_stat_statements", "--schema", "sales", "--connection-limit", "20", "--yes")
	e.eventuallySQL(pod, "postgres", "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = 'orders'", "orders_app")
	e.eventuallySQL(pod, "orders", "SELECT count(*) FROM pg_extension WHERE extname = 'pg_stat_statements'", "1")
	e.eventuallySQL(pod, "orders", "SELECT count(*) FROM pg_namespace WHERE nspname = 'sales'", "1")

	// The console reads and cannot write. CNPG 1.31 lets only granted roles
	// connect, so try a declared database, the application database, which
	// has no Database resource, and one created after the setup.
	e.sql(pod, "orders", "CREATE TABLE sales.items (id int); INSERT INTO sales.items VALUES (41), (42);")
	e.sql(pod, "app", "CREATE TABLE notes (id int); INSERT INTO notes VALUES (77)")
	e.run("database", "console-setup", "--cluster", "pg", "--yes")
	e.eventuallySQL(pod, "postgres", "SELECT rolsuper, rolcanlogin FROM pg_roles WHERE rolname = 'cnpgadmin_readonly'", "f|t")
	e.run("database", "create", "late", "--cluster", "pg", "--owner", "orders_app", "--yes")
	for _, q := range []struct{ db, sql, want string }{
		{"orders", "SELECT max(id) AS top FROM sales.items", "42"},
		{"app", "SELECT id FROM notes", "77"},
		{"late", "SELECT 6 * 9 AS n", "54"},
	} {
		e.eventuallySQL(pod, "postgres", "SELECT has_database_privilege('cnpgadmin_readonly', '"+q.db+"', 'CONNECT')", "t")
		has(t, e.run("database", "query", "--cluster", "pg", "--db", q.db, q.sql), q.want)
	}
	e.wantSQL(pod, "postgres", "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = 'app'", "app")
	if _, errOut, code := e.try("database", "console-setup", "--cluster", "pg", "--yes"); code == 0 || !strings.Contains(errOut, "already set up") {
		t.Fatalf("second console-setup: exit %d\n%s", code, errOut)
	}
	if out, _, code := e.try("database", "query", "--cluster", "pg", "--db", "orders", "INSERT INTO sales.items VALUES (43)"); code == 0 {
		t.Fatalf("the read-only console accepted an INSERT:\n%s", out)
	}
	e.wantSQL(pod, "orders", "SELECT count(*) FROM sales.items", "2")

	// Drift: clean, then a declared setting changed behind the operator's back.
	if out, errOut, code := e.try("database", "drift", "--cluster", "pg"); code != 0 {
		t.Fatalf("drift on an untouched cluster: exit %d\n%s%s", code, out, errOut)
	}
	e.sql(pod, "postgres", "ALTER DATABASE orders CONNECTION LIMIT 7")
	if out, errOut, code := e.try("database", "drift", "--cluster", "pg"); code != 3 {
		t.Fatalf("drift after ALTER DATABASE: exit %d, want 3\n%s%s", code, out, errOut)
	}

	e.run("pooler", "create", "pg", "--yes")
	e.eventually("pooler ready", changeWait, func() error {
		out, err := e.kubectl("rollout", "status", "deploy/pg-pooler-rw", "--timeout=5s").CombinedOutput()
		if err != nil {
			e.t.Logf("%s", out)
		}
		return err
	})

	// Dropping with --keep-data leaves the database; a real drop does not.
	e.run("database", "drop", "orders", "--cluster", "pg", "--keep-data", "--yes")
	e.eventually("Database resource gone", changeWait, func() error {
		return e.kubectl("wait", "--for=delete", "database/pg-orders", "--timeout=5s").Run()
	})
	e.wantSQL(pod, "postgres", dbExists, "1")
	e.run("database", "create", "orders", "--cluster", "pg", "--owner", "orders_app", "--yes")
	e.eventually("database adopted", changeWait, func() error {
		return e.kubectl("wait", "--for=jsonpath={.status.applied}=true", "database/pg-orders", "--timeout=5s").Run()
	})
	e.run("database", "drop", "orders", "--cluster", "pg", "--yes")
	e.eventuallySQL(pod, "postgres", dbExists, "0")
	e.run("database", "drop", "late", "--cluster", "pg", "--yes")
	e.eventuallySQL(pod, "postgres", "SELECT count(*) FROM pg_database WHERE datname = 'late'", "0")
	e.run("role", "drop", "orders_app", "--cluster", "pg", "--yes")
	e.eventuallySQL(pod, "postgres", roleExists, "0")
}
