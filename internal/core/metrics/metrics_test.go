package metrics

import (
	"context"
	"errors"
	"math"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func load(t *testing.T, name string) Raw {
	t.Helper()
	fh, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	r, err := Parse(fh)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestGaugesPrimary(t *testing.T) {
	g := gauges(load(t, "primary.txt"), "primary")
	want := map[Signal]float64{
		Up:                1,
		Connections:       41,
		ConnectionsPct:    41,
		LagBytes:          16 << 20,
		ArchiveFailing:    0,
		WALReady:          1,
		WALBytes:          201326592,
		DatabaseBytes:     1073741824 + 7.5e6,
		SlotRetainedBytes: 2 << 30, // debezium is inactive; the HA slot is active
		MaxTxSeconds:      12.5,
		XIDAge:            1.2e8,
		CheckpointsReqPct: 10,
	}
	for s, v := range want {
		if got, ok := g[s]; !ok || !near(got, v) {
			t.Errorf("%s = %v (present %v), want %v", s, got, ok, v)
		}
	}
	if _, ok := g[LagSeconds]; ok {
		t.Error("a primary has no replica lag signal")
	}
}

func TestGaugesReplicaAndDown(t *testing.T) {
	g := gauges(load(t, "replica.txt"), "replica")
	if g[LagSeconds] != 45 {
		t.Errorf("lag = %v", g[LagSeconds])
	}
	if _, ok := g[ArchiveFailing]; ok {
		t.Error("archiving is a primary signal")
	}
	g = gauges(load(t, "down.txt"), "primary")
	if len(g) != 1 || g[Up] != 0 {
		t.Errorf("down instance: %v", g)
	}
}

func TestArchiveFailing(t *testing.T) {
	r := Raw{
		mUp:           {{Value: 1}},
		mSinceArchive: {{Value: 600}},
		mSinceFailure: {{Value: 30}},
	}
	if gauges(r, "primary")[ArchiveFailing] != 1 {
		t.Error("a failure newer than the last success is failing")
	}
	r[mSinceFailure] = []Series{{Value: 900}}
	if gauges(r, "primary")[ArchiveFailing] != 0 {
		t.Error("an old failure followed by success is not failing")
	}
}

func TestRates(t *testing.T) {
	a := Counters{Commits: 1000, Rollbacks: 10, BlksHit: 900, BlksRead: 100, Deadlocks: 1, TempBytes: 0, ok: true}
	b := Counters{Commits: 1590, Rollbacks: 20, BlksHit: 1880, BlksRead: 120, Deadlocks: 2, TempBytes: 3000, ok: true}
	r := rates(a, b, 30)
	if !near(r[TPS], 20) || !near(r[CacheHitPct], 98) || !near(r[DeadlocksPerMin], 2) || !near(r[TempBytesPerSec], 100) {
		t.Errorf("rates = %v", r)
	}
	b.Commits = 10 // stats reset
	if _, ok := rates(a, b, 30)[TPS]; ok {
		t.Error("a counter that went down gives no rate")
	}
}

func TestGrade(t *testing.T) {
	d, _ := Lookup(CacheHitPct)
	if d.Grade(90) != Warning || d.Grade(99) != OK {
		t.Error("cache hit grades low values")
	}
	d, _ = Lookup(DeadlocksPerMin)
	if d.Grade(0) != OK || d.Grade(0.5) != Warning {
		t.Error("any deadlock warns")
	}
	d, _ = Lookup(Up)
	if d.Grade(0) != Critical || d.Grade(1) != OK {
		t.Error("down is critical")
	}
}

// fileSource serves testdata by pod and counts reads.
type fileSource struct {
	t     *testing.T
	files map[string]string
	errs  map[string]error
	reads atomic.Int32
	bump  float64
}

func (f *fileSource) Read(_ context.Context, tg Target) (Raw, error) {
	f.reads.Add(1)
	if err := f.errs[tg.Pod]; err != nil {
		return nil, err
	}
	r := load(f.t, f.files[tg.Pod])
	for i := range r[mCommits] {
		r[mCommits][i].Value += f.bump
	}
	return r, nil
}

func testCluster() *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-main"},
		Status: cnpgv1.ClusterStatus{
			InstanceNames:  []string{"pg-main-2", "pg-main-1"},
			CurrentPrimary: "pg-main-1",
		},
	}
}

func newCollector(t *testing.T, src Source) *Collector {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(testCluster()).Build()
	return &Collector{Source: src, Client: c, Store: &Store{}}
}

func TestCollect(t *testing.T) {
	src := &fileSource{t: t, files: map[string]string{"pg-main-1": "primary.txt", "pg-main-2": "replica.txt"}}
	c := newCollector(t, src)
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	s, err := c.Collect(ctx, "db", "pg-main", t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Instances) != 2 || s.Instances[0].Pod != "pg-main-1" || s.Instances[0].Role != "primary" || s.Instances[1].Role != "replica" {
		t.Fatalf("instances = %+v", s.Instances)
	}
	if _, ok := s.Values[TPS]; ok {
		t.Error("no TPS from one sample")
	}
	if s.Values[Connections] != 44 { // additive: 41 + 3
		t.Errorf("connections = %v", s.Values[Connections])
	}
	if s.Level != Warning { // 2 GiB held by an inactive slot; lag 45s
		t.Errorf("level = %v", s.Level)
	}
	if len(s.Findings) != 2 || s.Findings[0].Signal != SlotRetainedBytes || s.Findings[1].Signal != LagSeconds {
		t.Errorf("findings = %+v", s.Findings)
	}

	// Within MinInterval the snapshot is reused.
	if s2, _ := c.Collect(ctx, "db", "pg-main", t0.Add(5*time.Second)); s2 != s || src.reads.Load() != 2 {
		t.Error("a fresh snapshot is reused")
	}
	// 15s later: read again, but still inside the 30s exporter cache, so no rate.
	src.bump = 300
	s, _ = c.Collect(ctx, "db", "pg-main", t0.Add(15*time.Second))
	if _, ok := s.Values[TPS]; ok {
		t.Error("no rate inside the exporter cache TTL")
	}
	src.bump = 600
	s, _ = c.Collect(ctx, "db", "pg-main", t0.Add(30*time.Second))
	if !near(s.Instances[0].Values[TPS], 40) { // +600 on each of two databases over 30s
		t.Errorf("primary TPS = %v", s.Instances[0].Values[TPS])
	}
	if pts := c.Store.Series(Key("db", "pg-main"), Connections, time.Time{}); len(pts) != 3 {
		t.Errorf("history = %d points", len(pts))
	}
}

func TestCollectDenied(t *testing.T) {
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "pods/proxy"}, "x", errors.New("no"))
	src := &fileSource{t: t, errs: map[string]error{"pg-main-1": forbidden, "pg-main-2": forbidden}}
	c := newCollector(t, src)
	if _, err := c.Collect(context.Background(), "db", "pg-main", time.Now()); !errors.Is(err, ErrDenied) {
		t.Fatalf("err = %v", err)
	}
	src.errs["pg-main-2"] = nil
	src.files = map[string]string{"pg-main-2": "replica.txt"}
	s, err := c.Collect(context.Background(), "db", "pg-main", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if s.Level != Critical || !strings.Contains(s.Findings[0].Message, "unreadable") {
		t.Errorf("one unreadable instance is critical: %+v", s.Findings)
	}
}

func TestFormat(t *testing.T) {
	cases := map[string]string{
		Format(UnitBytes, 2<<30):  "2.0 GiB",
		Format(UnitSeconds, 45):   "45s",
		Format(UnitSeconds, 5400): "1.5h",
		Format(UnitPercent, 41.4): "41%",
		Format(UnitPerSec, 19.25): "19.2/s",
		Format(UnitCount, 1.2e8):  "120.0M",
		Format(UnitBool, 1):       "yes",
		Format(UnitBytesPS, 100):  "100 B/s",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
