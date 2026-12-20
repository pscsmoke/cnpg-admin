package tui

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

func readCluster(t *testing.T, c client.Client, m Model) *cnpgv1.Cluster {
	t.Helper()
	s := m.os.src
	var got cnpgv1.Cluster
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: s.Namespace, Name: s.Name}, &got); err != nil {
		t.Fatal(err)
	}
	return &got
}

func TestOperateHibernateAndWake(t *testing.T) {
	m, c, _ := newOperateModel(t)
	m = pressExec(m, "O")
	m = pressExec(m, "h")
	if m.os.stage != oReview || !strings.Contains(screen(m), "Hibernate cluster billing") || !strings.Contains(screen(m), `Type "billing"`) {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = typeText(m, "billing")
	m = pressExec(m, "enter")
	if got := readCluster(t, c, m).Annotations[cluster.HibernationAnnotation]; got != "on" {
		t.Fatalf("hibernation = %q", got)
	}
	if !strings.Contains(screen(m), "hibernating") {
		t.Fatalf("screen should show hibernation:\n%s", screen(m))
	}
	// h again offers to wake it up, with y/n.
	m = pressExec(m, "h")
	if !strings.Contains(screen(m), "Wake up cluster billing") || !strings.Contains(screen(m), "(y/n)") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "y")
	if got := readCluster(t, c, m).Annotations[cluster.HibernationAnnotation]; got != "off" {
		t.Fatalf("hibernation = %q", got)
	}
}

func TestOperateFenceAndRestart(t *testing.T) {
	m, c, _ := newOperateModel(t)
	m = pressExec(m, "O")
	m = press(m, "down") // billing-1, a replica
	m = pressExec(m, "f")
	if !strings.Contains(screen(m), "Fence instance billing-1") || !strings.Contains(screen(m), `Type "billing-1"`) {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = typeText(m, "billing-1")
	m = pressExec(m, "enter")
	if got := readCluster(t, c, m).Annotations[cluster.FencedAnnotation]; got != `["billing-1"]` {
		t.Fatalf("fenced = %q", got)
	}
	if !strings.Contains(screen(m), "fenced") {
		t.Fatalf("screen should mark the fenced instance:\n%s", screen(m))
	}
	// f on the fenced instance unfences it.
	m = pressExec(m, "f")
	if !strings.Contains(screen(m), "Unfence instance billing-1") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "y")
	if _, ok := readCluster(t, c, m).Annotations[cluster.FencedAnnotation]; ok {
		t.Fatal("still fenced")
	}

	m = pressExec(m, "X")
	if !strings.Contains(screen(m), "Restart every instance of cluster billing") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = typeText(m, "billing")
	m = pressExec(m, "enter")
	if got := readCluster(t, c, m).Annotations[cluster.RestartAnnotation]; got == "" {
		t.Fatal("restartedAt not set")
	}
}

func TestOperatePromoteReplicaCluster(t *testing.T) {
	m, c, _ := newOperateModel(t)
	m = pressExec(m, "O")
	m = pressExec(m, "p")
	if m.os.stage != oMain || !strings.Contains(screen(m), "not part of a replica cluster setup") {
		t.Fatalf("screen:\n%s", screen(m))
	}

	cl := readCluster(t, c, m)
	cl.Spec.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Primary: "billing-east", Source: "billing-east"}
	if err := c.Update(context.Background(), cl); err != nil {
		t.Fatal(err)
	}
	m = pressExec(m, "r")
	if !strings.Contains(screen(m), "replica cluster; primary cluster is billing-east") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "p")
	if m.os.stage != oReplica || !strings.Contains(screen(m), "Promotion token") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	// No token and the primary cluster is not here: the error says how.
	m = pressExec(m, "enter")
	if m.os.stage != oReplica || !strings.Contains(screen(m), "demotion token") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	token := base64.StdEncoding.EncodeToString([]byte(`{"latestCheckpointTimelineID":1}`))
	m = typeText(m, token)
	m = pressExec(m, "enter")
	if m.os.stage != oReview || !strings.Contains(screen(m), "Promote replica cluster billing to primary") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = typeText(m, "billing")
	m = pressExec(m, "enter")
	if r := readCluster(t, c, m).Spec.ReplicaCluster; r.Primary != "billing" || r.PromotionToken != token {
		t.Fatalf("replica = %+v", r)
	}
}

func TestOperatePromoteWithoutToken(t *testing.T) {
	m, c, _ := newOperateModel(t)
	cl := readCluster(t, c, pressExec(m, "O"))
	cl.Spec.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Primary: "billing-east", Source: "billing-east"}
	if err := c.Update(context.Background(), cl); err != nil {
		t.Fatal(err)
	}
	m = pressExec(m, "O")
	m = pressExec(m, "p")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	m = execCmd(next.(Model), cmd)
	if !strings.Contains(screen(m), "Promote without a token") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m = pressExec(m, "enter")
	if m.os.stage != oReview || !strings.Contains(screen(m), "failover") {
		t.Fatalf("screen:\n%s", screen(m))
	}
}
