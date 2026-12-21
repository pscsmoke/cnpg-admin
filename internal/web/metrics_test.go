package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

// testMetrics serves the core's exporter fixtures: pg-1 is the primary.
type testMetrics struct{ h *harness }

func (m testMetrics) Read(_ context.Context, t metrics.Target) (metrics.Raw, error) {
	if m.h.metricsErr != nil {
		return nil, m.h.metricsErr
	}
	file := "replica.txt"
	if t.Pod == "pg-1" {
		file = "primary.txt"
	}
	fh, err := os.Open("../core/metrics/testdata/" + file)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	return metrics.Parse(fh)
}

type clusterMetricsBody struct {
	Definitions []metrics.Definition `json:"definitions"`
	Snapshot    metrics.Snapshot     `json:"snapshot"`
	Source      metrics.SourceInfo   `json:"source"`
	History     []historyPoint       `json:"history"`
}

func TestClusterMetrics(t *testing.T) {
	h := newHarness(t, pgCluster())
	w := h.do("GET", "/api/clusters/prod/db/pg/metrics", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	body := decodeBody[clusterMetricsBody](t, w)
	if len(body.Definitions) == 0 || len(body.Snapshot.Instances) != 2 || len(body.History) != 1 {
		t.Fatalf("body = %+v", body)
	}
	if body.Snapshot.Level != metrics.Warning || body.History[0].Instances["pg-2"][metrics.LagSeconds] != 45 {
		t.Errorf("snapshot = %+v", body.Snapshot)
	}

	h.now = t0.Add(time.Minute)
	w = h.do("GET", "/api/clusters/prod/db/pg/metrics?since="+t0.Format(time.RFC3339Nano), nil)
	body = decodeBody[clusterMetricsBody](t, w)
	if len(body.History) != 1 || !body.History[0].At.Equal(h.now) {
		t.Errorf("since returns only newer points: %+v", body.History)
	}

	if w := h.do("GET", "/api/clusters/prod/db/pg/metrics?window=1000h", nil); w.Code != http.StatusBadRequest {
		t.Errorf("a window past 31 days: %d", w.Code)
	}
	// The live exporter keeps no history, so a window reads from memory.
	if w := h.do("GET", "/api/clusters/prod/db/pg/metrics?window=24h", nil); w.Code != http.StatusOK || decodeBody[clusterMetricsBody](t, w).Source.Ranges {
		t.Errorf("window on the exporter: %d %s", w.Code, w.Body)
	}

	h.metricsErr = apierrors.NewForbidden(schema.GroupResource{Resource: "pods/proxy"}, "pg-1", errors.New("no"))
	h.now = t0.Add(2 * time.Minute)
	if w := h.do("GET", "/api/clusters/prod/db/pg/metrics", nil); w.Code != http.StatusForbidden {
		t.Errorf("denied: %d %s", w.Code, w.Body)
	}
}

func TestFleetMetrics(t *testing.T) {
	h := newHarness(t, pgCluster())
	w := h.do("GET", "/api/contexts/prod/metrics?cluster=db/pg&cluster=db/missing", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	body := decodeBody[struct {
		Clusters map[string]fleetMetric `json:"clusters"`
	}](t, w)
	pg := body.Clusters["db/pg"]
	if pg.Level != metrics.Warning || pg.Values[metrics.Connections] != 44 || len(pg.Spark[metrics.LagSeconds]) != 1 {
		t.Errorf("db/pg = %+v", pg)
	}
	if body.Clusters["db/missing"].Error == "" {
		t.Error("a missing cluster reports an error")
	}
	if w := h.do("GET", "/api/contexts/prod/metrics?cluster=nope", nil); w.Code != http.StatusBadRequest {
		t.Errorf("bad key: %d", w.Code)
	}
}

func TestClusterForecastNeedsHistory(t *testing.T) {
	h := newHarness(t, pgCluster())
	w := h.do("GET", "/api/clusters/prod/db/pg/forecast", nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "noHistory") {
		t.Fatalf("forecast without a backend: %d %s", w.Code, w.Body)
	}
	if w := h.do("GET", "/api/clusters/prod/db/pg/forecast?window=1h", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("short window: %d", w.Code)
	}
}

func (m testMetrics) Alerts(context.Context, string) ([]metrics.AlertSeries, error) {
	return m.h.alerts, nil
}

func TestContextAlerts(t *testing.T) {
	h := newHarness(t, pgCluster())
	h.alerts = []metrics.AlertSeries{
		{Labels: map[string]string{"alertname": "CNPGVolumeFull", "alertstate": "firing", "severity": "critical", "namespace": "db", "cnpg_cluster": "pg", "persistentvolumeclaim": "pg-1"}, ActiveAt: t0.Add(-time.Hour)},
		{Labels: map[string]string{"alertname": "CNPGLongTransaction", "alertstate": "pending", "severity": "warning", "namespace": "other", "pod": "x-1"}},
	}
	w := h.do("GET", "/api/contexts/prod/alerts", nil)
	v := decodeBody[alertsView](t, w)
	if w.Code != http.StatusOK || len(v.Alerts) != 2 || v.Alerts[0].Cluster != "pg" || v.Alerts[0].Check != "cnpg-admin cluster forecast pg -n db" {
		t.Fatalf("alerts: %d %s", w.Code, w.Body)
	}
	w = h.do("GET", "/api/v1/contexts/prod/alerts?namespace=db", nil)
	if v := decodeBody[alertsView](t, w); w.Code != http.StatusOK || len(v.Alerts) != 1 {
		t.Fatalf("namespace: %d %s", w.Code, w.Body)
	}
}
