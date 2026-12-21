// Package cluster reads CloudNativePG Cluster resources and rolls their
// status into a summary every interface can show.
package cluster

import (
	"context"
	"sort"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/support"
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
	// BackupHealth grades the cluster's backups; nil when not assessed.
	BackupHealth *backup.Health `json:"backupHealth,omitempty"`
	// Support grades the operator and PostgreSQL versions and the TLS
	// certificates; nil when not assessed.
	Support *support.Report `json:"support,omitempty"`
	// Replication covers diverged instances and the failover quorum; nil
	// when not assessed.
	Replication *Replication `json:"replication,omitempty"`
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
	if len(list.Items) > 0 {
		assessBackups(ctx, c, opts.Namespace, list.Items, out, now)
		op := support.FindOperator(ctx, c, opts.Namespace, now)
		for i := range list.Items {
			out[i].Support = support.CheckCluster(&list.Items[i], &op, now)
		}
		assessReplication(ctx, c, opts.Namespace, list.Items, out)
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

// assessBackups grades every listed cluster's backups from one list each of
// Backups, ScheduledBackups and plugin ObjectStores. A list that fails (RBAC,
// no plugin installed) leaves its part unknown rather than failing the list.
func assessBackups(ctx context.Context, c client.Reader, namespace string, clusters []cnpgv1.Cluster, out []Summary, now time.Time) {
	type key struct{ ns, name string }
	backups := map[key][]backup.Summary{}
	schedules := map[key][]backup.Schedule{}
	var listErrs []string
	if items, err := backup.List(ctx, c, backup.ListOptions{Namespace: namespace}); err != nil {
		listErrs = append(listErrs, "Backups: "+err.Error())
	} else {
		for _, b := range items {
			k := key{b.Namespace, b.Cluster}
			backups[k] = append(backups[k], b)
		}
	}
	if items, err := backup.ListSchedules(ctx, c, backup.ListOptions{Namespace: namespace}, now); err != nil {
		listErrs = append(listErrs, "ScheduledBackups: "+err.Error())
	} else {
		for _, s := range items {
			k := key{s.Namespace, s.Cluster}
			schedules[k] = append(schedules[k], s)
		}
	}
	var stores map[string]*unstructured.Unstructured
	var storeErr error
	for i := range clusters {
		if name, _ := backup.StoreFor(&clusters[i]); name != "" {
			stores, storeErr = backup.ListObjectStores(ctx, c, namespace)
			break
		}
	}
	for i := range clusters {
		cl := &clusters[i]
		k := key{cl.Namespace, cl.Name}
		out[i].BackupHealth = backup.Assess(backup.Inputs{
			Cluster:    cl,
			Backups:    backups[k],
			Schedules:  schedules[k],
			Store:      backup.StoreFromList(cl, stores, storeErr),
			ListErrors: listErrs,
		}, now, backup.HealthOptions{})
		if t := out[i].BackupHealth.LastSuccessful; t != nil {
			v := *t
			out[i].LastBackup = &v
		}
	}
}

// assessReplication fills Replication for every listed cluster, reading
// the FailoverQuorums in one list when any cluster has the check on.
func assessReplication(ctx context.Context, c client.Reader, namespace string, clusters []cnpgv1.Cluster, out []Summary) {
	var quorums map[string]*cnpgv1.FailoverQuorum
	var qerr error
	for i := range clusters {
		if QuorumEnabled(&clusters[i]) {
			quorums, qerr = ListQuorums(ctx, c, namespace)
			break
		}
	}
	for i := range clusters {
		cl := &clusters[i]
		out[i].applyReplication(AssessReplication(cl, quorums[cl.Namespace+"/"+cl.Name], qerr))
	}
}

// applyReplication sets Replication and marks a cluster the operator calls
// healthy as degraded when its standbys cannot all take over.
func (s *Summary) applyReplication(r *Replication) {
	s.Replication = r
	if r.HasReplicationProblem() && s.Health == Healthy {
		s.Health = Degraded
	}
}
