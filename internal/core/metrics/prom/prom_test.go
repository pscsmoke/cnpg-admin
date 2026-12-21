package prom

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

func fixture(t *testing.T, name string) metrics.Raw {
	t.Helper()
	fh, err := os.Open("../testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	r, err := metrics.Parse(fh)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// fakeProm answers instant and range queries from the exporter fixtures,
// the way an OTel pipeline stores them: counters get _total, and pods and
// namespaces arrive as k8s_pod_name and k8s_namespace_name.
type fakeProm struct {
	t       *testing.T
	pods    map[string]metrics.Raw
	mu      sync.Mutex
	queries []string
	auth    []string
}

func (f *fakeProm) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.queries = append(f.queries, r.URL.Path+" "+r.URL.Query().Get("query"))
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.mu.Unlock()
	q := r.URL.Query().Get("query")
	name, _, _ := strings.Cut(q, "{")
	if !strings.Contains(q, `k8s_namespace_name="db"`) || (!strings.HasPrefix(q, "kubelet_") && !strings.Contains(q, `k8s_pod_name=~"pg-1|pg-2"`)) {
		f.t.Errorf("query without the namespace and pod matchers: %s", q)
	}
	stored := func(n string) string {
		if strings.Contains(n, "xact_commit") {
			return n + "_total"
		}
		return n
	}
	var result []map[string]any
	add := func(labels map[string]string, v float64) {
		pt := func(ts int64) []any { return []any{float64(ts), strconv.FormatFloat(v, 'g', -1, 64)} }
		item := map[string]any{"metric": labels}
		if strings.HasSuffix(r.URL.Path, "query_range") {
			start, _ := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
			step, _ := strconv.ParseInt(r.URL.Query().Get("step"), 10, 64)
			item["values"] = [][]any{pt(start), pt(start + step), pt(start + 2*step)}
		} else {
			ts, _ := strconv.ParseInt(r.URL.Query().Get("time"), 10, 64)
			item["value"] = pt(ts)
		}
		result = append(result, item)
	}
	if name == "kubelet_volume_stats_used_bytes" || name == "kubelet_volume_stats_capacity_bytes" {
		v := map[string]float64{"kubelet_volume_stats_used_bytes": 17e9, "kubelet_volume_stats_capacity_bytes": 20e9}[name]
		add(map[string]string{"__name__": name, "k8s_namespace_name": "db", "persistentvolumeclaim": "pg-1-wal"}, v)
		add(map[string]string{"__name__": name, "k8s_namespace_name": "db", "persistentvolumeclaim": "other-1"}, v)
	}
	for pod, raw := range f.pods {
		for metric, list := range raw {
			if stored(metric) != name {
				continue
			}
			for _, s := range list {
				labels := map[string]string{"__name__": name, "k8s_pod_name": pod, "k8s_namespace_name": "db", "job": "otel"}
				for k, v := range s.Labels {
					labels[k] = v
				}
				add(labels, s.Value)
			}
		}
	}
	if result == nil {
		result = []map[string]any{}
	}
	rt := "vector"
	if strings.HasSuffix(r.URL.Path, "query_range") {
		rt = "matrix"
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": rt, "result": result}})
}

func newFake(t *testing.T) (*fakeProm, *httptest.Server) {
	f := &fakeProm{t: t, pods: map[string]metrics.Raw{"pg-1": fixture(t, "primary.txt"), "pg-2": fixture(t, "replica.txt")}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

var targets = []metrics.Target{{Namespace: "db", Pod: "pg-1"}, {Namespace: "db", Pod: "pg-2"}}

func TestReadAll(t *testing.T) {
	f, srv := newFake(t)
	s, err := New(context.Background(), Config{URL: srv.URL + "/prom/api/v1/", BearerToken: "tok", NamespaceLabel: "k8s_namespace_name", PodLabel: "k8s_pod_name"})
	if err != nil {
		t.Fatal(err)
	}
	if info := s.Describe(); info.Kind != Prometheus || !info.Ranges || info.URL != srv.URL+"/prom" {
		t.Errorf("describe = %+v", info)
	}
	all, err := s.ReadAll(context.Background(), targets)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := all["pg-2"].Max("cnpg_pg_replication_lag", nil); v != 45 {
		t.Errorf("replica lag = %v", v)
	}
	if v, ok := all["pg-1"].Sum("cnpg_pg_stat_database_xact_commit", nil); !ok || v != 105000 {
		t.Errorf("commits via the _total fallback = %v %v", v, ok)
	}
	if v, _ := all["pg-1"].Max(metrics.VolumeUsed, map[string]string{"pvc": "pg-1-wal"}); v != 17e9 {
		t.Errorf("volume used = %v", v)
	}
	if len(all["pg-1"][metrics.VolumeUsed]) != 1 {
		t.Error("another cluster's PVC leaked in")
	}
	for i, q := range f.queries {
		if !strings.HasPrefix(q, "/prom/api/v1/query ") {
			t.Errorf("query path %s", q)
		}
		if f.auth[i] != "Bearer tok" {
			t.Errorf("auth = %q", f.auth[i])
		}
	}
}

func TestCollectorOverBackend(t *testing.T) {
	_, srv := newFake(t)
	s, err := New(context.Background(), Config{URL: srv.URL, NamespaceLabel: "k8s_namespace_name", PodLabel: "k8s_pod_name"})
	if err != nil {
		t.Fatal(err)
	}
	end := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	samples, err := s.ReadRange(context.Background(), targets, end.Add(-2*time.Minute), end, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 3 || !samples[1].At.Equal(end.Add(-time.Minute)) || len(samples[0].Pods) != 2 {
		t.Fatalf("samples = %+v", samples)
	}
}

type fakeToken struct{}

func (fakeToken) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "entra", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func TestCloudAuth(t *testing.T) {
	r := httptest.NewRequest("GET", "https://ws.eastus.prometheus.monitor.azure.com/api/v1/query?query=x", nil)
	if err := tokenAuth(fakeToken{}).authorize(context.Background(), r); err != nil || r.Header.Get("Authorization") != "Bearer entra" {
		t.Errorf("azure: %v %q", err, r.Header.Get("Authorization"))
	}
	r = httptest.NewRequest("GET", "https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1/api/v1/query?query=x", nil)
	creds := credentials.NewStaticCredentialsProvider("AKID", "SECRET", "")
	if err := sigv4Auth(creds, "eu-west-1").authorize(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if a := r.Header.Get("Authorization"); !strings.HasPrefix(a, "AWS4-HMAC-SHA256 Credential=AKID/") || !strings.Contains(a, "/eu-west-1/aps/aws4_request") {
		t.Errorf("aws: %q", a)
	}
}

func TestDetect(t *testing.T) {
	for raw, want := range map[string]string{
		"https://k8s-ws-abcd.eastus.prometheus.monitor.azure.com":           Azure,
		"https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1234": AWS,
		"http://prometheus.monitoring.svc:9090":                             Prometheus,
	} {
		u, _ := url.Parse(raw)
		if got := Detect(u); got != want {
			t.Errorf("%s: %s, want %s", raw, got, want)
		}
	}
	if _, err := New(context.Background(), Config{URL: "ftp://x"}); err == nil {
		t.Error("ftp URL accepted")
	}
	if _, err := New(context.Background(), Config{URL: "http://x", PodLabel: "bad label"}); err == nil {
		t.Error("bad label accepted")
	}
}

func TestAlerts(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		queries = append(queries, q)
		l := map[string]string{"__name__": "ALERTS", "alertname": "CNPGInstanceDown", "namespace": "db", "pod": "pg-2", "severity": "critical"}
		v := "1"
		if strings.HasPrefix(q, "ALERTS_FOR_STATE") {
			l["__name__"], v = "ALERTS_FOR_STATE", "1766300000"
		} else {
			l["alertstate"] = "firing"
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector",
			"result": []any{map[string]any{"metric": l, "value": []any{1766300100.0, v}}}}})
	}))
	t.Cleanup(srv.Close)
	s, err := New(context.Background(), Config{URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	as, err := s.Alerts(context.Background(), `ALERTS{source="cnpg-admin"} or ALERTS{alertname=~"CNPG.*"}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(as) != 1 || as[0].Labels["alertstate"] != "firing" || as[0].Labels["__name__"] != "" || as[0].ActiveAt.Unix() != 1766300000 {
		t.Fatalf("alerts = %+v", as)
	}
	if len(queries) != 2 || queries[1] != `ALERTS_FOR_STATE{source="cnpg-admin"} or ALERTS_FOR_STATE{alertname=~"CNPG.*"}` {
		t.Fatalf("queries = %q", queries)
	}
}
