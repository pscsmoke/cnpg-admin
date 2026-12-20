package cluster

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// Annotations and condition the CNPG operator reads, as in its pkg/utils.
const (
	// HibernationAnnotation set to "on" stops every pod and keeps the volumes.
	HibernationAnnotation = "cnpg.io/hibernation"
	// HibernationCondition is the status condition that reports hibernation.
	HibernationCondition = "cnpg.io/hibernation"
	// FencedAnnotation is a JSON list of fenced instances; "*" fences all.
	FencedAnnotation = "cnpg.io/fencedInstances"
	// FenceAll in the fenced list fences every instance.
	FenceAll = "*"
	// RestartAnnotation changed on the Cluster makes the operator restart
	// every instance, as "kubectl cnpg restart" does.
	RestartAnnotation = "kubectl.kubernetes.io/restartedAt"
)

// Hibernating reports whether the cluster is asked to hibernate.
func Hibernating(cl *cnpgv1.Cluster) bool { return cl.Annotations[HibernationAnnotation] == "on" }

// Fenced returns the fenced instances, "*" meaning all. A list the operator
// could not read either is an error.
func Fenced(cl *cnpgv1.Cluster) ([]string, error) {
	v, ok := cl.Annotations[FencedAnnotation]
	if !ok {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal([]byte(v), &list); err != nil {
		return nil, fmt.Errorf("annotation %s on cluster %s is not a JSON list (%q); fix it with kubectl first", FencedAnnotation, cl.Name, v)
	}
	sort.Strings(list)
	return list, nil
}

// IsFenced reports whether one instance is fenced.
func IsFenced(fenced []string, instance string) bool {
	return slices.Contains(fenced, FenceAll) || slices.Contains(fenced, instance)
}

// annotationPath is the JSON pointer of an annotation.
func annotationPath(key string) string {
	r := strings.NewReplacer("~", "~0", "/", "~1")
	return "/metadata/annotations/" + r.Replace(key)
}

// annotationPatch sets (value non-nil) or removes one annotation. When the
// annotation is there, a JSON patch tests its old value first, so a change
// made by someone else since planning is refused, not overwritten. When it is
// not, a merge patch adds just that key and keeps every other annotation.
func annotationPatch(cl *cnpgv1.Cluster, key string, value *string) (client.Patch, error) {
	old, ok := cl.Annotations[key]
	switch {
	case ok && value == nil:
		return jsonPatch(
			jsonPatchOp{Op: "test", Path: annotationPath(key), Value: old},
			jsonPatchOp{Op: "remove", Path: annotationPath(key)},
		)
	case ok:
		return jsonPatch(
			jsonPatchOp{Op: "test", Path: annotationPath(key), Value: old},
			jsonPatchOp{Op: "replace", Path: annotationPath(key), Value: *value},
		)
	case value == nil:
		return nil, fmt.Errorf("annotation %s is not set", key)
	}
	b, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{key: *value}}})
	if err != nil {
		return nil, err
	}
	return client.RawPatch(types.MergePatchType, b), nil
}

// withAnnotation is the cluster as it will be stored, for the plan step.
func withAnnotation(cl *cnpgv1.Cluster, key string, value *string) *cnpgv1.Cluster {
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	if value == nil {
		delete(after.Annotations, key)
		return after
	}
	if after.Annotations == nil {
		after.Annotations = map[string]string{}
	}
	after.Annotations[key] = *value
	return after
}

// fenceAction is the audit action of a fence or unfence.
func fenceAction(on bool) string {
	if on {
		return "cluster.fence"
	}
	return "cluster.unfence"
}

func instanceNames(cl *cnpgv1.Cluster) []string {
	var out []string
	for _, in := range instances(cl) {
		out = append(out, in.Name)
	}
	return out
}

// HibernateRequest asks to hibernate a cluster (On) or wake it up.
type HibernateRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	On        bool   `json:"on"`
}

// PlanHibernate plans declarative hibernation: the cnpg.io/hibernation
// annotation. On, the operator deletes every pod (primary first, without a
// switchover) and keeps the volumes; off, it recreates the pods.
func PlanHibernate(ctx context.Context, c client.Reader, req HibernateRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	cur, set := cl.Annotations[HibernationAnnotation]
	var value *string
	var p *change.Plan
	if req.On {
		if cur == "on" {
			return nil, fmt.Errorf("cluster %s is already hibernated (or hibernating)", cl.Name)
		}
		on := "on"
		value = &on
		p = &change.Plan{Action: "cluster.hibernate", Target: change.Target{Namespace: cl.Namespace, Cluster: cl.Name}, Title: "Hibernate cluster " + cl.Name, Confirm: cl.Name}
		p.Add("Cluster", cl.Namespace+"/"+cl.Name)
		p.Add("Pods", fmt.Sprintf("%d instance(s) stopped and deleted: %s", len(instanceNames(cl)), orNoneList(instanceNames(cl))))
		p.Add("Volumes", "kept, so waking the cluster up brings back the same data")
		p.Warnings = append(p.Warnings,
			"The database is down until you wake the cluster up: every client loses its connection and the services have no endpoints.",
			"WAL archiving and scheduled backups stop while it sleeps; scheduled backups fail until it is awake.",
			"The operator deletes the primary first and then the replicas, without a switchover, so the replicas stay in sync.")
		if cl.Status.TargetPrimary != cl.Status.CurrentPrimary {
			p.Warnings = append(p.Warnings, "A switchover or failover is in progress; hibernating now stops it midway.")
		}
	} else {
		if cur != "on" {
			return nil, fmt.Errorf("cluster %s is not hibernated", cl.Name)
		}
		off := "off"
		value = &off
		p = &change.Plan{Action: "cluster.wake", Target: change.Target{Namespace: cl.Namespace, Cluster: cl.Name}, Title: "Wake up cluster " + cl.Name + " from hibernation"}
		p.Add("Cluster", cl.Namespace+"/"+cl.Name)
		p.Add("Pods", "recreated on the kept volumes; the former primary comes back as primary")
		p.Warnings = append(p.Warnings, "Clients can connect again once the primary is ready; the cluster list shows when it is healthy.")
	}
	patch, err := annotationPatch(cl, HibernationAnnotation, value)
	if err != nil {
		return nil, err
	}
	why := fmt.Sprintf("set annotation %s=%s", HibernationAnnotation, *value)
	if set {
		why += fmt.Sprintf(" (now %q)", cur)
	}
	p.Steps = []change.Step{{Verb: change.Patch, Kind: "Cluster", Object: withAnnotation(cl, HibernationAnnotation, value), Patch: patch, Why: why}}
	return p, nil
}

// FenceRequest fences (On) or unfences one instance, or all with "*".
type FenceRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Instance is a pod name such as pg-main-2, or "*" for every instance.
	Instance string `json:"instance"`
	On       bool   `json:"on"`
}

// PlanFence plans fencing through the cnpg.io/fencedInstances annotation, the
// same change as "kubectl cnpg fencing on|off". A fenced instance's
// PostgreSQL is shut down while its pod keeps running, for investigation.
func PlanFence(ctx context.Context, c client.Reader, req FenceRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	fenced, err := Fenced(cl)
	if err != nil {
		return nil, err
	}
	names := instanceNames(cl)
	in := req.Instance
	if in == "" {
		return nil, fmt.Errorf("pick the instance to %s, or * for all; instances: %s", fenceVerb(req.On), orNoneList(names))
	}
	if in != FenceAll && !slices.Contains(names, in) && !(slices.Contains(fenced, in) && !req.On) {
		return nil, fmt.Errorf("%s is not an instance of cluster %s; instances: %s", in, cl.Name, orNoneList(names))
	}

	set := map[string]bool{}
	for _, f := range fenced {
		set[f] = true
	}
	if req.On {
		if set[FenceAll] || set[in] {
			return nil, fmt.Errorf("%s is already fenced", fenceTarget(in, cl.Name))
		}
		if in == FenceAll {
			set = map[string]bool{FenceAll: true}
		} else {
			set[in] = true
		}
	} else {
		switch {
		case len(set) == 0:
			return nil, fmt.Errorf("no instance of cluster %s is fenced", cl.Name)
		case in == FenceAll:
			set = map[string]bool{}
		case set[FenceAll]:
			return nil, fmt.Errorf("the whole cluster is fenced; unfence all instances (*), then fence the ones that should stay fenced")
		case !set[in]:
			return nil, fmt.Errorf("%s is not fenced; fenced: %s", in, strings.Join(fenced, ", "))
		default:
			delete(set, in)
		}
	}
	var next []string
	for k := range set {
		next = append(next, k)
	}
	sort.Strings(next)

	var value *string
	if len(next) > 0 {
		b, _ := json.Marshal(next)
		s := string(b)
		value = &s
	}
	patch, err := annotationPatch(cl, FencedAnnotation, value)
	if err != nil {
		return nil, err
	}
	why := "remove annotation " + FencedAnnotation
	if value != nil {
		why = fmt.Sprintf("set annotation %s=%s", FencedAnnotation, *value)
	}
	p := &change.Plan{
		Action: fenceAction(req.On),
		Target: change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:  fmt.Sprintf("%s %s", titleCase(fenceVerb(req.On)), fenceTarget(in, cl.Name)),
		Steps:  []change.Step{{Verb: change.Patch, Kind: "Cluster", Object: withAnnotation(cl, FencedAnnotation, value), Patch: patch, Why: why}},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Fenced now", orNoneList(fenced))
	p.Add("Fenced after", orNoneList(next))
	primary := cl.Status.CurrentPrimary
	if req.On {
		p.Confirm = in
		if in == FenceAll {
			p.Confirm = cl.Name
		}
		p.Warnings = append(p.Warnings, "Fenced PostgreSQL is shut down (fast shutdown) while the pod keeps running, so you can look inside it; the pod is reported not ready.")
		switch {
		case in == FenceAll:
			p.Warnings = append(p.Warnings, "Every instance stops: the database is down until you unfence it.")
		case in == primary:
			p.Warnings = append(p.Warnings, in+" is the primary: writes stop, and the operator does not fail over to a replica while the primary is fenced.")
		default:
			p.Warnings = append(p.Warnings, in+" stops serving reads and replication; the -ro and -r services drop it.")
		}
	} else {
		p.Warnings = append(p.Warnings, "The operator starts PostgreSQL again in the unfenced instance(s); they rejoin once they have caught up.")
	}
	return p, nil
}

func fenceVerb(on bool) string {
	if on {
		return "fence"
	}
	return "unfence"
}

func fenceTarget(instance, cluster string) string {
	if instance == FenceAll {
		return "every instance of cluster " + cluster
	}
	return "instance " + instance
}

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// RestartRequest asks for a rolling restart of the cluster, or, with
// Instance, a restart of one instance.
type RestartRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	Instance  string `json:"instance,omitempty"`
}

// PlanRestart plans what "kubectl cnpg restart" does. The whole cluster: set
// the kubectl.kubernetes.io/restartedAt annotation and the operator restarts
// the replicas one at a time, then the primary as its update strategy says.
// The primary alone: set the status phase that asks for an in-place restart.
// A replica alone: delete its pod; the operator recreates it on the same
// volume.
func PlanRestart(ctx context.Context, c client.Reader, req RestartRequest, now time.Time) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	if Hibernating(cl) {
		return nil, fmt.Errorf("cluster %s is hibernated; wake it up instead of restarting it", cl.Name)
	}
	st := cl.Status
	if st.TargetPrimary != st.CurrentPrimary {
		return nil, fmt.Errorf("a switchover or failover is in progress (from %s to %s); wait for it to finish", st.CurrentPrimary, st.TargetPrimary)
	}
	if req.Instance == "" {
		return planClusterRestart(cl, now)
	}
	names := instanceNames(cl)
	if !slices.Contains(names, req.Instance) {
		return nil, fmt.Errorf("%s is not an instance of cluster %s; instances: %s", req.Instance, cl.Name, orNoneList(names))
	}
	if req.Instance == st.CurrentPrimary {
		return planPrimaryRestart(cl)
	}
	return planReplicaRestart(ctx, c, cl, req.Instance)
}

func planClusterRestart(cl *cnpgv1.Cluster, now time.Time) (*change.Plan, error) {
	ts := now.UTC().Format(time.RFC3339)
	patch, err := annotationPatch(cl, RestartAnnotation, &ts)
	if err != nil {
		return nil, err
	}
	p := &change.Plan{
		Action:  "cluster.restart",
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:   "Restart every instance of cluster " + cl.Name,
		Confirm: cl.Name,
		Steps: []change.Step{{
			Verb: change.Patch, Kind: "Cluster", Object: withAnnotation(cl, RestartAnnotation, &ts), Patch: patch,
			Why: "set annotation " + RestartAnnotation + "=" + ts + ", as kubectl cnpg restart does; the operator does a rolling restart",
		}},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Instances", orNoneList(instanceNames(cl)))
	p.Add("Order", "replicas one at a time, then the primary")
	p.Warnings = append(p.Warnings, "Each replica is unavailable while it restarts; reads on the -ro and -r services move to the others.")
	strategy, method := cl.Spec.PrimaryUpdateStrategy, cl.Spec.PrimaryUpdateMethod
	switch {
	case strategy == cnpgv1.PrimaryUpdateStrategySupervised:
		p.Warnings = append(p.Warnings, "primaryUpdateStrategy is supervised: the operator restarts the replicas and then waits for you to switch over (or restart the primary) yourself.")
	case method == cnpgv1.PrimaryUpdateMethodSwitchover:
		p.Warnings = append(p.Warnings, "Then the operator switches over to a replica so the old primary can restart: writes stop for a few seconds and clients reconnect.")
	default:
		p.Warnings = append(p.Warnings, "Then the operator restarts the primary in place: writes stop until it is back up and clients reconnect.")
	}
	if cl.Spec.Instances == 1 {
		p.Warnings = append(p.Warnings, "With 1 instance the database is down while it restarts.")
	}
	return p, nil
}

func planPrimaryRestart(cl *cnpgv1.Cluster) (*change.Plan, error) {
	st := cl.Status
	reason := "Requested by the user"
	patch, err := jsonPatch(
		// Refuse if a failover moved the primary since planning.
		jsonPatchOp{Op: "test", Path: "/status/currentPrimary", Value: st.CurrentPrimary},
		jsonPatchOp{Op: "test", Path: "/status/targetPrimary", Value: st.TargetPrimary},
		jsonPatchOp{Op: "add", Path: "/status/phase", Value: cnpgv1.PhaseInplacePrimaryRestart},
		jsonPatchOp{Op: "add", Path: "/status/phaseReason", Value: reason},
	)
	if err != nil {
		return nil, err
	}
	after := cl.DeepCopy()
	after.Status.Phase = cnpgv1.PhaseInplacePrimaryRestart
	after.Status.PhaseReason = reason
	p := &change.Plan{
		Action:  "cluster.restart",
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:   fmt.Sprintf("Restart the primary %s of cluster %s in place", st.CurrentPrimary, cl.Name),
		Confirm: st.CurrentPrimary,
		Steps: []change.Step{{
			Verb: change.PatchStatus, Kind: "Cluster", Object: after, Patch: patch,
			Why: fmt.Sprintf("set status.phase to %q, as kubectl cnpg restart does for the primary; the operator restarts PostgreSQL in the pod", cnpgv1.PhaseInplacePrimaryRestart),
		}},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Instance", st.CurrentPrimary+" (primary)")
	p.Warnings = append(p.Warnings,
		"Writes stop until PostgreSQL is back up in the same pod; there is no switchover, and clients must reconnect.",
		"To keep writes going, switch over to a replica first and restart the old primary as a replica.")
	return p, nil
}

func planReplicaRestart(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster, instance string) (*change.Plan, error) {
	var pod corev1.Pod
	if err := c.Get(ctx, types.NamespacedName{Namespace: cl.Namespace, Name: instance}, &pod); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("instance %s has no pod right now; the operator is already recreating it", instance)
		}
		return nil, fmt.Errorf("reading pod %s/%s: %w", cl.Namespace, instance, err)
	}
	gone := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: pod.Namespace, Name: pod.Name, UID: pod.UID}}
	p := &change.Plan{
		Action:  "cluster.restart",
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:   fmt.Sprintf("Restart replica %s of cluster %s", instance, cl.Name),
		Confirm: instance,
		Steps: []change.Step{{
			Verb: change.Delete, Kind: "Pod", Object: gone,
			Why: "delete the pod, as kubectl cnpg restart does for a replica; the operator recreates it on the same volume",
		}},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Instance", instance+" (replica)")
	p.Add("Volume", "kept; the new pod starts on it and catches up from the primary")
	p.Warnings = append(p.Warnings, instance+" stops serving reads until the new pod is ready; the -ro and -r services move to the other instances.")
	if cl.Spec.MaxSyncReplicas > 0 || (cl.Spec.PostgresConfiguration.Synchronous != nil && cl.Spec.PostgresConfiguration.Synchronous.Number > 0) {
		p.Warnings = append(p.Warnings, "The cluster uses synchronous replication: if this replica is one of the synchronous standbys, commits may wait until it is back.")
	}
	return p, nil
}

// Topology says how a cluster takes part in replica clusters.
type Topology struct {
	// Replica is true when the cluster is a replica cluster (in continuous
	// recovery from another cluster), by the operator's own rule.
	Replica bool `json:"replica"`
	// Distributed is true for the distributed topology (spec.replica.primary,
	// CNPG 1.24+), false for a standalone replica cluster (spec.replica.enabled).
	Distributed bool `json:"distributed"`
	// Self is this cluster's name in the topology.
	Self string `json:"self,omitempty"`
	// Primary is the cluster the topology names as primary.
	Primary string `json:"primary,omitempty"`
	// Source is the external cluster it replicates from.
	Source string `json:"source,omitempty"`
	// DemotionToken is set once a demoted primary cluster has shut down; the
	// cluster that is promoted next uses it as its promotion token.
	DemotionToken string `json:"demotionToken,omitempty"`
	// ExternalClusters are the clusters it can replicate from.
	ExternalClusters []string `json:"externalClusters,omitempty"`
}

// TopologyOf reads a cluster's replica cluster settings.
func TopologyOf(cl *cnpgv1.Cluster) Topology {
	r := cl.Spec.ReplicaCluster
	if r == nil {
		return Topology{}
	}
	t := Topology{Self: r.Self, Primary: r.Primary, Source: r.Source, DemotionToken: cl.Status.DemotionToken}
	for _, e := range cl.Spec.ExternalClusters {
		t.ExternalClusters = append(t.ExternalClusters, e.Name)
	}
	if t.Self == "" {
		t.Self = cl.Name
	}
	if r.Enabled != nil {
		t.Replica = *r.Enabled
	} else {
		t.Distributed = true
		t.Replica = t.Self != r.Primary
	}
	return t
}

// PromoteRequest asks to promote a replica cluster to a primary cluster.
type PromoteRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Token is the demotion token of the former primary cluster (distributed
	// topology). Empty means: look for it on that cluster when it is in the
	// same namespace.
	Token string `json:"token,omitempty"`
	// WithoutToken promotes without waiting for the former primary: a
	// failover, after which the former primary must be rebuilt.
	WithoutToken bool `json:"withoutToken,omitempty"`
}

// PlanPromote plans the promotion of a replica cluster. In the distributed
// topology it sets spec.replica.primary to this cluster, with the former
// primary's demotion token as promotionToken so no data is lost; for a
// standalone replica cluster it sets spec.replica.enabled to false, which
// detaches it from its source for good.
func PlanPromote(ctx context.Context, c client.Reader, req PromoteRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	t := TopologyOf(cl)
	if !t.Replica {
		return nil, fmt.Errorf("cluster %s is not a replica cluster, so there is nothing to promote", cl.Name)
	}
	if !t.Distributed {
		return planStandalonePromote(cl, t)
	}
	if t.Primary == "" {
		return nil, fmt.Errorf("spec.replica of cluster %s sets neither enabled nor primary; fix it with kubectl first", cl.Name)
	}
	if req.Token != "" && req.WithoutToken {
		return nil, fmt.Errorf("give a promotion token or promote without one, not both")
	}

	token, tokenFrom := strings.TrimSpace(req.Token), "given"
	var hint string
	if token == "" && !req.WithoutToken {
		var former cnpgv1.Cluster
		err := c.Get(ctx, types.NamespacedName{Namespace: cl.Namespace, Name: t.Primary}, &former)
		switch {
		case err == nil:
			ft := TopologyOf(&former)
			switch {
			case !ft.Replica:
				hint = fmt.Sprintf("cluster %s is still the primary: demote it first (cnpg-admin cluster replica demote %s --to %s), then promote this one with its demotion token", t.Primary, t.Primary, t.Self)
			case ft.DemotionToken == "":
				hint = fmt.Sprintf("cluster %s is being demoted but has no demotion token yet; wait for status.demotionToken, then try again", t.Primary)
			default:
				token, tokenFrom = ft.DemotionToken, "read from cluster "+t.Primary+"'s status.demotionToken"
			}
		case apierrors.IsNotFound(err):
			hint = fmt.Sprintf("the primary cluster %s is not in namespace %s here; copy status.demotionToken from it after demoting it, and pass it as the token", t.Primary, cl.Namespace)
		default:
			hint = fmt.Sprintf("could not read the primary cluster %s for its demotion token (%v); pass the token yourself", t.Primary, err)
		}
		if token == "" {
			return nil, fmt.Errorf("a controlled promotion needs the former primary's demotion token: %s. To promote without it (a failover that needs the former primary rebuilt), choose to promote without a token", hint)
		}
	}
	if token != "" {
		if err := checkToken(token); err != nil {
			return nil, err
		}
		if cl.Spec.ReplicaCluster.MinApplyDelay != nil {
			return nil, fmt.Errorf("spec.replica.minApplyDelay is set, and CNPG cannot use a promotion token with a delayed replica; remove the delay first")
		}
	}

	ops := []jsonPatchOp{
		{Op: "test", Path: "/spec/replica/primary", Value: t.Primary},
		{Op: "replace", Path: "/spec/replica/primary", Value: t.Self},
	}
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	after.Spec.ReplicaCluster.Primary = t.Self
	if token != "" {
		ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/replica/promotionToken", Value: token})
		after.Spec.ReplicaCluster.PromotionToken = token
	} else if cl.Spec.ReplicaCluster.PromotionToken != "" {
		// An old token would make the operator wait for an LSN that may
		// never come; this promotion is meant to happen now.
		ops = append(ops, jsonPatchOp{Op: "remove", Path: "/spec/replica/promotionToken"})
		after.Spec.ReplicaCluster.PromotionToken = ""
	}
	patch, err := jsonPatch(ops...)
	if err != nil {
		return nil, err
	}
	why := "set spec.replica.primary from " + t.Primary + " to " + t.Self
	if token != "" {
		why += " and spec.replica.promotionToken, in one patch as CNPG requires"
	}
	p := &change.Plan{
		Action:  "replica.promote",
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:   fmt.Sprintf("Promote replica cluster %s to primary", cl.Name),
		Confirm: cl.Name,
		Steps:   []change.Step{{Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch, Why: why}},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Topology", "distributed (spec.replica.primary)")
	p.Add("Primary cluster now", t.Primary)
	p.Add("Primary cluster after", t.Self)
	if token != "" {
		p.Add("Promotion token", tokenFrom)
		p.Warnings = append(p.Warnings,
			"The operator first waits until this cluster has replayed WAL up to the token's checkpoint, then promotes it; no data is lost.",
			"Point your applications at this cluster's -rw service once it is promoted. "+t.Primary+" carries on as a replica of it.")
	} else {
		p.Destructive = true
		p.Warnings = append(p.Warnings,
			"Without a promotion token this is a failover: the cluster is promoted now, without waiting for the rest of "+t.Primary+"'s WAL, so recent writes there can be lost.",
			t.Primary+" cannot follow this cluster afterwards and has to be rebuilt as a replica. Make sure it no longer takes writes, or you will have two primaries.")
	}
	return p, nil
}

// checkToken makes sure a token looks like a CNPG demotion token: base64 JSON.
func checkToken(token string) error {
	b, err := base64.StdEncoding.DecodeString(token)
	if err != nil {
		return fmt.Errorf("the promotion token is not base64; copy status.demotionToken from the former primary cluster exactly")
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		return fmt.Errorf("the promotion token does not decode to JSON; copy status.demotionToken from the former primary cluster exactly")
	}
	return nil
}

func planStandalonePromote(cl *cnpgv1.Cluster, t Topology) (*change.Plan, error) {
	patch, err := jsonPatch(
		jsonPatchOp{Op: "test", Path: "/spec/replica/enabled", Value: true},
		jsonPatchOp{Op: "replace", Path: "/spec/replica/enabled", Value: false},
	)
	if err != nil {
		return nil, err
	}
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	f := false
	after.Spec.ReplicaCluster.Enabled = &f
	p := &change.Plan{
		Action:      "replica.promote",
		Target:      change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:       fmt.Sprintf("Promote replica cluster %s to a standalone primary", cl.Name),
		Confirm:     cl.Name,
		Destructive: true,
		Steps: []change.Step{{
			Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch,
			Why: "set spec.replica.enabled to false; the cluster leaves continuous recovery and takes writes",
		}},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Topology", "standalone replica cluster (spec.replica.enabled)")
	p.Add("Detaches from", t.Source)
	p.Warnings = append(p.Warnings,
		"The cluster stops following "+t.Source+" for good: it switches to a new timeline and turning it back into a replica means rebuilding it.",
		"The source keeps running and taking writes; make sure applications write to only one of the two.")
	return p, nil
}

// DemoteRequest asks to demote a primary cluster of a distributed topology
// to a replica of another cluster.
type DemoteRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// To is the cluster that becomes the primary, as named in the topology.
	To string `json:"to"`
}

// PlanDemote plans the first half of a controlled switch between clusters
// in the distributed topology: spec.replica.primary (and source) move to the
// other cluster. The operator stops writes, archives the last WAL and puts a
// demotion token in the status for the promotion of the other cluster.
func PlanDemote(ctx context.Context, c client.Reader, req DemoteRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	t := TopologyOf(cl)
	if !t.Distributed {
		return nil, fmt.Errorf("cluster %s is not part of a distributed topology (spec.replica.primary), so it cannot be demoted here", cl.Name)
	}
	if t.Replica {
		return nil, fmt.Errorf("cluster %s is already a replica cluster (its primary is %s)", cl.Name, t.Primary)
	}
	ext := t.ExternalClusters
	if req.To == "" {
		return nil, fmt.Errorf("pick the cluster that becomes the primary; external clusters: %s", orNoneList(ext))
	}
	if req.To == t.Self {
		return nil, fmt.Errorf("%s is this cluster", req.To)
	}
	if !slices.Contains(ext, req.To) {
		return nil, fmt.Errorf("%s is not in spec.externalClusters, so this cluster could not replicate from it; external clusters: %s", req.To, orNoneList(ext))
	}
	ops := []jsonPatchOp{
		{Op: "test", Path: "/spec/replica/primary", Value: t.Primary},
		{Op: "replace", Path: "/spec/replica/primary", Value: req.To},
		{Op: "add", Path: "/spec/replica/source", Value: req.To},
	}
	patch, err := jsonPatch(ops...)
	if err != nil {
		return nil, err
	}
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	after.Spec.ReplicaCluster.Primary = req.To
	after.Spec.ReplicaCluster.Source = req.To
	p := &change.Plan{
		Action:  "replica.demote",
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:   fmt.Sprintf("Demote cluster %s to a replica of %s", cl.Name, req.To),
		Confirm: cl.Name,
		Steps: []change.Step{{
			Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch,
			Why: "set spec.replica.primary and spec.replica.source to " + req.To,
		}},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Primary cluster after", req.To)
	p.Add("Replicates from", req.To)
	p.Warnings = append(p.Warnings,
		"Writes stop on this cluster as soon as the operator demotes it; until "+req.To+" is promoted no cluster takes writes.",
		"When status.demotionToken appears on this cluster, promote "+req.To+" with it (cnpg-admin cluster replica promote "+req.To+" finds it by itself when both are in this namespace).")
	return p, nil
}
