package cluster

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestPlanQueryAudit(t *testing.T) {
	ctx := context.Background()
	cl := threeNodes()
	cl.Spec.PrimaryUpdateStrategy = cnpgv1.PrimaryUpdateStrategySupervised
	c := opsClient(t, cl)
	get := func() *cnpgv1.Cluster {
		var got cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
			t.Fatal(err)
		}
		return &got
	}

	if _, err := PlanQueryAudit(ctx, c, QueryAuditRequest{Namespace: "db", Cluster: "pg", Classes: []string{"ddl,bogus"}}); err == nil || !strings.Contains(err.Error(), `unknown audit class "bogus"`) {
		t.Fatalf("err = %v", err)
	}
	if _, err := PlanQueryAudit(ctx, c, QueryAuditRequest{Namespace: "db", Cluster: "pg", Off: true}); err == nil || !strings.Contains(err.Error(), "already off") {
		t.Fatalf("err = %v", err)
	}

	// Turning it on with no parameters map yet: merge patch, restart, confirm.
	p, err := PlanQueryAudit(ctx, c, QueryAuditRequest{Namespace: "db", Cluster: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "pg" || p.Action != "cluster.query-audit" || !strings.Contains(p.Title, "Turn on") {
		t.Fatalf("plan = %+v", p)
	}
	all := strings.Join(p.Warnings, "\n")
	for _, want := range []string{"restart", "supervised", "must include the pgaudit extension", "passwords"} {
		if !strings.Contains(all, want) && !strings.Contains(detail(p.Details, "Restart"), want) {
			t.Errorf("plan lacks %q:\n%s", want, all)
		}
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	q := QueryAuditOf(get())
	if !q.Enabled || strings.Join(q.Classes, ",") != "ddl,role" || q.LogCatalog || q.LogParameter {
		t.Fatalf("after on: %+v", q)
	}

	// Changing classes: JSON patch with tests, no restart, no confirmation.
	p, err = PlanQueryAudit(ctx, c, QueryAuditRequest{Namespace: "db", Cluster: "pg", Classes: []string{"all", "-misc"}, LogRelation: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "" || !strings.Contains(strings.Join(p.Warnings, " "), "every SELECT") {
		t.Fatalf("plan = %+v", p)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	q = QueryAuditOf(get())
	if strings.Join(q.Classes, ",") != "all,-misc" || !q.LogRelation {
		t.Fatalf("after change: %+v", q)
	}
	if _, err := PlanQueryAudit(ctx, c, QueryAuditRequest{Namespace: "db", Cluster: "pg", Classes: []string{"all", "-misc"}, LogRelation: true}); err == nil || !strings.Contains(err.Error(), "nothing to change") {
		t.Fatalf("err = %v", err)
	}

	// A change made by someone else since planning is refused.
	stale, err := PlanQueryAudit(ctx, c, QueryAuditRequest{Namespace: "db", Cluster: "pg", Classes: []string{"ddl"}})
	if err != nil {
		t.Fatal(err)
	}
	other := get()
	other.Spec.PostgresConfiguration.Parameters["pgaudit.log"] = "write"
	if err := c.Update(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := stale.Apply(ctx, c, false); err == nil {
		t.Fatal("stale plan applied over someone else's change")
	}

	// Off removes every pgaudit parameter and keeps the others.
	other = get()
	other.Spec.PostgresConfiguration.Parameters["work_mem"] = "64MB"
	other.Spec.PostgresConfiguration.Parameters["pgaudit.role"] = "auditor"
	if err := c.Update(ctx, other); err != nil {
		t.Fatal(err)
	}
	p, err = PlanQueryAudit(ctx, c, QueryAuditRequest{Namespace: "db", Cluster: "pg", Off: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "pg" {
		t.Fatal("turning off restarts, so it needs confirmation")
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	params := get().Spec.PostgresConfiguration.Parameters
	if len(params) != 1 || params["work_mem"] != "64MB" {
		t.Fatalf("parameters = %v", params)
	}
}

func TestQueryAuditMinimalImage(t *testing.T) {
	cl := threeNodes()
	cl.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:18-minimal-trixie"
	p, err := PlanQueryAudit(context.Background(), opsClient(t, cl), QueryAuditRequest{Namespace: "db", Cluster: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "looks like a minimal image") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
}
