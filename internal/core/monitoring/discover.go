package monitoring

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Environment is what the Kubernetes cluster already runs for monitoring.
type Environment struct {
	// PodMonitor and AzurePodMonitor say which PodMonitor CRDs exist.
	PodMonitor      bool `json:"podMonitor"`
	AzurePodMonitor bool `json:"azurePodMonitor"`
	// SelectorLabels are the labels the only Prometheus Operator
	// Prometheus selects PodMonitors by.
	SelectorLabels map[string]string `json:"selectorLabels,omitempty"`
	Notes          []string          `json:"notes,omitempty"`
}

// Default picks the target that fits the cluster: the AKS add-on's CRD
// first, then the Prometheus Operator's, else a scrape config.
func (e Environment) Default() Target {
	switch {
	case e.AzurePodMonitor:
		return Azure
	case e.PodMonitor:
		return PodMonitor
	}
	return ScrapeConfig
}

func hasResource(d discovery.DiscoveryInterface, gv, resource string) bool {
	list, err := d.ServerResourcesForGroupVersion(gv)
	if err != nil {
		return false
	}
	for _, r := range list.APIResources {
		if r.Name == resource {
			return true
		}
	}
	return false
}

// Discover looks for PodMonitor CRDs and for the labels the Prometheus
// Operator selects PodMonitors by. Anything it may not read is skipped.
func Discover(ctx context.Context, d discovery.DiscoveryInterface, c client.Reader) Environment {
	var e Environment
	if d != nil {
		e.PodMonitor = hasResource(d, "monitoring.coreos.com/v1", "podmonitors")
		e.AzurePodMonitor = hasResource(d, "azmonitoring.coreos.com/v1", "podmonitors")
	}
	if !e.PodMonitor || c == nil {
		return e
	}
	var list unstructured.UnstructuredList
	list.SetGroupVersionKind(schema.GroupVersionKind{Group: "monitoring.coreos.com", Version: "v1", Kind: "PrometheusList"})
	if err := c.List(ctx, &list); err != nil {
		if !apierrors.IsForbidden(err) && !apierrors.IsNotFound(err) {
			e.Notes = append(e.Notes, fmt.Sprintf("Could not read Prometheus resources (%v); check which labels your Prometheus selects PodMonitors by.", err))
		}
		return e
	}
	switch len(list.Items) {
	case 0:
		e.Notes = append(e.Notes, "The PodMonitor CRD is installed, but no Prometheus resource was found to pick the PodMonitors up.")
	case 1:
		p := list.Items[0]
		sel, found, _ := unstructured.NestedStringMap(p.Object, "spec", "podMonitorSelector", "matchLabels")
		if found && len(sel) > 0 {
			e.SelectorLabels = sel
			keys := slices.Collect(maps.Keys(sel))
			sort.Strings(keys)
			pairs := make([]string, len(keys))
			for i, k := range keys {
				pairs[i] = k + "=" + sel[k]
			}
			e.Notes = append(e.Notes, fmt.Sprintf("Prometheus %s/%s selects PodMonitors labelled %s; the PodMonitors carry those labels.", p.GetNamespace(), p.GetName(), strings.Join(pairs, ", ")))
		}
		if _, found, _ := unstructured.NestedMap(p.Object, "spec", "podMonitorNamespaceSelector"); found {
			e.Notes = append(e.Notes, fmt.Sprintf("Prometheus %s/%s only watches some namespaces for PodMonitors (podMonitorNamespaceSelector); check it covers the clusters' namespaces.", p.GetNamespace(), p.GetName()))
		}
	default:
		e.Notes = append(e.Notes, fmt.Sprintf("%d Prometheus resources found; add --label for the one that should scrape these clusters if it selects PodMonitors by label.", len(list.Items)))
	}
	return e
}

// Prepare reads the clusters a request names, looks at what the cluster
// runs, fills in the target and PodMonitor selector labels when the request
// leaves them out, and generates the setup.
func Prepare(ctx context.Context, c client.Reader, d discovery.DiscoveryInterface, req Request) (*Setup, Environment, error) {
	clusters, err := ReadClusters(ctx, c, req.Namespace, req.Clusters)
	if err != nil {
		return nil, Environment{}, err
	}
	env := Discover(ctx, d, c)
	if req.Target == "" {
		req.Target = env.Default()
	}
	if req.Target == PodMonitor && len(env.SelectorLabels) > 0 {
		l := maps.Clone(env.SelectorLabels)
		maps.Copy(l, req.Labels) // the person's labels win
		req.Labels = l
	}
	s, err := Generate(req, clusters)
	if err != nil {
		return nil, env, err
	}
	switch {
	case req.Target == PodMonitor && !env.PodMonitor && d != nil:
		s.Notes = append([]string{"The Prometheus Operator's PodMonitor CRD was not found in this cluster: install the operator (for example kube-prometheus-stack) first, or pick another target."}, s.Notes...)
	case req.Target == Azure && !env.AzurePodMonitor && d != nil:
		s.Notes = append([]string{"The azmonitoring.coreos.com PodMonitor CRD was not found: enable the AKS Azure Monitor metrics add-on first, or pick another target."}, s.Notes...)
	}
	if req.Target == PodMonitor {
		s.Notes = append(s.Notes, env.Notes...)
	}
	return s, env, nil
}
