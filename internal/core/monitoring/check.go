package monitoring

import (
	"context"
	"fmt"

	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

// InstanceCheck says what a metrics source has for one instance.
type InstanceCheck struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	Pod       string `json:"pod"`
	// Found: the source has cnpg_collector_up for the pod. Up: its value
	// says PostgreSQL answered the exporter.
	Found bool `json:"found"`
	Up    bool `json:"up"`
	// Volume: the source has kubelet volume stats for the pod's volumes.
	// Always false for the live exporter, which does not serve them.
	Volume bool   `json:"volume"`
	Error  string `json:"error,omitempty"`
}

// Report is the result of a check.
type Report struct {
	Source    metrics.SourceInfo `json:"source"`
	Instances []InstanceCheck    `json:"instances"`
	// OK: every instance was found.
	OK    bool     `json:"ok"`
	Hints []string `json:"hints"`
}

// Check reads each cluster's instances from a metrics source, the way
// cnpg-admin's metrics views do, and reports what is missing.
func Check(ctx context.Context, src metrics.Source, clusters []Cluster) Report {
	r := Report{Source: metrics.Describe(src), OK: true, Hints: []string{}, Instances: []InstanceCheck{}}
	backend := r.Source.Kind != "exporter"
	var missing, noVolume, failed int
	for _, c := range clusters {
		if len(c.Instances) == 0 {
			r.Hints = append(r.Hints, fmt.Sprintf("Cluster %s/%s has no instances yet.", c.Namespace, c.Name))
			continue
		}
		targets := make([]metrics.Target, len(c.Instances))
		for i, pod := range c.Instances {
			targets[i] = metrics.Target{Namespace: c.Namespace, Pod: pod, TLS: c.TLS}
		}
		raws := map[string]metrics.Raw{}
		errs := map[string]error{}
		if b, ok := src.(metrics.BatchSource); ok {
			all, err := b.ReadAll(ctx, targets)
			if err != nil {
				for _, t := range targets {
					errs[t.Pod] = err
				}
			}
			raws = all
		} else {
			for _, t := range targets {
				raw, err := src.Read(ctx, t)
				if err != nil {
					errs[t.Pod] = err
					continue
				}
				raws[t.Pod] = raw
			}
		}
		for _, pod := range c.Instances {
			ic := InstanceCheck{Namespace: c.Namespace, Cluster: c.Name, Pod: pod}
			if err := errs[pod]; err != nil {
				ic.Error = err.Error()
				failed++
			}
			raw := raws[pod]
			if up := raw["cnpg_collector_up"]; len(up) > 0 {
				ic.Found = true
				v, _ := raw.Max("cnpg_collector_up", nil)
				ic.Up = v > 0
			}
			ic.Volume = len(raw[metrics.VolumeUsed]) > 0
			if !ic.Found {
				missing++
				r.OK = false
			} else if backend && !ic.Volume {
				noVolume++
			}
			r.Instances = append(r.Instances, ic)
		}
	}
	if missing > 0 && failed == 0 && backend {
		r.Hints = append(r.Hints, "The backend answered but has no cnpg_collector_up for these pods. Check that metrics arrive (query cnpg_collector_up in the backend) and that they carry the pod's namespace and name in the labels cnpg-admin reads (namespace and pod unless namespaceLabel and podLabel say otherwise). cnpg-admin monitoring setup writes a configuration that adds them.")
	}
	if failed > 0 && !backend {
		r.Hints = append(r.Hints, "Reading the exporters through the API server needs get on pods/proxy, and the instances must be running.")
	}
	if noVolume > 0 {
		r.Hints = append(r.Hints, "No kubelet volume stats for some instances, so the Volume used signal is left out. kube-prometheus-stack collects them; with the OTel Collector, add --volume-stats.")
	}
	if len(r.Instances) == 0 {
		r.OK = false
	}
	return r
}
