package cluster

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/utils/ptr"
)

func TestPlanMaintenance(t *testing.T) {
	ctx := context.Background()
	c := opsClient(t, threeNodes())
	req := MaintenanceRequest{Namespace: "db", Cluster: "pg"}

	_, err := PlanMaintenance(ctx, c, req)
	wantErr(t, err, "no node maintenance window in progress")

	// Set with CNPG's default reusePVC (on).
	req.InProgress = true
	p, err := PlanMaintenance(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Action != "cluster.maintenance.set" || p.Confirm != "pg" || !strings.Contains(strings.Join(p.Warnings, " "), "removes the cluster's PodDisruptionBudgets") {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	if got := MaintenanceOf(reread(t, c, "pg")); !got.InProgress || !got.ReusePVC {
		t.Fatalf("after set: %+v", got)
	}

	_, err = PlanMaintenance(ctx, c, req)
	wantErr(t, err, "already in a node maintenance window")

	// Turn reusePVC off while in progress.
	req.ReusePVC = ptr.To(false)
	p, err = PlanMaintenance(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Title, "reusePVC off") {
		t.Fatalf("title = %q", p.Title)
	}
	applyBoth(t, c, p)
	if got := MaintenanceOf(reread(t, c, "pg")); !got.InProgress || got.ReusePVC {
		t.Fatalf("after reusePVC off: %+v", got)
	}

	// Unset keeps reusePVC as it is.
	p, err = PlanMaintenance(ctx, c, MaintenanceRequest{Namespace: "db", Cluster: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "" || p.Action != "cluster.maintenance.unset" {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	if got := MaintenanceOf(reread(t, c, "pg")); got.InProgress || got.ReusePVC {
		t.Fatalf("after unset: %+v", got)
	}
}

func TestPlanMaintenanceSingleInstance(t *testing.T) {
	cl := threeNodes()
	cl.Spec.Instances = 1
	cl.Spec.EnablePDB = ptr.To(false)
	c := opsClient(t, cl)
	p, err := PlanMaintenance(context.Background(), c, MaintenanceRequest{Namespace: "db", Cluster: "pg", InProgress: true, ReusePVC: ptr.To(false)})
	if err != nil {
		t.Fatal(err)
	}
	w := strings.Join(p.Warnings, " ")
	if !strings.Contains(w, "CNPG still refuses to drain") || !strings.Contains(w, "enablePDB is already false") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
	if MaintenanceOf(&cnpgv1.Cluster{}) != (Maintenance{ReusePVC: true}) {
		t.Fatal("default maintenance")
	}
}
