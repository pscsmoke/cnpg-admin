package cluster

import (
	"context"
	"encoding/json"
	"fmt"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// Maintenance is a cluster's node maintenance window
// (spec.nodeMaintenanceWindow), as the operator reads it.
type Maintenance struct {
	// InProgress is true while the window is open.
	InProgress bool `json:"inProgress"`
	// ReusePVC is true when an instance on a drained node waits for the
	// node and its volume to come back, false when it is rebuilt on
	// another node with a new volume. CNPG's default is true.
	ReusePVC bool `json:"reusePVC"`
}

// MaintenanceOf reads the node maintenance window, with CNPG's defaults.
func MaintenanceOf(cl *cnpgv1.Cluster) Maintenance {
	m := Maintenance{ReusePVC: true}
	if w := cl.Spec.NodeMaintenanceWindow; w != nil {
		m.InProgress = w.InProgress
		if w.ReusePVC != nil {
			m.ReusePVC = *w.ReusePVC
		}
	}
	return m
}

// MaintenanceRequest opens (InProgress) or closes a cluster's node
// maintenance window.
type MaintenanceRequest struct {
	Namespace  string `json:"-"`
	Cluster    string `json:"-"`
	InProgress bool   `json:"inProgress"`
	// ReusePVC sets spec.nodeMaintenanceWindow.reusePVC; nil keeps the
	// current value (CNPG's default is true).
	ReusePVC *bool `json:"reusePVC,omitempty"`
}

// PlanMaintenance plans what "kubectl cnpg maintenance set|unset" does:
// patch spec.nodeMaintenanceWindow. While the window is open the operator
// lets nodes be drained: with reusePVC it removes the PodDisruptionBudgets
// and waits for the node to bring the instance's volume back; without it,
// it rebuilds an evicted instance on another node with a new volume.
func PlanMaintenance(ctx context.Context, c client.Reader, req MaintenanceRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	cur := MaintenanceOf(cl)
	next := Maintenance{InProgress: req.InProgress, ReusePVC: cur.ReusePVC}
	if req.ReusePVC != nil {
		next.ReusePVC = *req.ReusePVC
	}
	switch {
	case !req.InProgress && !cur.InProgress:
		return nil, fmt.Errorf("cluster %s has no node maintenance window in progress", cl.Name)
	case req.InProgress && cur.InProgress && next.ReusePVC == cur.ReusePVC:
		return nil, fmt.Errorf("cluster %s is already in a node maintenance window (reusePVC %s)", cl.Name, onOff(cur.ReusePVC))
	}

	body, err := json.Marshal(map[string]any{"spec": map[string]any{
		"nodeMaintenanceWindow": map[string]any{"inProgress": next.InProgress, "reusePVC": next.ReusePVC},
	}})
	if err != nil {
		return nil, err
	}
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	reuse := next.ReusePVC
	after.Spec.NodeMaintenanceWindow = &cnpgv1.NodeMaintenanceWindow{InProgress: next.InProgress, ReusePVC: &reuse}

	target := change.Target{Namespace: cl.Namespace, Cluster: cl.Name}
	step := change.Step{
		Verb: change.Patch, Kind: "Cluster", Object: after, Patch: client.RawPatch(types.MergePatchType, body),
		Why: fmt.Sprintf("set spec.nodeMaintenanceWindow to inProgress: %t, reusePVC: %t, as kubectl cnpg maintenance does", next.InProgress, next.ReusePVC),
	}
	var p *change.Plan
	switch {
	case !req.InProgress:
		p = &change.Plan{Action: "cluster.maintenance.unset", Target: target, Title: "End the node maintenance window of cluster " + cl.Name}
	case cur.InProgress:
		p = &change.Plan{Action: "cluster.maintenance.set", Target: target, Title: fmt.Sprintf("Turn reusePVC %s in the node maintenance window of cluster %s", onOff(next.ReusePVC), cl.Name), Confirm: cl.Name}
	default:
		p = &change.Plan{Action: "cluster.maintenance.set", Target: target, Title: "Start a node maintenance window on cluster " + cl.Name, Confirm: cl.Name}
	}
	p.Steps = []change.Step{step}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Maintenance now", maintenanceWords(cur))
	p.Add("Maintenance after", maintenanceWords(next))
	p.Add("Instances", fmt.Sprintf("%d: %s", cl.Spec.Instances, orNoneList(instanceNames(cl))))

	if !req.InProgress {
		p.Warnings = append(p.Warnings, "The operator brings back the PodDisruptionBudgets and its usual self-healing; drains are guarded again.")
		return p, nil
	}
	if next.ReusePVC {
		p.Warnings = append(p.Warnings,
			"The operator removes the cluster's PodDisruptionBudgets, so draining a node shuts down the instance on it right away. That instance stays down until the node (and its volume) comes back.",
			"If the primary is on a drained node, writes stop until a replica is promoted or the node returns.")
	} else {
		p.Warnings = append(p.Warnings,
			"An instance evicted from a drained node is rebuilt on another node with a new volume, cloned from the primary, and its old volume is deleted. Only worth it when a clone takes less time than the node is away.")
		if cl.Spec.Instances <= 1 {
			p.Warnings = append(p.Warnings, "With 1 instance and reusePVC off, CNPG still refuses to drain the node, since that would lose the only copy of the data. Turn reusePVC on (accepting downtime) or scale up and switch over first.")
		}
	}
	p.Warnings = append(p.Warnings, "Keep the window short: self-healing, rolling updates and PodDisruptionBudgets are limited while it is open. End it when the node work is done.")
	if cl.Spec.EnablePDB != nil && !*cl.Spec.EnablePDB {
		p.Warnings = append(p.Warnings, "spec.enablePDB is already false, so this cluster has no PodDisruptionBudgets to remove.")
	} else {
		p.Warnings = append(p.Warnings, "CNPG now recommends spec.enablePDB for drains instead of the maintenance window, which it keeps for clusters on node-local storage.")
	}
	return p, nil
}

func maintenanceWords(m Maintenance) string {
	if !m.InProgress {
		return fmt.Sprintf("off (reusePVC %s)", onOff(m.ReusePVC))
	}
	if m.ReusePVC {
		return "in progress, reusePVC on: wait for the node and reuse the volume"
	}
	return "in progress, reusePVC off: rebuild evicted instances elsewhere on new volumes"
}
