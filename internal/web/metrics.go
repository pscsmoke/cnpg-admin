package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

// collectors keeps one metrics collector, and so one history, per context
// and person: a collector reads with the clients it was made with and
// reuses recent readings, so in team mode it must never serve someone else.
type collectors struct {
	mu  sync.Mutex
	set map[string]*metrics.Collector
}

func (s *Server) collector(r *http.Request, c *kube.Clients) (*metrics.Collector, error) {
	key := c.Context + "\x00" + owner(r)
	s.metrics.mu.Lock()
	defer s.metrics.mu.Unlock()
	if s.metrics.set == nil {
		s.metrics.set = map[string]*metrics.Collector{}
	}
	col, ok := s.metrics.set[key]
	if !ok {
		var src metrics.Source = metrics.ProxySource{Kubernetes: c.Kubernetes}
		if s.cfg.MetricsSource != nil {
			var err error
			if src, err = s.cfg.MetricsSource(r.Context(), c); err != nil {
				return nil, err
			}
		}
		col = &metrics.Collector{Source: src, Client: c.Client, Store: &metrics.Store{}}
		s.metrics.set[key] = col
	}
	return col, nil
}

// rangeTimeout bounds a request that reads history from a backend.
const rangeTimeout = 60 * time.Second

// maxWindow bounds a history read.
const maxWindow = 31 * 24 * time.Hour

// historyPoint is one snapshot reduced to its values, for charts.
type historyPoint struct {
	At        time.Time                             `json:"at"`
	Values    map[metrics.Signal]float64            `json:"values"`
	Instances map[string]map[metrics.Signal]float64 `json:"instances"`
}

func history(list []*metrics.Snapshot) []historyPoint {
	out := make([]historyPoint, 0, len(list))
	for _, s := range list {
		p := historyPoint{At: s.At, Values: s.Values, Instances: map[string]map[metrics.Signal]float64{}}
		for _, in := range s.Instances {
			p.Instances[in.Pod] = in.Values
		}
		out = append(out, p)
	}
	return out
}

// clusterMetrics reads one cluster now (or reuses a reading from the last
// few seconds) and returns it with the history after ?since.
func (s *Server) clusterMetrics(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	var since time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "since must be an RFC 3339 time"})
			return
		}
		since = t
	}
	var window time.Duration
	if v := r.URL.Query().Get("window"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 || d > maxWindow {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "window must be a duration up to 744h, such as 6h"})
			return
		}
		window = d
	}
	ctx, cancel := readCtx(r)
	if window > 0 {
		cancel()
		ctx, cancel = context.WithTimeout(r.Context(), rangeTimeout)
	}
	defer cancel()
	ns, name := r.PathValue("ns"), r.PathValue("name")
	col, err := s.collector(r, c)
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	now := s.cfg.Now()
	snap, err := col.Collect(ctx, ns, name, now)
	if err != nil {
		metricsErr(w, err)
		return
	}
	// With a query backend and a window, history comes from its
	// retention; otherwise from what this process has read.
	var hist []*metrics.Snapshot
	if info := col.Info(); window > 0 && info.Ranges {
		if hist, err = col.Range(ctx, ns, name, now.Add(-window), now, metrics.StepFor(window)); err != nil {
			writeErr(w, err, http.StatusBadGateway)
			return
		}
	} else {
		hist = col.Store.Since(metrics.Key(ns, name), since)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"definitions": metrics.Definitions,
		"snapshot":    snap,
		"source":      col.Info(),
		"history":     history(hist),
	})
}

func metricsErr(w http.ResponseWriter, err error) {
	if errors.Is(err, metrics.ErrDenied) {
		writeJSON(w, http.StatusForbidden, apiError{Error: err.Error(), Code: "forbidden"})
		return
	}
	writeErr(w, err, http.StatusBadGateway)
}

// fleetMetric is one cluster in the fleet view: its grade, headline
// values and the last hour of a few signals for sparklines.
type fleetMetric struct {
	Level    metrics.Level                 `json:"level"`
	Values   map[metrics.Signal]float64    `json:"values,omitempty"`
	Findings []metrics.Finding             `json:"findings,omitempty"`
	Spark    map[metrics.Signal][]*float64 `json:"spark,omitempty"`
	Error    string                        `json:"error,omitempty"`
	Code     string                        `json:"code,omitempty"`
}

// sparkSignals are the fleet view's sparklines.
var sparkSignals = []metrics.Signal{metrics.LagSeconds, metrics.ConnectionsPct, metrics.TPS}

// maxFleetClusters bounds one fleet request.
const maxFleetClusters = 200

// fleetMetrics reads several clusters of one context: ?cluster=ns/name, repeated.
func (s *Server) fleetMetrics(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	keys := r.URL.Query()["cluster"]
	if len(keys) > maxFleetClusters {
		writeJSON(w, http.StatusBadRequest, apiError{Error: fmt.Sprintf("at most %d clusters per request", maxFleetClusters)})
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	col, err := s.collector(r, c)
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	now := s.cfg.Now()
	out := make(map[string]fleetMetric, len(keys))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for _, key := range keys {
		ns, name, found := strings.Cut(key, "/")
		if !found || ns == "" || name == "" {
			writeJSON(w, http.StatusBadRequest, apiError{Error: fmt.Sprintf("cluster %q must be namespace/name", key)})
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			fm := fleetMetric{}
			snap, err := col.Collect(ctx, ns, name, now)
			if err != nil {
				fm.Level, fm.Error = metrics.Unknown, err.Error()
				if errors.Is(err, metrics.ErrDenied) {
					fm.Code = "forbidden"
				}
			} else {
				fm.Level, fm.Values, fm.Findings = snap.Level, snap.Values, snap.Findings
				fm.Spark = map[metrics.Signal][]*float64{}
				hist := col.Store.Since(key, now.Add(-time.Hour))
				for _, sig := range sparkSignals {
					pts := make([]*float64, len(hist))
					for i, h := range hist {
						if v, ok := h.Values[sig]; ok {
							pts[i] = &v
						}
					}
					fm.Spark[sig] = pts
				}
			}
			mu.Lock()
			out[key] = fm
			mu.Unlock()
		}()
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, map[string]any{"at": now, "clusters": out})
}
