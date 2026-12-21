package cluster

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// Sync describes a cluster's synchronous replication: the
// spec.postgresql.synchronous stanza, the deprecated minSyncReplicas and
// maxSyncReplicas fields, and how the failure-domain keys split the
// instances.
type Sync struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	Instances int    `json:"instances"`
	Primary   string `json:"primary,omitempty"`
	// Enabled is true when either the stanza or the deprecated fields ask
	// for synchronous standbys.
	Enabled bool `json:"enabled"`
	// Summary says in words what a commit waits for.
	Summary string `json:"summary"`
	// Synchronous is the stanza as stored, nil when unset.
	Synchronous *cnpgv1.SynchronousReplicaConfiguration `json:"synchronous,omitempty"`
	// MinSyncReplicas and MaxSyncReplicas are the deprecated fields.
	MinSyncReplicas int `json:"minSyncReplicas,omitempty"`
	MaxSyncReplicas int `json:"maxSyncReplicas,omitempty"`
	// Domains shows, for each failure-domain key in use and each common
	// topology key, which value each instance has.
	Domains  []Domain `json:"domains,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// Domain is one failure-domain label key and its value on each instance.
type Domain struct {
	Key string `json:"key"`
	// Source is "pod" or "node": where the label is read from.
	Source string `json:"source"`
	// Values maps instance name to label value; an instance without the
	// label is left out.
	Values map[string]string `json:"values"`
	// Missing lists instances without the label: CNPG then ignores the
	// constraint entirely.
	Missing []string `json:"missing,omitempty"`
	// InUse is true when the cluster lists this key now.
	InUse bool `json:"inUse"`
}

// LegacySyncWarning is shown whenever a cluster still uses the deprecated
// fields.
const LegacySyncWarning = "minSyncReplicas and maxSyncReplicas are deprecated and removed in CloudNativePG 1.33. Move to spec.postgresql.synchronous (any change made here does it for you)."

// topologyKeys are offered as failure-domain keys when the instances have
// them.
var topologyKeys = []string{"topology.kubernetes.io/zone", "topology.kubernetes.io/region", "kubernetes.io/hostname"}

// GetSync reads a cluster's synchronous replication settings and the
// failure-domain labels of its instances. Labels it cannot read (no RBAC to
// list pods or get nodes) are left out.
func GetSync(ctx context.Context, c client.Reader, namespace, name string) (*Sync, error) {
	cl, err := getCluster(ctx, c, namespace, name)
	if err != nil {
		return nil, err
	}
	s := describeSync(cl)
	s.Domains = readDomains(ctx, c, cl, s.Synchronous)
	s.Warnings = append(s.Warnings, domainWarnings(s.Synchronous, s.Domains, cl.Status.CurrentPrimary)...)
	return s, nil
}

func describeSync(cl *cnpgv1.Cluster) *Sync {
	s := &Sync{
		Namespace: cl.Namespace, Cluster: cl.Name, Instances: cl.Spec.Instances, Primary: cl.Status.CurrentPrimary,
		MinSyncReplicas: cl.Spec.MinSyncReplicas, MaxSyncReplicas: cl.Spec.MaxSyncReplicas,
	}
	if sy := cl.Spec.PostgresConfiguration.Synchronous; sy != nil {
		s.Synchronous = sy.DeepCopy()
	}
	s.Enabled = s.Synchronous != nil || s.MaxSyncReplicas > 0
	s.Summary = syncWords(s.Synchronous, s.MinSyncReplicas, s.MaxSyncReplicas, cl.Spec.Instances)
	if s.MinSyncReplicas > 0 || s.MaxSyncReplicas > 0 {
		s.Warnings = append(s.Warnings, LegacySyncWarning)
	}
	return s
}

func syncWords(sy *cnpgv1.SynchronousReplicaConfiguration, minSync, maxSync, instances int) string {
	standbys := max(instances-1, 0)
	switch {
	case sy != nil:
		how := "any"
		if sy.Method == cnpgv1.SynchronousReplicaConfigurationMethodFirst {
			how = "the first, by priority,"
		}
		w := fmt.Sprintf("each commit waits for %s %d of %d standbys", how, sy.Number, standbys)
		if len(sy.StandbyNamesPre)+len(sy.StandbyNamesPost) > 0 {
			w = fmt.Sprintf("each commit waits for %s %d of the listed servers and %d standbys", how, sy.Number, standbys)
		}
		if sy.DataDurability == cnpgv1.DataDurabilityLevelPreferred {
			w += "; fewer when standbys are down (dataDurability preferred)"
		} else {
			w += "; writes stop when too few standbys answer (dataDurability required)"
		}
		return w
	case maxSync > 0:
		return fmt.Sprintf("each commit waits for up to %d standby(s), at least %d (deprecated minSyncReplicas/maxSyncReplicas)", maxSync, minSync)
	}
	return "asynchronous: commits do not wait for standbys, so a failover can lose the last few transactions"
}

// readDomains reads the label keys the cluster uses, plus the common
// topology keys, from the instance pods and their nodes.
func readDomains(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster, sy *cnpgv1.SynchronousReplicaConfiguration) []Domain {
	var pods corev1.PodList
	if err := c.List(ctx, &pods, client.InNamespace(cl.Namespace), client.MatchingLabels{"cnpg.io/cluster": cl.Name}); err != nil {
		return nil
	}
	var inst []corev1.Pod
	for _, p := range pods.Items {
		if p.Labels["cnpg.io/podRole"] == "instance" || p.Labels["cnpg.io/instanceRole"] != "" {
			inst = append(inst, p)
		}
	}
	nodes := map[string]map[string]string{}
	for _, p := range inst {
		if p.Spec.NodeName == "" || nodes[p.Spec.NodeName] != nil {
			continue
		}
		var n corev1.Node
		if err := c.Get(ctx, types.NamespacedName{Name: p.Spec.NodeName}, &n); err == nil {
			nodes[p.Spec.NodeName] = n.Labels
		}
	}
	var podKeys, nodeKeys []string
	if sy != nil {
		podKeys, nodeKeys = sy.PodFailureDomainKeys, sy.NodeFailureDomainKeys
	}
	var out []Domain
	add := func(key, source string, inUse bool) {
		for _, d := range out {
			if d.Key == key && d.Source == source {
				return
			}
		}
		d := Domain{Key: key, Source: source, Values: map[string]string{}, InUse: inUse}
		for _, p := range inst {
			labels := p.Labels
			if source == "node" {
				labels = nodes[p.Spec.NodeName]
			}
			if v, ok := labels[key]; ok {
				d.Values[p.Name] = v
			} else {
				d.Missing = append(d.Missing, p.Name)
			}
		}
		sort.Strings(d.Missing)
		// Offer a common key only where some instance has it.
		if inUse || len(d.Values) > 0 {
			out = append(out, d)
		}
	}
	for _, k := range podKeys {
		add(k, "pod", true)
	}
	for _, k := range nodeKeys {
		add(k, "node", true)
	}
	if len(nodes) > 0 {
		for _, k := range topologyKeys {
			add(k, "node", false)
		}
	}
	for _, k := range topologyKeys {
		add(k, "pod", false)
	}
	return out
}

// domainWarnings explains when the failure-domain constraint will not be
// applied: CNPG then picks synchronous standbys as if no keys were set.
func domainWarnings(sy *cnpgv1.SynchronousReplicaConfiguration, domains []Domain, primary string) []string {
	if sy == nil {
		return nil
	}
	var keys []Domain
	for _, d := range domains {
		if d.InUse {
			keys = append(keys, d)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	var out []string
	for _, d := range keys {
		if len(d.Missing) > 0 {
			out = append(out, fmt.Sprintf("Instance(s) %s have no %s label %s, so CloudNativePG ignores the failure-domain constraint and picks synchronous standbys anywhere.", strings.Join(d.Missing, ", "), d.Source, d.Key))
		}
	}
	if len(out) > 0 || primary == "" {
		return out
	}
	// A standby qualifies when it differs from the primary on every key.
	var instances []string
	for n := range keys[0].Values {
		instances = append(instances, n)
	}
	other := 0
	for _, n := range instances {
		if n == primary {
			continue
		}
		differs := true
		for _, d := range keys {
			if d.Values[n] == d.Values[primary] {
				differs = false
			}
		}
		if differs {
			other++
		}
	}
	if other < sy.Number {
		out = append(out, fmt.Sprintf("Only %d standby(s) are in a different failure domain from the primary %s, fewer than the %d synchronous standbys asked for, so CloudNativePG does not apply the constraint. Spread the instances (affinity.topologyKey) or lower the number.", other, primary, sy.Number))
	}
	return out
}

// SyncRequest edits spec.postgresql.synchronous. Nil fields keep their
// value; an empty list or string clears the field.
type SyncRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Disable removes synchronous replication (the stanza and the
	// deprecated fields), making replication asynchronous.
	Disable bool `json:"disable,omitempty"`
	// Method is "any" (quorum) or "first" (priority).
	Method *string `json:"method,omitempty"`
	// Number is how many standbys each commit waits for.
	Number *int `json:"number,omitempty"`
	// DataDurability is "required", "preferred", or "" for the default
	// (required).
	DataDurability *string `json:"dataDurability,omitempty"`
	FailoverQuorum *bool   `json:"failoverQuorum,omitempty"`
	// MaxStandbyNamesFromCluster caps the cluster's pods listed in
	// synchronous_standby_names; a negative value removes the cap.
	MaxStandbyNamesFromCluster *int      `json:"maxStandbyNamesFromCluster,omitempty"`
	StandbyNamesPre            *[]string `json:"standbyNamesPre,omitempty"`
	StandbyNamesPost           *[]string `json:"standbyNamesPost,omitempty"`
	PodFailureDomainKeys       *[]string `json:"podFailureDomainKeys,omitempty"`
	NodeFailureDomainKeys      *[]string `json:"nodeFailureDomainKeys,omitempty"`
}

func (r SyncRequest) empty() bool {
	return !r.Disable && r.Method == nil && r.Number == nil && r.DataDurability == nil && r.FailoverQuorum == nil &&
		r.MaxStandbyNamesFromCluster == nil && r.StandbyNamesPre == nil && r.StandbyNamesPost == nil &&
		r.PodFailureDomainKeys == nil && r.NodeFailureDomainKeys == nil
}

// PlanSync plans an edit of a cluster's synchronous replication. A cluster
// on the deprecated minSyncReplicas/maxSyncReplicas fields is moved to
// spec.postgresql.synchronous in the same patch, because CloudNativePG
// refuses a cluster that sets both. Changes reach PostgreSQL by reload
// (synchronous_standby_names); nothing restarts.
func PlanSync(ctx context.Context, c client.Reader, req SyncRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	if req.empty() {
		return nil, fmt.Errorf("nothing to change: give a setting such as --number 1, or --disable")
	}
	cur := cl.Spec.PostgresConfiguration.Synchronous
	legacy := cl.Spec.MinSyncReplicas > 0 || cl.Spec.MaxSyncReplicas > 0
	standbys := cl.Spec.Instances - 1

	var next *cnpgv1.SynchronousReplicaConfiguration
	if req.Disable {
		if req.Method != nil || req.Number != nil || req.DataDurability != nil || req.FailoverQuorum != nil ||
			req.MaxStandbyNamesFromCluster != nil || req.StandbyNamesPre != nil || req.StandbyNamesPost != nil ||
			req.PodFailureDomainKeys != nil || req.NodeFailureDomainKeys != nil {
			return nil, fmt.Errorf("disable turns synchronous replication off; give it alone")
		}
		if cur == nil && !legacy {
			return nil, fmt.Errorf("cluster %s already replicates asynchronously", cl.Name)
		}
	} else {
		switch {
		case cur != nil:
			next = cur.DeepCopy()
		case legacy:
			// Carry the deprecated target over: maxSyncReplicas standbys,
			// relaxed (preferred) when minSyncReplicas allowed fewer.
			next = &cnpgv1.SynchronousReplicaConfiguration{Method: cnpgv1.SynchronousReplicaConfigurationMethodAny, Number: max(cl.Spec.MaxSyncReplicas, 1)}
			if cl.Spec.MinSyncReplicas < cl.Spec.MaxSyncReplicas {
				next.DataDurability = cnpgv1.DataDurabilityLevelPreferred
			}
		default:
			next = &cnpgv1.SynchronousReplicaConfiguration{Method: cnpgv1.SynchronousReplicaConfigurationMethodAny, Number: 1}
		}
		if err := applySync(next, req); err != nil {
			return nil, err
		}
		if err := checkSync(next, standbys); err != nil {
			return nil, err
		}
	}

	diff := syncDiff(cur, next)
	if legacy {
		for _, f := range []struct {
			name string
			v    int
		}{{"minSyncReplicas", cl.Spec.MinSyncReplicas}, {"maxSyncReplicas", cl.Spec.MaxSyncReplicas}} {
			if f.v > 0 {
				diff = append(diff, change.FieldChange{Field: f.name, From: strconv.Itoa(f.v), Removed: true, Effect: change.Reload,
					Note: "deprecated; CloudNativePG refuses it next to postgresql.synchronous"})
			}
		}
	}
	if len(diff) == 0 {
		return nil, fmt.Errorf("nothing to change: the values given are what cluster %s already has", cl.Name)
	}

	// The patch. Scalars are tested rather than the whole stanza: the
	// stored form may omit defaults that a Go struct would write out.
	var ops []jsonPatchOp
	if cur != nil {
		ops = append(ops,
			jsonPatchOp{Op: "test", Path: "/spec/postgresql/synchronous/method", Value: cur.Method},
			jsonPatchOp{Op: "test", Path: "/spec/postgresql/synchronous/number", Value: cur.Number})
	}
	switch {
	case next == nil && cur != nil:
		ops = append(ops, jsonPatchOp{Op: "remove", Path: "/spec/postgresql/synchronous"})
	case next != nil && cur != nil:
		ops = append(ops, jsonPatchOp{Op: "replace", Path: "/spec/postgresql/synchronous", Value: next})
	case next != nil:
		ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/postgresql/synchronous", Value: next})
	}
	for _, f := range []struct {
		path string
		v    int
	}{{"/spec/minSyncReplicas", cl.Spec.MinSyncReplicas}, {"/spec/maxSyncReplicas", cl.Spec.MaxSyncReplicas}} {
		if f.v > 0 {
			ops = append(ops, jsonPatchOp{Op: "test", Path: f.path, Value: f.v}, jsonPatchOp{Op: "remove", Path: f.path})
		}
	}
	patch, err := jsonPatch(ops...)
	if err != nil {
		return nil, err
	}

	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	after.Spec.PostgresConfiguration.Synchronous = next
	after.Spec.MinSyncReplicas, after.Spec.MaxSyncReplicas = 0, 0

	title := fmt.Sprintf("Change synchronous replication of cluster %s", cl.Name)
	if next == nil {
		title = fmt.Sprintf("Turn off synchronous replication of cluster %s", cl.Name)
	} else if cur == nil && !legacy {
		title = fmt.Sprintf("Turn on synchronous replication of cluster %s", cl.Name)
	}
	var fields []string
	for _, d := range diff {
		fields = append(fields, d.Field)
	}
	p := &change.Plan{
		Action:  "cluster.sync",
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:   title,
		Confirm: cl.Name,
		Diff:    diff,
		Steps: []change.Step{{
			Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch,
			Why: "set " + strings.Join(fields, ", ") + "; refused if the synchronous settings changed since they were read",
		}},
		Manifests: []any{after},
		Explain:   explainSync,
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Instances", fmt.Sprintf("%d (%d standbys)", cl.Spec.Instances, max(standbys, 0)))
	p.Add("Before", syncWords(cur, cl.Spec.MinSyncReplicas, cl.Spec.MaxSyncReplicas, cl.Spec.Instances))
	p.Add("After", syncWords(next, 0, 0, cl.Spec.Instances))
	p.Add("Takes effect", "reload: the operator rewrites synchronous_standby_names; nothing restarts")

	if legacy {
		p.Warnings = append(p.Warnings, "The deprecated minSyncReplicas/maxSyncReplicas fields are removed in the same patch (CloudNativePG 1.33 drops them).")
	}
	if next != nil {
		p.Warnings = append(p.Warnings, syncWarnings(next, standbys)...)
		domains := readDomains(ctx, c, cl, next)
		p.Warnings = append(p.Warnings, domainWarnings(next, domains, cl.Status.CurrentPrimary)...)
	} else {
		p.Warnings = append(p.Warnings, "Commits stop waiting for standbys: a failover can lose the last transactions committed on the primary.")
	}
	if cl.Status.Phase != cnpgv1.PhaseHealthy && cl.Status.Phase != "" {
		p.Warnings = append(p.Warnings, fmt.Sprintf("The cluster is not healthy right now (%q).", cl.Status.Phase))
	}
	return p, nil
}

func applySync(s *cnpgv1.SynchronousReplicaConfiguration, req SyncRequest) error {
	if req.Method != nil {
		switch m := strings.ToLower(*req.Method); m {
		case "any", "quorum":
			s.Method = cnpgv1.SynchronousReplicaConfigurationMethodAny
		case "first", "priority":
			s.Method = cnpgv1.SynchronousReplicaConfigurationMethodFirst
		default:
			return fmt.Errorf("method %q: use any (quorum) or first (priority)", *req.Method)
		}
	}
	if req.Number != nil {
		s.Number = *req.Number
	}
	if req.DataDurability != nil {
		switch d := strings.ToLower(*req.DataDurability); d {
		case "", "default":
			s.DataDurability = ""
		case "required", "preferred":
			s.DataDurability = cnpgv1.DataDurabilityLevel(d)
		default:
			return fmt.Errorf("data durability %q: use required or preferred", *req.DataDurability)
		}
	}
	if req.FailoverQuorum != nil {
		s.FailoverQuorum = *req.FailoverQuorum
	}
	if req.MaxStandbyNamesFromCluster != nil {
		if *req.MaxStandbyNamesFromCluster < 0 {
			s.MaxStandbyNamesFromCluster = nil
		} else {
			v := *req.MaxStandbyNamesFromCluster
			s.MaxStandbyNamesFromCluster = &v
		}
	}
	list := func(in *[]string) []string {
		var out []string
		for _, v := range *in {
			if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
		return out
	}
	if req.StandbyNamesPre != nil {
		s.StandbyNamesPre = list(req.StandbyNamesPre)
	}
	if req.StandbyNamesPost != nil {
		s.StandbyNamesPost = list(req.StandbyNamesPost)
	}
	if req.PodFailureDomainKeys != nil {
		s.PodFailureDomainKeys = list(req.PodFailureDomainKeys)
	}
	if req.NodeFailureDomainKeys != nil {
		s.NodeFailureDomainKeys = list(req.NodeFailureDomainKeys)
	}
	return nil
}

// checkSync refuses what CloudNativePG would refuse, with a reason a person
// can act on.
func checkSync(s *cnpgv1.SynchronousReplicaConfiguration, standbys int) error {
	if s.Number < 1 {
		return fmt.Errorf("the number of synchronous standbys must be at least 1; to turn synchronous replication off, disable it")
	}
	external := len(s.StandbyNamesPre) + len(s.StandbyNamesPost)
	if external == 0 && standbys < 1 {
		return fmt.Errorf("the cluster has one instance, so there is no standby to wait for; scale to 3 instances first")
	}
	if external == 0 && s.Number > standbys {
		return fmt.Errorf("the cluster has %d standby(s), so a commit cannot wait for %d; lower the number or scale the cluster first", standbys, s.Number)
	}
	if s.MaxStandbyNamesFromCluster != nil && external == 0 && *s.MaxStandbyNamesFromCluster < s.Number {
		return fmt.Errorf("maxStandbyNamesFromCluster (%d) is below the number of synchronous standbys (%d)", *s.MaxStandbyNamesFromCluster, s.Number)
	}
	if s.DataDurability == cnpgv1.DataDurabilityLevelPreferred && external > 0 {
		return fmt.Errorf("dataDurability preferred works only without standbyNamesPre and standbyNamesPost; remove those or use required")
	}
	if len(s.PodFailureDomainKeys) > 0 && len(s.NodeFailureDomainKeys) > 0 {
		return fmt.Errorf("podFailureDomainKeys and nodeFailureDomainKeys cannot both be set; pick one")
	}
	for _, k := range slices.Concat(s.PodFailureDomainKeys, s.NodeFailureDomainKeys) {
		if strings.ContainsAny(k, " =,") {
			return fmt.Errorf("failure-domain key %q is not a label key", k)
		}
	}
	return nil
}

func syncWarnings(s *cnpgv1.SynchronousReplicaConfiguration, standbys int) []string {
	var out []string
	external := len(s.StandbyNamesPre) + len(s.StandbyNamesPost)
	if external == 0 && s.Number == standbys && s.DataDurability != cnpgv1.DataDurabilityLevelPreferred {
		out = append(out, fmt.Sprintf("Every standby (%d) must confirm each commit, and dataDurability is required: writes stop whenever any standby is down, including during rolling updates. Add an instance, lower the number, or use dataDurability preferred.", standbys))
	}
	if s.FailoverQuorum {
		out = append(out, "With failoverQuorum, the operator promotes a replica only when enough standbys confirm it has every committed transaction; if too few answer, automatic failover waits instead of risking data loss.")
	}
	if s.Method == cnpgv1.SynchronousReplicaConfigurationMethodFirst && external == 0 {
		out = append(out, "Method first waits for the first standbys by priority; with only cluster pods listed, any (quorum) is usually better, since one slow standby then does not hold up commits.")
	}
	return out
}

// syncFields flattens a stanza into named fields for a diff.
func syncFields(s *cnpgv1.SynchronousReplicaConfiguration) map[string]string {
	if s == nil {
		return map[string]string{}
	}
	m := map[string]string{
		"method": string(s.Method),
		"number": strconv.Itoa(s.Number),
	}
	if s.DataDurability != "" {
		m["dataDurability"] = string(s.DataDurability)
	}
	if s.FailoverQuorum {
		m["failoverQuorum"] = "true"
	}
	if s.MaxStandbyNamesFromCluster != nil {
		m["maxStandbyNamesFromCluster"] = strconv.Itoa(*s.MaxStandbyNamesFromCluster)
	}
	for k, v := range map[string][]string{
		"standbyNamesPre": s.StandbyNamesPre, "standbyNamesPost": s.StandbyNamesPost,
		"podFailureDomainKeys": s.PodFailureDomainKeys, "nodeFailureDomainKeys": s.NodeFailureDomainKeys,
	} {
		if len(v) > 0 {
			m[k] = strings.Join(v, ", ")
		}
	}
	return m
}

var syncFieldOrder = []string{"method", "number", "dataDurability", "failoverQuorum", "maxStandbyNamesFromCluster",
	"standbyNamesPre", "standbyNamesPost", "podFailureDomainKeys", "nodeFailureDomainKeys"}

func syncDiff(cur, next *cnpgv1.SynchronousReplicaConfiguration) []change.FieldChange {
	from, to := syncFields(cur), syncFields(next)
	var out []change.FieldChange
	for _, f := range syncFieldOrder {
		a, b := from[f], to[f]
		if a == b {
			continue
		}
		d := change.FieldChange{Field: "postgresql.synchronous." + f, From: a, To: b, Removed: b == "", Effect: change.Reload}
		if f == "failoverQuorum" {
			d.Effect = change.None
			d.Note = "read by the operator at failover"
		}
		if f == "dataDurability" && b == "" {
			d.Note = "back to the default, required"
		}
		out = append(out, d)
	}
	return out
}

func explainSync(err error) error {
	msg := err.Error()
	if strings.Contains(msg, "unknown field") {
		switch {
		case strings.Contains(msg, "FailureDomainKeys"):
			return fmt.Errorf("%w (the installed CNPG predates failure-domain keys; upgrade CNPG to 1.31 or later)", err)
		case strings.Contains(msg, "failoverQuorum"):
			return fmt.Errorf("%w (the installed CNPG predates failoverQuorum; upgrade CNPG)", err)
		case strings.Contains(msg, "dataDurability"):
			return fmt.Errorf("%w (the installed CNPG predates dataDurability; upgrade CNPG to 1.25 or later)", err)
		case strings.Contains(msg, "synchronous"):
			return fmt.Errorf("%w (the installed CNPG predates spec.postgresql.synchronous; upgrade CNPG to 1.24 or later)", err)
		}
	}
	return err
}

// ParseSyncEdits reads synchronous replication edits written as words, the
// way the TUI's config screen takes them:
//
//	sync.number=2 sync.method=any sync.durability=preferred
//	sync.failoverQuorum=true sync.podKeys=topology.kubernetes.io/zone
//	sync.nodeKeys=none sync=off
//
// ok is false when the line has no sync words, so it is a config edit.
func ParseSyncEdits(line string) (req SyncRequest, ok bool, err error) {
	words, err := splitWords(line)
	if err != nil {
		return req, false, err
	}
	other := 0
	for _, w := range words {
		k, v, _ := strings.Cut(w, "=")
		if k != "sync" && !strings.HasPrefix(k, "sync.") {
			other++
			continue
		}
		ok = true
		list := func() *[]string {
			out := []string{}
			if v != "none" && v != "" {
				out = strings.Split(v, ",")
			}
			return &out
		}
		switch k {
		case "sync":
			if v != "off" {
				return req, true, fmt.Errorf("%q: write sync=off to turn synchronous replication off", w)
			}
			req.Disable = true
		case "sync.number":
			n, err := strconv.Atoi(v)
			if err != nil {
				return req, true, fmt.Errorf("%q: the number must be a whole number", w)
			}
			req.Number = &n
		case "sync.method":
			req.Method = &v
		case "sync.durability", "sync.dataDurability":
			req.DataDurability = &v
		case "sync.failoverQuorum":
			b, err := strconv.ParseBool(v)
			if err != nil {
				return req, true, fmt.Errorf("%q: use true or false", w)
			}
			req.FailoverQuorum = &b
		case "sync.podKeys", "sync.podFailureDomainKeys":
			req.PodFailureDomainKeys = list()
		case "sync.nodeKeys", "sync.nodeFailureDomainKeys":
			req.NodeFailureDomainKeys = list()
		default:
			return req, true, fmt.Errorf("%q: sync edits are sync.number, sync.method, sync.durability, sync.failoverQuorum, sync.podKeys, sync.nodeKeys or sync=off", w)
		}
	}
	if ok && other > 0 {
		return req, true, fmt.Errorf("synchronous replication is a separate change: give sync.* edits on their own")
	}
	return req, ok, nil
}
