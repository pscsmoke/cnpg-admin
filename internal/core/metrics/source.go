// Package metrics reads the Prometheus metrics that every CloudNativePG
// instance exports on port 9187 and turns them into the handful of signals
// an operator acts on: replication lag, connections, TPS, WAL archiving,
// slots, long transactions, wraparound and so on.
//
// Raw metrics come from a Source. The first one, ProxySource, reads each
// pod's exporter live through the Kubernetes API server's pod proxy, so it
// needs nothing installed in the cluster, only "get" on pods/proxy. A query
// backend (Prometheus, Azure Monitor managed Prometheus, Amazon Managed
// Prometheus) implements the same interface. Signals, thresholds and rates
// are computed here from raw metric names, one name at a time, so every
// source shares the same logic.
package metrics

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"k8s.io/client-go/kubernetes"
)

// Port is the CNPG instance exporter's port.
const Port = 9187

// Target is one instance to read.
type Target struct {
	Namespace string `json:"namespace"`
	Pod       string `json:"pod"`
	// TLS is true when the cluster serves metrics over HTTPS
	// (.spec.monitoring.tls.enabled).
	TLS bool `json:"tls,omitempty"`
	// Port is the exporter's port; 0 means the instance exporter's (9187).
	// PgBouncer pods of a Pooler export on PoolerPort.
	Port int `json:"port,omitempty"`
}

// PoolerPort is the PgBouncer exporter's port in a Pooler's pods.
const PoolerPort = 9127

// Series is one time series' current value.
type Series struct {
	Labels map[string]string
	Value  float64
}

// Raw is one instance's metrics, by metric name.
type Raw map[string][]Series

// Source reads one instance's raw metrics.
type Source interface {
	Read(ctx context.Context, t Target) (Raw, error)
}

// ProxySource reads the exporter through the API server's pod proxy:
// GET /api/v1/namespaces/{ns}/pods/{[https:]pod:9187}/proxy/metrics.
type ProxySource struct {
	Kubernetes kubernetes.Interface
	// Timeout bounds one read; 0 means 10 seconds.
	Timeout time.Duration
}

// maxBody bounds one exporter response. A cluster with many databases and
// custom queries can export a lot, but not this much.
const maxBody = 32 << 20

// Read implements Source.
func (p ProxySource) Read(ctx context.Context, t Target) (Raw, error) {
	timeout := p.Timeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	port := t.Port
	if port == 0 {
		port = Port
	}
	name := fmt.Sprintf("%s:%d", t.Pod, port)
	if t.TLS {
		name = "https:" + name
	}
	rc, err := p.Kubernetes.CoreV1().RESTClient().Get().
		Namespace(t.Namespace).Resource("pods").Name(name).
		SubResource("proxy").Suffix("metrics").Stream(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading metrics of %s: %w", t.Pod, err)
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, maxBody))
	if err != nil {
		return nil, fmt.Errorf("reading metrics of %s: %w", t.Pod, err)
	}
	return Parse(bytes.NewReader(body))
}

// Parse reads the Prometheus text exposition format.
func Parse(r io.Reader) (Raw, error) {
	p := expfmt.NewTextParser(model.UTF8Validation)
	fams, err := p.TextToMetricFamilies(r)
	if err != nil {
		return nil, fmt.Errorf("parsing metrics: %w", err)
	}
	out := make(Raw, len(fams))
	for name, f := range fams {
		for _, m := range f.GetMetric() {
			v, ok := value(f.GetType(), m)
			if !ok {
				continue
			}
			labels := make(map[string]string, len(m.GetLabel()))
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			out[name] = append(out[name], Series{Labels: labels, Value: v})
		}
	}
	return out, nil
}

func value(t dto.MetricType, m *dto.Metric) (float64, bool) {
	switch t {
	case dto.MetricType_COUNTER:
		return m.GetCounter().GetValue(), true
	case dto.MetricType_GAUGE:
		return m.GetGauge().GetValue(), true
	case dto.MetricType_UNTYPED:
		return m.GetUntyped().GetValue(), true
	}
	return 0, false // histograms and summaries carry nothing we chart
}

// Sum adds every series of a metric whose labels match; ok is false when
// the metric has no such series.
func (r Raw) Sum(name string, match map[string]string) (float64, bool) {
	var sum float64
	found := false
	for _, s := range r[name] {
		if matches(s.Labels, match) && !math.IsNaN(s.Value) {
			sum += s.Value
			found = true
		}
	}
	return sum, found
}

// Max is the largest value of a metric whose labels match.
func (r Raw) Max(name string, match map[string]string) (float64, bool) {
	best := math.Inf(-1)
	found := false
	for _, s := range r[name] {
		if matches(s.Labels, match) && !math.IsNaN(s.Value) && s.Value > best {
			best = s.Value
			found = true
		}
	}
	return best, found
}

func matches(labels, match map[string]string) bool {
	for k, v := range match {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// BatchSource reads every instance of a cluster in one call, as a query
// backend does. The result is keyed by pod; a pod missing from it has no
// data.
type BatchSource interface {
	ReadAll(ctx context.Context, targets []Target) (map[string]Raw, error)
}

// RangeSource reads raw metrics over a time range, so history can come
// from a backend's retention instead of this process's memory.
type RangeSource interface {
	ReadRange(ctx context.Context, targets []Target, start, end time.Time, step time.Duration) ([]RangeSample, error)
}

// RangeSample is every instance's raw metrics at one step.
type RangeSample struct {
	At   time.Time
	Pods map[string]Raw
}

// SourceInfo says where metrics come from, for the interfaces to show.
type SourceInfo struct {
	// Kind is "exporter" (live pod proxy), "prometheus", "azure" or "aws".
	Kind string `json:"kind"`
	URL  string `json:"url,omitempty"`
	// Ranges is true when history can be read for any window.
	Ranges bool `json:"ranges"`
}

// Describer is implemented by sources that say what they are.
type Describer interface{ Describe() SourceInfo }

// Describe says where a source reads from.
func Describe(s Source) SourceInfo { return describe(s) }

func describe(s Source) SourceInfo {
	if d, ok := s.(Describer); ok {
		return d.Describe()
	}
	return SourceInfo{Kind: "exporter"}
}

// Describe implements Describer.
func (ProxySource) Describe() SourceInfo { return SourceInfo{Kind: "exporter"} }

// AlertSource is a query backend that can also list alerts: the ALERTS
// series a Prometheus-compatible rule evaluator writes.
type AlertSource interface {
	Alerts(ctx context.Context, query string) ([]AlertSeries, error)
}

// AlertSeries is one ALERTS series: its labels (alertname, alertstate and
// the rule's labels) and, when known, when it became active.
type AlertSeries struct {
	Labels   map[string]string
	ActiveAt time.Time
}
