package tui

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"github.com/charmbracelet/x/ansi"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/podlog"
	"github.com/pscsmoke/cnpg-admin/internal/core/support"
)

func TestFleetShowsTheSupportCheck(t *testing.T) {
	m := newLoaded(t)
	snap := sampleSnapshot()
	snap.Results[2].Clusters[0].Support = &support.Report{Level: support.Critical, CertLevel: support.OK,
		Postgres: support.Status{Version: "14.25"},
		Findings: []support.Finding{{Level: support.Critical, Text: "PostgreSQL 14 reached end of life on 2026-11-12"}}}
	m = step(m, snapshotMsg(snap))
	out := screen(m)
	if !strings.Contains(out, "CHECK") || !strings.Contains(out, "✖ critical") {
		t.Fatalf("no CHECK column:\n%s", out)
	}
	// The problems filter keeps the cluster with the version finding.
	m = press(m, "p")
	if !strings.Contains(names(m), "billing") {
		t.Fatalf("problems = %s", names(m))
	}
	for m.rows[m.cursor].Name != "billing" {
		m = press(m, "down")
	}
	m = press(m, "enter")
	if out := screen(m); !strings.Contains(out, "PostgreSQL 14.25") || !strings.Contains(out, "reached end of life") {
		t.Fatalf("details:\n%s", out)
	}
}

func TestOperateDeleteNeedsNamespaceAndName(t *testing.T) {
	m, c, _ := newOperateModel(t)
	sel, _ := m.Selected()
	m = pressExec(m, "O")
	if !strings.Contains(screen(m), "d delete cluster") {
		t.Fatalf("footer:\n%s", screen(m))
	}
	m = pressExec(m, "d")
	out := screen(m)
	if m.os.stage != oReview || !strings.Contains(out, "Delete cluster billing and all its data") || !strings.Contains(out, `Type "db/billing"`) || !strings.Contains(out, "cannot be undone") {
		t.Fatalf("screen:\n%s", out)
	}
	m = typeText(m, "billing")
	m = pressExec(m, "enter")
	if m.os.stage != oReview || !strings.Contains(screen(m), "exactly") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	for range "billing" {
		m = press(m, "backspace")
	}
	m = typeText(m, "db/billing")
	m = pressExec(m, "enter")
	if m.os.active || !strings.Contains(screen(m), "✓ Delete cluster billing") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	var got cnpgv1.Cluster
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name}, &got); !apierrors.IsNotFound(err) {
		t.Fatalf("cluster still there: %v", err)
	}
}

func TestOperateLogsOfAllInstancesAndReport(t *testing.T) {
	m, _, _ := newOperateModel(t)
	m.cfg.Operate.LogsAll = func(ctx context.Context, kc string, req podlog.Request) (*podlog.AllResult, error) {
		l1 := podlog.Parse(`{"level":"info","ts":"2026-12-20T10:00:00Z","msg":"from one"}`)
		l1.Pod = "billing-1"
		l2 := podlog.Parse(`{"level":"info","ts":"2026-12-20T10:00:01Z","msg":"from two"}`)
		l2.Pod = "billing-2"
		return &podlog.AllResult{Instances: []string{"billing-2", "billing-1"}, Lines: []podlog.Line{l1, l2},
			Errors: map[string]string{"billing-3": "container not running"}}, nil
	}
	wrote := ""
	m.cfg.Operate.Report = func(ctx context.Context, kc, ns, name string) (string, error) {
		wrote = ns + "/" + name
		return "/tmp/cnpg-report-db-billing.md", nil
	}
	m = pressExec(m, "O")
	m = pressExec(m, "l")
	m = pressExec(m, "a")
	out := screen(m)
	if !strings.Contains(out, "Logs of every instance") || !strings.Contains(out, "billing-1 │") || !strings.Contains(out, "billing-2 │") || !strings.Contains(out, "could not read billing-3") {
		t.Fatalf("screen:\n%s", out)
	}
	m = pressExec(m, "a")
	if out := screen(m); !strings.Contains(out, "Log of billing-2") {
		t.Fatalf("back to one instance:\n%s", out)
	}
	m = press(m, "esc")
	m = pressExec(m, "D")
	if wrote != "db/billing" || !strings.Contains(screen(m), "Diagnostics report written to /tmp/cnpg-report-db-billing.md") {
		t.Fatalf("report %q:\n%s", wrote, screen(m))
	}
}

func TestReplicationSummary(t *testing.T) {
	if got := replicationSummary(nil); got != "-" {
		t.Fatalf("nil = %q", got)
	}
	r := &cluster.Replication{Level: cluster.ReplCritical, Diverged: []cluster.Diverged{{Instance: "pg-2"}},
		Quorum: &cluster.Quorum{Found: true, R: 0, W: 1, N: 2}, Problems: []string{"automatic failover is blocked"}}
	got := ansi.Strip(replicationSummary(r))
	for _, want := range []string{"critical", "failover blocked (R0+W1 ≤ N2)", "diverged pg-2", "automatic failover is blocked"} {
		if !strings.Contains(got, want) {
			t.Errorf("summary %q lacks %q", got, want)
		}
	}
}
