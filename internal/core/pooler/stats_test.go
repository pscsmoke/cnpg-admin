package pooler

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

// fakeSource serves the exporter sample from the CNPG docs, plus an app pool.
type fakeSource struct {
	raw  metrics.Raw
	fail map[string]bool
	mu   sync.Mutex
	seen []metrics.Target
}

func (f *fakeSource) Read(_ context.Context, t metrics.Target) (metrics.Raw, error) {
	f.mu.Lock()
	f.seen = append(f.seen, t)
	f.mu.Unlock()
	if f.fail[t.Pod] {
		return nil, errors.New("proxy error")
	}
	return f.raw, nil
}

func sample(t *testing.T) metrics.Raw {
	t.Helper()
	fh, err := os.Open("testdata/pgbouncer-metrics.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	raw, err := metrics.Parse(fh)
	if err != nil {
		t.Fatal(err)
	}
	pool := map[string]string{"database": "app", "user": "app"}
	db := map[string]string{"database": "app"}
	for name, v := range map[string]float64{
		"cnpg_pgbouncer_pools_cl_active": 18, "cnpg_pgbouncer_pools_cl_waiting": 3,
		"cnpg_pgbouncer_pools_sv_active": 18, "cnpg_pgbouncer_pools_sv_idle": 2,
		"cnpg_pgbouncer_pools_maxwait": 1, "cnpg_pgbouncer_pools_maxwait_us": 500000,
	} {
		raw[name] = append(raw[name], metrics.Series{Labels: pool, Value: v})
	}
	for name, v := range map[string]float64{
		"cnpg_pgbouncer_stats_avg_query_count": 120, "cnpg_pgbouncer_stats_avg_xact_count": 60,
		"cnpg_pgbouncer_stats_avg_query_time": 4000, "cnpg_pgbouncer_stats_avg_wait_time": 2000,
	} {
		raw[name] = append(raw[name], metrics.Series{Labels: db, Value: v})
	}
	return raw
}

func TestReadStats(t *testing.T) {
	ctx := context.Background()
	po := &cnpgv1.Pooler{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-rw"},
		Spec: cnpgv1.PoolerSpec{Cluster: cnpgv1.LocalObjectReference{Name: "pg"}, Type: "rw",
			PgBouncer: &cnpgv1.PgBouncerSpec{PoolMode: "transaction", Parameters: map[string]string{"default_pool_size": "10"}}},
	}
	pod := func(name string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, Labels: map[string]string{PoolerLabel: "pg-rw"}},
			Status:     corev1.PodStatus{Phase: phase, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
		}
	}
	other := pod("other-1", corev1.PodRunning)
	other.Labels[PoolerLabel] = "other"
	c := testClient(t, po, pod("pg-rw-a", corev1.PodRunning), pod("pg-rw-b", corev1.PodRunning), pod("pg-rw-c", corev1.PodPending), other)
	src := &fakeSource{raw: sample(t), fail: map[string]bool{"pg-rw-b": true}}

	s, err := ReadStats(ctx, c, src, "db", "pg-rw", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(src.seen) != 2 || src.seen[0].Port != metrics.PoolerPort {
		t.Fatalf("read %+v", src.seen)
	}
	if len(s.Pods) != 3 || s.Pods[1].Error == "" || !strings.Contains(s.Pods[2].Error, "Pending") || s.Pods[0].Clients != 1 || s.Pods[0].Waiting != 3 {
		t.Fatalf("pods = %+v", s.Pods)
	}
	if len(s.Pools) != 1 || s.Pools[0].Database != "app" || s.Pools[0].ClientsActive != 18 || s.Total.MaxWait != 1.5 {
		t.Fatalf("pools = %+v total %+v", s.Pools, s.Total)
	}
	if len(s.Databases) != 1 || s.Databases[0].QPS != 120 || s.Databases[0].AvgQuery != 4 || s.Databases[0].AvgWait != 2 {
		t.Fatalf("databases = %+v", s.Databases)
	}
	all := strings.Join(s.Warnings, "\n")
	for _, want := range []string{"Only 1 of 3", "3 clients are waiting", "uses all 10 server connections"} {
		if !strings.Contains(all, want) {
			t.Errorf("warnings lack %q:\n%s", want, all)
		}
	}
	if s.PoolSize != 10 || s.MaxClients != 100 || s.PoolMode != "transaction" {
		t.Errorf("settings = %d %d %s", s.PoolSize, s.MaxClients, s.PoolMode)
	}
}
