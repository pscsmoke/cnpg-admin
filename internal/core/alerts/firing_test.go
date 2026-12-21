package alerts

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

type fakeAlerts struct{ series []metrics.AlertSeries }

func (fakeAlerts) Read(context.Context, metrics.Target) (metrics.Raw, error) { return nil, nil }
func (f fakeAlerts) Alerts(context.Context, string) ([]metrics.AlertSeries, error) {
	return f.series, nil
}

func TestRead(t *testing.T) {
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	src := fakeAlerts{series: []metrics.AlertSeries{
		{Labels: map[string]string{"alertname": "CNPGReplicationLagHigh", "alertstate": "firing", "severity": "warning", "namespace": "db", "pod": "pg-2", "cnpg_cluster": "pg", "source": "cnpg-admin"}, ActiveAt: at},
		{Labels: map[string]string{"alertname": "CNPGVolumeFull", "alertstate": "firing", "severity": "critical", "namespace": "db", "cnpg_cluster": "pg", "persistentvolumeclaim": "pg-1-wal"}},
		{Labels: map[string]string{"alertname": "CNPGClusterHACritical", "alertstate": "pending", "severity": "critical", "namespace": "db", "pod": "other-1"}},
		{Labels: map[string]string{"alertname": "CNPGInstanceDown", "alertstate": "firing", "severity": "critical", "namespace": "skip", "pod": "x-1"}},
	}}
	as, err := Read(context.Background(), src, []string{"db"})
	if err != nil {
		t.Fatal(err)
	}
	if len(as) != 3 {
		t.Fatalf("alerts = %+v", as)
	}
	if as[0].Cluster != "other" || as[0].State != "pending" {
		t.Fatalf("first = %+v", as[0])
	}
	if as[1].Name != "CNPGVolumeFull" || as[1].Summary != "Volume pg-1-wal is full" || as[1].Check != "cnpg-admin cluster forecast pg -n db" || as[1].Labels["persistentvolumeclaim"] != "pg-1-wal" {
		t.Fatalf("critical first within a cluster: %+v", as[1])
	}
	if as[2].Since == nil || !as[2].Since.Equal(at) || as[2].Summary != "Standby pg-2 is behind" {
		t.Fatalf("lag = %+v", as[2])
	}
	c := Tally(as)
	if c.Critical != 1 || c.Warning != 1 || c.Pending != 1 {
		t.Fatalf("tally = %+v", c)
	}
	if len(ByCluster(as)["db/pg"]) != 2 {
		t.Fatal("by cluster")
	}
	if _, err := Read(context.Background(), metrics.ProxySource{}, nil); !errors.Is(err, ErrNoBackend) {
		t.Fatalf("exporter: %v", err)
	}
}
