package alerts

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/monitoring"
)

// RuleName is the name of the PrometheusRule written in each namespace.
const RuleName = "cnpg-admin-alerts"

// Request says which clusters to write rules for.
type Request struct {
	// Namespace limits the clusters; empty means every namespace.
	Namespace string   `json:"namespace,omitempty"`
	Clusters  []string `json:"clusters,omitempty"`
	// Only keeps these alerts.
	Only []string `json:"only,omitempty"`
	// AlertLabels go on every alert (for Alertmanager routing).
	AlertLabels map[string]string `json:"alertLabels,omitempty"`
	// ObjectLabels go on the PrometheusRule objects. When empty, the
	// labels the only Prometheus selects rules by are used.
	ObjectLabels map[string]string `json:"objectLabels,omitempty"`
}

// Setup is the generated rules: the groups, and the PrometheusRule
// objects that carry them.
type Setup struct {
	Targets []Target                     `json:"targets"`
	Groups  []Group                      `json:"groups"`
	Objects []*unstructured.Unstructured `json:"-"`
	Notes   []string                     `json:"notes,omitempty"`
}

// ReadTargets reads the clusters a request names.
func ReadTargets(ctx context.Context, c client.Reader, namespace string, names []string) ([]Target, error) {
	var items []cnpgv1.Cluster
	if len(names) > 0 {
		if namespace == "" {
			return nil, fmt.Errorf("naming clusters needs a namespace")
		}
		for _, n := range names {
			var cl cnpgv1.Cluster
			if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: n}, &cl); err != nil {
				return nil, fmt.Errorf("reading cluster %s/%s: %w", namespace, n, err)
			}
			items = append(items, cl)
		}
	} else {
		var list cnpgv1.ClusterList
		var opts []client.ListOption
		if namespace != "" {
			opts = append(opts, client.InNamespace(namespace))
		}
		if err := c.List(ctx, &list, opts...); err != nil {
			return nil, fmt.Errorf("listing clusters: %w", err)
		}
		items = list.Items
	}
	out := make([]Target, 0, len(items))
	for _, cl := range items {
		out = append(out, Target{Namespace: cl.Namespace, Name: cl.Name, Instances: cl.Spec.Instances})
	}
	if len(out) == 0 {
		where := "any namespace"
		if namespace != "" {
			where = "namespace " + namespace
		}
		return nil, fmt.Errorf("no PostgreSQL clusters in %s", where)
	}
	return out, nil
}

// Prepare reads the clusters, finds the labels Prometheus selects rules by
// (unless the request gives object labels) and builds the rules.
func Prepare(ctx context.Context, c client.Reader, req Request) (*Setup, error) {
	targets, err := ReadTargets(ctx, c, req.Namespace, req.Clusters)
	if err != nil {
		return nil, err
	}
	s := &Setup{Targets: targets}
	labels := req.ObjectLabels
	if len(labels) == 0 {
		labels, s.Notes = ruleSelector(ctx, c)
	}
	s.Groups, err = Groups(targets, Options{Only: req.Only, Labels: req.AlertLabels})
	if err != nil {
		return nil, err
	}
	for _, g := range s.Groups {
		ns := strings.TrimPrefix(g.Name, "cnpg-admin.")
		meta := map[string]string{monitoring.ManagedByLabel: monitoring.ManagedBy}
		maps.Copy(meta, labels)
		s.Objects = append(s.Objects, object(ns, meta, g))
	}
	s.Notes = append(s.Notes,
		"The rules expect the namespace and pod labels a Prometheus Operator PodMonitor adds (cnpg-admin monitoring setup --target podmonitor writes one).",
		"Route the alerts in Alertmanager on severity, namespace and cnpg_cluster; every alert also carries source=cnpg-admin.")
	return s, nil
}

func object(ns string, labels map[string]string, g Group) *unstructured.Unstructured {
	b, _ := json.Marshal(map[string]any{
		"apiVersion": "monitoring.coreos.com/v1",
		"kind":       "PrometheusRule",
		"metadata":   map[string]any{"name": RuleName, "namespace": ns, "labels": labels},
		"spec":       map[string]any{"groups": []Group{g}},
	})
	u := &unstructured.Unstructured{}
	_ = u.UnmarshalJSON(b)
	return u
}

// ruleSelector reads the only Prometheus resource's ruleSelector labels.
func ruleSelector(ctx context.Context, c client.Reader) (map[string]string, []string) {
	var list unstructured.UnstructuredList
	list.SetGroupVersionKind(schema.GroupVersionKind{Group: "monitoring.coreos.com", Version: "v1", Kind: "PrometheusList"})
	if err := c.List(ctx, &list); err != nil {
		if apierrors.IsForbidden(err) || apierrors.IsNotFound(err) || meta404(err) {
			return nil, []string{"Could not read Prometheus resources: check which labels your Prometheus selects PrometheusRules by (--object-label)."}
		}
		return nil, []string{fmt.Sprintf("Could not read Prometheus resources (%v); check which labels your Prometheus selects PrometheusRules by.", err)}
	}
	switch len(list.Items) {
	case 0:
		return nil, []string{"No Prometheus resource found to load the PrometheusRules."}
	case 1:
		p := list.Items[0]
		var notes []string
		sel, found, _ := unstructured.NestedStringMap(p.Object, "spec", "ruleSelector", "matchLabels")
		if found && len(sel) > 0 {
			keys := slices.Sorted(maps.Keys(sel))
			pairs := make([]string, len(keys))
			for i, k := range keys {
				pairs[i] = k + "=" + sel[k]
			}
			notes = append(notes, fmt.Sprintf("Prometheus %s/%s selects rules labelled %s; the PrometheusRules carry those labels.", p.GetNamespace(), p.GetName(), strings.Join(pairs, ", ")))
		}
		if _, found, _ := unstructured.NestedMap(p.Object, "spec", "ruleNamespaceSelector"); found {
			notes = append(notes, fmt.Sprintf("Prometheus %s/%s only loads rules from some namespaces (ruleNamespaceSelector); check it covers the clusters' namespaces.", p.GetNamespace(), p.GetName()))
		}
		return sel, notes
	default:
		return nil, []string{fmt.Sprintf("%d Prometheus resources found; add --object-label for the one that should load these rules if it selects rules by label.", len(list.Items))}
	}
}

func meta404(err error) bool {
	return strings.Contains(err.Error(), "no matches for kind")
}

// PlanApply turns a setup into a change: create or update one
// PrometheusRule per namespace.
func PlanApply(ctx context.Context, c client.Reader, s *Setup) (*change.Plan, error) {
	p := &change.Plan{Action: "alerts.rules", Title: "Write CloudNativePG alert rules", Explain: explainRules}
	if len(s.Targets) == 1 {
		p.Target = change.Target{Namespace: s.Targets[0].Namespace, Cluster: s.Targets[0].Name}
	}
	names := make([]string, len(s.Targets))
	for i, t := range s.Targets {
		names[i] = t.Namespace + "/" + t.Name
	}
	sort.Strings(names)
	p.Add("Clusters", strings.Join(names, ", "))
	n := 0
	for _, g := range s.Groups {
		n += len(g.Rules)
	}
	p.Add("Rules", fmt.Sprintf("%d in %d PrometheusRule %s", n, len(s.Objects), plural(len(s.Objects), "object", "objects")))
	if err := monitoring.AddObjectSteps(ctx, c, p, s.Objects); err != nil {
		return nil, err
	}
	p.Warnings = append(p.Warnings, s.Notes...)
	return p, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func explainRules(err error) error {
	if strings.Contains(err.Error(), "no matches for kind") || strings.Contains(err.Error(), "the server could not find the requested resource") {
		return fmt.Errorf("%w (the PrometheusRule CRD of the Prometheus Operator is not installed; use --format rules for a plain Prometheus rules file)", err)
	}
	return err
}
