package metrics

import (
	"context"
	"errors"
	"testing"
	"time"
)

// backendSource plays a query backend: every pod's commits grow by 30/s.
type backendSource struct{ t *testing.T }

func (b backendSource) raw(pod string, at time.Time) Raw {
	r := load(b.t, map[string]string{"pg-main-1": "primary.txt", "pg-main-2": "replica.txt"}[pod])
	r[mCommits] = []Series{{Labels: map[string]string{"datname": "app"}, Value: float64(at.Unix()) * 30}}
	return r
}

func (b backendSource) Read(context.Context, Target) (Raw, error) { return nil, errors.New("unused") }

func (b backendSource) ReadAll(_ context.Context, ts []Target) (map[string]Raw, error) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	out := map[string]Raw{}
	for _, t := range ts {
		out[t.Pod] = b.raw(t.Pod, now)
	}
	return out, nil
}

func (b backendSource) ReadRange(_ context.Context, ts []Target, start, end time.Time, step time.Duration) ([]RangeSample, error) {
	var out []RangeSample
	for at := start; !at.After(end); at = at.Add(step) {
		s := RangeSample{At: at, Pods: map[string]Raw{}}
		for _, t := range ts {
			s.Pods[t.Pod] = b.raw(t.Pod, at)
		}
		out = append(out, s)
	}
	return out, nil
}

func (backendSource) Describe() SourceInfo { return SourceInfo{Kind: "prometheus", Ranges: true} }

func TestCollectorWithBackend(t *testing.T) {
	c := newCollector(t, backendSource{t})
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s, err := c.Collect(context.Background(), "db", "pg-main", now)
	if err != nil {
		t.Fatal(err)
	}
	// The first read already has rates, from a reading two minutes back.
	if v := s.Instances[0].Values[TPS]; !near(v, 30) {
		t.Errorf("first-read TPS = %v", v)
	}
	if s.Source.Kind != "prometheus" {
		t.Errorf("source = %+v", s.Source)
	}
	hist, err := c.Range(context.Background(), "db", "pg-main", now.Add(-time.Hour), now, StepFor(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 121 || hist[0].At != now.Add(-time.Hour) { // 30s steps
		t.Fatalf("history = %d points from %v", len(hist), hist[0].At)
	}
	if _, ok := hist[0].Values[TPS]; ok {
		t.Error("the first step has no earlier reading")
	}
	if v := hist[10].Values[TPS]; !near(v, 60) { // two instances at 30/s each
		t.Errorf("cluster TPS = %v", v)
	}
	if got := Spark(hist, TPS, 40); len([]rune(got)) != 40 {
		t.Errorf("spark = %q", got)
	}
	if _, err := newCollector(t, &fileSource{t: t}).Range(context.Background(), "db", "pg-main", now.Add(-time.Hour), now, time.Minute); !errors.Is(err, ErrNoRanges) {
		t.Errorf("exporter range: %v", err)
	}
}
