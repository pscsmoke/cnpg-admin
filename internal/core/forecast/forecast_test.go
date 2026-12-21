package forecast

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

var t0 = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)

func history(days int, perDay map[string]float64, start map[string]float64) []*metrics.Snapshot {
	var out []*metrics.Snapshot
	for h := 0; h <= days*24; h += 6 {
		x := float64(h) / 24
		s := &metrics.Snapshot{At: t0.Add(time.Duration(h) * time.Hour), Values: map[metrics.Signal]float64{
			metrics.DatabaseBytes: 10e9 + x*1e9, metrics.WALBytes: 1e9,
		}}
		for pod, rate := range perDay {
			s.Instances = append(s.Instances, metrics.Instance{Pod: pod, Role: "replica", Values: map[metrics.Signal]float64{metrics.DiskUsedPct: start[pod] + rate*x}})
		}
		out = append(out, s)
	}
	return out
}

func TestCompute(t *testing.T) {
	hist := history(7, map[string]float64{"pg-1": 2, "pg-2": 0, "pg-3": 5}, map[string]float64{"pg-1": 40, "pg-2": 50, "pg-3": 30})
	now := t0.Add(7 * 24 * time.Hour)
	r, err := Compute("db", "pg", hist, DefaultWindow, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Volumes) != 3 {
		t.Fatalf("volumes = %+v", r.Volumes)
	}
	v1, v2, v3 := r.Volumes[0], r.Volumes[1], r.Volumes[2]
	if math.Abs(v1.UsedPct.Now-54) > 0.01 || math.Abs(*v1.DaysUntilFull-23) > 0.01 || v1.Level != metrics.Warning || v1.UsedPct.Fit < 0.99 {
		t.Errorf("pg-1 = %+v days %v", v1.UsedPct, *v1.DaysUntilFull)
	}
	if v2.DaysUntilFull != nil || v2.Level != metrics.OK {
		t.Errorf("pg-2 = %+v", v2)
	}
	if math.Abs(*v3.DaysUntilFull-7) > 0.01 || v3.Level != metrics.Critical {
		t.Errorf("pg-3 = %+v", v3)
	}
	if r.Level != metrics.Critical || math.Abs(*r.Soonest-7) > 0.01 {
		t.Errorf("result = %+v", r)
	}
	if r.Database == nil || math.Abs(r.Database.PerDay-1e9) > 1 || math.Abs(r.Database.In30Days-47e9) > 1e3 {
		t.Errorf("database = %+v", r.Database)
	}
	if r.WAL == nil || r.WAL.PerDay != 0 {
		t.Errorf("wal = %+v", r.WAL)
	}
}

func TestTooShort(t *testing.T) {
	hist := history(0, map[string]float64{"pg-1": 1}, map[string]float64{"pg-1": 10})
	if _, err := Compute("db", "pg", hist, DefaultWindow, t0); !errors.Is(err, ErrTooShort) {
		t.Fatalf("err = %v", err)
	}
}
