// Package cluster reads CloudNativePG Cluster resources and rolls their
// status into a summary every interface can show.
package cluster

import (
	"context"
	"sort"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Health is a one-word state for a cluster.
type Health string

const (
	Healthy  Health = "Healthy"
	Degraded Health = "Degraded"
	Working  Health = "Working"
	Unknown  Health = "Unknown"
)

// Summary is the fleet-view row for one CNPG cluster.
type Summary struct {
	Context        string        `json:"context"`
	Namespace      string        `json:"namespace"`
	Name           string        `json:"name"`
	Health         Health        `json:"health"`
	Phase          string        `json:"phase"`
	Instances      int           `json:"instances"`
	ReadyInstances int           `json:"readyInstances"`
	Primary        string        `json:"primary"`
	Image          string        `json:"image"`
	LastBackup     *time.Time    `json:"lastBackup,omitempty"`
	Age            time.Duration `json:"-"`
	Created        time.Time     `json:"created"`
}

// ListOptions narrows a list. An empty Namespace means all namespaces.
type ListOptions struct {
	Namespace string
}

// List returns a summary of every Cluster the client can see.
func List(ctx context.Context, c client.Client, kubeContext string, opts ListOptions, now time.Time) ([]Summary, error) {
	var list cnpgv1.ClusterList
	var lo []client.ListOption
	if opts.Namespace != "" {
		lo = append(lo, client.InNamespace(opts.Namespace))
	}
	if err := c.List(ctx, &list, lo...); err != nil {
		return nil, err
	}
	out := make([]Summary, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, Summarize(&list.Items[i], kubeContext, now))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// Summarize turns one Cluster into a Summary.
func Summarize(cl *cnpgv1.Cluster, kubeContext string, now time.Time) Summary {
	s := Summary{
		Context:        kubeContext,
		Namespace:      cl.Namespace,
		Name:           cl.Name,
		Phase:          cl.Status.Phase,
		Instances:      cl.Spec.Instances,
		ReadyInstances: cl.Status.ReadyInstances,
		Primary:        cl.Status.CurrentPrimary,
		Image:          cl.Status.Image,
		Created:        cl.CreationTimestamp.Time,
		Age:            now.Sub(cl.CreationTimestamp.Time),
	}
	if s.Image == "" {
		s.Image = cl.Spec.ImageName
	}
	if t, err := time.Parse(time.RFC3339, cl.Status.LastSuccessfulBackup); err == nil {
		s.LastBackup = &t
	}
	s.Health = health(cl)
	return s
}

func health(cl *cnpgv1.Cluster) Health {
	switch {
	case cl.Status.Phase == "":
		return Unknown
	case cl.Status.Phase == cnpgv1.PhaseHealthy && cl.Status.ReadyInstances >= cl.Spec.Instances:
		return Healthy
	case cl.Status.Phase == cnpgv1.PhaseHealthy:
		return Degraded
	case cl.Status.ReadyInstances == 0:
		return Degraded
	default:
		// The operator is acting: upgrading, switching over, creating replicas.
		return Working
	}
}
