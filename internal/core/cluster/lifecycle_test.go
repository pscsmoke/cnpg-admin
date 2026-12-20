package cluster

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

func reread(t *testing.T, c client.Client, name string) *cnpgv1.Cluster {
	t.Helper()
	var got cnpgv1.Cluster
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: name}, &got); err != nil {
		t.Fatal(err)
	}
	return &got
}

func applyBoth(t *testing.T, c client.Client, p *change.Plan) {
	t.Helper()
	ctx := context.Background()
	if err := p.Apply(ctx, c, true); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatalf("apply: %v", err)
	}
}

func wantErr(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestPlanHibernate(t *testing.T) {
	ctx := context.Background()
	cl := threeNodes()
	cl.Annotations = map[string]string{"keep": "me"}
	c := opsClient(t, cl)
	req := HibernateRequest{Namespace: "db", Cluster: "pg"}

	_, err := PlanHibernate(ctx, c, req)
	wantErr(t, err, "not hibernated")

	req.On = true
	p, err := PlanHibernate(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "pg" || p.Steps[0].Verb != change.Patch {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	got := reread(t, c, "pg")
	if got.Annotations[HibernationAnnotation] != "on" || got.Annotations["keep"] != "me" {
		t.Fatalf("annotations = %v", got.Annotations)
	}
	_, err = PlanHibernate(ctx, c, req)
	wantErr(t, err, "already hibernated")

	req.On = false
	p, err = PlanHibernate(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "" {
		t.Fatalf("waking up should not ask for a name: %+v", p)
	}
	applyBoth(t, c, p)
	if got := reread(t, c, "pg"); got.Annotations[HibernationAnnotation] != "off" {
		t.Fatalf("annotations = %v", got.Annotations)
	}
}

func TestHibernateRefusesChangedAnnotation(t *testing.T) {
	ctx := context.Background()
	cl := threeNodes()
	cl.Annotations = map[string]string{HibernationAnnotation: "off"}
	c := opsClient(t, cl)
	p, err := PlanHibernate(ctx, c, HibernateRequest{Namespace: "db", Cluster: "pg", On: true})
	if err != nil {
		t.Fatal(err)
	}
	// Someone else changes the annotation after planning.
	now := reread(t, c, "pg")
	now.Annotations[HibernationAnnotation] = "on"
	if err := c.Update(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(ctx, c, false); err == nil {
		t.Fatal("apply should fail the JSON patch test")
	}
}

func TestPlanFence(t *testing.T) {
	ctx := context.Background()
	c := opsClient(t, threeNodes())
	req := FenceRequest{Namespace: "db", Cluster: "pg", On: true}

	_, err := PlanFence(ctx, c, req)
	wantErr(t, err, "instances: pg-1, pg-2, pg-3")
	req.Instance = "pg-9"
	_, err = PlanFence(ctx, c, req)
	wantErr(t, err, "not an instance")

	req.Instance = "pg-2"
	p, err := PlanFence(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "pg-2" {
		t.Fatalf("confirm = %q", p.Confirm)
	}
	applyBoth(t, c, p)

	req.Instance = "pg-1"
	p, err = PlanFence(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "primary") {
		t.Errorf("fencing the primary should warn: %v", p.Warnings)
	}
	applyBoth(t, c, p)
	if got := reread(t, c, "pg").Annotations[FencedAnnotation]; got != `["pg-1","pg-2"]` {
		t.Fatalf("fenced = %s", got)
	}
	_, err = PlanFence(ctx, c, req)
	wantErr(t, err, "already fenced")

	d := Describe(reread(t, c, "pg"), "ctx", time.Now())
	if !d.Instances[0].Fenced || !d.Instances[1].Fenced || d.Instances[2].Fenced {
		t.Errorf("instances = %+v", d.Instances)
	}

	req.On, req.Instance = false, "pg-3"
	_, err = PlanFence(ctx, c, req)
	wantErr(t, err, "not fenced")
	req.Instance = "pg-2"
	p, err = PlanFence(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "" {
		t.Fatalf("unfencing should not ask for a name")
	}
	applyBoth(t, c, p)
	if got := reread(t, c, "pg").Annotations[FencedAnnotation]; got != `["pg-1"]` {
		t.Fatalf("fenced = %s", got)
	}

	// Fence all, then single unfence is refused, unfence all removes it.
	req.On, req.Instance = true, FenceAll
	p, err = PlanFence(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "pg" {
		t.Fatalf("confirm = %q", p.Confirm)
	}
	applyBoth(t, c, p)
	req.On, req.Instance = false, "pg-1"
	_, err = PlanFence(ctx, c, req)
	wantErr(t, err, "whole cluster is fenced")
	req.Instance = FenceAll
	p, err = PlanFence(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	applyBoth(t, c, p)
	if _, ok := reread(t, c, "pg").Annotations[FencedAnnotation]; ok {
		t.Fatal("annotation should be gone")
	}
}

func TestFenceBadAnnotation(t *testing.T) {
	cl := threeNodes()
	cl.Annotations = map[string]string{FencedAnnotation: "pg-1"}
	c := opsClient(t, cl)
	_, err := PlanFence(context.Background(), c, FenceRequest{Namespace: "db", Cluster: "pg", Instance: "pg-2", On: true})
	wantErr(t, err, "not a JSON list")
	if d := Describe(cl, "ctx", time.Now()); d.FencedError == "" {
		t.Error("detail should report the bad annotation")
	}
}

func TestPlanRestart(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-2", UID: "uid-2"}}
	c := opsClient(t, threeNodes(), pod)
	req := RestartRequest{Namespace: "db", Cluster: "pg"}

	// Whole cluster.
	p, err := PlanRestart(ctx, c, req, now)
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "pg" {
		t.Fatalf("confirm = %q", p.Confirm)
	}
	applyBoth(t, c, p)
	if got := reread(t, c, "pg").Annotations[RestartAnnotation]; got != "2026-12-20T12:00:00Z" {
		t.Fatalf("restartedAt = %q", got)
	}
	// A second restart replaces the timestamp.
	p, err = PlanRestart(ctx, c, req, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	applyBoth(t, c, p)
	if got := reread(t, c, "pg").Annotations[RestartAnnotation]; got != "2026-12-20T13:00:00Z" {
		t.Fatalf("restartedAt = %q", got)
	}

	// Unknown instance.
	req.Instance = "pg-9"
	_, err = PlanRestart(ctx, c, req, now)
	wantErr(t, err, "not an instance")

	// A replica: its pod is deleted.
	req.Instance = "pg-2"
	p, err = PlanRestart(ctx, c, req, now)
	if err != nil {
		t.Fatal(err)
	}
	if p.Steps[0].Verb != change.Delete || p.Steps[0].Kind != "Pod" || p.Confirm != "pg-2" {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-2"}, &corev1.Pod{}); !apierrors.IsNotFound(err) {
		t.Fatalf("pod should be gone: %v", err)
	}
	// Its pod is gone now.
	_, err = PlanRestart(ctx, c, req, now)
	wantErr(t, err, "no pod right now")

	// The primary: the in-place restart phase.
	req.Instance = "pg-1"
	p, err = PlanRestart(ctx, c, req, now)
	if err != nil {
		t.Fatal(err)
	}
	if p.Steps[0].Verb != change.PatchStatus || p.Confirm != "pg-1" {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	if got := reread(t, c, "pg").Status.Phase; got != cnpgv1.PhaseInplacePrimaryRestart {
		t.Fatalf("phase = %q", got)
	}
}

func TestRestartRefusals(t *testing.T) {
	ctx := context.Background()
	cl := threeNodes()
	cl.Annotations = map[string]string{HibernationAnnotation: "on"}
	c := opsClient(t, cl)
	_, err := PlanRestart(ctx, c, RestartRequest{Namespace: "db", Cluster: "pg"}, time.Now())
	wantErr(t, err, "hibernated")

	cl = threeNodes()
	cl.Status.TargetPrimary = "pg-2"
	c = opsClient(t, cl)
	_, err = PlanRestart(ctx, c, RestartRequest{Namespace: "db", Cluster: "pg"}, time.Now())
	wantErr(t, err, "in progress")
}

func token(t *testing.T) string {
	t.Helper()
	return base64.StdEncoding.EncodeToString([]byte(`{"latestCheckpointTimelineID":1,"redoWalFile":"000000010000000000000004"}`))
}

func distributed(name, primary string) *cnpgv1.Cluster {
	cl := threeNodes()
	cl.Name = name
	cl.Spec.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Primary: primary, Source: "other"}
	cl.Spec.ExternalClusters = []cnpgv1.ExternalCluster{{Name: "east"}, {Name: "west"}}
	return cl
}

func TestTopologyOf(t *testing.T) {
	if tp := TopologyOf(threeNodes()); tp.Replica || tp.Distributed {
		t.Errorf("plain cluster: %+v", tp)
	}
	if tp := TopologyOf(distributed("west", "east")); !tp.Replica || !tp.Distributed || tp.Self != "west" {
		t.Errorf("distributed replica: %+v", tp)
	}
	if tp := TopologyOf(distributed("east", "east")); tp.Replica || !tp.Distributed {
		t.Errorf("distributed primary: %+v", tp)
	}
	cl := threeNodes()
	cl.Spec.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Enabled: ptr.To(true), Source: "src"}
	if tp := TopologyOf(cl); !tp.Replica || tp.Distributed {
		t.Errorf("standalone: %+v", tp)
	}
}

func TestPlanPromoteDistributed(t *testing.T) {
	ctx := context.Background()
	east, west := distributed("east", "east"), distributed("west", "east")
	c := opsClient(t, east, west)
	req := PromoteRequest{Namespace: "db", Cluster: "west"}

	_, err := PlanPromote(ctx, c, PromoteRequest{Namespace: "db", Cluster: "east"})
	wantErr(t, err, "not a replica cluster")

	// East is still the primary: no token to find.
	_, err = PlanPromote(ctx, c, req)
	wantErr(t, err, "demote it first")

	// Demote east to west.
	_, err = PlanDemote(ctx, c, DemoteRequest{Namespace: "db", Cluster: "east", To: "north"})
	wantErr(t, err, "not in spec.externalClusters")
	p, err := PlanDemote(ctx, c, DemoteRequest{Namespace: "db", Cluster: "east", To: "west"})
	if err != nil {
		t.Fatal(err)
	}
	applyBoth(t, c, p)
	got := reread(t, c, "east")
	if got.Spec.ReplicaCluster.Primary != "west" || got.Spec.ReplicaCluster.Source != "west" {
		t.Fatalf("east replica = %+v", got.Spec.ReplicaCluster)
	}

	// No token yet.
	_, err = PlanPromote(ctx, c, req)
	wantErr(t, err, "no demotion token yet")

	// The operator writes the token.
	got.Status.DemotionToken = token(t)
	if err := c.Status().Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	p, err = PlanPromote(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Destructive || p.Confirm != "west" {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	w := reread(t, c, "west")
	if w.Spec.ReplicaCluster.Primary != "west" || w.Spec.ReplicaCluster.PromotionToken != token(t) {
		t.Fatalf("west replica = %+v", w.Spec.ReplicaCluster)
	}
	_, err = PlanPromote(ctx, c, req)
	wantErr(t, err, "not a replica cluster")
}

func TestPlanPromoteTokenChoices(t *testing.T) {
	ctx := context.Background()
	c := opsClient(t, distributed("west", "east"))
	req := PromoteRequest{Namespace: "db", Cluster: "west"}

	_, err := PlanPromote(ctx, c, req)
	wantErr(t, err, "not in namespace db")

	req.Token = "not base64!"
	_, err = PlanPromote(ctx, c, req)
	wantErr(t, err, "not base64")

	req.Token, req.WithoutToken = token(t), true
	_, err = PlanPromote(ctx, c, req)
	wantErr(t, err, "not both")

	req.Token = ""
	p, err := PlanPromote(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive {
		t.Fatal("promotion without a token should be marked destructive")
	}
	applyBoth(t, c, p)
	if w := reread(t, c, "west"); w.Spec.ReplicaCluster.Primary != "west" || w.Spec.ReplicaCluster.PromotionToken != "" {
		t.Fatalf("west replica = %+v", w.Spec.ReplicaCluster)
	}
}

func TestPromoteDelayedReplicaWithToken(t *testing.T) {
	cl := distributed("west", "east")
	cl.Spec.ReplicaCluster.MinApplyDelay = &metav1.Duration{Duration: time.Hour}
	c := opsClient(t, cl)
	_, err := PlanPromote(context.Background(), c, PromoteRequest{Namespace: "db", Cluster: "west", Token: token(t)})
	wantErr(t, err, "minApplyDelay")
}

func TestPlanPromoteStandalone(t *testing.T) {
	ctx := context.Background()
	cl := threeNodes()
	cl.Spec.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Enabled: ptr.To(true), Source: "origin"}
	c := opsClient(t, cl)
	p, err := PlanPromote(ctx, c, PromoteRequest{Namespace: "db", Cluster: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || p.Confirm != "pg" {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	if got := reread(t, c, "pg"); got.Spec.ReplicaCluster.Enabled == nil || *got.Spec.ReplicaCluster.Enabled {
		t.Fatalf("replica = %+v", got.Spec.ReplicaCluster)
	}
	_, err = PlanDemote(ctx, c, DemoteRequest{Namespace: "db", Cluster: "pg", To: "origin"})
	wantErr(t, err, "not part of a distributed topology")
}
