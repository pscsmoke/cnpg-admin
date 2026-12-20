package cluster

import (
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func opsClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&cnpgv1.Cluster{}).Build()
}

func threeNodes() *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
		Spec:       cnpgv1.ClusterSpec{Instances: 3, StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}},
		Status: cnpgv1.ClusterStatus{
			Phase:          cnpgv1.PhaseHealthy,
			CurrentPrimary: "pg-1",
			TargetPrimary:  "pg-1",
			InstanceNames:  []string{"pg-1", "pg-2", "pg-3"},
			InstancesStatus: map[cnpgv1.PodStatus][]string{
				cnpgv1.PodHealthy: {"pg-1", "pg-2"},
				cnpgv1.PodFailed:  {"pg-3"},
			},
		},
	}
}

func TestPlanSwitchover(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	c := opsClient(t, threeNodes())
	req := SwitchoverRequest{Namespace: "db", Cluster: "pg"}

	for target, want := range map[string]string{
		"":     "healthy replicas: pg-2",
		"pg-1": "already the primary",
		"pg-3": "not a healthy replica",
		"pg-9": "not an instance",
	} {
		req.Target = target
		if _, err := PlanSwitchover(ctx, c, req, now); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("target %q: err = %v, want %q", target, err, want)
		}
	}

	req.Target = "pg-2"
	p, err := PlanSwitchover(ctx, c, req, now)
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "pg-2" || p.Steps[0].Verb != "patch-status" {
		t.Fatalf("plan = %+v", p)
	}
	if err := p.Apply(ctx, c, true); err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.TargetPrimary != "pg-2" || got.Status.Phase != cnpgv1.PhaseSwitchover || got.Status.TargetPrimaryTimestamp == "" {
		t.Fatalf("status = %+v", got.Status)
	}
	// Planned again now, it is refused: a switchover is in progress.
	if _, err := PlanSwitchover(ctx, c, req, now); err == nil || !strings.Contains(err.Error(), "in progress") {
		t.Fatalf("err = %v", err)
	}
	// The old plan no longer applies: its test of targetPrimary fails.
	if err := p.Apply(ctx, c, false); err == nil {
		t.Fatal("stale switchover applied")
	}
}

func TestPlanScale(t *testing.T) {
	ctx := context.Background()
	cl := threeNodes()
	cl.Spec.MaxSyncReplicas = 1
	c := opsClient(t, cl)
	req := ScaleRequest{Namespace: "db", Cluster: "pg"}
	for n, want := range map[int]string{0: "at least 1", 3: "already has 3", 1: "maxSyncReplicas"} {
		req.Instances = n
		if _, err := PlanScale(ctx, c, req); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("instances %d: err = %v, want %q", n, err, want)
		}
	}

	req.Instances = 5
	up, err := PlanScale(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if up.Confirm != "" || !strings.HasPrefix(up.Title, "Scale up") {
		t.Fatalf("plan = %+v", up)
	}

	req.Instances = 2
	down, err := PlanScale(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if down.Confirm != "pg" || !strings.Contains(detail(down.Details, "Removed"), "pg-3") {
		t.Fatalf("plan = %+v", down)
	}
	if err := down.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Instances != 2 {
		t.Fatalf("instances = %d", got.Spec.Instances)
	}
	// The scale-up plan was made for 3 instances; it must not apply now.
	if err := up.Apply(ctx, c, false); err == nil {
		t.Fatal("stale scale applied")
	}
}

func detail(ds []change.Detail, label string) string {
	for _, d := range ds {
		if d.Label == label {
			return d.Value
		}
	}
	return ""
}
