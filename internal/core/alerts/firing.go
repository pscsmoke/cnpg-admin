package alerts

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

// Alert is one alert that fires (or is pending) for a CNPG cluster.
type Alert struct {
	Name      string            `json:"name"`
	State     string            `json:"state"`
	Severity  string            `json:"severity,omitempty"`
	Namespace string            `json:"namespace"`
	Cluster   string            `json:"cluster,omitempty"`
	Pod       string            `json:"pod,omitempty"`
	Since     *time.Time        `json:"since,omitempty"`
	Summary   string            `json:"summary,omitempty"`
	Check     string            `json:"check,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
}

// Key is the namespace/cluster an alert belongs to.
func (a Alert) Key() string { return a.Namespace + "/" + a.Cluster }

// ErrNoBackend is returned when metrics come from the live exporters,
// which know nothing about alerts.
var ErrNoBackend = errors.New("alerts need a metrics backend (--metrics-url or the settings file): the live exporters do not evaluate rules")

// Query is the PromQL that finds CloudNativePG alerts: the ones cnpg-admin
// writes (source="cnpg-admin") and CNPG's own sample alerts (CNPG...).
const Query = `ALERTS{source="cnpg-admin"} or ALERTS{alertname=~"CNPG.*"}`

// Read returns the firing and pending alerts, newest first within each
// cluster, critical first. namespaces, when set, keeps only those.
func Read(ctx context.Context, src metrics.Source, namespaces []string) ([]Alert, error) {
	q, ok := src.(metrics.AlertSource)
	if !ok {
		return nil, ErrNoBackend
	}
	raw, err := q.Alerts(ctx, Query)
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{}
	for _, n := range namespaces {
		keep[n] = true
	}
	out := make([]Alert, 0, len(raw))
	for _, r := range raw {
		a := fromLabels(r.Labels)
		if len(keep) > 0 && !keep[a.Namespace] {
			continue
		}
		if !r.ActiveAt.IsZero() {
			t := r.ActiveAt
			a.Since = &t
		}
		out = append(out, a)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Key() != out[j].Key() {
			return out[i].Key() < out[j].Key()
		}
		if rank(out[i]) != rank(out[j]) {
			return rank(out[i]) < rank(out[j])
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func rank(a Alert) int {
	r := 2
	switch a.Severity {
	case string(Critical):
		r = 0
	case string(Warning):
		r = 1
	}
	if a.State != "firing" {
		r += 3
	}
	return r
}

var podCluster = regexp.MustCompile(`^(.+)-[0-9]+$`)

// fromLabels reads an ALERTS series' labels. The cluster comes from
// cnpg_cluster (cnpg-admin's rules), else cluster, else the pod name.
func fromLabels(l map[string]string) Alert {
	a := Alert{Name: l["alertname"], State: l["alertstate"], Severity: l["severity"], Namespace: l["namespace"], Pod: l["pod"]}
	a.Cluster = l["cnpg_cluster"]
	if a.Cluster == "" {
		a.Cluster = l["cluster"]
	}
	if a.Cluster == "" {
		if m := podCluster.FindStringSubmatch(a.Pod); m != nil {
			a.Cluster = m[1]
		}
	}
	if r, ok := Lookup(a.Name); ok {
		a.Check = strings.NewReplacer("CLUSTER", orWord(a.Cluster, "CLUSTER"), "NAMESPACE", orWord(a.Namespace, "NAMESPACE")).Replace(r.Check)
		a.Summary = summary(r.Summary, l)
	}
	a.Labels = map[string]string{}
	for k, v := range l {
		switch k {
		case "alertname", "alertstate", "severity", "namespace", "pod", "cnpg_cluster", "__name__", "source":
		default:
			a.Labels[k] = v
		}
	}
	if len(a.Labels) == 0 {
		a.Labels = nil
	}
	return a
}

func orWord(s, w string) string {
	if s == "" {
		return w
	}
	return s
}

var labelRef = regexp.MustCompile(`\{\{ \$labels\.([a-zA-Z_][a-zA-Z0-9_]*) \}\}`)

// summary fills the label references of a rule's summary; a value
// reference (only in annotations) is dropped with its formatting.
func summary(tmpl string, l map[string]string) string {
	s := labelRef.ReplaceAllStringFunc(tmpl, func(m string) string {
		return l[labelRef.FindStringSubmatch(m)[1]]
	})
	s = regexp.MustCompile(`\s*\{\{ \$value[^}]*\}\}`).ReplaceAllString(s, "")
	return strings.Join(strings.Fields(s), " ")
}

// ByCluster groups alerts by namespace/cluster.
func ByCluster(as []Alert) map[string][]Alert {
	out := map[string][]Alert{}
	for _, a := range as {
		out[a.Key()] = append(out[a.Key()], a)
	}
	return out
}

// Count is a short tally for the fleet view.
type Count struct {
	Critical int `json:"critical"`
	Warning  int `json:"warning"`
	Other    int `json:"other"`
	Pending  int `json:"pending"`
}

// Tally counts alerts by severity; pending ones only in Pending.
func Tally(as []Alert) Count {
	var c Count
	for _, a := range as {
		switch {
		case a.State != "firing":
			c.Pending++
		case a.Severity == string(Critical):
			c.Critical++
		case a.Severity == string(Warning):
			c.Warning++
		default:
			c.Other++
		}
	}
	return c
}
