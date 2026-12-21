//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
)

const (
	// The minimal image has no pgvector, so the extension can only come from
	// its own image. Both are built on trixie to match system libraries.
	pgMinimal   = "ghcr.io/cloudnative-pg/postgresql:18-minimal-trixie"
	vectorImage = "ghcr.io/cloudnative-pg/pgvector:0.8.7-18-trixie"
)

// TestInsights covers what cnpg-admin reads from a running cluster, a
// configuration change, and an extension mounted from an image volume.
func TestInsights(t *testing.T) {
	e := newEnv(t)
	e.run("cluster", "create", "pg", "--image", pgMinimal, "--memory", "1Gi", "--yes") // tune sizes from memory
	pod := e.waitHealthy("pg", 1, readyWait).Status.CurrentPrimary
	e.run("cluster", "check", "pg")
	e.run("cluster", "replication", "pg")

	e.createLogin("pg", "shop_owner")
	e.run("database", "create", "shop", "--cluster", "pg", "--owner", "shop_owner", "--yes")
	e.eventuallySQL(pod, "postgres", "SELECT count(*) FROM pg_database WHERE datname = 'shop'", "1")
	has(t, e.run("database", "inspect", "--cluster", "pg"), "shop", "shop_owner")
	has(t, e.run("database", "list", "--cluster", "pg"), "shop")
	has(t, e.run("role", "list", "--cluster", "pg"), "shop_owner")

	// A session holding a transaction open shows up.
	sleeper := e.kubectl("exec", pod, "-c", "postgres", "--", "psql", "-X", "-d", "shop", "-c", "SET application_name = 'e2e_sleeper'", "-c", "SELECT pg_sleep(60)")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() }()
	e.eventually("sessions shows the sleeper", changeWait, func() error {
		out, errOut, code := e.try("cluster", "sessions", "pg", "--idle", "-o", "json")
		if code != 0 || !strings.Contains(out, "e2e_sleeper") {
			return fmt.Errorf("exit %d: %s", code, errOut)
		}
		return nil
	})
	e.run("metrics", "pg")
	e.run("cluster", "tune", "pg")
	if strings.TrimSpace(e.run("cluster", "logs", "pg", "--tail", "20")) == "" {
		t.Fatal("cluster logs printed nothing")
	}

	// Setting its parameter makes CNPG load pg_stat_statements.
	e.run("cluster", "statements", "pg") // not set up yet: explains how
	e.run("cluster", "config", "set", "pg", "pg_stat_statements.max=2000", "log_min_duration_statement=1234", "--yes")
	e.eventuallySQL(pod, "postgres", "SHOW log_min_duration_statement", "1234ms")
	e.eventuallySQL(pod, "postgres", "SELECT current_setting('shared_preload_libraries') LIKE '%pg_stat_statements%'", "t")
	e.eventually("statements available", changeWait, func() error {
		out, errOut, code := e.try("cluster", "statements", "pg", "-o", "json")
		if code != 0 || !strings.Contains(out, `"available": true`) {
			return fmt.Errorf("exit %d: %s%s", code, out, errOut)
		}
		return nil
	})
	has(t, e.run("cluster", "config", "show", "pg"), "log_min_duration_statement")
	e.waitHealthy("pg", 1, changeWait)

	// The extension's files come from its image, mounted into the pod.
	e.wantSQL(pod, "shop", "SELECT count(*) FROM pg_available_extensions WHERE name = 'vector'", "0")
	e.run("cluster", "extension", "add", "pg", "vector", "--image", vectorImage, "--database", "shop", "--yes")
	e.eventuallySQL(pod, "shop", "SELECT count(*) FROM pg_extension WHERE extname = 'vector'", "1")
	e.wantSQL(pod, "shop", "SELECT '[1,2,3]'::vector <-> '[1,2,5]'::vector", "2")
	has(t, e.run("cluster", "extension", "list", "pg"), "vector")
	e.waitHealthy("pg", 1, changeWait)

	has(t, e.run("cluster", "report", "pg"), "pg", pod)
}
