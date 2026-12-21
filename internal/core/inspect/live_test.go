package inspect

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// localRunner runs the package's psql command line on this machine, against
// the server in $CNPG_ADMIN_TEST_PGHOST (a socket directory), as postgres.
type localRunner struct{ host string }

func (l localRunner) Run(ctx context.Context, _, _, db, q string) ([]byte, error) {
	cmd := Command(db, q)
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	c.Env = append(os.Environ(), "PGHOST="+l.host, "PGUSER=postgres")
	out, err := c.Output()
	if ee, ok := err.(*exec.ExitError); ok {
		return nil, &psqlError{string(ee.Stderr)}
	}
	return out, err
}

type psqlError struct{ msg string }

func (e *psqlError) Error() string { return strings.TrimSpace(e.msg) }

// TestQueriesLive runs every query against a real server. It is skipped
// unless CNPG_ADMIN_TEST_PGHOST names one.
func TestQueriesLive(t *testing.T) {
	host := os.Getenv("CNPG_ADMIN_TEST_PGHOST")
	if host == "" {
		t.Skip("CNPG_ADMIN_TEST_PGHOST not set")
	}
	r := localRunner{host}
	ctx := context.Background()
	var srv serverResult
	out, err := r.Run(ctx, "", "", "postgres", serverQuery)
	if err != nil {
		t.Fatal(err)
	}
	if err := jsonUnmarshal(out, &srv); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if srv.Version == "" || len(srv.Databases) < 3 || len(srv.Roles) == 0 || srv.MaxConnections == 0 {
		t.Fatalf("server = %+v", srv)
	}
	for _, d := range srv.Databases {
		if d.Name == "postgres" && (d.SizeBytes == nil || *d.SizeBytes == 0 || d.Encoding == "" || d.Tablespace != "pg_default") {
			t.Errorf("postgres = %+v", d)
		}
	}
	for _, q := range []string{activityQuery, objectsQuery, detailQuery} {
		out, err := r.Run(ctx, "", "", "postgres", q)
		if err != nil {
			t.Fatalf("%v", err)
		}
		var v map[string]any
		if err := jsonUnmarshal(out, &v); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	// The session really is read-only.
	if _, err := r.Run(ctx, "", "", "postgres", "CREATE TABLE cnpg_admin_should_fail (x int)"); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("write in an inspect session: %v", err)
	}
	// A database name with quotes reaches psql intact.
	if _, err := r.Run(ctx, "", "", `no 'such' db`, "SELECT 1"); err == nil || !strings.Contains(err.Error(), `"no 'such' db" does not exist`) {
		t.Fatalf("quoted database: %v", err)
	}
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
