package cluster

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/support"
)

// Instance is one PostgreSQL instance (pod) of a cluster.
type Instance struct {
	Name     string `json:"name"`
	Role     string `json:"role"`   // primary, replica or unknown
	Status   string `json:"status"` // healthy, replicating, failed or unknown
	Timeline int    `json:"timeline,omitempty"`
	IP       string `json:"ip,omitempty"`
	// Fenced is true when PostgreSQL in it is stopped by fencing.
	Fenced bool `json:"fenced,omitempty"`
}

// Condition is a status condition on the Cluster.
type Condition struct {
	Type    string    `json:"type"`
	Status  string    `json:"status"`
	Reason  string    `json:"reason,omitempty"`
	Message string    `json:"message,omitempty"`
	Changed time.Time `json:"changed"`
}

// Event is a Kubernetes event about the cluster or one of its instances.
type Event struct {
	Type    string    `json:"type"`
	Reason  string    `json:"reason"`
	Object  string    `json:"object"`
	Message string    `json:"message"`
	Count   int32     `json:"count"`
	Last    time.Time `json:"last"`
}

// Detail is everything the cluster detail view shows.
type Detail struct {
	Summary
	PhaseReason   string      `json:"phaseReason,omitempty"`
	TargetPrimary string      `json:"targetPrimary,omitempty"`
	Timeline      int         `json:"timeline,omitempty"`
	Instances     []Instance  `json:"instanceList"`
	Conditions    []Condition `json:"conditions"`
	StorageSize   string      `json:"storageSize,omitempty"`
	StorageClass  string      `json:"storageClass,omitempty"`
	WALStorage    string      `json:"walStorageSize,omitempty"`
	// Backup says where WAL and base backups go, in words.
	Backup string `json:"backup"`
	// FirstRecoverability is the earliest point a restore can reach.
	FirstRecoverability *time.Time `json:"firstRecoverability,omitempty"`
	LastFailedBackup    *time.Time `json:"lastFailedBackup,omitempty"`
	// Services clients connect to.
	Services  Services `json:"services"`
	AppSecret string   `json:"appSecret,omitempty"`
	Replica   bool     `json:"replicaCluster"`
	// Topology is how the cluster takes part in replica clusters.
	Topology Topology `json:"topology"`
	// Hibernation is the cnpg.io/hibernation annotation ("on", "off" or
	// empty); Hibernated is true once the operator reports it hibernated.
	Hibernation string `json:"hibernation,omitempty"`
	Hibernated  bool   `json:"hibernated"`
	// Fenced lists the fenced instances, "*" for all.
	Fenced []string `json:"fenced"`
	// FencedError is set when the fencing annotation cannot be read.
	FencedError string `json:"fencedError,omitempty"`
	// Maintenance is the node maintenance window.
	Maintenance Maintenance `json:"maintenance"`
	Events      []Event     `json:"events"`
	// EventsError is set when events could not be read; the rest still shows.
	EventsError string `json:"eventsError,omitempty"`
}

// Services are the cluster's read-write, read-only and read services.
type Services struct {
	ReadWrite string `json:"rw"`
	ReadOnly  string `json:"ro"`
	Read      string `json:"r"`
}

// Get reads one cluster and its recent events.
func Get(ctx context.Context, c client.Reader, kubeContext, namespace, name string, now time.Time) (*Detail, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &cl); err != nil {
		return nil, err
	}
	d := Describe(&cl, kubeContext, now)
	evs, err := events(ctx, c, &cl)
	if err != nil {
		d.EventsError = err.Error()
	}
	d.Events = evs
	var fq *cnpgv1.FailoverQuorum
	var qerr error
	if QuorumEnabled(&cl) {
		fq, qerr = ReadQuorum(ctx, c, namespace, name)
	}
	d.applyReplication(AssessReplication(&cl, fq, qerr))
	op := support.FindOperator(ctx, c, namespace, now)
	d.Support = support.CheckCluster(&cl, &op, now)
	if h, err := backup.CheckCluster(ctx, c, namespace, name, now, backup.HealthOptions{}); err == nil {
		d.BackupHealth = h
		if t := h.LastSuccessful; t != nil {
			v := *t
			d.LastBackup = &v
		}
		if t := h.FirstRecoverability; t != nil && d.FirstRecoverability == nil {
			v := *t
			d.FirstRecoverability = &v
		}
	}
	return d, nil
}

// Describe builds a Detail from a Cluster, without events.
func Describe(cl *cnpgv1.Cluster, kubeContext string, now time.Time) *Detail {
	s := cl.Spec
	st := cl.Status
	d := &Detail{
		Summary:       Summarize(cl, kubeContext, now),
		PhaseReason:   st.PhaseReason,
		TargetPrimary: st.TargetPrimary,
		Timeline:      st.TimelineID,
		StorageSize:   s.StorageConfiguration.Size,
		Backup:        backupWords(cl),
		Services: Services{
			ReadWrite: cl.Name + "-rw",
			ReadOnly:  cl.Name + "-ro",
			Read:      cl.Name + "-r",
		},
		Topology:    TopologyOf(cl),
		Hibernation: cl.Annotations[HibernationAnnotation],
		Fenced:      []string{},
		Conditions:  []Condition{},
		Events:      []Event{},
	}
	if st.WriteService != "" {
		d.Services.ReadWrite = st.WriteService
	}
	if s.StorageConfiguration.StorageClass != nil {
		d.StorageClass = *s.StorageConfiguration.StorageClass
	}
	if s.WalStorage != nil {
		d.WALStorage = s.WalStorage.Size
	}
	if t, err := time.Parse(time.RFC3339, st.FirstRecoverabilityPoint); err == nil {
		d.FirstRecoverability = &t
	}
	if t, err := time.Parse(time.RFC3339, st.LastFailedBackup); err == nil {
		d.LastFailedBackup = &t
	}
	if s.Bootstrap == nil || s.Bootstrap.InitDB == nil || s.Bootstrap.InitDB.Secret == nil {
		d.AppSecret = cl.Name + "-app"
	} else {
		d.AppSecret = s.Bootstrap.InitDB.Secret.Name
	}
	for _, c := range st.Conditions {
		d.Conditions = append(d.Conditions, Condition{Type: c.Type, Status: string(c.Status), Reason: c.Reason, Message: c.Message, Changed: c.LastTransitionTime.Time})
	}
	d.Replica = d.Topology.Replica
	for _, c := range st.Conditions {
		if c.Type == HibernationCondition && c.Status == "True" {
			d.Hibernated = true
		}
	}
	if f, err := Fenced(cl); err != nil {
		d.FencedError = err.Error()
	} else if f != nil {
		d.Fenced = f
	}
	d.Maintenance = MaintenanceOf(cl)
	d.Instances = instances(cl)
	for i := range d.Instances {
		d.Instances[i].Fenced = IsFenced(d.Fenced, d.Instances[i].Name)
	}
	return d
}

func instances(cl *cnpgv1.Cluster) []Instance {
	status := map[string]string{}
	for st, pods := range cl.Status.InstancesStatus {
		for _, p := range pods {
			status[p] = string(st)
		}
	}
	names := map[string]bool{}
	for _, n := range cl.Status.InstanceNames {
		names[n] = true
	}
	for n := range status {
		names[n] = true
	}
	out := make([]Instance, 0, len(names))
	for n := range names {
		in := Instance{Name: n, Role: "replica", Status: status[n]}
		if in.Status == "" {
			in.Status = "unknown"
		}
		if rep, ok := cl.Status.InstancesReportedState[cnpgv1.PodName(n)]; ok {
			in.Timeline, in.IP = rep.TimeLineID, rep.IP
			if rep.IsPrimary {
				in.Role = "primary"
			}
		}
		if n == cl.Status.CurrentPrimary {
			in.Role = "primary"
		}
		out = append(out, in)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Role == "primary") != (out[j].Role == "primary") {
			return out[i].Role == "primary"
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func backupWords(cl *cnpgv1.Cluster) string {
	var parts []string
	for _, p := range cl.Spec.Plugins {
		if p.IsWALArchiver != nil && *p.IsWALArchiver {
			w := "plugin " + p.Name
			if store := p.Parameters["barmanObjectName"]; store != "" {
				w += " (object store " + store + ")"
			}
			parts = append(parts, w)
		}
	}
	if b := cl.Spec.Backup; b != nil {
		if b.BarmanObjectStore != nil {
			parts = append(parts, "in-core Barman Cloud to "+b.BarmanObjectStore.DestinationPath)
		}
		if b.VolumeSnapshot != nil {
			parts = append(parts, "volume snapshots")
		}
	}
	if len(parts) == 0 {
		return "none configured"
	}
	return strings.Join(parts, "; ")
}

// maxEvents bounds the events listed for one cluster.
const maxEvents = 50

// events returns the namespace's events about the cluster or its pods,
// newest first.
func events(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) ([]Event, error) {
	var list corev1.EventList
	if err := c.List(ctx, &list, client.InNamespace(cl.Namespace)); err != nil {
		return []Event{}, fmt.Errorf("listing events: %w", err)
	}
	ours := func(o corev1.ObjectReference) bool {
		if o.Kind == "Cluster" && o.Name == cl.Name {
			return true
		}
		// Instance pods and their jobs are named CLUSTER-N[-suffix].
		return (o.Kind == "Pod" || o.Kind == "Job" || o.Kind == "PersistentVolumeClaim") && strings.HasPrefix(o.Name, cl.Name+"-")
	}
	out := []Event{}
	for _, e := range list.Items {
		if !ours(e.InvolvedObject) {
			continue
		}
		last := e.LastTimestamp.Time
		if last.IsZero() {
			last = e.EventTime.Time
		}
		if last.IsZero() {
			last = e.CreationTimestamp.Time
		}
		count := e.Count
		if count == 0 {
			count = 1
		}
		out = append(out, Event{Type: e.Type, Reason: e.Reason, Object: e.InvolvedObject.Kind + "/" + e.InvolvedObject.Name, Message: e.Message, Count: count, Last: last})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Last.After(out[j].Last) })
	if len(out) > maxEvents {
		out = out[:maxEvents]
	}
	return out, nil
}
