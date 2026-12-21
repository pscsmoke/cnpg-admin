package cluster

import (
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

func TestPlanReload(t *testing.T) {
	ctx := context.Background()
	cl := threeNodes()
	cl.Annotations = map[string]string{"keep": "me"}
	c := opsClient(t, cl)
	now := time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC)
	p, err := PlanReload(ctx, c, ReloadRequest{Namespace: "db", Cluster: "pg"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if p.Action != "cluster.reload" || p.Confirm != "" || p.Destructive {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	got := reread(t, c, "pg")
	if got.Annotations[ReloadAnnotation] != "2026-12-21T04:00:00Z" || got.Annotations["keep"] != "me" {
		t.Fatalf("annotations = %v", got.Annotations)
	}
	// A second reload replaces the timestamp.
	p, err = PlanReload(ctx, c, ReloadRequest{Namespace: "db", Cluster: "pg"}, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	applyBoth(t, c, p)
	if got := reread(t, c, "pg"); got.Annotations[ReloadAnnotation] != "2026-12-21T05:00:00Z" {
		t.Fatalf("annotations = %v", got.Annotations)
	}

	h := threeNodes()
	h.Name = "sleepy"
	h.Annotations = map[string]string{HibernationAnnotation: "on"}
	c = opsClient(t, h)
	_, err = PlanReload(ctx, c, ReloadRequest{Namespace: "db", Cluster: "sleepy"}, now)
	wantErr(t, err, "hibernated")
}

func TestPlanConfigInPlaceResize(t *testing.T) {
	ctx := context.Background()
	c := opsClient(t, configured())
	mem := "2Gi"
	p, err := PlanConfig(ctx, c, ConfigRequest{Namespace: "db", Cluster: "pg", ResourcesUpdateStrategy: "inPlace", Requests: ResourceEdit{Memory: &mem}})
	if err != nil {
		t.Fatal(err)
	}
	var effects []string
	for _, d := range p.Diff {
		effects = append(effects, d.Field+"="+string(d.Effect))
	}
	if strings.Join(effects, ",") != "resourcesUpdateStrategy=,resources.requests.memory="+string(change.InPlace) {
		t.Fatalf("diff = %v", effects)
	}
	for _, w := range p.Warnings {
		if strings.Contains(w, "Every instance restarts") {
			t.Fatalf("in-place resize should not warn about restarts: %v", p.Warnings)
		}
	}
	applyBoth(t, c, p)
	got := reread(t, c, "pg")
	if got.Spec.ResourcesUpdateStrategy != cnpgv1.ResourcesUpdateStrategyInPlace {
		t.Fatalf("strategy = %q", got.Spec.ResourcesUpdateStrategy)
	}
	if cfg, _ := GetConfig(ctx, c, "db", "pg"); cfg.ResourcesUpdateStrategy != "inPlace" {
		t.Fatalf("config = %+v", cfg)
	}
	_, err = PlanConfig(ctx, c, ConfigRequest{Namespace: "db", Cluster: "pg", ResourcesUpdateStrategy: "sideways"})
	wantErr(t, err, "recreate or inPlace")
}
