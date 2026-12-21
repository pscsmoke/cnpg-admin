package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pscsmoke/cnpg-admin/internal/core/access"
	"github.com/pscsmoke/cnpg-admin/internal/core/alerts"
	"github.com/pscsmoke/cnpg-admin/internal/core/forecast"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

// collectors keeps one metrics collector, and so one history, per context
// and person: a collector reads with the clients it was made with and
// reuses recent readings, so in team mode it must never serve someone else.
type collectors struct {
	mu  sync.Mutex
	set map[string]*collectorEntry
	// access caches metricsAllowed answers, by context, person and namespace.
	access map[string]accessAnswer
}

type collectorEntry struct {
	col  *metrics.Collector
	used time.Time
}

// collectorIdle is how long an unused collector and its history are kept.
// The history itself covers an hour, so after that nothing is lost, and a
// person who signed out or left stops costing memory.
const collectorIdle = time.Hour

// metricsAccessTTL is how long an answer about a person's access to a
// namespace's metrics is reused, so a polling page does not ask the API
// server on every read.
const metricsAccessTTL = time.Minute

func (s *Server) collector(r *http.Request, c *kube.Clients) (*metrics.Collector, error) {
	key := c.Context + "\x00" + owner(r)
	s.metrics.mu.Lock()
	defer s.metrics.mu.Unlock()
	if s.metrics.set == nil {
		s.metrics.set = map[string]*collectorEntry{}
	}
	now := s.cfg.Now()
	for k, e := range s.metrics.set {
		if now.Sub(e.used) > collectorIdle {
			delete(s.metrics.set, k)
		}
	}
	if e, ok := s.metrics.set[key]; ok {
		e.used = now
		return e.col, nil
	}
	var col *metrics.Collector
	{
		var src metrics.Source = metrics.ProxySource{Kubernetes: c.Kubernetes}
		if s.cfg.MetricsSource != nil {
			var err error
			if src, err = s.cfg.MetricsSource(r.Context(), c); err != nil {
				return nil, err
			}
		}
		col = &metrics.Collector{Source: src, Client: c.Client, Store: &metrics.Store{}}
		s.metrics.set[key] = &collectorEntry{col: col, used: now}
	}
	return col, nil
}

// metricsAllowed checks, in team mode, that the person may read metrics in
// a namespace when they come from a query backend. The live exporter is
// read through the API server as the person, so Kubernetes already decides.
// A backend is read with the server's own credentials, so the server asks
// the same question itself: may this person "get" pods/proxy there?
func (s *Server) metricsAllowed(ctx context.Context, r *http.Request, c *kube.Clients, col *metrics.Collector, namespace string) error {
	if !s.team || col.Info().Kind == "exporter" {
		return nil
	}
	key := c.Context + "\x00" + owner(r) + "\x00" + namespace
	now := s.cfg.Now()
	s.metrics.mu.Lock()
	if s.metrics.access == nil {
		s.metrics.access = map[string]accessAnswer{}
	}
	for k, a := range s.metrics.access {
		if now.Sub(a.at) > metricsAccessTTL {
			delete(s.metrics.access, k)
		}
	}
	a, ok := s.metrics.access[key]
	s.metrics.mu.Unlock()
	if !ok {
		res := access.Review(ctx, c.Client, []access.Check{{Key: "metrics", Verb: "get", Resource: "pods/proxy", Namespace: namespace}})
		a = accessAnswer{allowed: res["metrics"].Allowed, at: now}
		s.metrics.mu.Lock()
		s.metrics.access[key] = a
		s.metrics.mu.Unlock()
	}
	if !a.allowed {
		return metrics.ErrDenied
	}
	return nil
}

type accessAnswer struct {
	allowed bool
	at      time.Time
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
	if err := s.metricsAllowed(ctx, r, c, col, ns); err != nil {
		metricsErr(w, err)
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
			var snap *metrics.Snapshot
			err := s.metricsAllowed(ctx, r, c, col, ns)
			if err == nil {
				snap, err = col.Collect(ctx, ns, name, now)
			}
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

// clusterForecast projects disk use from the metrics backend's history
// over ?window= (default 7 days, at most 31).
func (s *Server) clusterForecast(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	window := forecast.DefaultWindow
	if v := r.URL.Query().Get("window"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < forecast.MinSpan || d > maxWindow {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "window must be a duration from 6h to 744h, such as 168h"})
			return
		}
		window = d
	}
	ctx, cancel := context.WithTimeout(r.Context(), rangeTimeout)
	defer cancel()
	ns, name := r.PathValue("ns"), r.PathValue("name")
	col, err := s.collector(r, c)
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	if err := s.metricsAllowed(ctx, r, c, col, ns); err != nil {
		metricsErr(w, err)
		return
	}
	now := s.cfg.Now()
	hist, err := col.Range(ctx, ns, name, now.Add(-window), now, max(time.Hour, window/240))
	switch {
	case errors.Is(err, metrics.ErrNoRanges):
		writeJSON(w, http.StatusConflict, apiError{Error: "Forecasting needs history from a metrics backend (Prometheus, Azure Monitor or Amazon Managed Prometheus); start the server with --metrics-source.", Code: "noHistory"})
		return
	case err != nil:
		metricsErr(w, err)
		return
	}
	res, err := forecast.Compute(ns, name, hist, window, now)
	if errors.Is(err, forecast.ErrTooShort) {
		writeJSON(w, http.StatusConflict, apiError{Error: err.Error(), Code: "noHistory"})
		return
	}
	if err != nil {
		writeErr(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// alertsView is the CloudNativePG alerts of one context.
type alertsView struct {
	Context string         `json:"context"`
	Alerts  []alerts.Alert `json:"alerts"`
	// Hidden counts alerts in namespaces the person may not read metrics in
	// (team mode).
	Hidden int `json:"hidden,omitempty"`
}

// contextAlerts returns the alerts that fire or are pending in a context,
// from its metrics backend. ?namespace= keeps one namespace.
func (s *Server) contextAlerts(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	col, err := s.collector(r, c)
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	var nss []string
	if ns := r.URL.Query().Get("namespace"); ns != "" {
		nss = []string{ns}
	}
	as, err := alerts.Read(ctx, col.Source, nss)
	switch {
	case errors.Is(err, alerts.ErrNoBackend):
		writeJSON(w, http.StatusConflict, apiError{Error: "Alerts need a metrics backend whose rules write ALERTS (Prometheus or Amazon Managed Prometheus); start the server with --metrics-source.", Code: "noBackend"})
		return
	case err != nil:
		metricsErr(w, err)
		return
	}
	v := alertsView{Context: c.Context, Alerts: []alerts.Alert{}}
	allowed := map[string]bool{}
	for _, a := range as {
		ok, seen := allowed[a.Namespace]
		if !seen {
			ok = s.metricsAllowed(ctx, r, c, col, a.Namespace) == nil
			allowed[a.Namespace] = ok
		}
		if !ok {
			v.Hidden++
			continue
		}
		v.Alerts = append(v.Alerts, a)
	}
	writeJSON(w, http.StatusOK, v)
}
