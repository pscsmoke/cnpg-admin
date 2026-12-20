package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/credentials"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/podlog"
)

// newOperateModel opens a fleet view whose operations screen runs the real
// core against a fake API server holding the selected cluster.
func newOperateModel(t *testing.T) (Model, client.Client, *[]podlog.Request) {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	snap := sampleSnapshot()
	m := New(context.Background(), Config{
		Fetch: func(context.Context, time.Time) fleet.Snapshot { return snap },
		Now:   func() time.Time { return now },
	})
	m = step(m, tea.WindowSizeMsg{Width: 140, Height: 40})
	m = step(m, m.Init()())
	sel, _ := m.Selected() // prod/db/billing, primary billing-2

	c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&cnpgv1.Cluster{}).WithObjects(
		&cnpgv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: sel.Namespace, Name: sel.Name},
			Spec: cnpgv1.ClusterSpec{
				Instances:             3,
				EnableSuperuserAccess: ptr.To(true),
				Plugins:               []cnpgv1.PluginConfiguration{{Name: "barman-cloud.cloudnative-pg.io", IsWALArchiver: ptr.To(true)}},
			},
			Status: cnpgv1.ClusterStatus{
				Phase: cnpgv1.PhaseHealthy, CurrentPrimary: "billing-2", TargetPrimary: "billing-2",
				InstanceNames:   []string{"billing-1", "billing-2", "billing-3"},
				InstancesStatus: map[cnpgv1.PodStatus][]string{cnpgv1.PodHealthy: {"billing-1", "billing-2", "billing-3"}},
			},
		},
	).Build()
	var logReqs []podlog.Request
	m.cfg.Operate = &OperateConfig{
		Detail: func(ctx context.Context, kc, ns, name string) (*cluster.Detail, error) {
			return cluster.Get(ctx, c, kc, ns, name, now)
		},
		Plan: func(ctx context.Context, kc string, build Builder) (*change.Plan, error) {
			p, err := build(ctx, c)
			if err != nil {
				return nil, err
			}
			return p, p.Apply(ctx, c, true)
		},
		Apply: func(ctx context.Context, kc string, p *change.Plan) error { return p.Apply(ctx, c, false) },
		Logs: func(ctx context.Context, kc string, req podlog.Request) (*podlog.Result, error) {
			logReqs = append(logReqs, req)
			pod := req.Instance
			if pod == "" {
				pod = "billing-2"
			}
			return &podlog.Result{Pod: pod, Instances: []string{"billing-1", "billing-2", "billing-3"}, Lines: []podlog.Line{
				podlog.Parse(`{"level":"info","ts":"2026-12-20T10:00:00Z","logger":"postgres","msg":"record","record":{"error_severity":"LOG","message":"checkpoint complete on ` + pod + `"}}`),
			}}, nil
		},
		Credentials: func(ctx context.Context, kc, ns, name string, u credentials.User, reveal bool) (*credentials.Credentials, error) {
			return &credentials.Credentials{User: u, Secret: name + "-" + string(u), Username: string(u), Password: map[bool]string{true: "hunter2", false: credentials.Mask}[reveal], Host: name + "-rw", Port: "5432", Revealed: reveal}, nil
		},
	}
	return m, c, &logReqs
}

func TestOperateSwitchoverNeedsTheInstanceName(t *testing.T) {
	m, c, _ := newOperateModel(t)
	sel, _ := m.Selected()
	if !strings.Contains(screen(m), "O operate") {
		t.Fatalf("footer should offer O:\n%s", screen(m))
	}
	m = pressExec(m, "O")
	out := screen(m)
	if !m.os.active || !strings.Contains(out, "billing-2") || !strings.Contains(out, "primary") || !strings.Contains(out, "plugin barman-cloud") {
		t.Fatalf("screen:\n%s", out)
	}
	// The primary is listed first; move to billing-1 and switch over to it.
	m = press(m, "down")
	m = pressExec(m, "w")
	if m.os.stage != oReview || !strings.Contains(screen(m), "Switch over cluster billing to billing-1") || !strings.Contains(screen(m), `Type "billing-1"`) {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = typeText(m, "billing-3")
	m = pressExec(m, "enter")
	if m.os.stage != oReview || !strings.Contains(screen(m), "exactly") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	for range "billing-3" {
		m = press(m, "backspace")
	}
	m = typeText(m, "billing-1")
	m = pressExec(m, "enter")
	if m.os.stage != oMain || !strings.Contains(screen(m), "✓ Switch over cluster billing") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	var got cnpgv1.Cluster
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.TargetPrimary != "billing-1" {
		t.Fatalf("targetPrimary = %q", got.Status.TargetPrimary)
	}
	if !strings.Contains(screen(m), "Switching to") {
		t.Fatalf("screen should show the switchover:\n%s", screen(m))
	}
}

func TestOperateBackupAndScale(t *testing.T) {
	m, c, _ := newOperateModel(t)
	sel, _ := m.Selected()
	m = pressExec(m, "O")

	m = pressExec(m, "b")
	if m.os.stage != oReview || !strings.Contains(screen(m), "Back up cluster billing now") || !strings.Contains(screen(m), "(y/n)") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "y")
	var list cnpgv1.BackupList
	if err := c.List(context.Background(), &list, client.InNamespace(sel.Namespace)); err != nil || len(list.Items) != 1 || list.Items[0].Spec.Method != cnpgv1.BackupMethodPlugin {
		t.Fatalf("backups = %+v, %v", list.Items, err)
	}

	m = press(m, "i")
	if m.os.stage != oScale {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = press(m, "-")
	m = pressExec(m, "enter")
	if m.os.stage != oReview || !strings.Contains(screen(m), "Scale down cluster billing from 3 to 2") || !strings.Contains(screen(m), `Type "billing"`) {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = typeText(m, "billing")
	m = pressExec(m, "enter")
	var got cnpgv1.Cluster
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: sel.Namespace, Name: sel.Name}, &got); err != nil || got.Spec.Instances != 2 {
		t.Fatalf("instances = %d, %v", got.Spec.Instances, err)
	}
}

func TestOperateLogsAndCredentials(t *testing.T) {
	m, _, reqs := newOperateModel(t)
	m = pressExec(m, "O")

	m = pressExec(m, "l")
	if m.os.stage != oLogs || !strings.Contains(screen(m), "checkpoint complete on billing-2") || !strings.Contains(screen(m), "LOG") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	m = execCmd(next.(Model), cmd)
	if last := (*reqs)[len(*reqs)-1]; last.Instance != "billing-3" {
		t.Fatalf("log request = %+v", last)
	}
	m = press(m, "esc")

	m = pressExec(m, "c")
	if m.os.stage != oCreds || !strings.Contains(screen(m), credentials.Mask) || strings.Contains(screen(m), "hunter2") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "v")
	if !strings.Contains(screen(m), "hunter2") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = press(m, "esc")
	if m.os.creds != nil || m.os.reveal {
		t.Fatal("the revealed secret should be forgotten on leaving")
	}
}
