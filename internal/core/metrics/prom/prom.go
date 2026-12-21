// Package prom reads CNPG metrics from a Prometheus-compatible query API:
// Prometheus itself (or Thanos, Mimir, VictoriaMetrics), Azure Monitor
// managed Prometheus (AKS) and Amazon Managed Service for Prometheus (EKS).
// Whatever ships the exporter's metrics there, Prometheus scraping a
// PodMonitor or an OpenTelemetry Collector remote-writing them, the query
// side is the same API; only sign-in differs.
//
// Every query names exactly one metric (Azure requires it); ratios and
// rates are computed by package metrics, the same way as for the live
// exporter.
package prom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

// Backend types.
const (
	Prometheus = "prometheus"
	Azure      = "azure"
	AWS        = "aws"
)

// Config describes one backend.
type Config struct {
	// Type is prometheus, azure or aws; empty detects it from the URL.
	Type string `json:"type,omitempty"`
	// URL is the query endpoint, without /api/v1: for Azure the
	// workspace's query endpoint, for AWS .../workspaces/<id>.
	URL string `json:"url"`
	// Prometheus sign-in: a bearer token (or a file holding one), or basic auth.
	BearerToken     string `json:"bearerToken,omitempty"`
	BearerTokenFile string `json:"bearerTokenFile,omitempty"`
	Username        string `json:"username,omitempty"`
	Password        string `json:"password,omitempty"`
	PasswordFile    string `json:"passwordFile,omitempty"`
	// Region is the AWS region; empty reads it from the URL.
	Region string `json:"region,omitempty"`
	// NamespaceLabel and PodLabel name the labels that carry the pod's
	// namespace and name; OTel pipelines sometimes rename them (for
	// example to k8s_namespace_name and k8s_pod_name). Defaults:
	// namespace and pod.
	NamespaceLabel string `json:"namespaceLabel,omitempty"`
	PodLabel       string `json:"podLabel,omitempty"`
	// Selector is extra label matchers added to every query, such as
	// cluster="prod-eu" when one backend holds several Kubernetes clusters.
	Selector string `json:"selector,omitempty"`
	// Timeout bounds one query; 0 means 15 seconds.
	Timeout time.Duration `json:"timeout,omitempty"`
}

var (
	azureHost = regexp.MustCompile(`(?i)\.prometheus\.monitor\.azure\.(com|cn|us)$`)
	awsHost   = regexp.MustCompile(`(?i)^aps-workspaces\.([a-z0-9-]+)\.amazonaws\.com(\.cn)?$`)
	labelName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

// Detect returns the backend type a URL points at.
func Detect(u *url.URL) string {
	switch {
	case azureHost.MatchString(u.Hostname()):
		return Azure
	case awsHost.MatchString(u.Hostname()):
		return AWS
	}
	return Prometheus
}

// Source is a metrics.Source over a query API.
type Source struct {
	cfg    Config
	base   *url.URL
	client *http.Client
	auth   authorizer
}

// New checks a config and prepares its sign-in. Cloud credentials come
// from the standard chains: az login, workload or managed identity for
// Azure; profiles, SSO, IRSA or pod identity for AWS.
func New(ctx context.Context, cfg Config) (*Source, error) {
	u, err := url.Parse(strings.TrimSuffix(cfg.URL, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("metrics backend URL %q must be an http(s) URL", cfg.URL)
	}
	u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), "/api/v1")
	if cfg.Type == "" {
		cfg.Type = Detect(u)
	}
	if cfg.NamespaceLabel == "" {
		cfg.NamespaceLabel = "namespace"
	}
	if cfg.PodLabel == "" {
		cfg.PodLabel = "pod"
	}
	for _, l := range []string{cfg.NamespaceLabel, cfg.PodLabel} {
		if !labelName.MatchString(l) {
			return nil, fmt.Errorf("%q is not a valid label name", l)
		}
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 15 * time.Second
	}
	s := &Source{cfg: cfg, base: u, client: &http.Client{Timeout: cfg.Timeout}}
	switch cfg.Type {
	case Prometheus:
		s.auth, err = staticAuth(cfg)
	case Azure:
		s.auth, err = azureAuth()
	case AWS:
		region := cfg.Region
		if region == "" {
			if m := awsHost.FindStringSubmatch(u.Hostname()); m != nil {
				region = m[1]
			}
		}
		if region == "" {
			return nil, errors.New("aws metrics backend needs a region")
		}
		s.auth, err = awsAuth(ctx, region)
	default:
		return nil, fmt.Errorf("unknown metrics backend type %q (want prometheus, azure or aws)", cfg.Type)
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Describe implements metrics.Describer.
func (s *Source) Describe() metrics.SourceInfo {
	u := *s.base
	u.User = nil
	return metrics.SourceInfo{Kind: s.cfg.Type, URL: u.String(), Ranges: true}
}

// Read implements metrics.Source for one instance.
func (s *Source) Read(ctx context.Context, t metrics.Target) (metrics.Raw, error) {
	all, err := s.ReadAll(ctx, []metrics.Target{t})
	if err != nil {
		return nil, err
	}
	if len(all[t.Pod]) == 0 {
		return nil, fmt.Errorf("no metrics for %s in the %s backend", t.Pod, s.cfg.Type)
	}
	return all[t.Pod], nil
}

// ReadAll implements metrics.BatchSource: one instant query per metric
// name covers every instance.
func (s *Source) ReadAll(ctx context.Context, targets []metrics.Target) (map[string]metrics.Raw, error) {
	if len(targets) == 0 {
		return map[string]metrics.Raw{}, nil
	}
	at := time.Now()
	samples, err := s.fetch(ctx, targets, func(ctx context.Context, q string) ([]series, error) {
		return s.instant(ctx, q, at)
	})
	if err != nil {
		return nil, err
	}
	out := map[string]metrics.Raw{}
	for _, smp := range samples {
		for pod, raw := range smp.Pods {
			out[pod] = raw
		}
	}
	return out, nil
}

// ReadRange implements metrics.RangeSource.
func (s *Source) ReadRange(ctx context.Context, targets []metrics.Target, start, end time.Time, step time.Duration) ([]metrics.RangeSample, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	return s.fetch(ctx, targets, func(ctx context.Context, q string) ([]series, error) {
		return s.rangeQuery(ctx, q, start, end, step)
	})
}

// series is one result series: its labels and its points.
type series struct {
	labels map[string]string
	points []point
}

type point struct {
	at time.Time
	v  float64
}

// metricQuery is one query and the name its results are stored under.
type metricQuery struct {
	name     string
	query    string
	fallback string // tried when query returns nothing
	pvc      bool   // kubelet volume stats, keyed by PVC rather than pod
}

func (s *Source) queries(targets []metrics.Target) []metricQuery {
	ns := targets[0].Namespace
	pods := make([]string, len(targets))
	for i, t := range targets {
		pods[i] = regexp.QuoteMeta(t.Pod)
	}
	podRe := strings.Join(pods, "|")
	match := fmt.Sprintf(`%s=%q,%s=~%q`, s.cfg.NamespaceLabel, ns, s.cfg.PodLabel, podRe)
	if s.cfg.Selector != "" {
		match += "," + s.cfg.Selector
	}
	var out []metricQuery
	for _, name := range metrics.MetricNames() {
		q := metricQuery{name: name, query: name + "{" + match + "}"}
		// OpenTelemetry's Prometheus exporters add _total to counters.
		if !strings.HasSuffix(name, "_total") {
			q.fallback = name + "_total{" + match + "}"
		}
		out = append(out, q)
	}
	// CNPG names an instance's PVCs <pod>, <pod>-wal and <pod>-tbs-<name>.
	pvc := fmt.Sprintf(`%s=%q,persistentvolumeclaim=~"(%s)(-wal|-tbs-.+)?"`, s.cfg.NamespaceLabel, ns, podRe)
	if s.cfg.Selector != "" {
		pvc += "," + s.cfg.Selector
	}
	out = append(out,
		metricQuery{name: metrics.VolumeUsed, query: "kubelet_volume_stats_used_bytes{" + pvc + "}", pvc: true},
		metricQuery{name: metrics.VolumeCapacity, query: "kubelet_volume_stats_capacity_bytes{" + pvc + "}", pvc: true},
	)
	return out
}

// fetch runs every metric query and regroups the results by time and pod.
func (s *Source) fetch(ctx context.Context, targets []metrics.Target, run func(context.Context, string) ([]series, error)) ([]metrics.RangeSample, error) {
	queries := s.queries(targets)
	pods := map[string]bool{}
	for _, t := range targets {
		pods[t.Pod] = true
	}
	results := make([][]series, len(queries))
	errs := make([]error, len(queries))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i, q := range queries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			res, err := run(ctx, q.query)
			if err == nil && len(res) == 0 && q.fallback != "" {
				res, err = run(ctx, q.fallback)
			}
			results[i], errs[i] = res, err
		}()
	}
	wg.Wait()
	// The exporter's own metrics must answer; the rest may be missing
	// (custom or disabled queries, no kubelet stats).
	for i, q := range queries {
		if errs[i] != nil && (q.name == metrics.MetricNames()[0] || errors.Is(errs[i], errAuth)) {
			return nil, errs[i]
		}
	}
	byTime := map[int64]map[string]metrics.Raw{}
	for i, q := range queries {
		for _, sr := range results[i] {
			pod := sr.labels[s.cfg.PodLabel]
			labels := map[string]string{}
			for k, v := range sr.labels {
				if k != "__name__" {
					labels[k] = v
				}
			}
			if q.pvc {
				claim := sr.labels["persistentvolumeclaim"]
				pod = podOfPVC(claim, pods)
				labels = map[string]string{"pvc": claim}
			}
			if !pods[pod] {
				continue
			}
			for _, p := range sr.points {
				ts := p.at.Unix()
				if byTime[ts] == nil {
					byTime[ts] = map[string]metrics.Raw{}
				}
				if byTime[ts][pod] == nil {
					byTime[ts][pod] = metrics.Raw{}
				}
				byTime[ts][pod][q.name] = append(byTime[ts][pod][q.name], metrics.Series{Labels: labels, Value: p.v})
			}
		}
	}
	times := make([]int64, 0, len(byTime))
	for ts := range byTime {
		times = append(times, ts)
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	out := make([]metrics.RangeSample, 0, len(times))
	for _, ts := range times {
		out = append(out, metrics.RangeSample{At: time.Unix(ts, 0).UTC(), Pods: byTime[ts]})
	}
	return out, nil
}

func podOfPVC(claim string, pods map[string]bool) string {
	if pods[claim] {
		return claim
	}
	if p, ok := strings.CutSuffix(claim, "-wal"); ok && pods[p] {
		return p
	}
	if i := strings.Index(claim, "-tbs-"); i > 0 && pods[claim[:i]] {
		return claim[:i]
	}
	return ""
}

func (s *Source) instant(ctx context.Context, q string, at time.Time) ([]series, error) {
	v := url.Values{"query": {q}, "time": {strconv.FormatInt(at.Unix(), 10)}}
	return s.call(ctx, "query", v)
}

func (s *Source) rangeQuery(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]series, error) {
	v := url.Values{
		"query": {q},
		"start": {strconv.FormatInt(start.Unix(), 10)},
		"end":   {strconv.FormatInt(end.Unix(), 10)},
		"step":  {strconv.FormatInt(int64(step.Seconds()), 10)},
	}
	return s.call(ctx, "query_range", v)
}

var errAuth = errors.New("the metrics backend refused the credentials")

// maxResponse bounds one query response.
const maxResponse = 64 << 20

func (s *Source) call(ctx context.Context, endpoint string, v url.Values) ([]series, error) {
	u := *s.base
	u.Path += "/api/v1/" + endpoint
	u.RawQuery = v.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if err := s.auth.authorize(ctx, req); err != nil {
		return nil, fmt.Errorf("signing in to the %s metrics backend: %w", s.cfg.Type, err)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("querying the %s metrics backend: %w", s.cfg.Type, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	if err != nil {
		return nil, fmt.Errorf("querying the %s metrics backend: %w", s.cfg.Type, err)
	}
	var r struct {
		Status    string `json:"status"`
		ErrorType string `json:"errorType"`
		Error     string `json:"error"`
		Data      struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  []any             `json:"value"`
				Values [][]any           `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	jerr := json.Unmarshal(body, &r)
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%w (HTTP %d): %s", errAuth, res.StatusCode, snippet(body))
	}
	if res.StatusCode != http.StatusOK || jerr != nil || r.Status != "success" {
		msg := r.Error
		if msg == "" {
			msg = snippet(body)
		}
		return nil, fmt.Errorf("the %s metrics backend answered HTTP %d: %s", s.cfg.Type, res.StatusCode, msg)
	}
	out := make([]series, 0, len(r.Data.Result))
	for _, item := range r.Data.Result {
		sr := series{labels: item.Metric}
		pairs := item.Values
		if item.Value != nil {
			pairs = [][]any{item.Value}
		}
		for _, p := range pairs {
			if pt, ok := parsePoint(p); ok {
				sr.points = append(sr.points, pt)
			}
		}
		out = append(out, sr)
	}
	return out, nil
}

func parsePoint(p []any) (point, bool) {
	if len(p) != 2 {
		return point{}, false
	}
	ts, ok := p[0].(float64)
	str, ok2 := p[1].(string)
	if !ok || !ok2 {
		return point{}, false
	}
	v, err := strconv.ParseFloat(str, 64)
	if err != nil {
		return point{}, false
	}
	sec := int64(ts)
	return point{at: time.Unix(sec, int64((ts-float64(sec))*1e9)).UTC(), v: v}, true
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

// Alerts implements metrics.AlertSource. It reads the ALERTS series the
// query matches, and ALERTS_FOR_STATE for when each became active (rule
// evaluators that do not write it leave the time empty).
func (s *Source) Alerts(ctx context.Context, query string) ([]metrics.AlertSeries, error) {
	now := time.Now()
	res, err := s.instant(ctx, query, now)
	if err != nil {
		return nil, err
	}
	since := map[string]time.Time{}
	forQ := strings.ReplaceAll(query, "ALERTS{", "ALERTS_FOR_STATE{")
	if fs, err := s.instant(ctx, forQ, now); err == nil {
		for _, f := range fs {
			if len(f.points) > 0 && f.points[0].v > 0 {
				since[alertKey(f.labels)] = time.Unix(int64(f.points[0].v), 0)
			}
		}
	}
	out := make([]metrics.AlertSeries, 0, len(res))
	for _, r := range res {
		delete(r.labels, "__name__")
		out = append(out, metrics.AlertSeries{Labels: r.labels, ActiveAt: since[alertKey(r.labels)]})
	}
	return out, nil
}

// alertKey identifies an alert across ALERTS and ALERTS_FOR_STATE, which
// differ only in alertstate and the metric name.
func alertKey(l map[string]string) string {
	keys := make([]string, 0, len(l))
	for k := range l {
		if k != "alertstate" && k != "__name__" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "=" + l[k] + "\x00")
	}
	return b.String()
}
