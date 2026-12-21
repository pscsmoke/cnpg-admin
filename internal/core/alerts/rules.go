// Package alerts writes Prometheus alert rules for CloudNativePG clusters
// and reads back the alerts that fire.
//
// The rules use the metrics every CNPG instance exports (port 9187) and the
// kubelet's volume stats, with the namespace and pod labels a Prometheus
// Operator PodMonitor adds. Every rule is scoped to the clusters it was
// generated for (namespace and instance pod names), and every alert carries
// the labels namespace and cnpg_cluster, so the fleet view can put it next
// to its cluster and Alertmanager can route on them.
package alerts

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Severity of an alert, as the "severity" label.
type Severity string

const (
	Critical Severity = "critical"
	Warning  Severity = "warning"
)

// Rule is one alerting rule.
type Rule struct {
	Alert    string   `json:"alert"`
	Severity Severity `json:"severity"`
	For      string   `json:"for"`
	// Expr is a template: {{sel}} becomes the instance selector
	// (namespace and pod), {{pvc}} the volume selector, {{keep}} the
	// labels an aggregation keeps.
	Expr string `json:"-"`
	// Summary and Description are the alert's annotations; {{ $labels.x }}
	// and {{ $value }} are Prometheus template variables.
	Summary     string `json:"summary"`
	Description string `json:"description"`
	// Check is the cnpg-admin command that looks into it.
	Check string `json:"check"`
}

// Catalog is every rule cnpg-admin writes, in the order the docs list
// them. Thresholds follow the fleet view and cnpg-admin metrics.
var Catalog = []Rule{
	{Alert: "CNPGInstanceDown", Severity: Critical, For: "2m",
		Expr:        `max by ({{keep}}) ({{relabel}}(cnpg_collector_up{{{sel}}})) == 0`,
		Summary:     "PostgreSQL is down in {{ $labels.namespace }}/{{ $labels.pod }}",
		Description: "The CNPG exporter in pod {{ $labels.pod }} reports PostgreSQL as not running for 2 minutes.",
		Check:       "cnpg-admin cluster get CLUSTER -n NAMESPACE"},
	{Alert: "CNPGNoStandbyStreaming", Severity: Critical, For: "5m",
		Expr:        `max by (namespace, cnpg_cluster) ({{relabel}}(cnpg_pg_replication_streaming_replicas{{{sel}}{{ha}}})) == 0`,
		Summary:     "No standby streams from the primary of {{ $labels.namespace }}/{{ $labels.cnpg_cluster }}",
		Description: "The cluster has more than one instance but no standby has streamed from the primary for 5 minutes. A failover now could lose data or find no candidate.",
		Check:       "cnpg-admin cluster replication CLUSTER -n NAMESPACE"},
	{Alert: "CNPGReplicationLagHigh", Severity: Warning, For: "5m",
		Expr:        `max by ({{keep}}) ({{relabel}}(cnpg_pg_replication_lag{{{sel}}})) > 300`,
		Summary:     "Standby {{ $labels.pod }} is {{ $value | humanizeDuration }} behind",
		Description: "Replay lag on {{ $labels.namespace }}/{{ $labels.pod }} has been over 5 minutes for 5 minutes.",
		Check:       "cnpg-admin metrics CLUSTER -n NAMESPACE"},
	{Alert: "CNPGWALArchivingStuck", Severity: Critical, For: "10m",
		Expr:        `max by ({{keep}}) ({{relabel}}(cnpg_collector_pg_wal_archive_status{{{sel}}, value="ready"})) > 10`,
		Summary:     "WAL archiving is falling behind on {{ $labels.namespace }}/{{ $labels.pod }}",
		Description: "{{ $value }} WAL segments wait to be archived. Point-in-time recovery is behind, and pg_wal keeps growing until the volume fills.",
		Check:       "cnpg-admin backup health -n NAMESPACE"},
	{Alert: "CNPGWALArchivingFailing", Severity: Warning, For: "10m",
		Expr:        `max by ({{keep}}) ({{relabel}}(cnpg_pg_stat_archiver_seconds_since_last_failure{{{sel}}} >= 0 and cnpg_pg_stat_archiver_seconds_since_last_failure{{{sel}}} < cnpg_pg_stat_archiver_seconds_since_last_archival{{{sel}}}))`,
		Summary:     "WAL archiving failed last on {{ $labels.namespace }}/{{ $labels.pod }}",
		Description: "The last WAL archive attempt failed and none has succeeded since. Check the object store credentials and reachability.",
		Check:       "cnpg-admin logs CLUSTER -n NAMESPACE"},
	{Alert: "CNPGBackupTooOld", Severity: Warning, For: "15m",
		Expr:        `time() - max by (namespace, cnpg_cluster) ({{relabel}}(cnpg_collector_last_available_backup_timestamp{{{sel}}} > 0)) > 93600`,
		Summary:     "Last backup of {{ $labels.namespace }}/{{ $labels.cnpg_cluster }} is {{ $value | humanizeDuration }} old",
		Description: "No backup has completed for more than 26 hours (a daily schedule plus slack).",
		Check:       "cnpg-admin backup health -n NAMESPACE"},
	{Alert: "CNPGVolumeAlmostFull", Severity: Warning, For: "10m",
		Expr:        `max by (namespace, cnpg_cluster, persistentvolumeclaim) ({{pvcrelabel}}(kubelet_volume_stats_used_bytes{{{pvc}}} / kubelet_volume_stats_capacity_bytes{{{pvc}}})) > 0.85`,
		Summary:     "Volume {{ $labels.persistentvolumeclaim }} is {{ $value | humanizePercentage }} full",
		Description: "Grow the volume (cnpg-admin cluster config set CLUSTER storage.size=...) or free space before PostgreSQL stops.",
		Check:       "cnpg-admin cluster forecast CLUSTER -n NAMESPACE"},
	{Alert: "CNPGVolumeFull", Severity: Critical, For: "5m",
		Expr:        `max by (namespace, cnpg_cluster, persistentvolumeclaim) ({{pvcrelabel}}(kubelet_volume_stats_used_bytes{{{pvc}}} / kubelet_volume_stats_capacity_bytes{{{pvc}}})) > 0.95`,
		Summary:     "Volume {{ $labels.persistentvolumeclaim }} is {{ $value | humanizePercentage }} full",
		Description: "PostgreSQL stops when the data or WAL volume is full. Grow it now.",
		Check:       "cnpg-admin cluster forecast CLUSTER -n NAMESPACE"},
	{Alert: "CNPGConnectionsNearMax", Severity: Warning, For: "10m",
		Expr:        `max by ({{keep}}) ({{relabel}}(sum by (namespace, pod) (cnpg_backends_total{{{sel}}}) / on (namespace, pod) max by (namespace, pod) (cnpg_pg_settings_setting{{{sel}}, name="max_connections"}))) > 0.9`,
		Summary:     "{{ $labels.pod }} uses {{ $value | humanizePercentage }} of max_connections",
		Description: "New connections fail once max_connections is reached. Add a pooler (cnpg-admin pooler create) or raise max_connections.",
		Check:       "cnpg-admin metrics CLUSTER -n NAMESPACE"},
	{Alert: "CNPGLongTransaction", Severity: Warning, For: "5m",
		Expr:        `max by ({{keep}}) ({{relabel}}(cnpg_backends_max_tx_duration_seconds{{{sel}}})) > 3600`,
		Summary:     "A transaction on {{ $labels.pod }} has run for {{ $value | humanizeDuration }}",
		Description: "Long transactions hold back vacuum and can bloat tables. Find it with the read-only query console (pg_stat_activity).",
		Check:       "cnpg-admin metrics CLUSTER -n NAMESPACE"},
	{Alert: "CNPGInactiveSlotHoldsWAL", Severity: Warning, For: "15m",
		Expr:        `max by (namespace, cnpg_cluster, pod, slot_name) ({{relabel}}(cnpg_pg_replication_slots_pg_wal_lsn_diff{{{sel}}} and on (namespace, pod, slot_name) cnpg_pg_replication_slots_active{{{sel}}} == 0)) > 1073741824`,
		Summary:     "Inactive slot {{ $labels.slot_name }} holds {{ $value | humanize1024 }}B of WAL on {{ $labels.pod }}",
		Description: "WAL is kept for a slot nobody reads. Drop the slot or start its consumer before the WAL volume fills.",
		Check:       "cnpg-admin cluster slots show CLUSTER -n NAMESPACE"},
	{Alert: "CNPGXIDWraparoundRisk", Severity: Warning, For: "15m",
		Expr:        `max by ({{keep}}) ({{relabel}}(cnpg_pg_database_xid_age{{{sel}}})) > 1000000000`,
		Summary:     "Transaction ID age on {{ $labels.pod }} is {{ $value | humanize }}",
		Description: "PostgreSQL stops accepting writes near 2 billion. Run VACUUM FREEZE (cnpg-admin maintenance freeze) and look for what blocks autovacuum.",
		Check:       "cnpg-admin maintenance freeze CLUSTER -n NAMESPACE"},
}

// Names returns the alert names cnpg-admin writes.
func Names() []string {
	out := make([]string, len(Catalog))
	for i, r := range Catalog {
		out[i] = r.Alert
	}
	return out
}

// Lookup returns the rule of an alert name.
func Lookup(name string) (Rule, bool) {
	for _, r := range Catalog {
		if r.Alert == name {
			return r, true
		}
	}
	return Rule{}, false
}

// Target is one cluster the rules watch.
type Target struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Instances int    `json:"instances"`
}

// Group is one Prometheus rule group: the rules for one namespace.
type Group struct {
	Name     string         `json:"name"`
	Interval string         `json:"interval,omitempty"`
	Rules    []RenderedRule `json:"rules"`
}

// RenderedRule is a rule as Prometheus reads it.
type RenderedRule struct {
	Alert       string            `json:"alert"`
	Expr        string            `json:"expr"`
	For         string            `json:"for,omitempty"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
}

// Options tune the generated rules.
type Options struct {
	// Only, when set, keeps only these alerts.
	Only []string
	// Labels go on every alert, for Alertmanager routing (team=dba).
	Labels map[string]string
}

var nameRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// Groups renders one rule group per namespace of the targets.
func Groups(targets []Target, opt Options) ([]Group, error) {
	if len(targets) == 0 {
		return nil, fmt.Errorf("no clusters to write alert rules for")
	}
	for _, n := range opt.Only {
		if _, ok := Lookup(n); !ok {
			return nil, fmt.Errorf("unknown alert %q (known: %s)", n, strings.Join(Names(), ", "))
		}
	}
	for k := range opt.Labels {
		if !labelName.MatchString(k) {
			return nil, fmt.Errorf("%q is not a valid Prometheus label name", k)
		}
	}
	byNS := map[string][]Target{}
	for _, t := range targets {
		if !nameRe.MatchString(t.Name) || !nameRe.MatchString(t.Namespace) {
			return nil, fmt.Errorf("cluster %s/%s: not a valid Kubernetes name", t.Namespace, t.Name)
		}
		byNS[t.Namespace] = append(byNS[t.Namespace], t)
	}
	namespaces := make([]string, 0, len(byNS))
	for ns := range byNS {
		namespaces = append(namespaces, ns)
	}
	sort.Strings(namespaces)
	var out []Group
	for _, ns := range namespaces {
		ts := byNS[ns]
		sort.Slice(ts, func(i, j int) bool { return ts[i].Name < ts[j].Name })
		var names, ha []string
		for _, t := range ts {
			names = append(names, regexp.QuoteMeta(t.Name))
			if t.Instances > 1 {
				ha = append(ha, regexp.QuoteMeta(t.Name))
			}
		}
		g := Group{Name: "cnpg-admin." + ns}
		for _, r := range Catalog {
			if len(opt.Only) > 0 && !contains(opt.Only, r.Alert) {
				continue
			}
			if r.Alert == "CNPGNoStandbyStreaming" && len(ha) == 0 {
				continue
			}
			g.Rules = append(g.Rules, render(r, ns, names, ha, opt.Labels))
		}
		if len(g.Rules) > 0 {
			out = append(out, g)
		}
	}
	return out, nil
}

var labelName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func render(r Rule, ns string, names, ha []string, extra map[string]string) RenderedRule {
	alt := "(" + strings.Join(names, "|") + ")"
	sel := fmt.Sprintf(`namespace=%q, pod=~%q`, ns, alt+"-[0-9]+")
	pvc := fmt.Sprintf(`namespace=%q, persistentvolumeclaim=~%q`, ns, alt+"-[0-9]+(-wal|-tbs-.+)?")
	haSel := ""
	if len(ha) > 0 && len(ha) < len(names) {
		haSel = fmt.Sprintf(`, pod=~%q`, "("+strings.Join(ha, "|")+")-[0-9]+")
		// pod appears twice in the selector; both must match, which keeps
		// only clusters with standbys.
	}
	expr := r.Expr
	expr = strings.ReplaceAll(expr, "{{{sel}}}", "{"+sel+"}")
	expr = strings.ReplaceAll(expr, "{{{sel}}{{ha}}}", "{"+sel+haSel+"}")
	expr = strings.ReplaceAll(expr, "{{{sel}}, ", "{"+sel+", ")
	expr = strings.ReplaceAll(expr, "{{{pvc}}}", "{"+pvc+"}")
	expr = strings.ReplaceAll(expr, "{{keep}}", "namespace, cnpg_cluster, pod")
	// The cluster name comes from the pod or claim name, so the rules work
	// whatever labels the scrape adds.
	expr = strings.ReplaceAll(expr, "{{relabel}}(", `label_replace(`)
	expr = closeRelabel(expr, `label_replace(`, `, "cnpg_cluster", "$1", "pod", "(.+)-[0-9]+"`)
	expr = strings.ReplaceAll(expr, "{{pvcrelabel}}(", `label_replace(`)
	expr = closeRelabel(expr, `label_replace(`, `, "cnpg_cluster", "$1", "persistentvolumeclaim", "(.+)-[0-9]+(-wal|-tbs-.+)?"`)
	labels := map[string]string{"severity": string(r.Severity), "source": "cnpg-admin"}
	for k, v := range extra {
		labels[k] = v
	}
	return RenderedRule{
		Alert: r.Alert, Expr: expr, For: r.For, Labels: labels,
		Annotations: map[string]string{"summary": r.Summary, "description": r.Description, "cnpg_admin_check": r.Check},
	}
}

// closeRelabel finds each label_replace( that has no arguments yet and
// appends the relabel arguments before its matching closing parenthesis.
func closeRelabel(expr, open, args string) string {
	var b strings.Builder
	for {
		i := strings.Index(expr, open)
		if i < 0 {
			b.WriteString(expr)
			return b.String()
		}
		start := i + len(open)
		depth, end := 1, -1
		for j := start; j < len(expr); j++ {
			switch expr[j] {
			case '(':
				depth++
			case ')':
				depth--
			}
			if depth == 0 {
				end = j
				break
			}
		}
		if end < 0 {
			b.WriteString(expr)
			return b.String()
		}
		inner := expr[start:end]
		if strings.Contains(inner, `"cnpg_cluster"`) {
			// Already done (a second pass for the other kind).
			b.WriteString(expr[:end+1])
			expr = expr[end+1:]
			continue
		}
		b.WriteString(expr[:start])
		b.WriteString(inner)
		b.WriteString(args)
		b.WriteString(")")
		expr = expr[end+1:]
	}
}
