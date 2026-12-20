package metrics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Instance is one instance's reading.
type Instance struct {
	Pod   string `json:"pod"`
	Role  string `json:"role"`
	Error string `json:"error,omitempty"`
	// Values holds the signals that could be computed; a missing key
	// means unknown (not exported, or a rate with no earlier sample).
	Values   map[Signal]float64 `json:"values"`
	Levels   map[Signal]Level   `json:"levels"`
	Counters Counters           `json:"-"`
}

// Finding is one signal past a threshold, or one instance that could not
// be read.
type Finding struct {
	Signal  Signal  `json:"signal,omitempty"`
	Pod     string  `json:"pod"`
	Level   Level   `json:"level"`
	Value   float64 `json:"value,omitempty"`
	Message string  `json:"message"`
}

// Snapshot is one reading of every instance of a cluster.
type Snapshot struct {
	Namespace string     `json:"namespace"`
	Cluster   string     `json:"cluster"`
	At        time.Time  `json:"at"`
	Instances []Instance `json:"instances"`
	// Values is the cluster-wide value of each signal: the sum across
	// instances for additive signals, otherwise the worst instance.
	Values   map[Signal]float64 `json:"values"`
	Level    Level              `json:"level"`
	Findings []Finding          `json:"findings"`
}

// ErrDenied explains a refused read.
var ErrDenied = errors.New("reading metrics needs \"get\" on pods/proxy in the cluster's namespace")

// Collector reads clusters' metrics and keeps their history in a Store.
type Collector struct {
	Source Source
	Client client.Reader
	Store  *Store
	// MinInterval returns the last snapshot instead of reading again when
	// it is younger than this; 0 means 10 seconds. Several web tabs and
	// the fleet view then share one read.
	MinInterval time.Duration

	mu       sync.Mutex
	inflight map[string]*call
}

type call struct {
	done chan struct{}
	snap *Snapshot
	err  error
}

// Collect reads a cluster now, or returns a recent snapshot.
func (c *Collector) Collect(ctx context.Context, namespace, name string, now time.Time) (*Snapshot, error) {
	key := Key(namespace, name)
	min := c.MinInterval
	if min == 0 {
		min = 10 * time.Second
	}
	if last := c.Store.Latest(key); last != nil && now.Sub(last.At) < min {
		return last, nil
	}
	// One read per cluster at a time: later callers wait for it.
	c.mu.Lock()
	if c.inflight == nil {
		c.inflight = map[string]*call{}
	}
	if cl, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-cl.done:
			return cl.snap, cl.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	cl := &call{done: make(chan struct{})}
	c.inflight[key] = cl
	c.mu.Unlock()

	cl.snap, cl.err = c.read(ctx, namespace, name, now)
	if cl.err == nil {
		c.Store.Add(cl.snap)
	}
	c.mu.Lock()
	delete(c.inflight, key)
	c.mu.Unlock()
	close(cl.done)
	return cl.snap, cl.err
}

// DefaultTTL is CNPG's default metrics query cache (metricsQueriesTTL).
const DefaultTTL = 30 * time.Second

func (c *Collector) read(ctx context.Context, namespace, name string, now time.Time) (*Snapshot, error) {
	var cl cnpgv1.Cluster
	if err := c.Client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &cl); err != nil {
		return nil, fmt.Errorf("reading cluster %s/%s: %w", namespace, name, err)
	}
	tls := false
	ttl := DefaultTTL
	if m := cl.Spec.Monitoring; m != nil {
		tls = m.TLSConfig != nil && m.TLSConfig.Enabled
		if m.MetricsQueriesTTL != nil {
			ttl = m.MetricsQueriesTTL.Duration
		}
	}
	pods := append([]string(nil), cl.Status.InstanceNames...)
	sort.Strings(pods)
	if len(pods) == 0 {
		return nil, fmt.Errorf("cluster %s has no instances yet", name)
	}
	type result struct {
		raw Raw
		err error
	}
	results := make([]result, len(pods))
	var wg sync.WaitGroup
	for i, pod := range pods {
		wg.Add(1)
		go func() {
			defer wg.Done()
			raw, err := c.Source.Read(ctx, Target{Namespace: namespace, Pod: pod, TLS: tls})
			results[i] = result{raw, err}
		}()
	}
	wg.Wait()

	prev := c.Store.Before(Key(namespace, name), now.Add(-ttl))
	snap := &Snapshot{Namespace: namespace, Cluster: name, At: now, Findings: []Finding{}}
	denied := 0
	for i, pod := range pods {
		role := "replica"
		if pod == cl.Status.CurrentPrimary {
			role = "primary"
		}
		in := Instance{Pod: pod, Role: role, Values: map[Signal]float64{}, Levels: map[Signal]Level{}}
		if err := results[i].err; err != nil {
			if apierrors.IsForbidden(err) {
				denied++
			}
			in.Error = err.Error()
		} else {
			in.Values = gauges(results[i].raw, role)
			in.Counters = counters(results[i].raw)
			if prev != nil {
				if p := prev.instance(pod); p != nil {
					for s, v := range rates(p.Counters, in.Counters, now.Sub(prev.At).Seconds()) {
						in.Values[s] = v
					}
				}
			}
		}
		snap.Instances = append(snap.Instances, in)
	}
	if denied == len(pods) {
		return nil, ErrDenied
	}
	grade(snap)
	return snap, nil
}

func (s *Snapshot) instance(pod string) *Instance {
	for i := range s.Instances {
		if s.Instances[i].Pod == pod {
			return &s.Instances[i]
		}
	}
	return nil
}

// grade fills levels, cluster values and findings.
func grade(s *Snapshot) {
	s.Values = map[Signal]float64{}
	s.Level = OK
	for i := range s.Instances {
		in := &s.Instances[i]
		if in.Error != "" {
			s.Level = Worse(s.Level, Critical)
			s.Findings = append(s.Findings, Finding{Pod: in.Pod, Level: Critical, Message: "metrics unreadable: " + in.Error})
			continue
		}
		for _, d := range Definitions {
			v, ok := in.Values[d.Signal]
			if !ok {
				continue
			}
			l := d.Grade(v)
			in.Levels[d.Signal] = l
			if l == Warning || l == Critical {
				s.Level = Worse(s.Level, l)
				s.Findings = append(s.Findings, Finding{Signal: d.Signal, Pod: in.Pod, Level: l, Value: v,
					Message: d.Title + " " + Format(d.Unit, v)})
			}
		}
	}
	for _, d := range Definitions {
		agg, n := 0.0, 0
		for _, in := range s.Instances {
			v, ok := in.Values[d.Signal]
			if !ok {
				continue
			}
			switch {
			case n == 0:
				agg = v
			case d.Additive:
				agg += v
			case d.Below:
				agg = math.Min(agg, v)
			default:
				agg = math.Max(agg, v)
			}
			n++
		}
		if n > 0 {
			s.Values[d.Signal] = agg
		}
	}
	sort.SliceStable(s.Findings, func(i, j int) bool { return s.Findings[i].Level.Rank() > s.Findings[j].Level.Rank() })
}

// Format shows a value in its unit: 1.2 GiB, 45 s, 82%, 120/s.
func Format(u Unit, v float64) string {
	switch u {
	case UnitBool:
		if v >= 0.5 {
			return "yes"
		}
		return "no"
	case UnitPercent:
		return fmt.Sprintf("%.0f%%", v)
	case UnitPerSec:
		return trim(v) + "/s"
	case UnitPerMin:
		return trim(v) + "/min"
	case UnitSeconds:
		return seconds(v)
	case UnitBytes:
		return bytesString(v)
	case UnitBytesPS:
		return bytesString(v) + "/s"
	}
	return count(v)
}

func trim(v float64) string {
	switch {
	case v == 0:
		return "0"
	case v >= 100:
		return fmt.Sprintf("%.0f", v)
	case v >= 10:
		return fmt.Sprintf("%.1f", v)
	}
	return fmt.Sprintf("%.2f", v)
}

func count(v float64) string {
	switch a := math.Abs(v); {
	case a >= 1e9:
		return fmt.Sprintf("%.2fB", v/1e9)
	case a >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case a >= 1e4:
		return fmt.Sprintf("%.1fk", v/1e3)
	}
	return fmt.Sprintf("%.0f", v)
}

func seconds(v float64) string {
	switch {
	case v >= 86400:
		return fmt.Sprintf("%.1fd", v/86400)
	case v >= 3600:
		return fmt.Sprintf("%.1fh", v/3600)
	case v >= 60:
		return fmt.Sprintf("%.1fm", v/60)
	}
	return fmt.Sprintf("%.0fs", v)
}

func bytesString(v float64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f B", v)
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}
