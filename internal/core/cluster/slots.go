package cluster

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// Slots describes a cluster's replication slot settings
// (spec.replicationSlots): the physical slots the operator keeps for each
// standby (high availability), the synchronization of logical decoding
// slots to standbys, so logical replication carries on after a failover or
// switchover, and the copying of user-defined physical slots.
type Slots struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	Major     int    `json:"major,omitempty"`
	// HighAvailability is true when the operator keeps a physical slot for
	// each standby (the default).
	HighAvailability bool   `json:"highAvailability"`
	SlotPrefix       string `json:"slotPrefix"`
	// SynchronizeLogicalDecoding copies logical slots to standbys.
	SynchronizeLogicalDecoding bool `json:"synchronizeLogicalDecoding"`
	// SynchronizeReplicas copies user-defined physical slots to standbys.
	SynchronizeReplicas bool     `json:"synchronizeReplicas"`
	ExcludePatterns     []string `json:"excludePatterns,omitempty"`
	UpdateInterval      int      `json:"updateInterval"`
	// HotStandbyFeedback is the hot_standby_feedback parameter as set.
	HotStandbyFeedback string `json:"hotStandbyFeedback,omitempty"`
	// FailoverSlots is true when pg_failover_slots is preloaded (needed
	// for logical slot sync before PostgreSQL 17).
	FailoverSlots bool `json:"failoverSlots"`
	// Summary says in words whether logical replication from this
	// cluster carries on after a failover.
	Summary  string   `json:"summary"`
	Warnings []string `json:"warnings,omitempty"`
}

func slotsMajor(cl *cnpgv1.Cluster) int {
	v := versionInfo(cl)
	if v.DataMajor != 0 {
		return v.DataMajor
	}
	return v.Image.Major
}

func describeSlots(cl *cnpgv1.Cluster) *Slots {
	s := &Slots{Namespace: cl.Namespace, Cluster: cl.Name, Major: slotsMajor(cl), HighAvailability: true,
		SlotPrefix: cnpgv1.DefaultReplicationSlotsHASlotPrefix, UpdateInterval: cnpgv1.DefaultReplicationSlotsUpdateInterval}
	if rs := cl.Spec.ReplicationSlots; rs != nil {
		if ha := rs.HighAvailability; ha != nil {
			if ha.Enabled != nil {
				s.HighAvailability = *ha.Enabled
			}
			if ha.SlotPrefix != "" {
				s.SlotPrefix = ha.SlotPrefix
			}
			s.SynchronizeLogicalDecoding = ha.SynchronizeLogicalDecoding
		}
		if rs.UpdateInterval > 0 {
			s.UpdateInterval = rs.UpdateInterval
		}
		if sr := rs.SynchronizeReplicas; sr != nil {
			s.SynchronizeReplicas = sr.Enabled == nil || *sr.Enabled
			s.ExcludePatterns = sr.ExcludePatterns
		}
	}
	s.HotStandbyFeedback = cl.Spec.PostgresConfiguration.Parameters["hot_standby_feedback"]
	s.FailoverSlots = slices.Contains(cl.Spec.PostgresConfiguration.AdditionalLibraries, "pg_failover_slots")
	s.Summary, s.Warnings = slotWords(s, cl.Spec.Instances)
	return s
}

func feedbackOn(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "on", "true", "1", "yes":
		return true
	}
	return false
}

func slotWords(s *Slots, instances int) (string, []string) {
	var warn []string
	if instances < 2 {
		return "single instance: there is no standby to keep slots for", nil
	}
	if !s.HighAvailability {
		warn = append(warn, "The operator keeps no slot for the standbys: if one falls behind while the primary recycles WAL, it must be cloned again.")
		return "no slots for standbys; logical slots are lost on failover", warn
	}
	if !s.SynchronizeLogicalDecoding {
		return "standbys have slots; logical replication slots stay on the primary, so subscribers must be set up again after a failover or switchover", warn
	}
	if s.Major > 0 && s.Major < 17 && !s.FailoverSlots {
		warn = append(warn, fmt.Sprintf("Logical slot sync needs PostgreSQL 17, or pg_failover_slots in shared_preload_libraries before it; this cluster runs %d without it.", s.Major))
	}
	if s.Major >= 17 {
		if !feedbackOn(s.HotStandbyFeedback) {
			warn = append(warn, "PostgreSQL 17 synchronizes logical slots only with hot_standby_feedback = on.")
		}
		warn = append(warn, "Only slots created with failover = true are synchronized: create subscriptions with failover = true (CNPG Subscription parameters: failover: \"true\").")
	}
	return "standbys have slots, and logical slots are copied to them, so logical replication carries on after a failover or switchover", warn
}

// GetSlots reads a cluster's replication slot settings.
func GetSlots(ctx context.Context, c client.Reader, namespace, name string) (*Slots, error) {
	cl, err := getCluster(ctx, c, namespace, name)
	if err != nil {
		return nil, err
	}
	return describeSlots(cl), nil
}

// SlotsRequest changes spec.replicationSlots. Nil fields keep their value.
type SlotsRequest struct {
	Namespace                  string    `json:"-"`
	Cluster                    string    `json:"-"`
	HighAvailability           *bool     `json:"highAvailability,omitempty"`
	SynchronizeLogicalDecoding *bool     `json:"synchronizeLogicalDecoding,omitempty"`
	SynchronizeReplicas        *bool     `json:"synchronizeReplicas,omitempty"`
	ExcludePatterns            *[]string `json:"excludePatterns,omitempty"`
	UpdateInterval             *int      `json:"updateInterval,omitempty"`
	// SetFeedback, with logical slot sync on PostgreSQL 17+, also sets
	// hot_standby_feedback = on in the same patch. Default true.
	SetFeedback *bool `json:"setFeedback,omitempty"`
}

// PlanSlots plans a change to spec.replicationSlots. Every field changed is
// tested against the value read first, so a concurrent edit of the same
// field is refused rather than overwritten.
func PlanSlots(ctx context.Context, c client.Reader, req SlotsRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	cur := describeSlots(cl)
	next := *cur
	if req.HighAvailability != nil {
		next.HighAvailability = *req.HighAvailability
	}
	if req.SynchronizeLogicalDecoding != nil {
		next.SynchronizeLogicalDecoding = *req.SynchronizeLogicalDecoding
	}
	if req.SynchronizeReplicas != nil {
		next.SynchronizeReplicas = *req.SynchronizeReplicas
	}
	if req.ExcludePatterns != nil {
		var pats []string
		for _, p := range *req.ExcludePatterns {
			if p = strings.TrimSpace(p); p == "" {
				continue
			}
			if _, err := regexp.Compile(p); err != nil {
				return nil, fmt.Errorf("exclude pattern %q is not a regular expression: %v", p, err)
			}
			pats = append(pats, p)
		}
		next.ExcludePatterns = pats
	}
	if req.UpdateInterval != nil {
		if *req.UpdateInterval < 1 {
			return nil, fmt.Errorf("the update interval is in seconds and must be at least 1")
		}
		next.UpdateInterval = *req.UpdateInterval
	}
	if next.SynchronizeLogicalDecoding && !next.HighAvailability {
		return nil, fmt.Errorf("logical slot sync needs the operator's standby slots (high availability); keep them on")
	}
	if next.SynchronizeLogicalDecoding && !cur.SynchronizeLogicalDecoding && next.Major > 0 && next.Major < 17 && !next.FailoverSlots {
		return nil, fmt.Errorf("cluster %s runs PostgreSQL %d: logical slot sync needs PostgreSQL 17, or the pg_failover_slots extension in shared_preload_libraries (an image that ships it)", cl.Name, next.Major)
	}
	if len(next.ExcludePatterns) > 0 && !next.SynchronizeReplicas {
		return nil, fmt.Errorf("exclude patterns apply only when user-defined slots are synchronized")
	}

	rs := cl.Spec.ReplicationSlots
	var ops []jsonPatchOp
	var diff []change.FieldChange
	boolStr := func(b bool) string { return strconv.FormatBool(b) }
	if rs == nil {
		ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/replicationSlots", Value: map[string]any{}})
	}
	ha := (*cnpgv1.ReplicationSlotsHAConfiguration)(nil)
	if rs != nil {
		ha = rs.HighAvailability
	}
	haObj := func() {
		if ha == nil {
			ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/replicationSlots/highAvailability", Value: map[string]any{}})
			ha = &cnpgv1.ReplicationSlotsHAConfiguration{}
		}
	}
	setField := func(path string, curSet bool, curVal, val any) {
		if curSet {
			ops = append(ops, jsonPatchOp{Op: "test", Path: path, Value: curVal})
		}
		ops = append(ops, jsonPatchOp{Op: "add", Path: path, Value: val})
	}
	if next.HighAvailability != cur.HighAvailability {
		haObj()
		setField("/spec/replicationSlots/highAvailability/enabled", ha.Enabled != nil, ptrVal(ha.Enabled), next.HighAvailability)
		diff = append(diff, change.FieldChange{Field: "replicationSlots.highAvailability.enabled", From: boolStr(cur.HighAvailability), To: boolStr(next.HighAvailability), Effect: change.Reload,
			Note: "the operator creates or drops the standby slots"})
	}
	if next.SynchronizeLogicalDecoding != cur.SynchronizeLogicalDecoding {
		haObj()
		setField("/spec/replicationSlots/highAvailability/synchronizeLogicalDecoding", ha.SynchronizeLogicalDecoding, ha.SynchronizeLogicalDecoding, next.SynchronizeLogicalDecoding)
		diff = append(diff, change.FieldChange{Field: "replicationSlots.highAvailability.synchronizeLogicalDecoding", From: boolStr(cur.SynchronizeLogicalDecoding), To: boolStr(next.SynchronizeLogicalDecoding), Effect: change.Reload})
	}
	if next.UpdateInterval != cur.UpdateInterval {
		setField("/spec/replicationSlots/updateInterval", rs != nil && rs.UpdateInterval > 0, curInt(rs), next.UpdateInterval)
		diff = append(diff, change.FieldChange{Field: "replicationSlots.updateInterval", From: strconv.Itoa(cur.UpdateInterval) + "s", To: strconv.Itoa(next.UpdateInterval) + "s", Effect: change.None})
	}
	if next.SynchronizeReplicas != cur.SynchronizeReplicas || !slices.Equal(next.ExcludePatterns, cur.ExcludePatterns) {
		sr := map[string]any{"enabled": next.SynchronizeReplicas}
		if len(next.ExcludePatterns) > 0 {
			sr["excludePatterns"] = next.ExcludePatterns
		}
		if rs != nil && rs.SynchronizeReplicas != nil && rs.SynchronizeReplicas.Enabled != nil {
			ops = append(ops, jsonPatchOp{Op: "test", Path: "/spec/replicationSlots/synchronizeReplicas/enabled", Value: *rs.SynchronizeReplicas.Enabled})
		}
		ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/replicationSlots/synchronizeReplicas", Value: sr})
		if next.SynchronizeReplicas != cur.SynchronizeReplicas {
			diff = append(diff, change.FieldChange{Field: "replicationSlots.synchronizeReplicas.enabled", From: boolStr(cur.SynchronizeReplicas), To: boolStr(next.SynchronizeReplicas), Effect: change.None})
		}
		if !slices.Equal(next.ExcludePatterns, cur.ExcludePatterns) {
			diff = append(diff, change.FieldChange{Field: "replicationSlots.synchronizeReplicas.excludePatterns", From: strings.Join(cur.ExcludePatterns, ", "), To: strings.Join(next.ExcludePatterns, ", "), Removed: len(next.ExcludePatterns) == 0, Effect: change.None})
		}
	}
	// PostgreSQL 17 slot sync needs hot_standby_feedback on the standbys.
	setFeedback := req.SetFeedback == nil || *req.SetFeedback
	if next.SynchronizeLogicalDecoding && next.Major >= 17 && !feedbackOn(next.HotStandbyFeedback) && setFeedback {
		if cl.Spec.PostgresConfiguration.Parameters == nil {
			ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/postgresql/parameters", Value: map[string]string{"hot_standby_feedback": "on"}})
		} else {
			if cur.HotStandbyFeedback != "" {
				ops = append(ops, jsonPatchOp{Op: "test", Path: "/spec/postgresql/parameters/hot_standby_feedback", Value: cur.HotStandbyFeedback})
			}
			ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/postgresql/parameters/hot_standby_feedback", Value: "on"})
		}
		diff = append(diff, change.FieldChange{Field: "postgresql.parameters.hot_standby_feedback", From: cur.HotStandbyFeedback, To: "on", Effect: change.Reload,
			Note: "PostgreSQL 17 synchronizes logical slots only with it"})
		next.HotStandbyFeedback = "on"
	}
	if len(diff) == 0 {
		return nil, fmt.Errorf("nothing to change: cluster %s already has these slot settings", cl.Name)
	}
	patch, err := jsonPatch(ops...)
	if err != nil {
		return nil, err
	}

	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	if after.Spec.ReplicationSlots == nil {
		after.Spec.ReplicationSlots = &cnpgv1.ReplicationSlotsConfiguration{}
	}
	ars := after.Spec.ReplicationSlots
	if ars.HighAvailability == nil {
		ars.HighAvailability = &cnpgv1.ReplicationSlotsHAConfiguration{}
	}
	ars.HighAvailability.Enabled = &next.HighAvailability
	ars.HighAvailability.SynchronizeLogicalDecoding = next.SynchronizeLogicalDecoding
	ars.UpdateInterval = next.UpdateInterval
	ars.SynchronizeReplicas = &cnpgv1.SynchronizeReplicasConfiguration{Enabled: &next.SynchronizeReplicas, ExcludePatterns: next.ExcludePatterns}
	if next.HotStandbyFeedback != cur.HotStandbyFeedback {
		if after.Spec.PostgresConfiguration.Parameters == nil {
			after.Spec.PostgresConfiguration.Parameters = map[string]string{}
		}
		after.Spec.PostgresConfiguration.Parameters["hot_standby_feedback"] = next.HotStandbyFeedback
	}

	p := &change.Plan{
		Action:    "cluster.slots",
		Target:    change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:     "Change replication slots of cluster " + cl.Name,
		Diff:      diff,
		Steps:     []change.Step{{Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch, Why: "edit spec.replicationSlots; refused if a field changed since it was read"}},
		Manifests: []any{after},
		Explain:   explainSlots,
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	if next.Major > 0 {
		p.Add("PostgreSQL", strconv.Itoa(next.Major))
	}
	summary, warn := slotWords(&next, cl.Spec.Instances)
	p.Add("Before", cur.Summary)
	p.Add("After", summary)
	p.Add("Takes effect", "reload: nothing restarts")
	p.Warnings = append(p.Warnings, warn...)
	if cur.HighAvailability && !next.HighAvailability {
		p.Confirm = cl.Name
		p.Warnings = append(p.Warnings, "The operator drops the standbys' slots, so the primary stops keeping WAL for them.")
	}
	if cur.SynchronizeLogicalDecoding && !next.SynchronizeLogicalDecoding {
		p.Confirm = cl.Name
		p.Warnings = append(p.Warnings, "Logical slots stop being copied to standbys: after the next failover or switchover, subscribers to this cluster stop receiving changes until they are set up again.")
	}
	if next.SynchronizeLogicalDecoding && !cur.SynchronizeLogicalDecoding && cl.Spec.Instances < 2 {
		p.Warnings = append(p.Warnings, "The cluster has one instance, so there is no standby to copy slots to yet.")
	}
	return p, nil
}

func ptrVal(b *bool) any {
	if b == nil {
		return nil
	}
	return *b
}

func curInt(rs *cnpgv1.ReplicationSlotsConfiguration) any {
	if rs == nil {
		return nil
	}
	return rs.UpdateInterval
}

func explainSlots(err error) error {
	if strings.Contains(err.Error(), "unknown field") && strings.Contains(err.Error(), "synchronizeLogicalDecoding") {
		return fmt.Errorf("%w (the installed CNPG predates logical slot sync; upgrade CNPG)", err)
	}
	return err
}
