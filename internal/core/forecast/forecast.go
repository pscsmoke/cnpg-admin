// Package forecast projects a cluster's disk use from its metrics history:
// a least-squares line through each instance's volume use, database size
// and WAL size, and the days until the fullest volume reaches 100%.
//
// History comes from a metrics backend's retention (Prometheus, Azure
// Monitor, Amazon Managed Prometheus); the live exporter keeps none.
package forecast

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

// Levels of a forecast, as in metrics.
const (
	WarnDays     = 30.0
	CriticalDays = 14.0
	// MinSpan is the least history a line is drawn through.
	MinSpan = 6 * time.Hour
	// DefaultWindow is how far back the forecast looks by default.
	DefaultWindow = 7 * 24 * time.Hour
)

// Trend is a straight line through one series.
type Trend struct {
	Now float64 `json:"now"`
	// PerDay is the slope; positive is growth.
	PerDay float64 `json:"perDay"`
	// In30Days and In90Days are the line's values then.
	In30Days float64 `json:"in30Days"`
	In90Days float64 `json:"in90Days"`
	// Fit is R², 0 to 1: how well a line describes the history.
	Fit    float64 `json:"fit"`
	Points int     `json:"points"`
}

// Volume is one instance's disk forecast.
type Volume struct {
	Pod     string `json:"pod"`
	Role    string `json:"role,omitempty"`
	UsedPct Trend  `json:"usedPct"`
	// DaysUntilFull is nil when use is flat or shrinking.
	DaysUntilFull *float64      `json:"daysUntilFull,omitempty"`
	FullAt        *time.Time    `json:"fullAt,omitempty"`
	Level         metrics.Level `json:"level"`
}

// Result is a cluster's forecast.
type Result struct {
	Namespace string    `json:"namespace"`
	Cluster   string    `json:"cluster"`
	At        time.Time `json:"at"`
	Window    string    `json:"window"`
	Volumes   []Volume  `json:"volumes"`
	// Database and WAL are bytes, cluster-wide (database size is the
	// primary's; WAL the largest instance's).
	Database *Trend `json:"database,omitempty"`
	WAL      *Trend `json:"wal,omitempty"`
	// Soonest is the fewest days until any volume fills, nil if none grows.
	Soonest *float64      `json:"soonest,omitempty"`
	Level   metrics.Level `json:"level"`
	Notes   []string      `json:"notes,omitempty"`
}

// ErrTooShort is returned when the history spans less than MinSpan.
var ErrTooShort = errors.New("not enough history to draw a trend: the metrics backend has less than 6 hours for this cluster")

// Compute builds the forecast from history, oldest first.
func Compute(namespace, cluster string, hist []*metrics.Snapshot, window time.Duration, now time.Time) (*Result, error) {
	var snaps []*metrics.Snapshot
	for _, s := range hist {
		if s != nil {
			snaps = append(snaps, s)
		}
	}
	if len(snaps) < 3 || snaps[len(snaps)-1].At.Sub(snaps[0].At) < MinSpan {
		return nil, ErrTooShort
	}
	res := &Result{Namespace: namespace, Cluster: cluster, At: now, Window: window.String(), Level: metrics.OK}

	type series struct {
		role   string
		points [][2]float64
	}
	pods := map[string]*series{}
	var db, wal [][2]float64
	t0 := snaps[0].At
	for _, s := range snaps {
		x := s.At.Sub(t0).Hours() / 24
		for _, in := range s.Instances {
			v, ok := in.Values[metrics.DiskUsedPct]
			if !ok {
				continue
			}
			p := pods[in.Pod]
			if p == nil {
				p = &series{}
				pods[in.Pod] = p
			}
			p.role = in.Role
			p.points = append(p.points, [2]float64{x, v})
		}
		if v, ok := s.Values[metrics.DatabaseBytes]; ok {
			db = append(db, [2]float64{x, v})
		}
		if v, ok := s.Values[metrics.WALBytes]; ok {
			wal = append(wal, [2]float64{x, v})
		}
	}
	xNow := now.Sub(t0).Hours() / 24
	names := make([]string, 0, len(pods))
	for n := range pods {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := pods[n]
		tr, ok := fit(p.points, xNow)
		if !ok {
			continue
		}
		v := Volume{Pod: n, Role: p.role, UsedPct: tr, Level: metrics.OK}
		if tr.PerDay > 0.001 && tr.Now < 100 {
			d := (100 - tr.Now) / tr.PerDay
			at := now.Add(time.Duration(d * 24 * float64(time.Hour)))
			v.DaysUntilFull, v.FullAt = &d, &at
			switch {
			case d < CriticalDays:
				v.Level = metrics.Critical
			case d < WarnDays:
				v.Level = metrics.Warning
			}
			if res.Soonest == nil || d < *res.Soonest {
				res.Soonest = &d
			}
		} else if tr.Now >= 100 {
			zero := 0.0
			v.DaysUntilFull, v.Level, res.Soonest = &zero, metrics.Critical, &zero
		}
		res.Level = metrics.Worse(res.Level, v.Level)
		res.Volumes = append(res.Volumes, v)
	}
	if tr, ok := fit(db, xNow); ok {
		res.Database = &tr
	}
	if tr, ok := fit(wal, xNow); ok {
		res.WAL = &tr
	}
	if len(res.Volumes) == 0 {
		res.Notes = append(res.Notes, "No volume use in the history: the backend needs the kubelet's kubelet_volume_stats_* metrics for the cluster's PVCs.")
	}
	for _, v := range res.Volumes {
		if v.UsedPct.Fit < 0.5 && v.DaysUntilFull != nil {
			res.Notes = append(res.Notes, fmt.Sprintf("%s: use does not grow steadily (fit %.2f), so its date is rough.", v.Pod, v.UsedPct.Fit))
		}
	}
	if res.WAL != nil && res.WAL.PerDay > 0 && res.WAL.Fit > 0.5 {
		res.Notes = append(res.Notes, "WAL on disk is growing: check archiving and inactive replication slots, which keep WAL until it fills the volume.")
	}
	return res, nil
}

// fit draws the least-squares line through points (x in days) and
// projects from the latest reading at its slope.
func fit(pts [][2]float64, xNow float64) (Trend, bool) {
	if len(pts) < 3 || pts[len(pts)-1][0]-pts[0][0] < MinSpan.Hours()/24 {
		return Trend{}, false
	}
	var sx, sy, sxx, sxy float64
	n := float64(len(pts))
	for _, p := range pts {
		sx += p[0]
		sy += p[1]
		sxx += p[0] * p[0]
		sxy += p[0] * p[1]
	}
	den := n*sxx - sx*sx
	if den == 0 {
		return Trend{}, false
	}
	slope := (n*sxy - sx*sy) / den
	icpt := (sy - slope*sx) / n
	mean := sy / n
	var ssTot, ssRes float64
	for _, p := range pts {
		e := p[1] - (icpt + slope*p[0])
		ssRes += e * e
		d := p[1] - mean
		ssTot += d * d
	}
	r2 := 1.0
	if ssTot > 0 {
		r2 = math.Max(0, 1-ssRes/ssTot)
	}
	// Project from the latest reading, at the line's pace.
	last := pts[len(pts)-1]
	cur := last[1] + slope*math.Max(0, xNow-last[0])
	_ = icpt
	return Trend{Now: cur, PerDay: slope, In30Days: cur + 30*slope, In90Days: cur + 90*slope, Fit: r2, Points: len(pts)}, true
}
