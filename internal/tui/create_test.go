package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/access"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/provision"
)

// newCreateModel opens a fleet view whose new cluster screen runs the real
// core against a fake API server.
func newCreateModel(t *testing.T, allowed bool) (Model, client.Client) {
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
	m = step(m, tea.WindowSizeMsg{Width: 140, Height: 50})
	m = step(m, m.Init()())
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "fast"}, Provisioner: "ebs.csi.aws.com"},
	).Build()
	m.cfg.Create = &CreateConfig{
		Options: func(ctx context.Context, kc, ns string) (provision.Options, error) {
			o := provision.ReadOptions(ctx, c, ns)
			// The fake cannot answer access reviews; answer them here.
			o.Access = map[string]access.Result{"createCluster": {Allowed: allowed}, "createSchedule": {Allowed: allowed}}
			return o, nil
		},
		Plan: func(ctx context.Context, kc string, build Builder) (*change.Plan, error) {
			p, err := build(ctx, c)
			if err != nil {
				return nil, err
			}
			return p, p.Apply(ctx, c, true)
		},
		Apply: func(ctx context.Context, kc string, p *change.Plan) error { return p.Apply(ctx, c, false) },
	}
	return m, c
}

func createExec(m Model, cmd tea.Cmd) Model {
	if cmd == nil {
		return m
	}
	// Cursor blinks and other timers would block; skip commands that do
	// not answer at once (core calls against the fake answer in ms).
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(100 * time.Millisecond):
		return m
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			m = createExec(m, c)
		}
		return m
	}
	switch msg.(type) {
	case createOptionsMsg, createPlanMsg, createAppliedMsg:
		next, cmd := m.Update(msg)
		return createExec(next.(Model), cmd)
	case snapshotMsg:
		next, _ := m.Update(msg)
		return next.(Model)
	}
	return m
}

func createPress(m Model, keys ...string) Model {
	for _, k := range keys {
		var msg tea.KeyPressMsg
		switch k {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "tab":
			msg = tea.KeyPressMsg{Code: tea.KeyTab}
		case "right":
			msg = tea.KeyPressMsg{Code: tea.KeyRight}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		default:
			msg = tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
		}
		next, cmd := m.Update(msg)
		m = createExec(next.(Model), cmd)
	}
	return m
}

func TestCreateClusterFromPresetWithSchedule(t *testing.T) {
	m, c := newCreateModel(t, true)
	if !strings.Contains(screen(m), "N new") {
		t.Fatalf("footer should offer N:\n%s", screen(m))
	}
	sel, _ := m.Selected()
	m = createPress(m, "N")
	if !m.cs.active || m.cs.kubeContext() != sel.Context || m.cs.namespace() != sel.Namespace || m.cs.focus != cfName {
		t.Fatalf("form = %+v", m.cs)
	}
	m = createPress(m, strings.Split("ledger", "")...)
	// Preset → ha; storage class → fast; backups → volume snapshots.
	m = createPress(m, "tab", "right", "tab", "tab", "tab", "right", "tab", "tab", "right", "right")
	out := screen(m)
	for _, want := range []string{"ha · High availability", "fast", "volume snapshots", "Snapshot class", provision.DefaultSchedule} {
		if !strings.Contains(out, want) {
			t.Fatalf("screen lacks %q:\n%s", want, out)
		}
	}
	m = createPress(m, "tab", "tab", "tab", "right", "enter")
	if m.cs.stage != cReview {
		t.Fatalf("stage = %d, err = %v\n%s", m.cs.stage, m.cs.err, screen(m))
	}
	out = screen(m)
	if !strings.Contains(out, "Create cluster ledger in "+sel.Namespace+" (High availability)") || !strings.Contains(out, `Type "ledger" to create it`) ||
		!strings.Contains(out, "create ScheduledBackup ledger-backup") {
		t.Fatalf("review:\n%s", out)
	}

	// A wrong name creates nothing.
	m = createPress(m, "l", "e", "d", "enter")
	if m.cs.stage != cReview || !strings.Contains(screen(m), "exactly") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	var cl cnpgv1.Cluster
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: sel.Namespace, Name: "ledger"}, &cl); err == nil {
		t.Fatal("created without confirmation")
	}
	m = createPress(m, "g", "e", "r", "enter")
	if m.cs.stage != cDone || !strings.Contains(screen(m), "Created "+sel.Namespace+"/ledger") {
		t.Fatalf("stage = %d err = %v\n%s", m.cs.stage, m.cs.err, screen(m))
	}
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: sel.Namespace, Name: "ledger"}, &cl); err != nil {
		t.Fatal(err)
	}
	if cl.Spec.Instances != 3 || *cl.Spec.StorageConfiguration.StorageClass != "fast" || cl.Spec.Backup.VolumeSnapshot == nil {
		t.Fatalf("cluster = %+v", cl.Spec)
	}
	var sb cnpgv1.ScheduledBackup
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: sel.Namespace, Name: "ledger-backup"}, &sb); err != nil || !*sb.Spec.Immediate {
		t.Fatalf("schedule = %+v, %v", sb.Spec, err)
	}
	m = createPress(m, "x")
	if m.cs.active {
		t.Fatal("any key should return to the fleet")
	}
}

func TestCreateClusterRefusedByRBAC(t *testing.T) {
	m, _ := newCreateModel(t, false)
	m = createPress(m, "N", "x", "enter")
	m = createPress(m, "ctrl+s")
	if !strings.Contains(screen(m), "RBAC does not let you create clusters") || m.cs.stage != cForm {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = createPress(m, "esc")
	if m.cs.active {
		t.Fatal("esc should close the form")
	}
}
