package cluster

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// ZoneKey is the well-known node label for availability zones.
const ZoneKey = "topology.kubernetes.io/zone"

// Scheduling describes where a cluster's instances run and how updates
// reach the primary: pod anti-affinity, node selector, tolerations, zone
// spread, priority class, the PodDisruptionBudget, and the primary update
// strategy and method. Placement shows where each instance is now.
type Scheduling struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	Instances int    `json:"instances"`
	// AntiAffinity is off, preferred (default) or required.
	AntiAffinity string            `json:"antiAffinity"`
	TopologyKey  string            `json:"topologyKey"`
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
	Tolerations  []string          `json:"tolerations,omitempty"`
	// ZoneSpread is off, preferred or required: a topology spread
	// constraint over zones that cnpg-admin manages.
	ZoneSpread string `json:"zoneSpread"`
	// OtherSpread counts topology spread constraints set by hand.
	OtherSpread       int    `json:"otherSpread,omitempty"`
	PriorityClassName string `json:"priorityClassName,omitempty"`
	PDB               bool   `json:"pdb"`
	// PrimaryUpdateStrategy is unsupervised (default) or supervised.
	PrimaryUpdateStrategy string `json:"primaryUpdateStrategy"`
	// PrimaryUpdateMethod is restart (default) or switchover.
	PrimaryUpdateMethod string `json:"primaryUpdateMethod"`
	// HasCustomAffinity is true when nodeAffinity or additional pod
	// (anti-)affinity is set: shown, but edited only in YAML.
	HasCustomAffinity bool        `json:"hasCustomAffinity,omitempty"`
	Placement         []Placement `json:"placement,omitempty"`
	// MatchingNodes counts nodes the node selector and tolerations allow,
	// -1 when nodes cannot be read.
	MatchingNodes int      `json:"matchingNodes"`
	Warnings      []string `json:"warnings,omitempty"`
}

// Placement is where one instance runs.
type Placement struct {
	Instance string `json:"instance"`
	Primary  bool   `json:"primary,omitempty"`
	Node     string `json:"node,omitempty"`
	Zone     string `json:"zone,omitempty"`
}

func describeScheduling(cl *cnpgv1.Cluster) *Scheduling {
	a := cl.Spec.Affinity
	s := &Scheduling{Namespace: cl.Namespace, Cluster: cl.Name, Instances: cl.Spec.Instances,
		AntiAffinity: "preferred", TopologyKey: "kubernetes.io/hostname", NodeSelector: a.NodeSelector,
		PriorityClassName: cl.Spec.PriorityClassName, PDB: cl.Spec.EnablePDB == nil || *cl.Spec.EnablePDB,
		PrimaryUpdateStrategy: string(cl.Spec.PrimaryUpdateStrategy), PrimaryUpdateMethod: string(cl.Spec.PrimaryUpdateMethod), ZoneSpread: "off"}
	if a.EnablePodAntiAffinity != nil && !*a.EnablePodAntiAffinity {
		s.AntiAffinity = "off"
	} else if a.PodAntiAffinityType == cnpgv1.PodAntiAffinityTypeRequired {
		s.AntiAffinity = "required"
	}
	if a.TopologyKey != "" {
		s.TopologyKey = a.TopologyKey
	}
	if s.PrimaryUpdateStrategy == "" {
		s.PrimaryUpdateStrategy = string(cnpgv1.PrimaryUpdateStrategyUnsupervised)
	}
	if s.PrimaryUpdateMethod == "" {
		s.PrimaryUpdateMethod = string(cnpgv1.PrimaryUpdateMethodRestart)
	}
	for _, t := range a.Tolerations {
		s.Tolerations = append(s.Tolerations, FormatToleration(t))
	}
	for _, c := range cl.Spec.TopologySpreadConstraints {
		if ownSpread(cl.Name, c) {
			s.ZoneSpread = "preferred"
			if c.WhenUnsatisfiable == corev1.DoNotSchedule {
				s.ZoneSpread = "required"
			}
		} else {
			s.OtherSpread++
		}
	}
	s.HasCustomAffinity = a.NodeAffinity != nil || a.AdditionalPodAffinity != nil || a.AdditionalPodAntiAffinity != nil
	return s
}

// ownSpread recognises the zone spread constraint cnpg-admin writes.
func ownSpread(cluster string, c corev1.TopologySpreadConstraint) bool {
	return c.TopologyKey == ZoneKey && c.MaxSkew == 1 && c.LabelSelector != nil &&
		len(c.LabelSelector.MatchLabels) == 1 && c.LabelSelector.MatchLabels["cnpg.io/cluster"] == cluster
}

func zoneSpread(cluster, mode string) corev1.TopologySpreadConstraint {
	w := corev1.ScheduleAnyway
	if mode == "required" {
		w = corev1.DoNotSchedule
	}
	return corev1.TopologySpreadConstraint{MaxSkew: 1, TopologyKey: ZoneKey, WhenUnsatisfiable: w,
		LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"cnpg.io/cluster": cluster}}}
}

// FormatToleration writes a toleration as key=value:Effect, key:Effect
// (exists), or * for "tolerate everything".
func FormatToleration(t corev1.Toleration) string {
	out := t.Key
	if t.Key == "" && t.Operator == corev1.TolerationOpExists {
		out = "*"
	}
	if t.Value != "" {
		out += "=" + t.Value
	}
	if t.Effect != "" {
		out += ":" + string(t.Effect)
	}
	return out
}

// ParseToleration reads key=value:Effect, key:Effect (any value), key=value
// (any effect) or key (any value, any effect).
func ParseToleration(s string) (corev1.Toleration, error) {
	s = strings.TrimSpace(s)
	var t corev1.Toleration
	rest, effect, hasEffect := strings.Cut(s, ":")
	if hasEffect {
		switch strings.ToLower(effect) {
		case "noschedule":
			t.Effect = corev1.TaintEffectNoSchedule
		case "prefernoschedule":
			t.Effect = corev1.TaintEffectPreferNoSchedule
		case "noexecute":
			t.Effect = corev1.TaintEffectNoExecute
		default:
			return t, fmt.Errorf("toleration %q: the effect is NoSchedule, PreferNoSchedule or NoExecute", s)
		}
	}
	key, value, hasValue := strings.Cut(rest, "=")
	if key == "" {
		return t, fmt.Errorf("toleration %q: give a taint key, such as dedicated=postgres:NoSchedule", s)
	}
	if errs := validation.IsQualifiedName(key); len(errs) > 0 {
		return t, fmt.Errorf("toleration %q: %s", s, strings.Join(errs, "; "))
	}
	t.Key = key
	if hasValue {
		t.Operator, t.Value = corev1.TolerationOpEqual, value
	} else {
		t.Operator = corev1.TolerationOpExists
	}
	return t, nil
}

// GetScheduling reads a cluster's scheduling settings, where its instances
// run now, and how many nodes it may use.
func GetScheduling(ctx context.Context, c client.Reader, namespace, name string) (*Scheduling, error) {
	cl, err := getCluster(ctx, c, namespace, name)
	if err != nil {
		return nil, err
	}
	s := describeScheduling(cl)
	s.Placement, s.MatchingNodes = placement(ctx, c, cl, s.NodeSelector, cl.Spec.Affinity.Tolerations)
	s.Warnings = schedulingWarnings(s)
	return s, nil
}

func placement(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster, selector map[string]string, tolerations []corev1.Toleration) ([]Placement, int) {
	var nodes corev1.NodeList
	zones := map[string]string{}
	matching := -1
	if err := c.List(ctx, &nodes); err == nil {
		matching = 0
		for _, n := range nodes.Items {
			zones[n.Name] = n.Labels[ZoneKey]
			if nodeFits(&n, selector, tolerations) {
				matching++
			}
		}
	}
	var pods corev1.PodList
	if err := c.List(ctx, &pods, client.InNamespace(cl.Namespace), client.MatchingLabels{"cnpg.io/cluster": cl.Name}); err != nil {
		return nil, matching
	}
	var out []Placement
	for _, p := range pods.Items {
		if p.Labels["cnpg.io/podRole"] != "instance" && p.Labels["cnpg.io/instanceRole"] == "" {
			continue
		}
		out = append(out, Placement{Instance: p.Name, Primary: p.Name == cl.Status.CurrentPrimary, Node: p.Spec.NodeName, Zone: zones[p.Spec.NodeName]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Instance < out[j].Instance })
	return out, matching
}

func nodeFits(n *corev1.Node, selector map[string]string, tolerations []corev1.Toleration) bool {
	if n.Spec.Unschedulable {
		return false
	}
	if len(selector) > 0 && !labels.SelectorFromSet(selector).Matches(labels.Set(n.Labels)) {
		return false
	}
	for _, taint := range n.Spec.Taints {
		if taint.Effect == corev1.TaintEffectPreferNoSchedule {
			continue
		}
		ok := false
		for _, t := range tolerations {
			if tolerates(t, taint) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// tolerates is corev1.Toleration.ToleratesTaint without its logger.
func tolerates(t corev1.Toleration, taint corev1.Taint) bool {
	if t.Effect != "" && t.Effect != taint.Effect {
		return false
	}
	if t.Key != "" && t.Key != taint.Key {
		return false
	}
	switch t.Operator {
	case corev1.TolerationOpExists:
		return true
	case "", corev1.TolerationOpEqual:
		return t.Value == taint.Value
	}
	return false
}

func schedulingWarnings(s *Scheduling) []string {
	var out []string
	if s.MatchingNodes >= 0 && s.MatchingNodes < s.Instances {
		w := fmt.Sprintf("Only %d node(s) match the node selector and tolerations, for %d instances.", s.MatchingNodes, s.Instances)
		if s.AntiAffinity == "required" && s.TopologyKey == "kubernetes.io/hostname" {
			w += " With required anti-affinity, instances beyond that stay Pending."
		}
		out = append(out, w)
	}
	nodes, zones := map[string][]string{}, map[string]bool{}
	for _, p := range s.Placement {
		if p.Node != "" {
			nodes[p.Node] = append(nodes[p.Node], p.Instance)
		}
		if p.Zone != "" {
			zones[p.Zone] = true
		}
	}
	for n, insts := range nodes {
		if len(insts) > 1 {
			out = append(out, fmt.Sprintf("Instances %s share node %s: losing it takes down more than one.", strings.Join(insts, ", "), n))
		}
	}
	if len(s.Placement) > 1 && len(zones) == 1 {
		out = append(out, "Every instance is in one zone; a zone outage takes the whole cluster down. Zone spread places them across zones.")
	}
	if !s.PDB && s.Instances > 1 {
		out = append(out, "The PodDisruptionBudget is off: a node drain can evict the primary and replicas at once.")
	}
	sort.Strings(out)
	return out
}

// SchedulingRequest changes scheduling settings. Nil fields keep their
// value; an empty map or list clears it.
type SchedulingRequest struct {
	Namespace             string             `json:"-"`
	Cluster               string             `json:"-"`
	AntiAffinity          *string            `json:"antiAffinity,omitempty"`
	TopologyKey           *string            `json:"topologyKey,omitempty"`
	NodeSelector          *map[string]string `json:"nodeSelector,omitempty"`
	Tolerations           *[]string          `json:"tolerations,omitempty"`
	ZoneSpread            *string            `json:"zoneSpread,omitempty"`
	PriorityClassName     *string            `json:"priorityClassName,omitempty"`
	PDB                   *bool              `json:"pdb,omitempty"`
	PrimaryUpdateStrategy *string            `json:"primaryUpdateStrategy,omitempty"`
	PrimaryUpdateMethod   *string            `json:"primaryUpdateMethod,omitempty"`
}

func oneOf(field, v string, allowed ...string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	for _, a := range allowed {
		if v == strings.ToLower(a) {
			return a, nil
		}
	}
	return "", fmt.Errorf("%s %q: use %s", field, v, strings.Join(allowed, ", "))
}

// PlanScheduling plans a change to where a cluster's instances run and how
// updates reach its primary. Changes to the pod template (affinity, node
// selector, tolerations, spread, priority class) make the operator roll
// the instances, one at a time.
func PlanScheduling(ctx context.Context, c client.Reader, req SchedulingRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	cur := describeScheduling(cl)
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	a := &after.Spec.Affinity
	var diff []change.FieldChange
	var ops []jsonPatchOp
	// set writes one field, testing its stored value first when it has one.
	touchesAffinity := false
	set := func(path string, curVal any, curSet bool, val any, remove bool) {
		touchesAffinity = touchesAffinity || strings.HasPrefix(path, "/spec/affinity/")
		if curSet {
			ops = append(ops, jsonPatchOp{Op: "test", Path: path, Value: curVal})
		}
		switch {
		case remove && curSet:
			ops = append(ops, jsonPatchOp{Op: "remove", Path: path})
		case !remove:
			ops = append(ops, jsonPatchOp{Op: "add", Path: path, Value: val})
		}
	}
	add := func(field, from, to string, effect change.Effect, note string) {
		diff = append(diff, change.FieldChange{Field: field, From: from, To: to, Removed: to == "", Effect: effect, Note: note})
	}
	rolls := "the operator rolls the instances to apply it"

	if req.AntiAffinity != nil {
		v, err := oneOf("anti-affinity", *req.AntiAffinity, "off", "preferred", "required")
		if err != nil {
			return nil, err
		}
		if v != cur.AntiAffinity {
			en := v != "off"
			set("/spec/affinity/enablePodAntiAffinity", ptrVal(cl.Spec.Affinity.EnablePodAntiAffinity), cl.Spec.Affinity.EnablePodAntiAffinity != nil, en, false)
			a.EnablePodAntiAffinity = &en
			if v != "off" {
				set("/spec/affinity/podAntiAffinityType", cl.Spec.Affinity.PodAntiAffinityType, cl.Spec.Affinity.PodAntiAffinityType != "", v, false)
				a.PodAntiAffinityType = v
			}
			add("affinity.podAntiAffinity", cur.AntiAffinity, v, change.Restart, rolls)
		}
	}
	if req.TopologyKey != nil {
		k := strings.TrimSpace(*req.TopologyKey)
		if k == "" {
			k = "kubernetes.io/hostname"
		}
		if errs := validation.IsQualifiedName(k); len(errs) > 0 {
			return nil, fmt.Errorf("topology key %q: %s", k, strings.Join(errs, "; "))
		}
		if k != cur.TopologyKey {
			set("/spec/affinity/topologyKey", cl.Spec.Affinity.TopologyKey, cl.Spec.Affinity.TopologyKey != "", k, false)
			a.TopologyKey = k
			add("affinity.topologyKey", cur.TopologyKey, k, change.Restart, rolls)
		}
	}
	if req.NodeSelector != nil {
		next := map[string]string{}
		for k, v := range *req.NodeSelector {
			if errs := validation.IsQualifiedName(k); len(errs) > 0 {
				return nil, fmt.Errorf("node selector key %q: %s", k, strings.Join(errs, "; "))
			}
			next[k] = v
		}
		if !reflect.DeepEqual(next, nonNilMap(cl.Spec.Affinity.NodeSelector)) {
			set("/spec/affinity/nodeSelector", cl.Spec.Affinity.NodeSelector, len(cl.Spec.Affinity.NodeSelector) > 0, next, len(next) == 0)
			a.NodeSelector = next
			add("affinity.nodeSelector", mapWords(cl.Spec.Affinity.NodeSelector), mapWords(next), change.Restart, rolls)
		}
	}
	if req.Tolerations != nil {
		var next []corev1.Toleration
		var words []string
		for _, w := range *req.Tolerations {
			if strings.TrimSpace(w) == "" {
				continue
			}
			t, err := ParseToleration(w)
			if err != nil {
				return nil, err
			}
			next = append(next, t)
			words = append(words, FormatToleration(t))
		}
		if strings.Join(words, ", ") != strings.Join(cur.Tolerations, ", ") {
			set("/spec/affinity/tolerations", cl.Spec.Affinity.Tolerations, len(cl.Spec.Affinity.Tolerations) > 0, next, len(next) == 0)
			a.Tolerations = next
			add("affinity.tolerations", strings.Join(cur.Tolerations, ", "), strings.Join(words, ", "), change.Restart, rolls)
		}
	}
	if req.ZoneSpread != nil {
		v, err := oneOf("zone spread", *req.ZoneSpread, "off", "preferred", "required")
		if err != nil {
			return nil, err
		}
		if v != cur.ZoneSpread {
			var next []corev1.TopologySpreadConstraint
			for _, tc := range cl.Spec.TopologySpreadConstraints {
				if !ownSpread(cl.Name, tc) {
					next = append(next, tc)
				}
			}
			if v != "off" {
				next = append(next, zoneSpread(cl.Name, v))
			}
			set("/spec/topologySpreadConstraints", cl.Spec.TopologySpreadConstraints, len(cl.Spec.TopologySpreadConstraints) > 0, next, len(next) == 0)
			after.Spec.TopologySpreadConstraints = next
			add("topologySpreadConstraints (zones)", cur.ZoneSpread, v, change.Restart, rolls)
		}
	}
	if req.PriorityClassName != nil {
		v := strings.TrimSpace(*req.PriorityClassName)
		if v != "" {
			if errs := validation.IsDNS1123Subdomain(v); len(errs) > 0 {
				return nil, fmt.Errorf("priority class %q: %s", v, strings.Join(errs, "; "))
			}
		}
		if v != cl.Spec.PriorityClassName {
			set("/spec/priorityClassName", cl.Spec.PriorityClassName, cl.Spec.PriorityClassName != "", v, v == "")
			after.Spec.PriorityClassName = v
			add("priorityClassName", cl.Spec.PriorityClassName, v, change.Restart, rolls)
		}
	}
	if req.PDB != nil && *req.PDB != cur.PDB {
		set("/spec/enablePDB", ptrVal(cl.Spec.EnablePDB), cl.Spec.EnablePDB != nil, *req.PDB, false)
		after.Spec.EnablePDB = req.PDB
		add("enablePDB", strconv.FormatBool(cur.PDB), strconv.FormatBool(*req.PDB), change.None, "the operator creates or deletes the PodDisruptionBudgets")
	}
	if req.PrimaryUpdateStrategy != nil {
		v, err := oneOf("primary update strategy", *req.PrimaryUpdateStrategy, "unsupervised", "supervised")
		if err != nil {
			return nil, err
		}
		if v != cur.PrimaryUpdateStrategy {
			set("/spec/primaryUpdateStrategy", string(cl.Spec.PrimaryUpdateStrategy), cl.Spec.PrimaryUpdateStrategy != "", v, false)
			after.Spec.PrimaryUpdateStrategy = cnpgv1.PrimaryUpdateStrategy(v)
			add("primaryUpdateStrategy", cur.PrimaryUpdateStrategy, v, change.None, "read at the next update")
		}
	}
	if req.PrimaryUpdateMethod != nil {
		v, err := oneOf("primary update method", *req.PrimaryUpdateMethod, "restart", "switchover")
		if err != nil {
			return nil, err
		}
		if v != cur.PrimaryUpdateMethod {
			set("/spec/primaryUpdateMethod", string(cl.Spec.PrimaryUpdateMethod), cl.Spec.PrimaryUpdateMethod != "", v, false)
			after.Spec.PrimaryUpdateMethod = cnpgv1.PrimaryUpdateMethod(v)
			add("primaryUpdateMethod", cur.PrimaryUpdateMethod, v, change.None, "read at the next update")
		}
	}
	if len(diff) == 0 {
		return nil, fmt.Errorf("nothing to change: cluster %s already has these scheduling settings", cl.Name)
	}
	// /spec/affinity always exists in the stored form (it is not a pointer),
	// but may be missing as JSON when empty.
	if touchesAffinity && reflect.DeepEqual(cl.Spec.Affinity, cnpgv1.AffinityConfiguration{}) {
		ops = append([]jsonPatchOp{{Op: "add", Path: "/spec/affinity", Value: map[string]any{}}}, ops...)
	}
	patch, err := jsonPatch(ops...)
	if err != nil {
		return nil, err
	}
	next := describeScheduling(after)
	pl, matching := placement(ctx, c, cl, next.NodeSelector, after.Spec.Affinity.Tolerations)
	next.Placement, next.MatchingNodes = pl, matching

	p := &change.Plan{
		Action:    "cluster.scheduling",
		Target:    change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:     "Change scheduling of cluster " + cl.Name,
		Confirm:   cl.Name,
		Diff:      diff,
		Steps:     []change.Step{{Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch, Why: "edit the scheduling fields; refused if one changed since it was read"}},
		Manifests: []any{after},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	restarts := false
	for _, d := range diff {
		if d.Effect == change.Restart {
			restarts = true
		}
	}
	if restarts {
		p.Add("Takes effect", "the operator recreates the instances one at a time on the new placement (replicas first, then the primary by "+next.PrimaryUpdateMethod+")")
		if next.PrimaryUpdateStrategy == "supervised" {
			p.Warnings = append(p.Warnings, "The primary update strategy is supervised: the replicas roll, then the operator waits for you to switch over or restart the primary.")
		}
	} else {
		p.Add("Takes effect", "nothing restarts")
	}
	if matching >= 0 && matching < cl.Spec.Instances {
		w := fmt.Sprintf("Only %d node(s) match the new node selector and tolerations, for %d instances.", matching, cl.Spec.Instances)
		if next.AntiAffinity == "required" {
			w += " With required anti-affinity, instances beyond that stay Pending and the rollout stops."
		}
		p.Warnings = append(p.Warnings, w)
	}
	if next.ZoneSpread == "required" {
		p.Warnings = append(p.Warnings, "Required zone spread: an instance that cannot keep the zones balanced stays Pending. Nodes need the "+ZoneKey+" label.")
	}
	if cur.PDB && !next.PDB && cl.Spec.Instances > 1 {
		p.Warnings = append(p.Warnings, "Without the PodDisruptionBudget, a node drain can evict the primary and replicas at once. CNPG suggests turning it off only for maintenance of a single-instance cluster or in development.")
	}
	if cur.AntiAffinity != "off" && next.AntiAffinity == "off" {
		p.Warnings = append(p.Warnings, "Without pod anti-affinity, several instances can land on one node.")
	}
	if cur.HasCustomAffinity {
		p.Warnings = append(p.Warnings, "The cluster also sets nodeAffinity or additional pod (anti-)affinity; those are kept as they are.")
	}
	return p, nil
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func mapWords(m map[string]string) string {
	var out []string
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}
