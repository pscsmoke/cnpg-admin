package cluster

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
)

func slots17() *cnpgv1.Cluster {
	cl := threeNodes()
	cl.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:17.5-system-trixie"
	return cl
}

func TestPlanSlots(t *testing.T) {
	ctx := context.Background()
	c := opsClient(t, slots17())
	s, err := GetSlots(ctx, c, "db", "pg")
	if err != nil {
		t.Fatal(err)
	}
	if !s.HighAvailability || s.SynchronizeLogicalDecoding || s.Major != 17 || !strings.Contains(s.Summary, "set up again") {
		t.Fatalf("slots = %+v", s)
	}
	on := true
	p, err := PlanSlots(ctx, c, SlotsRequest{Namespace: "db", Cluster: "pg", SynchronizeLogicalDecoding: &on})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Diff) != 2 || p.Diff[1].Field != "postgresql.parameters.hot_standby_feedback" || p.Confirm != "" {
		t.Fatalf("diff = %+v", p.Diff)
	}
	applyBoth(t, c, p)
	got := reread(t, c, "pg")
	if !got.Spec.ReplicationSlots.HighAvailability.SynchronizeLogicalDecoding || got.Spec.PostgresConfiguration.Parameters["hot_standby_feedback"] != "on" {
		t.Fatalf("spec = %+v", got.Spec.ReplicationSlots)
	}
	s, _ = GetSlots(ctx, c, "db", "pg")
	if !strings.Contains(s.Summary, "carries on") {
		t.Fatalf("summary = %q", s.Summary)
	}

	// User-defined slots with exclusions, and a new interval.
	pats := []string{"^tmp_", "  "}
	iv := 10
	p, err = PlanSlots(ctx, c, SlotsRequest{Namespace: "db", Cluster: "pg", SynchronizeReplicas: &on, ExcludePatterns: &pats, UpdateInterval: &iv})
	if err != nil {
		t.Fatal(err)
	}
	applyBoth(t, c, p)
	got = reread(t, c, "pg")
	if sr := got.Spec.ReplicationSlots.SynchronizeReplicas; sr == nil || !*sr.Enabled || len(sr.ExcludePatterns) != 1 || got.Spec.ReplicationSlots.UpdateInterval != 10 {
		t.Fatalf("slots = %+v", got.Spec.ReplicationSlots)
	}

	// Turning logical sync off asks for the name.
	off := false
	p, err = PlanSlots(ctx, c, SlotsRequest{Namespace: "db", Cluster: "pg", SynchronizeLogicalDecoding: &off})
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "pg" {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)

	for _, tc := range []struct {
		req  SlotsRequest
		want string
	}{
		{SlotsRequest{HighAvailability: &off, SynchronizeLogicalDecoding: &on}, "keep them on"},
		{SlotsRequest{ExcludePatterns: &[]string{"("}}, "regular expression"},
		{SlotsRequest{UpdateInterval: &[]int{0}[0]}, "at least 1"},
		{SlotsRequest{SynchronizeReplicas: &off}, "exclude patterns apply only"},
		{SlotsRequest{SynchronizeReplicas: &on}, "nothing to change"},
	} {
		tc.req.Namespace, tc.req.Cluster = "db", "pg"
		_, err := PlanSlots(ctx, c, tc.req)
		wantErr(t, err, tc.want)
	}

	// PostgreSQL 16 needs pg_failover_slots.
	old := threeNodes()
	old.Name = "old"
	old.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:16.9"
	c = opsClient(t, old)
	_, err = PlanSlots(ctx, c, SlotsRequest{Namespace: "db", Cluster: "old", SynchronizeLogicalDecoding: &on})
	wantErr(t, err, "pg_failover_slots")
	old.Spec.PostgresConfiguration.AdditionalLibraries = []string{"pg_failover_slots"}
	c = opsClient(t, old)
	p, err = PlanSlots(ctx, c, SlotsRequest{Namespace: "db", Cluster: "old", SynchronizeLogicalDecoding: &on})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Diff) != 1 {
		t.Fatalf("diff = %+v", p.Diff)
	}
	applyBoth(t, c, p)
}
