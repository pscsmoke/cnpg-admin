//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/tui"
)

// addUnreachableContext adds a context whose API server refuses connections.
func addUnreachableContext(t *testing.T, path string) {
	t.Helper()
	cfg, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Clusters["dead"] = &clientcmdapi.Cluster{Server: "https://127.0.0.1:1"}
	cfg.AuthInfos["dead"] = &clientcmdapi.AuthInfo{Token: "x"}
	cfg.Contexts["dead"] = &clientcmdapi.Context{Cluster: "dead", AuthInfo: "dead"}
	if err := clientcmd.WriteToFile(*cfg, path); err != nil {
		t.Fatal(err)
	}
}

func TestFleetAcrossContexts(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	addUnreachableContext(t, kubeconfig)
	ctx := context.Background()
	for _, ns := range []string{"databases", "analytics"} {
		if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
			t.Fatal(err)
		}
	}
	createCluster(t, c, "databases", "orders", 3, 3, cnpgv1.PhaseHealthy)
	createCluster(t, c, "databases", "billing", 3, 2, cnpgv1.PhaseHealthy)
	createCluster(t, c, "analytics", "warehouse", 2, 2, "Switchover in progress")

	l := kube.Loader{Kubeconfig: kubeconfig}
	all, err := l.Contexts()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, kc := range all {
		names = append(names, kc.Name)
	}
	fetch := func(ctx context.Context, now time.Time) fleet.Snapshot {
		return fleet.Fetch(ctx, names, fleet.KubeLister(l, fleet.Scope{AllNamespaces: true}), fleet.Options{Timeout: 5 * time.Second}, now)
	}

	snap := fetch(ctx, time.Now())
	if len(snap.Results) != 2 {
		t.Fatalf("results = %+v", snap.Results)
	}
	if f := snap.Failed(); len(f) != 1 || f[0].Context != "dead" {
		t.Fatalf("failed = %+v", f)
	}
	if n := len(snap.Clusters()); n != 3 {
		t.Fatalf("clusters = %d, want 3", n)
	}

	m := tui.New(ctx, tui.Config{Fetch: fetch})
	var model tea.Model = m
	model, _ = model.Update(tea.WindowSizeMsg{Width: 160, Height: 30})
	model, _ = model.Update(m.Init()())
	screen := ansi.Strip(model.View().Content)
	t.Logf("\n%s", screen)
	for _, want := range []string{"3 clusters", "1 healthy", "1 degraded", "1 working", "2 contexts (1 unreachable)", "billing", "warehouse", `context "dead"`} {
		if !strings.Contains(screen, want) {
			t.Errorf("screen missing %q", want)
		}
	}
	// Problems first: billing (Degraded) is the top row.
	lines := strings.Split(screen, "\n")
	for i, l := range lines {
		if strings.Contains(l, "CONTEXT") {
			if !strings.Contains(lines[i+1], "billing") {
				t.Errorf("first row is not billing: %q", lines[i+1])
			}
			break
		}
	}
}
