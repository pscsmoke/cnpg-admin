package cluster

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func quorumCluster() *cnpgv1.Cluster {
	cl := newCluster("db", "pg", 3, 3, cnpgv1.PhaseHealthy)
	cl.Spec.PostgresConfiguration.Synchronous = &cnpgv1.SynchronousReplicaConfiguration{Method: "any", Number: 1, FailoverQuorum: true}
	cl.Status.InstanceNames = []string{"pg-1", "pg-2", "pg-3"}
	cl.Status.InstancesStatus = map[cnpgv1.PodStatus][]string{cnpgv1.PodHealthy: {"pg-1", "pg-2", "pg-3"}}
	return cl
}

func quorum(primary string, w int, names ...string) *cnpgv1.FailoverQuorum {
	return &cnpgv1.FailoverQuorum{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
		Status:     cnpgv1.FailoverQuorumStatus{Method: "any", Primary: primary, StandbyNumber: w, StandbyNames: names},
	}
}

func TestParseLSN(t *testing.T) {
	v, err := ParseLSN("1/3000060")
	if err != nil || v != 1<<32|0x3000060 {
		t.Fatalf("ParseLSN = %x, %v", v, err)
	}
	if _, err := ParseLSN("nope"); err == nil {
		t.Fatal("want error")
	}
}

func TestReplicationAsyncHealthy(t *testing.T) {
	cl := newCluster("db", "pg", 3, 3, cnpgv1.PhaseHealthy)
	r := AssessReplication(cl, nil, nil)
	if r.Level != ReplOK || r.Quorum != nil || r.Sync != nil || len(r.Diverged) != 0 {
		t.Fatalf("got %+v", r)
	}
}

func TestReplicationDiverged(t *testing.T) {
	cl := newCluster("db", "pg", 3, 2, cnpgv1.PhaseHealthy)
	cl.Status.DivergedInstances = map[cnpgv1.PodName]cnpgv1.DivergedInstanceStatus{
		"pg-3": {TimeLineID: 2, PrimaryTimeLineID: 3, ForkLSN: "0/5000000", ReplayLSN: "0/5000800", DetectedAt: "2026-12-20T10:00:00Z", Parked: true, PVCUID: "u1"},
	}
	r := AssessReplication(cl, nil, nil)
	if r.Level != ReplWarning || len(r.Diverged) != 1 {
		t.Fatalf("got %+v", r)
	}
	d := r.Diverged[0]
	if d.Instance != "pg-3" || d.ExtraWALBytes != 0x800 || !d.Parked || d.DetectedAt == nil {
		t.Fatalf("diverged = %+v", d)
	}
	if !strings.Contains(strings.Join(r.Problems, " "), "pg-3") {
		t.Fatalf("problems = %v", r.Problems)
	}

	cl.Status.Conditions = []metav1.Condition{{Type: string(cnpgv1.ConditionNoPromotableInstance), Status: "True"}}
	if r := AssessReplication(cl, nil, nil); r.Level != ReplCritical || !r.NoPromotable {
		t.Fatalf("no promotable: %+v", r)
	}
}

func TestReplicationNoForkLSN(t *testing.T) {
	cl := newCluster("db", "pg", 2, 1, cnpgv1.PhaseHealthy)
	cl.Status.DivergedInstances = map[cnpgv1.PodName]cnpgv1.DivergedInstanceStatus{"pg-2": {TimeLineID: 4, PrimaryTimeLineID: 5, ReplayLSN: "0/1"}}
	if d := AssessReplication(cl, nil, nil).Diverged[0]; d.ExtraWALBytes != -1 {
		t.Fatalf("extra = %d, want -1", d.ExtraWALBytes)
	}
}

func TestQuorumAllowed(t *testing.T) {
	// 3 instances, number 1: N=2 standbys, W=1, R=2 → 3 > 2, one spare.
	r := AssessReplication(quorumCluster(), quorum("pg-1", 1, "pg-2", "pg-3"), nil)
	q := r.Quorum
	if q == nil || !q.FailoverAllowed || q.R != 2 || q.W != 1 || q.N != 2 || q.Spare != 0 {
		t.Fatalf("quorum = %+v", q)
	}
	// No spare is the normal 3-instance setup, so it is not a problem.
	if r.Level != ReplOK {
		t.Fatalf("level = %s, want ok", r.Level)
	}
}

func TestQuorumBlocked(t *testing.T) {
	cl := quorumCluster()
	cl.Status.InstancesStatus = map[cnpgv1.PodStatus][]string{cnpgv1.PodHealthy: {"pg-1", "pg-2"}, cnpgv1.PodFailed: {"pg-3"}}
	r := AssessReplication(cl, quorum("pg-1", 1, "pg-2", "pg-3"), nil)
	q := r.Quorum
	if q.FailoverAllowed || q.R != 1 || r.Level != ReplCritical {
		t.Fatalf("quorum = %+v level %s", q, r.Level)
	}
	if q.Standbys[1].Promotable || q.Standbys[1].Reason != "instance is failed" {
		t.Fatalf("standbys = %+v", q.Standbys)
	}
	if !strings.Contains(q.Verdict, "1 + 1 ≤ 2") {
		t.Fatalf("verdict = %q", q.Verdict)
	}
}

func TestQuorumExcludesExternalDivergedFenced(t *testing.T) {
	cl := quorumCluster()
	cl.Spec.Instances = 4
	cl.Status.InstanceNames = append(cl.Status.InstanceNames, "pg-4")
	cl.Status.InstancesStatus[cnpgv1.PodHealthy] = append(cl.Status.InstancesStatus[cnpgv1.PodHealthy], "pg-4")
	cl.Status.DivergedInstances = map[cnpgv1.PodName]cnpgv1.DivergedInstanceStatus{"pg-3": {TimeLineID: 1, PrimaryTimeLineID: 2, ReplayLSN: "0/1"}}
	cl.Annotations = map[string]string{FencedAnnotation: `["pg-4"]`}
	r := AssessReplication(cl, quorum("pg-1", 2, "remote-dc", "pg-2", "pg-3", "pg-4"), nil)
	q := r.Quorum
	if q.N != 4 || q.R != 1 || q.FailoverAllowed {
		t.Fatalf("quorum = %+v", q)
	}
	want := []string{"not an instance of this cluster (external standby)", "", "diverged from the primary's timeline", "fenced"}
	for i, s := range q.Standbys {
		if s.Reason != want[i] {
			t.Errorf("%s reason = %q, want %q", s.Name, s.Reason, want[i])
		}
	}
}

func TestQuorumMissingEmptyStaleError(t *testing.T) {
	cl := quorumCluster()
	if q := AssessReplication(cl, nil, nil).Quorum; q.Found || !q.Empty || q.FailoverAllowed {
		t.Fatalf("missing: %+v", q)
	}
	if q := AssessReplication(cl, quorum("", 0), nil).Quorum; !q.Found || !q.Empty || q.FailoverAllowed {
		t.Fatalf("empty: %+v", q)
	}
	if q := AssessReplication(cl, quorum("pg-2", 1, "pg-1", "pg-3"), nil).Quorum; !q.Stale {
		t.Fatalf("stale: %+v", q)
	}
	r := AssessReplication(cl, nil, errors.New("forbidden"))
	if r.Quorum.Error != "forbidden" || r.Level != ReplWarning {
		t.Fatalf("error: %+v", r)
	}
}

func TestListAndGetFillReplication(t *testing.T) {
	cl := quorumCluster()
	sc, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(sc).WithObjects(cl, quorum("pg-1", 1, "pg-2", "pg-3")).WithStatusSubresource(cl).Build()
	items, err := List(context.Background(), c, "ctx", ListOptions{}, time.Now())
	if err != nil || len(items) != 1 {
		t.Fatalf("List: %v %v", items, err)
	}
	if r := items[0].Replication; r == nil || r.Quorum == nil || !r.Quorum.FailoverAllowed {
		t.Fatalf("list replication = %+v", items[0].Replication)
	}
	d, err := Get(context.Background(), c, "ctx", "db", "pg", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if d.Replication == nil || d.Replication.Quorum.R != 2 {
		t.Fatalf("get replication = %+v", d.Replication)
	}
	if d.Health != Healthy {
		t.Fatalf("health = %s", d.Health)
	}
	// A blocked quorum marks the cluster degraded even though the operator
	// calls it healthy.
	cl2 := quorumCluster()
	cl2.Name = "pg2"
	c2 := fake.NewClientBuilder().WithScheme(sc).WithObjects(cl2).Build()
	d2, err := Get(context.Background(), c2, "ctx", "db", "pg2", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if d2.Health != Degraded || d2.Replication.Level != ReplCritical {
		t.Fatalf("missing quorum: health %s level %s", d2.Health, d2.Replication.Level)
	}
}
