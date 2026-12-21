package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

const token = "test-token"

var t0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

type harness struct {
	t     *testing.T
	srv   *Server
	c     client.Client
	audit *bytes.Buffer
	log   string // audit log file
	now   time.Time
	// metricsErr, when set, is returned for every metrics read.
	metricsErr error
	// alerts are the ALERTS series the test backend returns.
	alerts []metrics.AlertSeries
}

func newHarness(t *testing.T, objs ...client.Object) *harness {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&cnpgv1.Cluster{}).Build()
	h := &harness{t: t, c: c, audit: &bytes.Buffer{}, now: t0, log: filepath.Join(t.TempDir(), "audit.jsonl")}
	srv, err := New(Config{
		Contexts: []string{"prod", "arn:aws:eks:eu-west-1:1:cluster/stage"},
		List: func(ctx context.Context, kc string, now time.Time) ([]cluster.Summary, error) {
			if kc != "prod" {
				return nil, errors.New("unreachable")
			}
			return cluster.List(ctx, c, kc, cluster.ListOptions{}, now)
		},
		Connect: func(kc string) (*kube.Clients, error) {
			return &kube.Clients{Context: kc, Client: c, Kubernetes: k8sfake.NewClientset()}, nil
		},
		Token:    token,
		Version:  "test",
		Audit:    h.audit,
		Recorder: &audit.Recorder{Log: &audit.File{Path: h.log}, Events: true, Interface: audit.Web, Now: func() time.Time { return h.now }},
		Now:      func() time.Time { return h.now },
		Assets:   fstest.MapFS{"index.html": {Data: []byte("<html>app</html>")}, "assets/app.js": {Data: []byte("js")}},
		MetricsSource: func(context.Context, *kube.Clients) (metrics.Source, error) {
			return testMetrics{h}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.srv = srv
	return h
}

// do sends an authenticated request the way the browser app does.
func (h *harness) do(method, path string, body any) *httptest.ResponseRecorder {
	h.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:8484"+path, r)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: token})
	if method != http.MethodGet {
		req.Header.Set(csrfHeader, "1")
		req.Header.Set("Origin", "http://127.0.0.1:8484")
	}
	w := httptest.NewRecorder()
	h.srv.ServeHTTP(w, req)
	return w
}

func decodeBody[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("decoding %q: %v", w.Body.String(), err)
	}
	return v
}

func pgCluster() *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg", CreationTimestamp: metav1.NewTime(t0.Add(-48 * time.Hour))},
		Spec: cnpgv1.ClusterSpec{
			Instances:            2,
			Bootstrap:            &cnpgv1.BootstrapConfiguration{InitDB: &cnpgv1.BootstrapInitDB{}},
			Managed:              &cnpgv1.ManagedConfiguration{Roles: []cnpgv1.RoleConfiguration{{Name: "orders_app", Login: true}}},
			StorageConfiguration: cnpgv1.StorageConfiguration{Size: "10Gi"},
		},
		Status: cnpgv1.ClusterStatus{
			Phase: cnpgv1.PhaseHealthy, ReadyInstances: 2, CurrentPrimary: "pg-1",
			InstanceNames:   []string{"pg-1", "pg-2"},
			InstancesStatus: map[cnpgv1.PodStatus][]string{cnpgv1.PodHealthy: {"pg-1", "pg-2"}},
		},
	}
}

func TestGuard(t *testing.T) {
	h := newHarness(t, pgCluster())
	send := func(method, host, path string, mod func(*http.Request)) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://"+host+path, nil)
		if mod != nil {
			mod(req)
		}
		w := httptest.NewRecorder()
		h.srv.ServeHTTP(w, req)
		return w
	}
	withCookie := func(r *http.Request) { r.AddCookie(&http.Cookie{Name: cookieName, Value: token}) }

	if w := send("GET", "127.0.0.1:8484", "/api/fleet", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("no cookie: %d", w.Code)
	}
	if w := send("GET", "127.0.0.1:8484", "/api/fleet", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: cookieName, Value: "nope"}) }); w.Code != http.StatusUnauthorized {
		t.Errorf("wrong cookie: %d", w.Code)
	}
	// DNS rebinding: a page on evil.example resolving to 127.0.0.1.
	if w := send("GET", "evil.example:8484", "/api/fleet", withCookie); w.Code != http.StatusMisdirectedRequest {
		t.Errorf("foreign Host: %d", w.Code)
	}
	if w := send("GET", "localhost:8484", "/api/session", withCookie); w.Code != http.StatusOK {
		t.Errorf("localhost: %d", w.Code)
	}
	// CSRF: changes need the header and a matching Origin.
	if w := send("POST", "127.0.0.1:8484", "/api/plans/x/apply", withCookie); w.Code != http.StatusForbidden {
		t.Errorf("no csrf header: %d", w.Code)
	}
	if w := send("POST", "127.0.0.1:8484", "/api/plans/x/apply", func(r *http.Request) {
		withCookie(r)
		r.Header.Set(csrfHeader, "1")
		r.Header.Set("Origin", "http://evil.example")
	}); w.Code != http.StatusForbidden {
		t.Errorf("foreign origin: %d", w.Code)
	}
	// The startup link sets the cookie and drops the token from the URL.
	w := send("GET", "127.0.0.1:8484", "/?token="+token, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("token link: %d %q", w.Code, w.Header().Get("Location"))
	}
	ck := w.Result().Cookies()
	if len(ck) != 1 || ck[0].Value != token || !ck[0].HttpOnly || ck[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie = %+v", ck)
	}
	if w := send("GET", "127.0.0.1:8484", "/?token=wrong", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("wrong token link: %d", w.Code)
	}
	// The app shell loads without a session; app routes fall back to it.
	if w := send("GET", "127.0.0.1:8484", "/some/route", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "app") {
		t.Errorf("spa fallback: %d %q", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q", got)
	}
}

func TestFleetAndDetail(t *testing.T) {
	h := newHarness(t, pgCluster())
	w := h.do("GET", "/api/fleet", nil)
	if w.Code != 200 {
		t.Fatalf("fleet: %d %s", w.Code, w.Body)
	}
	f := decodeBody[struct {
		Results []fleetResult `json:"results"`
	}](t, w)
	if len(f.Results) != 2 {
		t.Fatalf("results = %+v", f.Results)
	}
	// Sorted by context: the failing EKS context first, then prod.
	if f.Results[0].Error == "" || len(f.Results[1].Clusters) != 1 || f.Results[1].Clusters[0].Health != cluster.Healthy {
		t.Fatalf("results = %+v", f.Results)
	}
	if w := h.do("GET", "/api/fleet?context=other", nil); w.Code != http.StatusBadRequest {
		t.Errorf("unknown context: %d", w.Code)
	}

	w = h.do("GET", "/api/clusters/prod/db/pg", nil)
	if w.Code != 200 {
		t.Fatalf("detail: %d %s", w.Code, w.Body)
	}
	d := decodeBody[cluster.Detail](t, w)
	if len(d.Instances) != 2 || d.Instances[0].Role != "primary" || d.Services.ReadWrite != "pg-rw" || d.AppSecret != "pg-app" {
		t.Fatalf("detail = %+v", d)
	}
	if w := h.do("GET", "/api/clusters/prod/db/missing", nil); w.Code != http.StatusNotFound {
		t.Errorf("missing cluster: %d", w.Code)
	}
	if w := h.do("GET", "/api/clusters/elsewhere/db/pg", nil); w.Code != http.StatusNotFound {
		t.Errorf("unserved context: %d", w.Code)
	}
	// Context names with slashes (EKS) travel escaped.
	if w := h.do("GET", "/api/clusters/arn:aws:eks:eu-west-1:1:cluster%2Fstage/db/pg", nil); w.Code != 200 {
		t.Errorf("escaped context: %d %s", w.Code, w.Body)
	}
	for _, p := range []string{"databases", "roles", "backups"} {
		if w := h.do("GET", "/api/clusters/prod/db/pg/"+p, nil); w.Code != 200 || !strings.HasPrefix(w.Body.String(), "[") {
			t.Errorf("%s: %d %s", p, w.Code, w.Body)
		}
	}
}

func TestDatabaseCreateThenDrop(t *testing.T) {
	h := newHarness(t, pgCluster())
	w := h.do("POST", "/api/clusters/prod/db/pg/databases/plan", map[string]any{
		"action": "create", "create": map[string]any{"name": "orders", "owner": "orders_app", "extensions": []string{"pgcrypto"}},
	})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.ID == "" || p.Context != "prod" || p.Kind != "database.create" || len(p.Steps) != 1 || !strings.Contains(p.Manifest, "kind: Database") {
		t.Fatalf("plan = %+v", p)
	}
	// Planning wrote nothing.
	var list cnpgv1.DatabaseList
	if err := h.c.List(context.Background(), &list); err != nil || len(list.Items) != 0 {
		t.Fatalf("databases after plan: %d, %v", len(list.Items), err)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var d cnpgv1.Database
	if err := h.c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: "pg-orders"}, &d); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.audit.String(), `kind=database.create`) || !strings.Contains(h.audit.String(), "applied") {
		t.Errorf("audit = %q", h.audit)
	}
	// A plan applies once.
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != http.StatusNotFound {
		t.Errorf("second apply: %d", w.Code)
	}

	// Drop needs the name typed back.
	w = h.do("POST", "/api/clusters/prod/db/pg/databases/plan", map[string]any{"action": "drop", "drop": map[string]any{"name": "orders"}})
	if w.Code != 200 {
		t.Fatalf("drop plan: %d %s", w.Code, w.Body)
	}
	p = decodeBody[planView](t, w)
	if !p.Destructive || p.Confirm != "orders" {
		t.Fatalf("drop plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "order"}); w.Code != http.StatusBadRequest {
		t.Fatalf("mistyped confirm: %d", w.Code)
	}
	if err := h.c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: "pg-orders"}, &d); err != nil {
		t.Fatalf("database gone after mistyped confirm: %v", err)
	}
	// A mistyped confirmation can be retried.
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "orders"}); w.Code != 200 {
		t.Fatalf("drop apply: %d %s", w.Code, w.Body)
	}
	if err := h.c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: "pg-orders"}, &d); err == nil {
		t.Fatal("database still there after drop")
	}
}

func TestPlanExpires(t *testing.T) {
	h := newHarness(t, pgCluster())
	w := h.do("POST", "/api/clusters/prod/db/pg/roles/plan", map[string]any{"action": "create", "create": map[string]any{"name": "reader", "noPassword": true}})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	h.now = h.now.Add(PlanTTL + time.Second)
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != http.StatusNotFound {
		t.Fatalf("expired apply: %d", w.Code)
	}
	if h.audit.Len() != 0 {
		t.Errorf("expired plan was audited: %q", h.audit)
	}
}

func TestPlanErrors(t *testing.T) {
	h := newHarness(t, pgCluster())
	// Bad input is refused before anything is planned.
	if w := h.do("POST", "/api/clusters/prod/db/pg/databases/plan", map[string]any{"action": "explode"}); w.Code != http.StatusBadRequest {
		t.Errorf("bad action: %d", w.Code)
	}
	if w := h.do("POST", "/api/clusters/prod/db/pg/databases/plan", map[string]any{"action": "create", "bogus": 1}); w.Code != http.StatusBadRequest {
		t.Errorf("unknown field: %d", w.Code)
	}
	// The core's validation comes back as 422 with its message.
	w := h.do("POST", "/api/clusters/prod/db/pg/restore/plan", map[string]any{"name": "pg"})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "already exists") {
		t.Errorf("restore over itself: %d %s", w.Code, w.Body)
	}
}

func TestRestorePlan(t *testing.T) {
	cl := pgCluster()
	tr := true
	cl.Spec.Plugins = []cnpgv1.PluginConfiguration{{Name: "barman-cloud.cloudnative-pg.io", IsWALArchiver: &tr, Parameters: map[string]string{"barmanObjectName": "s3"}}}
	h := newHarness(t, cl)
	w := h.do("POST", "/api/clusters/prod/db/pg/restore/plan", map[string]any{"name": "pg-pitr", "target": map[string]any{"time": "2026-12-20T10:00:00Z"}})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Confirm != "pg-pitr" || p.Kind != "restore" || !strings.Contains(p.Manifest, "recovery") {
		t.Fatalf("plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg-pitr"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var got cnpgv1.Cluster
	if err := h.c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: "pg-pitr"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Bootstrap == nil || got.Spec.Bootstrap.Recovery == nil {
		t.Fatalf("restored cluster has no recovery bootstrap: %+v", got.Spec.Bootstrap)
	}
}

func TestEvents(t *testing.T) {
	ev := func(name, kind, obj string, at time.Time) *corev1.Event {
		return &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Namespace: "db", Name: name},
			InvolvedObject: corev1.ObjectReference{Kind: kind, Name: obj, Namespace: "db"},
			Reason:         "R", Message: name, Type: "Normal", LastTimestamp: metav1.NewTime(at),
		}
	}
	h := newHarness(t, pgCluster(),
		ev("a", "Cluster", "pg", t0.Add(-time.Hour)),
		ev("b", "Pod", "pg-1", t0.Add(-time.Minute)),
		ev("c", "Pod", "other-1", t0),
		ev("d", "Cluster", "pgx", t0),
	)
	d := decodeBody[cluster.Detail](t, h.do("GET", "/api/clusters/prod/db/pg", nil))
	if len(d.Events) != 2 || d.Events[0].Message != "b" || d.Events[1].Message != "a" {
		t.Fatalf("events = %+v", d.Events)
	}
}
