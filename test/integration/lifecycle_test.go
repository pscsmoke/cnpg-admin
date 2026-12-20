//go:build integration

package integration

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

// TestLifecycleAgainstAPIServer runs hibernation, fencing, restarts and
// replica cluster promotion through the CLI against a real API server with
// the CNPG CRDs, so the annotation patches, the JSON-patch tests, the pod
// delete precondition and strict validation are checked by Kubernetes. There
// is no operator, so nothing acts on the changes.
func TestLifecycleAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "life"}}); err != nil {
		t.Fatal(err)
	}
	newCluster := func(name string, replica *cnpgv1.ReplicaClusterConfiguration, ext ...string) {
		t.Helper()
		cl := &cnpgv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: "life", Name: name},
			Spec: cnpgv1.ClusterSpec{
				Instances:            3,
				StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"},
				ReplicaCluster:       replica,
			},
		}
		for _, e := range ext {
			cl.Spec.ExternalClusters = append(cl.Spec.ExternalClusters, cnpgv1.ExternalCluster{Name: e, ConnectionParameters: map[string]string{"host": e + "-rw"}})
		}
		if err := c.Create(ctx, cl); err != nil {
			t.Fatal(err)
		}
		cl.Status = cnpgv1.ClusterStatus{
			Phase: cnpgv1.PhaseHealthy, Instances: 3, ReadyInstances: 3,
			CurrentPrimary: name + "-1", TargetPrimary: name + "-1",
			InstanceNames:   []string{name + "-1", name + "-2", name + "-3"},
			InstancesStatus: map[cnpgv1.PodStatus][]string{cnpgv1.PodHealthy: {name + "-1", name + "-2", name + "-3"}},
		}
		if err := c.Status().Update(ctx, cl); err != nil {
			t.Fatal(err)
		}
	}
	get := func(name string) *cnpgv1.Cluster {
		t.Helper()
		var got cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: "life", Name: name}, &got); err != nil {
			t.Fatal(err)
		}
		return &got
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "life"}
	cmd := func(args ...string) []string { return append(append([]string{"cluster"}, args...), k...) }

	newCluster("pg", nil)

	// Hibernation asks for the cluster name; waking up does not.
	if _, _, err := runWithInput(t, "nope\n", cmd("hibernate", "pg")...); err == nil {
		t.Fatal("hibernated without confirmation")
	}
	if _, errOut, err := runWithInput(t, "pg\n", cmd("hibernate", "pg")...); err != nil {
		t.Fatalf("hibernate: %v\n%s", err, errOut)
	}
	if got := get("pg").Annotations[cluster.HibernationAnnotation]; got != "on" {
		t.Fatalf("hibernation = %q", got)
	}
	if _, _, err := run(t, cmd("restart", "pg")...); err == nil || !strings.Contains(err.Error(), "hibernated") {
		t.Fatalf("restart while hibernated: %v", err)
	}
	if _, errOut, err := run(t, cmd("wake", "pg")...); err != nil {
		t.Fatalf("wake: %v\n%s", err, errOut)
	}
	if got := get("pg").Annotations[cluster.HibernationAnnotation]; got != "off" {
		t.Fatalf("hibernation = %q", got)
	}

	// Fencing.
	out, _, err := run(t, cmd("fence", "pg", "pg-3", "--dry-run")...)
	if err != nil || !strings.Contains(out, "Fence instance pg-3 (dry run)") {
		t.Fatalf("fence dry run: %v\n%s", err, out)
	}
	if _, ok := get("pg").Annotations[cluster.FencedAnnotation]; ok {
		t.Fatal("dry run fenced")
	}
	for _, in := range []string{"pg-3", "pg-2"} {
		if _, errOut, err := run(t, cmd("fence", "pg", in, "--yes")...); err != nil {
			t.Fatalf("fence %s: %v\n%s", in, err, errOut)
		}
	}
	if got := get("pg").Annotations[cluster.FencedAnnotation]; got != `["pg-2","pg-3"]` {
		t.Fatalf("fenced = %s", got)
	}
	if _, errOut, err := run(t, cmd("unfence", "pg", "--all")...); err != nil {
		t.Fatalf("unfence all: %v\n%s", err, errOut)
	}
	if _, ok := get("pg").Annotations[cluster.FencedAnnotation]; ok {
		t.Fatal("still fenced")
	}

	// Rolling restart, then the primary in place.
	if _, errOut, err := runWithInput(t, "pg\n", cmd("restart", "pg")...); err != nil {
		t.Fatalf("restart: %v\n%s", err, errOut)
	}
	if got := get("pg").Annotations[cluster.RestartAnnotation]; got == "" {
		t.Fatal("restartedAt not set")
	}
	if _, errOut, err := runWithInput(t, "pg-1\n", cmd("restart", "pg", "pg-1")...); err != nil {
		t.Fatalf("restart primary: %v\n%s", err, errOut)
	}
	if got := get("pg").Status.Phase; got != cnpgv1.PhaseInplacePrimaryRestart {
		t.Fatalf("phase = %q", got)
	}

	// A replica: its pod is deleted, but not a pod recreated since planning.
	pod := func() {
		t.Helper()
		p := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "life", Name: "pg-2"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "postgres", Image: "postgres"}}},
		}
		if err := c.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	pod()
	if _, errOut, err := run(t, cmd("restart", "pg", "pg-2", "--yes")...); err != nil {
		t.Fatalf("restart replica: %v\n%s", err, errOut)
	}
	// envtest has no kubelet, so the pod keeps a deletion timestamp only if
	// it has finalizers; without, it is gone.
	if err := c.Get(ctx, types.NamespacedName{Namespace: "life", Name: "pg-2"}, &corev1.Pod{}); !apierrors.IsNotFound(err) {
		t.Fatalf("pod still there: %v", err)
	}
	pod()
	p, err := cluster.PlanRestart(ctx, c, cluster.RestartRequest{Namespace: "life", Cluster: "pg", Instance: "pg-2"}, get("pg").CreationTimestamp.Time)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "life", Name: "pg-2"}}, client.GracePeriodSeconds(0)); err != nil {
		t.Fatal(err)
	}
	pod()
	if err := p.Apply(ctx, c, false); err == nil || !strings.Contains(err.Error(), "UID") {
		t.Fatalf("deleting a recreated pod: %v", err)
	}

	// Distributed topology: demote east, then promote west with the token.
	newCluster("east", &cnpgv1.ReplicaClusterConfiguration{Primary: "east", Source: "west"}, "west")
	newCluster("west", &cnpgv1.ReplicaClusterConfiguration{Primary: "east", Source: "east"}, "east")
	if _, _, err := run(t, cmd("replica", "promote", "west", "--yes")...); err == nil || !strings.Contains(err.Error(), "demote it first") {
		t.Fatalf("promote before demote: %v", err)
	}
	if _, errOut, err := runWithInput(t, "east\n", cmd("replica", "demote", "east", "--to", "west")...); err != nil {
		t.Fatalf("demote: %v\n%s", err, errOut)
	}
	if r := get("east").Spec.ReplicaCluster; r.Primary != "west" || r.Source != "west" {
		t.Fatalf("east replica = %+v", r)
	}
	token := base64.StdEncoding.EncodeToString([]byte(`{"latestCheckpointTimelineID":1}`))
	east := get("east")
	east.Status.DemotionToken = token
	if err := c.Status().Update(ctx, east); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := runWithInput(t, "west\n", cmd("replica", "promote", "west")...)
	if err != nil || !strings.Contains(out, "read from cluster east") {
		t.Fatalf("promote: %v\n%s\n%s", err, out, errOut)
	}
	if r := get("west").Spec.ReplicaCluster; r.Primary != "west" || r.PromotionToken != token {
		t.Fatalf("west replica = %+v", r)
	}

	// A token from a file must decode.
	f := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(f, []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run(t, cmd("replica", "promote", "east", "--token-file", f, "--yes")...); err == nil || !strings.Contains(err.Error(), "not base64") {
		t.Fatalf("bad token file: %v", err)
	}

	// Standalone replica cluster.
	newCluster("dr", &cnpgv1.ReplicaClusterConfiguration{Enabled: boolPtr(true), Source: "pg"}, "pg")
	if _, errOut, err := run(t, cmd("replica", "promote", "dr", "--yes")...); err != nil {
		t.Fatalf("promote standalone: %v\n%s", err, errOut)
	}
	if r := get("dr").Spec.ReplicaCluster; r.Enabled == nil || *r.Enabled {
		t.Fatalf("dr replica = %+v", r)
	}
}

func boolPtr(b bool) *bool { return &b }
