//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/cli"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

// seedReplication creates two quorum clusters in "databases": pg-ok, whose
// quorum allows failover, and pg-split, with a diverged standby and a
// quorum that blocks failover. It reports whether the CRDs keep
// status.divergedInstances, which CNPG 1.31 added; older CRDs prune it.
func seedReplication(t *testing.T, c client.Client) bool {
	t.Helper()
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		healthy  []string
		failed   []string
		diverged map[cnpgv1.PodName]cnpgv1.DivergedInstanceStatus
	}{
		{name: "pg-ok", healthy: []string{"pg-ok-1", "pg-ok-2", "pg-ok-3"}},
		{
			name: "pg-split", healthy: []string{"pg-split-1", "pg-split-2"}, failed: []string{"pg-split-3"},
			diverged: map[cnpgv1.PodName]cnpgv1.DivergedInstanceStatus{"pg-split-2": {
				TimeLineID: 3, PrimaryTimeLineID: 4, ForkLSN: "0/9000000", ReplayLSN: "0/9A3F2C8",
				DetectedAt: "2026-12-21T01:12:00Z", Parked: true, PVCUID: "6c1d0a57-2b1e-4d3a-9a51-0f6b0b3f2b10",
			}},
		},
	} {
		cl := &cnpgv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: "databases", Name: tc.name},
			Spec: cnpgv1.ClusterSpec{
				Instances:            3,
				StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"},
				PostgresConfiguration: cnpgv1.PostgresConfiguration{Synchronous: &cnpgv1.SynchronousReplicaConfiguration{
					Method: "any", Number: 1, DataDurability: "required", FailoverQuorum: true,
				}},
			},
		}
		if err := c.Create(ctx, cl); err != nil {
			t.Fatalf("create %s: %v", tc.name, err)
		}
		names := append(append([]string{}, tc.healthy...), tc.failed...)
		cl.Status = cnpgv1.ClusterStatus{
			Phase: cnpgv1.PhaseHealthy, Instances: 3, ReadyInstances: len(tc.healthy), CurrentPrimary: tc.name + "-1", TargetPrimary: tc.name + "-1",
			TimelineID: 4, Image: "ghcr.io/cloudnative-pg/postgresql:18.1", InstanceNames: names,
			InstancesStatus:   map[cnpgv1.PodStatus][]string{cnpgv1.PodHealthy: tc.healthy},
			DivergedInstances: tc.diverged,
		}
		if len(tc.failed) > 0 {
			cl.Status.InstancesStatus[cnpgv1.PodFailed] = tc.failed
		}
		if len(tc.diverged) > 0 {
			cl.Status.Conditions = []metav1.Condition{{
				Type: string(cnpgv1.ConditionReplicasHealthy), Status: metav1.ConditionFalse, Reason: string(cnpgv1.ConditionReasonReplicasDiverged),
				Message: "pg-split-2 diverged", LastTransitionTime: metav1.Now(),
			}}
		}
		if err := c.Status().Update(ctx, cl); err != nil {
			t.Fatalf("status %s: %v", tc.name, err)
		}
		fq := &cnpgv1.FailoverQuorum{ObjectMeta: metav1.ObjectMeta{Namespace: "databases", Name: tc.name}}
		if err := c.Create(ctx, fq); err != nil {
			t.Fatalf("create quorum %s: %v", tc.name, err)
		}
		fq.Status = cnpgv1.FailoverQuorumStatus{Method: "any", StandbyNumber: 1, Primary: tc.name + "-1", StandbyNames: []string{tc.name + "-2", tc.name + "-3"}}
		if err := c.Status().Update(ctx, fq); err != nil {
			t.Fatalf("quorum status %s: %v", tc.name, err)
		}
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, client.ObjectKey{Namespace: "databases", Name: "pg-split"}, &got); err != nil {
		t.Fatal(err)
	}
	return len(got.Status.DivergedInstances) > 0
}

func TestReplicationAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	if err := c.Create(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "databases"}}); err != nil {
		t.Fatal(err)
	}
	hasDiverged := seedReplication(t, c)

	out, _, err := run(t, "--kubeconfig", kubeconfig, "cluster", "replication")
	if err != nil {
		t.Fatalf("fleet: %v", err)
	}
	fleetWant := []string{"pg-ok", "failover allowed (R2+W1 > N2", "pg-split", "CRITICAL"}
	if hasDiverged {
		fleetWant = append(fleetWant, "pg-split-2")
	}
	for _, want := range fleetWant {
		if !strings.Contains(out, want) {
			t.Errorf("fleet output lacks %q:\n%s", want, out)
		}
	}

	_, _, err = run(t, "--kubeconfig", kubeconfig, "cluster", "replication", "--fail-on", "critical")
	if !errors.Is(err, cli.ErrHealth) {
		t.Fatalf("--fail-on critical: err = %v, want ErrHealth", err)
	}

	out, _, err = run(t, "--kubeconfig", kubeconfig, "cluster", "replication", "pg-split")
	if err != nil {
		t.Fatalf("single: %v", err)
	}
	singleWant := []string{"Replication of databases/pg-split: CRITICAL", "no, instance is failed"}
	if hasDiverged {
		singleWant = append(singleWant, "pg-split-2: timeline 3, primary moved on to timeline 4 at 0/9000000",
			"10.2 MiB past the fork", "cnpg-admin cluster destroy pg-split 2 -n databases", "R + W ≤ N (0 + 1 ≤ 2)", "no, diverged")
	} else {
		// CNPG 1.30: no divergence reporting, so pg-split-2 counts in R.
		singleWant = append(singleWant, "none reported by the operator", "R + W ≤ N (1 + 1 ≤ 2)", "pg-split-2               promotable: yes")
	}
	for _, want := range singleWant {
		if !strings.Contains(out, want) {
			t.Errorf("single output lacks %q:\n%s", want, out)
		}
	}

	out, _, err = run(t, "--kubeconfig", kubeconfig, "cluster", "replication", "pg-ok", "-o", "json")
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	var r cluster.Replication
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if r.Level != cluster.ReplOK || r.Quorum == nil || !r.Quorum.FailoverAllowed || r.Quorum.R != 2 {
		t.Fatalf("pg-ok = %+v", r)
	}

	// The diagnostics report has the section too.
	out, _, err = run(t, "--kubeconfig", kubeconfig, "cluster", "report", "pg-split")
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if !strings.Contains(out, "## Replication (critical)") || (hasDiverged && !strings.Contains(out, "Diverged pg-split-2")) {
		t.Errorf("report lacks the replication section:\n%s", out)
	}
}
