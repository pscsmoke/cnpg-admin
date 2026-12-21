package console

import (
	"context"
	"os"
	"strings"
	"testing"
)

// TestQueryLive runs statements against a real server as a role set up like
// SetupPlan's (over TLS when CNPG_ADMIN_TEST_PGTLS is set). Skipped unless CNPG_ADMIN_TEST_PGADDR (host:port) names one
// with role cnpgadmin_readonly (password in CNPG_ADMIN_TEST_PGPASS) and a
// database "shop" with table items(id, name, data bytea, j jsonb, n numeric).
func TestQueryLive(t *testing.T) {
	addr := os.Getenv("CNPG_ADMIN_TEST_PGADDR")
	if addr == "" {
		t.Skip("CNPG_ADMIN_TEST_PGADDR not set")
	}
	pass := os.Getenv("CNPG_ADMIN_TEST_PGPASS")
	run := func(sql string, max int) (*Result, error) {
		return Query(context.Background(), addr, DefaultRole, pass, os.Getenv("CNPG_ADMIN_TEST_PGTLS") != "", Request{Namespace: "db", Cluster: "pg", Database: "shop", SQL: sql, MaxRows: max})
	}
	res, err := run("SELECT id, name, data, j, n FROM items ORDER BY id", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Columns) != 5 || res.Columns[2].Type != "bytea" || len(res.Rows) != 2 || !res.Truncated {
		t.Fatalf("res = %+v", res)
	}
	if *res.Rows[0][2] != `\x0102` || *res.Rows[0][3] != `{"a": 1}` || *res.Rows[0][4] != "1.50" || res.Rows[1][1] != nil {
		t.Fatalf("row values = %q %q %q", *res.Rows[0][2], *res.Rows[0][3], *res.Rows[0][4])
	}
	if res, err := run("SELECT 1; ", 0); err != nil || res.Command != "SELECT 1" {
		t.Fatalf("trailing semicolon: %+v %v", res, err)
	}

	refused := map[string]string{
		"INSERT INTO items VALUES (9)":                               "read-only",
		"SELECT 1; DELETE FROM items":                                "one statement",
		"SET default_transaction_read_only = off; DELETE FROM items": "one statement",
		"COMMIT; DELETE FROM items":                                  "one statement",
		"WITH d AS (DELETE FROM items RETURNING *) SELECT * FROM d":  "read-only",
		"CREATE TEMP TABLE t (x int)":                                "read-only",
		"SELECT nextval('s')":                                        "",
		"SELECT set_config('transaction_read_only', 'off', true), 1": "",
		"COPY (SELECT 1) TO PROGRAM 'true'":                          "",
		"SELECT pg_read_file('/etc/passwd')":                         "permission denied",
		"SELECT lo_create(0)":                                        "read-only",
		"SET ROLE postgres":                                          "permission denied",
	}
	for sql, want := range refused {
		_, err := run(sql, 0)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", sql, err, want)
		}
	}
	// Nothing was written.
	res, err = run("SELECT count(*) FROM items", 0)
	if err != nil || *res.Rows[0][0] != "3" {
		t.Fatalf("count = %+v %v", res, err)
	}
}
