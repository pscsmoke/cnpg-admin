// Package report gathers a diagnostics report for one CNPG cluster: its
// status, spec, versions and certificates, backup health, pods, volumes,
// events and the recent log of every instance, in one document to attach to
// a ticket. It only reads, and never reads a Secret.
package report

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/podlog"
)

// DefaultLogTail is how many lines of each instance's log a report takes.
const DefaultLogTail = 100

// Options tune what a report includes.
type Options struct {
	// LogTail is the lines per instance; 0 means DefaultLogTail and a
	// negative value leaves logs out (they can hold SQL with data in it).
	LogTail int64
}

// Pod is one instance pod as Kubernetes sees it.
type Pod struct {
	Name     string     `json:"name"`
	Phase    string     `json:"phase"`
	Ready    bool       `json:"ready"`
	Restarts int32      `json:"restarts"`
	Node     string     `json:"node,omitempty"`
	Started  *time.Time `json:"started,omitempty"`
	// LastTermination is why the postgres container last stopped, if it did.
	LastTermination string `json:"lastTermination,omitempty"`
	OperatorVersion string `json:"operatorVersion,omitempty"`
}

// Volume is one PersistentVolumeClaim of the cluster.
type Volume struct {
	Name         string `json:"name"`
	Phase        string `json:"phase"`
	Requested    string `json:"requested,omitempty"`
	Capacity     string `json:"capacity,omitempty"`
	StorageClass string `json:"storageClass,omitempty"`
	Role         string `json:"role,omitempty"` // PG_DATA or PG_WAL
}

// Report is the whole diagnostics report.
type Report struct {
	Generated time.Time       `json:"generated"`
	Context   string          `json:"context"`
	Cluster   *cluster.Detail `json:"cluster"`
	// Spec is the Cluster's spec as stored.
	Spec    cnpgv1.ClusterSpec `json:"spec"`
	Pods    []Pod              `json:"pods"`
	Volumes []Volume           `json:"volumes"`
	Logs    *podlog.AllResult  `json:"logs,omitempty"`
	// Errors are the parts that could not be read; the rest is still there.
	Errors []string `json:"errors"`
}

// Collect reads everything. Only the cluster itself is required; any other
// part that fails (RBAC, a pod that is gone) is noted in Errors.
func Collect(ctx context.Context, c client.Reader, cs kubernetes.Interface, kubeContext, namespace, name string, opts Options, now time.Time) (*Report, error) {
	d, err := cluster.Get(ctx, c, kubeContext, namespace, name, now)
	if err != nil {
		return nil, err
	}
	r := &Report{Generated: now, Context: kubeContext, Cluster: d, Pods: []Pod{}, Volumes: []Volume{}, Errors: []string{}}
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &cl); err == nil {
		r.Spec = cl.Spec
	}
	if d.EventsError != "" {
		r.Errors = append(r.Errors, "events: "+d.EventsError)
	}
	sel := []client.ListOption{client.InNamespace(namespace), client.MatchingLabels{"cnpg.io/cluster": name}}
	var pods corev1.PodList
	if err := c.List(ctx, &pods, sel...); err != nil {
		r.Errors = append(r.Errors, "pods: "+err.Error())
	} else {
		for _, p := range pods.Items {
			r.Pods = append(r.Pods, pod(&p))
		}
		sort.Slice(r.Pods, func(i, j int) bool { return r.Pods[i].Name < r.Pods[j].Name })
	}
	var pvcs corev1.PersistentVolumeClaimList
	if err := c.List(ctx, &pvcs, sel...); err != nil {
		r.Errors = append(r.Errors, "volumes: "+err.Error())
	} else {
		for _, v := range pvcs.Items {
			vol := Volume{Name: v.Name, Phase: string(v.Status.Phase), Role: v.Labels["cnpg.io/pvcRole"]}
			if q, ok := v.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
				vol.Requested = q.String()
			}
			if q, ok := v.Status.Capacity[corev1.ResourceStorage]; ok {
				vol.Capacity = q.String()
			}
			if v.Spec.StorageClassName != nil {
				vol.StorageClass = *v.Spec.StorageClassName
			}
			r.Volumes = append(r.Volumes, vol)
		}
		sort.Slice(r.Volumes, func(i, j int) bool { return r.Volumes[i].Name < r.Volumes[j].Name })
	}
	if opts.LogTail >= 0 {
		tail := opts.LogTail
		if tail == 0 {
			tail = DefaultLogTail
		}
		switch {
		case cs == nil:
			r.Errors = append(r.Errors, "logs: not available for this context")
		default:
			logs, err := podlog.ReadAll(ctx, cs, c, podlog.Request{Namespace: namespace, Cluster: name, Tail: tail}, now)
			if err != nil {
				r.Errors = append(r.Errors, "logs: "+err.Error())
			} else {
				r.Logs = logs
				for _, p := range sortedKeys(logs.Errors) {
					r.Errors = append(r.Errors, "log of "+p+": "+logs.Errors[p])
				}
			}
		}
	}
	return r, nil
}

func pod(p *corev1.Pod) Pod {
	out := Pod{Name: p.Name, Phase: string(p.Status.Phase), Node: p.Spec.NodeName, OperatorVersion: p.Annotations["cnpg.io/operatorVersion"]}
	if p.Status.StartTime != nil {
		t := p.Status.StartTime.Time
		out.Started = &t
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			out.Ready = true
		}
	}
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name != podlog.Container {
			continue
		}
		out.Restarts = cs.RestartCount
		if t := cs.LastTerminationState.Terminated; t != nil {
			out.LastTermination = fmt.Sprintf("%s (exit %d) at %s", t.Reason, t.ExitCode, t.FinishedAt.UTC().Format(time.RFC3339))
		}
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Filename is a name to save the report under.
func (r *Report) Filename(ext string) string {
	return fmt.Sprintf("cnpg-report-%s-%s-%s.%s", r.Cluster.Namespace, r.Cluster.Name, r.Generated.UTC().Format("20060102-150405"), ext)
}

// Markdown renders the report for people: a ticket attachment or a chat
// paste. The JSON form has everything; this has what is usually asked for.
func (r *Report) Markdown() string {
	var b strings.Builder
	d := r.Cluster
	w := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	ts := func(t *time.Time) string {
		if t == nil {
			return "-"
		}
		return t.UTC().Format("2006-01-02 15:04:05 UTC")
	}
	w("# Diagnostics report: cluster %s/%s\n\n", d.Namespace, d.Name)
	w("Generated %s by cnpg-admin, context `%s`. No Secret was read.\n\n", r.Generated.UTC().Format("2006-01-02 15:04:05 UTC"), r.Context)
	w("## Summary\n\n")
	w("| | |\n|---|---|\n")
	w("| Health | %s (phase %q%s) |\n", d.Health, d.Phase, reason(d.PhaseReason))
	w("| Instances | %d ready of %d |\n", d.ReadyInstances, d.Summary.Instances)
	w("| Primary | %s (target %s, timeline %d) |\n", or(d.Primary), or(d.TargetPrimary), d.Timeline)
	w("| Image | %s |\n", or(d.Image))
	w("| Storage | %s %s, WAL %s |\n", or(d.StorageSize), d.StorageClass, or(d.WALStorage))
	w("| Backups | %s |\n", d.Backup)
	w("| Last backup | %s |\n", ts(d.LastBackup))
	w("| Replica cluster | %v |\n", d.Replica)
	if d.Hibernation != "" {
		w("| Hibernation | %s (hibernated: %v) |\n", d.Hibernation, d.Hibernated)
	}
	if len(d.Fenced) > 0 {
		w("| Fenced | %s |\n", strings.Join(d.Fenced, ", "))
	}
	if s := d.Support; s != nil {
		w("\n## Versions and certificates (%s)\n\n", s.Level)
		w("- %s\n", s.Postgres.Text)
		if s.Operator != nil {
			src := s.Operator.Source
			if s.Operator.Name != "" {
				src += " " + s.Operator.Namespace + "/" + s.Operator.Name
			}
			w("- Operator: %s", s.Operator.Status.Text)
			if src != "" {
				w(" (from %s)", src)
			}
			if s.Operator.Error != "" {
				w(" — %s", s.Operator.Error)
			}
			w("\n")
		}
		for _, p := range s.Plugins {
			w("- Plugin %s %s\n", p.Name, p.Version)
		}
		for _, c := range s.Certificates {
			w("- [%s] %s\n", c.Level, c.Text)
		}
	}
	if h := d.BackupHealth; h != nil {
		w("\n## Backup health (%s)\n\n", h.Level)
		w("- WAL archiving: %s %s\n", h.WAL.State, h.WAL.Message)
		w("- Last successful: %s %s\n", ts(h.LastSuccessful), h.LastSuccessfulName)
		if h.LastFailed != nil {
			w("- Last failed: %s %s %s\n", ts(h.LastFailed), h.LastFailedName, h.LastFailedError)
		}
		for _, i := range h.Issues {
			w("- [%s] %s\n", i.Level, i.Text)
		}
	}
	if rp := d.Replication; rp != nil {
		w("\n## Replication (%s)\n\n", rp.Level)
		for _, p := range rp.Problems {
			w("- %s\n", p)
		}
		if len(rp.Diverged) == 0 {
			w("- No diverged instances reported\n")
		}
		for _, dv := range rp.Diverged {
			w("- Diverged %s: %s\n", dv.Instance, dv.Text())
		}
		if q := rp.Quorum; q == nil {
			w("- Failover quorum: off\n")
		} else if q.Error != "" {
			w("- Failover quorum: unknown (%s)\n", q.Error)
		} else {
			w("- Failover quorum: %s\n", q.Verdict)
			for _, s := range q.Standbys {
				if s.Promotable {
					w("  - %s: promotable\n", s.Name)
				} else {
					w("  - %s: not promotable, %s\n", s.Name, s.Reason)
				}
			}
		}
	}
	w("\n## Instances\n\n| Instance | Role | Status | Pod phase | Ready | Restarts | Node | Last termination |\n|---|---|---|---|---|---|---|---|\n")
	pods := map[string]Pod{}
	for _, p := range r.Pods {
		pods[p.Name] = p
	}
	for _, in := range d.Instances {
		p := pods[in.Name]
		w("| %s | %s | %s | %s | %v | %d | %s | %s |\n", in.Name, in.Role, in.Status, or(p.Phase), p.Ready, p.Restarts, or(p.Node), or(p.LastTermination))
	}
	if len(r.Volumes) > 0 {
		w("\n## Volumes\n\n| PVC | Role | Phase | Requested | Capacity | Class |\n|---|---|---|---|---|---|\n")
		for _, v := range r.Volumes {
			w("| %s | %s | %s | %s | %s | %s |\n", v.Name, or(v.Role), v.Phase, or(v.Requested), or(v.Capacity), or(v.StorageClass))
		}
	}
	w("\n## Conditions\n\n")
	for _, c := range d.Conditions {
		w("- %s=%s %s %s (%s)\n", c.Type, c.Status, c.Reason, c.Message, c.Changed.UTC().Format(time.RFC3339))
	}
	w("\n## Events (newest first)\n\n")
	if len(d.Events) == 0 {
		w("None.\n")
	}
	for _, e := range d.Events {
		w("- %s %s %s %s ×%d: %s\n", e.Last.UTC().Format(time.RFC3339), e.Type, e.Reason, e.Object, e.Count, e.Message)
	}
	if r.Logs != nil {
		w("\n## Logs (last lines of each instance, merged by time)\n\n```\n")
		for _, l := range r.Logs.Lines {
			w("%s | %s\n", l.Pod, l.String())
		}
		w("```\n")
	}
	if len(r.Errors) > 0 {
		w("\n## Not collected\n\n")
		for _, e := range r.Errors {
			w("- %s\n", e)
		}
	}
	return b.String()
}

func or(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func reason(r string) string {
	if r == "" {
		return ""
	}
	return ": " + r
}
