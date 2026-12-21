package web

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/console"
	"github.com/pscsmoke/cnpg-admin/internal/core/inspect"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

// cannedRunner answers inspection queries with a fixed server.
type cannedRunner struct{}

func (cannedRunner) Run(_ context.Context, _, _, _, q string) ([]byte, error) {
	if strings.Contains(q, "max_connections") {
		return []byte(`{"version":"17.2","inRecovery":false,"maxConnections":100,
		 "databases":[{"name":"app","owner":"app","sizeBytes":8000000,"encoding":"UTF8","collate":"C","ctype":"C","connectionLimit":-1,"allowConnections":true,"tablespace":"pg_default"},
		              {"name":"scratch","owner":"bob","sizeBytes":1000,"encoding":"UTF8","collate":"C","ctype":"C","connectionLimit":-1,"allowConnections":true,"tablespace":"pg_default"}],
		 "roles":[{"name":"app","login":true,"inherit":true,"connectionLimit":-1,"inRoles":[]},{"name":"orders_app","login":true,"inherit":true,"connectionLimit":-1,"inRoles":[]}]}`), nil
	}
	if strings.Contains(q, "pg_stat_activity") {
		return []byte(`{"sessions":[{"database":"scratch","user":"bob","state":"active","count":2}]}`), nil
	}
	return []byte(`{"extensions":[],"schemas":[],"tables":[],"stats":null}`), nil
}

func instancePod(name string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, Labels: map[string]string{"cnpg.io/cluster": "pg", "cnpg.io/podRole": "instance"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "postgres"}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}
}

func TestInspect(t *testing.T) {
	h := newHarness(t, pgCluster(), instancePod("pg-1"), instancePod("pg-2"))
	h.srv.cfg.Inspect = func(*kube.Clients) inspect.Runner { return cannedRunner{} }
	w := h.do("GET", "/api/clusters/prod/db/pg/inspect", nil)
	if w.Code != 200 {
		t.Fatalf("inspect: %d %s", w.Code, w.Body)
	}
	rep := decodeBody[inspect.Report](t, w)
	if len(rep.Databases) != 2 || rep.Databases[1].ManagedBy != "" || rep.Databases[1].Connections.Total != 4 || rep.Databases[0].ManagedBy != inspect.ManagedBootstrap {
		t.Fatalf("report = %+v", rep.Databases)
	}
	w = h.do("GET", "/api/clusters/prod/db/pg/inspect/databases/scratch", nil)
	d := decodeBody[inspect.Detail](t, w)
	if w.Code != 200 || d.Database.Name != "scratch" || len(d.Sessions) != 2 {
		t.Fatalf("detail: %d %+v", w.Code, d)
	}
	if w := h.do("GET", "/api/clusters/prod/db/pg/inspect/databases/nope", nil); w.Code == 200 {
		t.Fatal("unknown database served")
	}
}

// fixedTunnel points the console at a server this test can reach.
type fixedTunnel struct{ addr string }

func (f fixedTunnel) Open(context.Context, string, string) (string, func(), error) {
	return f.addr, func() {}, nil
}

func TestConsole(t *testing.T) {
	h := newHarness(t, pgCluster(), instancePod("pg-1"), instancePod("pg-2"))
	w := h.do("POST", "/api/clusters/prod/db/pg/console/query", map[string]any{"database": "shop", "sql": "SELECT 1"})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "notSetUp") {
		t.Fatalf("not set up: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/api/clusters/prod/db/pg/console/query", map[string]any{"database": "shop", "sql": "SELECT 1", "timeoutSeconds": 600}); w.Code != http.StatusBadRequest {
		t.Fatalf("long timeout: %d", w.Code)
	}

	// Set it up through a plan, as the Console tab does.
	w = h.do("POST", "/api/clusters/prod/db/pg/console/setup/plan", map[string]any{})
	if w.Code != 200 {
		t.Fatalf("setup plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if strings.Contains(w.Body.String(), "password\":") {
		t.Fatalf("plan leaks the password: %s", w.Body)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var sec corev1.Secret
	if err := h.c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: console.SecretName("pg")}, &sec); err != nil {
		t.Fatalf("secret: %v", err)
	}

	addr := os.Getenv("CNPG_ADMIN_TEST_PGADDR")
	if addr == "" || os.Getenv("CNPG_ADMIN_TEST_PGTLS") == "" {
		t.Skip("no live PostgreSQL with TLS for the query itself")
	}
	// The fake client keeps StringData; give the role the test server's password.
	sec.Data = map[string][]byte{"username": []byte(console.DefaultRole), "password": []byte(os.Getenv("CNPG_ADMIN_TEST_PGPASS"))}
	if err := h.c.Update(context.Background(), &sec); err != nil {
		t.Fatal(err)
	}
	h.srv.cfg.Tunnel = func(*kube.Clients) console.Tunnel { return fixedTunnel{addr} }
	w = h.do("POST", "/api/clusters/prod/db/pg/console/query", map[string]any{"database": "shop", "sql": "SELECT count(*) AS n FROM items"})
	res := decodeBody[console.Result](t, w)
	if w.Code != 200 || res.Instance != "pg-2" || res.Primary || *res.Rows[0][0] != "3" {
		t.Fatalf("query: %d %s", w.Code, w.Body)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/console/query", map[string]any{"database": "shop", "sql": "DELETE FROM items"})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "read-only") {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	log, err := os.ReadFile(h.log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), `"action":"console.query"`) || !strings.Contains(string(log), "SELECT count(*) AS n FROM items") || !strings.Contains(string(log), `"result":"queried"`) || !strings.Contains(string(log), `"result":"failed"`) {
		t.Fatalf("audit log:\n%s", log)
	}
}

// insightsRunner answers the sessions and pg_stat_statements queries.
type insightsRunner struct{}

func (insightsRunner) Run(_ context.Context, _, _, db, q string) ([]byte, error) {
	switch {
	case strings.Contains(q, "pg_blocking_pids"):
		return []byte(`{"sessions":[{"pid":7,"user":"app","database":"app","state":"idle in transaction","xactSeconds":900,"query":"UPDATE t"},
		 {"pid":8,"user":"app","database":"app","state":"active","waitType":"Lock","wait":"transactionid","xactSeconds":30,"blockedBy":[7],"query":"UPDATE t"}]}`), nil
	case strings.Contains(q, "'installed'"):
		return []byte(`{"installed":true,"preloaded":true}`), nil
	case strings.Contains(q, "FROM pg_stat_statements"):
		return []byte(`{"statements":[{"queryId":"1","user":"app","database":"app","calls":3,"totalMs":12,"meanMs":4,"rows":3,"query":"SELECT $1"}]}`), nil
	}
	return nil, os.ErrNotExist
}

func TestSessionsAndStatements(t *testing.T) {
	h := newHarness(t, pgCluster(), instancePod("pg-1"), instancePod("pg-2"))
	h.srv.cfg.Inspect = func(*kube.Clients) inspect.Runner { return insightsRunner{} }
	w := h.do("GET", "/api/clusters/prod/db/pg/sessions?min=1", nil)
	rep := decodeBody[inspect.SessionReport](t, w)
	if w.Code != 200 || rep.Blocked != 1 || len(rep.Sessions) != 2 || rep.Sessions[0].PID != 7 || rep.Sessions[0].Blocking != 1 {
		t.Fatalf("sessions: %d %s", w.Code, w.Body)
	}
	if w := h.do("GET", "/api/clusters/prod/db/pg/sessions?min=abc", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("bad min: %d", w.Code)
	}
	w = h.do("GET", "/api/v1/clusters/prod/db/pg/statements?order=mean&limit=5", nil)
	st := decodeBody[inspect.StatementReport](t, w)
	if w.Code != 200 || !st.Available || st.Database != "postgres" || len(st.Statements) != 1 || st.Order != "mean" {
		t.Fatalf("statements: %d %s", w.Code, w.Body)
	}
	if w := h.do("GET", "/api/clusters/prod/db/pg/statements?order=bad", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("bad order: %d", w.Code)
	}
}
