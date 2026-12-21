package monitoring

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// PlanApply turns a setup into a change: create each object, or update one
// that an earlier run wrote. An object of the same name that cnpg-admin did
// not write is left alone and stops the plan. An existing Namespace is kept.
func PlanApply(ctx context.Context, c client.Reader, s *Setup) (*change.Plan, error) {
	if len(s.Objects) == 0 {
		return nil, fmt.Errorf("the %s target has nothing to apply; add the generated configuration to Prometheus yourself", s.Target)
	}
	p := &change.Plan{Action: "monitoring.setup", Title: fmt.Sprintf("Set up monitoring (%s)", s.Target)}
	if len(s.Clusters) == 1 {
		p.Target = change.Target{Namespace: s.Clusters[0].Namespace, Cluster: s.Clusters[0].Name}
	}
	names := make([]string, len(s.Clusters))
	for i, cl := range s.Clusters {
		names[i] = cl.Namespace + "/" + cl.Name
	}
	p.Add("Clusters", strings.Join(names, ", "))
	p.Add("Target", string(s.Target))
	p.Add("Scrape interval", s.Interval)
	if s.QueryURL != "" {
		p.Add("Query URL", s.QueryURL)
	}
	if err := AddObjectSteps(ctx, c, p, s.Objects); err != nil {
		return nil, err
	}
	p.Warnings = append(p.Warnings, s.Notes...)
	return p, nil
}

// AddObjectSteps adds a step per object to a plan: create it, or update
// the version an earlier cnpg-admin run wrote. An object of the same name
// that cnpg-admin did not write stops the plan. An existing Namespace is
// kept.
func AddObjectSteps(ctx context.Context, c client.Reader, p *change.Plan, objs []*unstructured.Unstructured) error {
	for _, o := range objs {
		cur := &unstructured.Unstructured{}
		cur.SetGroupVersionKind(o.GroupVersionKind())
		err := c.Get(ctx, client.ObjectKeyFromObject(o), cur)
		kind := o.GetKind()
		switch {
		case apierrors.IsNotFound(err):
			p.Steps = append(p.Steps, change.Step{Verb: change.Create, Kind: kind, Object: o.DeepCopy(), Why: createWhy(kind)})
			if kind == "Namespace" {
				p.Warnings = append(p.Warnings, fmt.Sprintf("Namespace %s is new, so the API server checks the objects in it only when they are created: a dry run cannot create the namespace first.", o.GetName()))
			}
		case err != nil:
			return fmt.Errorf("reading %s %s: %w", kind, ref(o), err)
		case kind == "Namespace":
			// Kept as it is.
		case cur.GetLabels()[ManagedByLabel] != ManagedBy:
			return fmt.Errorf("%s %s already exists and was not written by cnpg-admin; remove it or pick another name", kind, ref(o))
		default:
			next := o.DeepCopy()
			next.SetResourceVersion(cur.GetResourceVersion())
			p.Steps = append(p.Steps, change.Step{Verb: change.Update, Kind: kind, Object: next, Why: "replace the version an earlier run wrote"})
		}
		p.Manifests = append(p.Manifests, o.Object)
	}
	return nil
}

func ref(o client.Object) string {
	if o.GetNamespace() == "" {
		return o.GetName()
	}
	return o.GetNamespace() + "/" + o.GetName()
}

func createWhy(kind string) string {
	switch kind {
	case "PodMonitor":
		return "scrape the cluster's instances"
	case "PrometheusRule":
		return "alert rules for the clusters in this namespace"
	case "Namespace":
		return "home for the Collector"
	case "ServiceAccount":
		return "identity the Collector scrapes and writes with"
	case "ClusterRole", "Role", "ClusterRoleBinding", "RoleBinding":
		return "let the Collector find the pods it scrapes"
	case "ConfigMap":
		return "Collector configuration"
	case "Deployment":
		return "run the Collector"
	}
	return "create it"
}
