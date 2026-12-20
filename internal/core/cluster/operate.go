package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// jsonPatchOp is one RFC 6902 operation. Day-to-day operations use JSON
// patches that first test the values they were planned against, instead of
// a resourceVersion lock: the operator rewrites the Cluster status every few
// seconds, which would make an optimistic lock fail on almost every apply,
// while the test still refuses a change if what it depends on has moved.
type jsonPatchOp struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value"`
}

func jsonPatch(ops ...jsonPatchOp) (client.Patch, error) {
	b, err := json.Marshal(ops)
	if err != nil {
		return nil, err
	}
	return client.RawPatch(types.JSONPatchType, b), nil
}

func getCluster(ctx context.Context, c client.Reader, namespace, name string) (*cnpgv1.Cluster, error) {
	if name == "" {
		return nil, fmt.Errorf("a cluster name is required")
	}
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &cl); err != nil {
		return nil, fmt.Errorf("reading cluster %s/%s: %w", namespace, name, err)
	}
	return &cl, nil
}

// SwitchoverRequest asks to make another instance the primary.
type SwitchoverRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Target is the instance (pod) to promote, such as pg-main-2.
	Target string `json:"target"`
}

// Candidates are the instances a switchover can promote: healthy replicas.
func Candidates(cl *cnpgv1.Cluster) []string {
	var out []string
	for _, in := range instances(cl) {
		if in.Role != "primary" && in.Status == string(cnpgv1.PodHealthy) {
			out = append(out, in.Name)
		}
	}
	return out
}

// PlanSwitchover plans a controlled switchover, the same request as
// "kubectl cnpg promote": it sets the Cluster status's targetPrimary, and the
// operator shuts the primary down cleanly and promotes the target.
func PlanSwitchover(ctx context.Context, c client.Reader, req SwitchoverRequest, now time.Time) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	st := cl.Status
	cands := Candidates(cl)
	if req.Target == "" {
		if len(cands) == 0 {
			return nil, fmt.Errorf("cluster %s has no healthy replica to switch over to", cl.Name)
		}
		return nil, fmt.Errorf("pick the instance to promote; healthy replicas: %s", strings.Join(cands, ", "))
	}
	if st.CurrentPrimary == "" || st.TargetPrimary == "" {
		return nil, fmt.Errorf("cluster %s has no primary yet; wait for it to finish starting", cl.Name)
	}
	if req.Target == st.CurrentPrimary && st.TargetPrimary == st.CurrentPrimary {
		return nil, fmt.Errorf("%s is already the primary", req.Target)
	}
	if st.TargetPrimary != st.CurrentPrimary {
		return nil, fmt.Errorf("a switchover or failover is already in progress (from %s to %s); wait for it to finish", st.CurrentPrimary, st.TargetPrimary)
	}
	known := false
	for _, in := range instances(cl) {
		if in.Name == req.Target {
			known = true
		}
	}
	if !known {
		return nil, fmt.Errorf("%s is not an instance of cluster %s; instances: %s", req.Target, cl.Name, strings.Join(cl.Status.InstanceNames, ", "))
	}
	healthy := false
	for _, n := range cands {
		if n == req.Target {
			healthy = true
		}
	}
	if !healthy {
		return nil, fmt.Errorf("%s is not a healthy replica, so promoting it could lose data or fail; healthy replicas: %s", req.Target, orNoneList(cands))
	}

	reason := "Switching over to " + req.Target
	patch, err := jsonPatch(
		// Refuse if a failover or another switchover happened since planning.
		jsonPatchOp{Op: "test", Path: "/status/currentPrimary", Value: st.CurrentPrimary},
		jsonPatchOp{Op: "test", Path: "/status/targetPrimary", Value: st.TargetPrimary},
		jsonPatchOp{Op: "replace", Path: "/status/targetPrimary", Value: req.Target},
		jsonPatchOp{Op: "add", Path: "/status/targetPrimaryTimestamp", Value: pgTimestamp(now)},
		jsonPatchOp{Op: "add", Path: "/status/phase", Value: cnpgv1.PhaseSwitchover},
		jsonPatchOp{Op: "add", Path: "/status/phaseReason", Value: reason},
	)
	if err != nil {
		return nil, err
	}
	after := cl.DeepCopy()
	after.Status.TargetPrimary = req.Target
	after.Status.Phase = cnpgv1.PhaseSwitchover
	after.Status.PhaseReason = reason

	p := &change.Plan{
		Action:  "cluster.switchover",
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:   fmt.Sprintf("Switch over cluster %s to %s", cl.Name, req.Target),
		Confirm: req.Target,
		Steps: []change.Step{{
			Verb: change.PatchStatus, Kind: "Cluster", Object: after, Patch: patch,
			Why: "set status.targetPrimary to " + req.Target + ", as kubectl cnpg promote does; the operator does the switchover",
		}},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Primary now", st.CurrentPrimary)
	p.Add("New primary", req.Target)
	p.Warnings = append(p.Warnings,
		"Writes stop for a few seconds: the operator shuts the current primary down cleanly, promotes "+req.Target+" and moves the -rw service. Clients must reconnect.",
		"The old primary "+st.CurrentPrimary+" restarts as a replica.")
	if cl.Status.Phase != cnpgv1.PhaseHealthy {
		p.Warnings = append(p.Warnings, fmt.Sprintf("The cluster is not healthy right now (%q).", cl.Status.Phase))
	}
	if isReplicaCluster(cl) {
		p.Warnings = append(p.Warnings, "This is a replica cluster: this moves its designated primary, it does not promote the replica cluster to a primary cluster.")
	}
	return p, nil
}

// pgTimestamp is the format CNPG uses for targetPrimaryTimestamp.
func pgTimestamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05.000000Z07:00") }

func isReplicaCluster(cl *cnpgv1.Cluster) bool {
	r := cl.Spec.ReplicaCluster
	return r != nil && r.Enabled != nil && *r.Enabled
}

func orNoneList(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}

// ScaleRequest sets a cluster's number of instances.
type ScaleRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	Instances int    `json:"instances"`
}

// PlanScale plans a change to spec.instances.
func PlanScale(ctx context.Context, c client.Reader, req ScaleRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	cur, want := cl.Spec.Instances, req.Instances
	if want < 1 {
		return nil, fmt.Errorf("a cluster needs at least 1 instance; to stop it, hibernate it instead")
	}
	if want == cur {
		return nil, fmt.Errorf("cluster %s already has %d instance(s)", cl.Name, cur)
	}
	sp := cl.Spec
	if sp.MaxSyncReplicas > 0 && want <= sp.MaxSyncReplicas {
		return nil, fmt.Errorf("maxSyncReplicas is %d, so the cluster needs at least %d instances; lower maxSyncReplicas first", sp.MaxSyncReplicas, sp.MaxSyncReplicas+1)
	}
	if s := sp.PostgresConfiguration.Synchronous; s != nil && want <= s.Number {
		return nil, fmt.Errorf("synchronous replication waits for %d standby(s), so the cluster needs at least %d instances; change spec.postgresql.synchronous first", s.Number, s.Number+1)
	}
	patch, err := jsonPatch(
		jsonPatchOp{Op: "test", Path: "/spec/instances", Value: cur},
		jsonPatchOp{Op: "replace", Path: "/spec/instances", Value: want},
	)
	if err != nil {
		return nil, err
	}
	after := cl.DeepCopy()
	after.Spec.Instances = want
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil

	verb := "Scale up"
	if want < cur {
		verb = "Scale down"
	}
	p := &change.Plan{
		Action: "cluster.scale",
		Target: change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:  fmt.Sprintf("%s cluster %s from %d to %d instances", verb, cl.Name, cur, want),
		Steps: []change.Step{{
			Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch,
			Why: fmt.Sprintf("set spec.instances from %d to %d", cur, want),
		}},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Instances", fmt.Sprintf("%d → %d", cur, want))
	if want > cur {
		size := sp.StorageConfiguration.Size
		if size == "" {
			size = "the default size"
		}
		p.Add("New storage", fmt.Sprintf("%d new volume(s) of %s", want-cur, size))
		p.Warnings = append(p.Warnings, "Each new replica clones the primary (or restores from backup) before it serves reads; that loads the primary and takes time for large databases.")
	} else {
		p.Confirm = cl.Name
		gone := removed(cl, cur-want)
		if len(gone) > 0 {
			p.Add("Removed", strings.Join(gone, ", ")+" (likely)")
		}
		p.Warnings = append(p.Warnings, fmt.Sprintf("The operator removes %d replica(s), highest number first, never the primary, and deletes their volumes (PVCs).", cur-want))
		if want == 1 {
			p.Warnings = append(p.Warnings, "With 1 instance the cluster has no replica: no automatic failover, and the database is down whenever that pod restarts.")
		}
	}
	return p, nil
}

// removed guesses which instances a scale down removes: replicas with the
// highest serial.
func removed(cl *cnpgv1.Cluster, n int) []string {
	type inst struct {
		name   string
		serial int
	}
	var reps []inst
	for _, name := range cl.Status.InstanceNames {
		if name == cl.Status.CurrentPrimary {
			continue
		}
		i := strings.LastIndex(name, "-")
		s, err := strconv.Atoi(name[i+1:])
		if err != nil {
			return nil
		}
		reps = append(reps, inst{name, s})
	}
	sort.Slice(reps, func(i, j int) bool { return reps[i].serial > reps[j].serial })
	var out []string
	for i := 0; i < n && i < len(reps); i++ {
		out = append(out, reps[i].name)
	}
	return out
}
