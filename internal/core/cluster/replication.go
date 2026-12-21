package cluster

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Replication is the state of a cluster's standbys that decides whether
// they can take over: instances that diverged from the primary's timeline
// (CNPG 1.31+) and the failover quorum of synchronous replication.
type Replication struct {
	// Sync is the synchronous replication setting, nil when replication is
	// asynchronous.
	Sync *SyncSetting `json:"sync,omitempty"`
	// Diverged lists the instances the operator reports as diverged, by name.
	Diverged []Diverged `json:"diverged"`
	// NoPromotable is true when the operator reports that every active
	// instance diverged, so nothing can replace the primary.
	NoPromotable bool `json:"noPromotable,omitempty"`
	// Quorum is the failover quorum check; nil unless failoverQuorum is on.
	Quorum *Quorum `json:"quorum,omitempty"`
	// Level is ok, warning or critical; Problems says why in words.
	Level    string   `json:"level"`
	Problems []string `json:"problems"`
}

// Replication levels.
const (
	ReplOK       = "ok"
	ReplWarning  = "warning"
	ReplCritical = "critical"
)

// SyncSetting is spec.postgresql.synchronous in words.
type SyncSetting struct {
	Method         string `json:"method"` // any (quorum) or first (priority)
	Number         int    `json:"number"`
	DataDurability string `json:"dataDurability,omitempty"`
	FailoverQuorum bool   `json:"failoverQuorum"`
}

// Diverged is one instance that replayed WAL the current primary never had.
type Diverged struct {
	Instance        string     `json:"instance"`
	Timeline        int        `json:"timeline"`
	PrimaryTimeline int        `json:"primaryTimeline"`
	ForkLSN         string     `json:"forkLSN,omitempty"`
	ReplayLSN       string     `json:"replayLSN"`
	DetectedAt      *time.Time `json:"detectedAt,omitempty"`
	Parked          bool       `json:"parked"`
	PVCUID          string     `json:"pvcUID,omitempty"`
	// ExtraWALBytes is how much WAL the instance holds past the fork, the
	// span (ForkLSN, ReplayLSN]; -1 when it cannot be worked out.
	ExtraWALBytes int64 `json:"extraWALBytes"`
	// State is the instance's current state in the cluster status.
	State string `json:"state,omitempty"`
}

// Quorum is the failover quorum check: the operator promotes a standby
// only when R + W > N, so at least one promotable standby is sure to hold
// every committed transaction.
type Quorum struct {
	// Found is false while the FailoverQuorum object is missing; Error is
	// set when it could not be read.
	Found bool   `json:"found"`
	Error string `json:"error,omitempty"`
	// Method, StandbyNames, W (standbyNumber) and Primary come from the
	// FailoverQuorum status the primary last wrote.
	Method       string   `json:"method,omitempty"`
	StandbyNames []string `json:"standbyNames"`
	Primary      string   `json:"primary,omitempty"`
	// N is the number of potentially synchronous standbys, W how many must
	// confirm each commit, R how many of the N could be promoted now.
	N int `json:"n"`
	W int `json:"w"`
	R int `json:"r"`
	// Standbys says, per name in StandbyNames, whether it counts in R.
	Standbys []QuorumStandby `json:"standbys"`
	// Empty is true while the primary has not filled the object since the
	// last promotion or synchronous configuration change.
	Empty bool `json:"empty"`
	// Stale is true when the primary that wrote it is not the current one.
	Stale bool `json:"stale"`
	// FailoverAllowed is the R + W > N check; Spare is how many more
	// promotable standbys can be lost before it fails (R + W - N - 1).
	FailoverAllowed bool   `json:"failoverAllowed"`
	Spare           int    `json:"spare"`
	Verdict         string `json:"verdict"`
}

// QuorumStandby is one potentially synchronous standby.
type QuorumStandby struct {
	Name       string `json:"name"`
	Promotable bool   `json:"promotable"`
	// Reason says why it does not count in R.
	Reason string `json:"reason,omitempty"`
}

// QuorumEnabled says whether the cluster asks for a failover quorum check.
func QuorumEnabled(cl *cnpgv1.Cluster) bool {
	s := cl.Spec.PostgresConfiguration.Synchronous
	return s != nil && s.FailoverQuorum
}

// ReadQuorum reads the cluster's FailoverQuorum object (same name as the
// cluster). It returns nil, nil when it does not exist.
func ReadQuorum(ctx context.Context, c client.Reader, namespace, name string) (*cnpgv1.FailoverQuorum, error) {
	var fq cnpgv1.FailoverQuorum
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &fq); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return &fq, nil
}

// ListQuorums reads every FailoverQuorum in a namespace ("" for all),
// keyed by namespace/name.
func ListQuorums(ctx context.Context, c client.Reader, namespace string) (map[string]*cnpgv1.FailoverQuorum, error) {
	var list cnpgv1.FailoverQuorumList
	var lo []client.ListOption
	if namespace != "" {
		lo = append(lo, client.InNamespace(namespace))
	}
	if err := c.List(ctx, &list, lo...); err != nil {
		return nil, err
	}
	out := make(map[string]*cnpgv1.FailoverQuorum, len(list.Items))
	for i := range list.Items {
		fq := &list.Items[i]
		out[fq.Namespace+"/"+fq.Name] = fq
	}
	return out, nil
}

// AssessReplication works out the Replication of a cluster from its status
// and, when failover quorum is on, its FailoverQuorum (nil if missing).
// quorumErr is the error reading it, if any.
func AssessReplication(cl *cnpgv1.Cluster, fq *cnpgv1.FailoverQuorum, quorumErr error) *Replication {
	r := &Replication{Diverged: []Diverged{}, Problems: []string{}, Level: ReplOK}
	if s := cl.Spec.PostgresConfiguration.Synchronous; s != nil {
		r.Sync = &SyncSetting{Method: string(s.Method), Number: s.Number, DataDurability: string(s.DataDurability), FailoverQuorum: s.FailoverQuorum}
	}
	state := map[string]string{}
	for st, pods := range cl.Status.InstancesStatus {
		for _, p := range pods {
			state[p] = string(st)
		}
	}
	diverged := map[string]bool{}
	for pod, d := range cl.Status.DivergedInstances {
		n := string(pod)
		diverged[n] = true
		dv := Diverged{
			Instance: n, Timeline: d.TimeLineID, PrimaryTimeline: d.PrimaryTimeLineID,
			ForkLSN: d.ForkLSN, ReplayLSN: d.ReplayLSN, Parked: d.Parked, PVCUID: d.PVCUID,
			ExtraWALBytes: -1, State: state[n],
		}
		if t, err := time.Parse(time.RFC3339, d.DetectedAt); err == nil {
			dv.DetectedAt = &t
		}
		if d.ForkLSN != "" {
			fork, err1 := ParseLSN(d.ForkLSN)
			replay, err2 := ParseLSN(d.ReplayLSN)
			if err1 == nil && err2 == nil && replay >= fork {
				dv.ExtraWALBytes = int64(replay - fork)
			}
		}
		r.Diverged = append(r.Diverged, dv)
	}
	sort.Slice(r.Diverged, func(i, j int) bool { return r.Diverged[i].Instance < r.Diverged[j].Instance })
	for _, c := range cl.Status.Conditions {
		if c.Type == string(cnpgv1.ConditionNoPromotableInstance) && c.Status == "True" {
			r.NoPromotable = true
		}
	}
	if len(r.Diverged) > 0 {
		names := make([]string, len(r.Diverged))
		for i, d := range r.Diverged {
			names[i] = d.Instance
		}
		r.Level = ReplWarning
		r.Problems = append(r.Problems, fmt.Sprintf("%s diverged from the primary's timeline and is fenced until rebuilt", plural(names, "instance")))
	}
	if r.NoPromotable {
		r.Level = ReplCritical
		r.Problems = append([]string{"no instance can replace the primary: every standby diverged"}, r.Problems...)
	}
	if QuorumEnabled(cl) {
		r.Quorum = assessQuorum(cl, fq, quorumErr, state, diverged)
		switch {
		case r.Quorum.Error != "":
			r.Level = worseRepl(r.Level, ReplWarning)
			r.Problems = append(r.Problems, "failover quorum unknown: "+r.Quorum.Error)
		case !r.Quorum.FailoverAllowed:
			r.Level = ReplCritical
			// The most serious problem goes first: it is the one shown alone.
			r.Problems = append([]string{"automatic failover is blocked: " + r.Quorum.Headline()}, r.Problems...)
		}
	}
	return r
}

func assessQuorum(cl *cnpgv1.Cluster, fq *cnpgv1.FailoverQuorum, err error, state map[string]string, diverged map[string]bool) *Quorum {
	q := &Quorum{StandbyNames: []string{}, Standbys: []QuorumStandby{}}
	switch {
	case err != nil:
		q.Error = err.Error()
		q.Verdict = "could not read the FailoverQuorum: " + err.Error()
		return q
	case fq == nil:
		q.Empty = true
		q.Verdict = "the FailoverQuorum object does not exist yet, and the operator allows no failover without it"
		return q
	}
	q.Found = true
	st := fq.Status
	q.Method, q.Primary, q.W, q.N = st.Method, st.Primary, st.StandbyNumber, len(st.StandbyNames)
	q.StandbyNames = append(q.StandbyNames, st.StandbyNames...)
	if q.Primary == "" || q.N == 0 || q.W == 0 {
		q.Empty = true
		q.Verdict = "the primary has not filled in the failover quorum since the last promotion or synchronous configuration change, and the operator allows no failover until it does"
		return q
	}
	q.Stale = cl.Status.CurrentPrimary != "" && q.Primary != cl.Status.CurrentPrimary
	members := map[string]bool{}
	for _, n := range cl.Status.InstanceNames {
		members[n] = true
	}
	for n := range state {
		members[n] = true
	}
	fenced, _ := Fenced(cl)
	for _, n := range st.StandbyNames {
		s := QuorumStandby{Name: n}
		switch {
		case !members[n]:
			s.Reason = "not an instance of this cluster (external standby)"
		case n == cl.Status.CurrentPrimary:
			s.Reason = "is the current primary"
		case diverged[n]:
			s.Reason = "diverged from the primary's timeline"
		case IsFenced(fenced, n):
			s.Reason = "fenced"
		case state[n] == cnpgv1.PodHealthy:
			s.Promotable = true
		case state[n] == "":
			s.Reason = "not reporting its state"
		default:
			s.Reason = "instance is " + state[n]
		}
		if s.Promotable {
			q.R++
		}
		q.Standbys = append(q.Standbys, s)
	}
	q.FailoverAllowed = q.R+q.W > q.N
	q.Spare = max(q.R+q.W-q.N-1, 0)
	if q.FailoverAllowed {
		q.Verdict = fmt.Sprintf("R + W > N (%d + %d > %d): a promotable standby is sure to hold every committed transaction", q.R, q.W, q.N)
	} else {
		q.Verdict = fmt.Sprintf("R + W ≤ N (%d + %d ≤ %d): no promotable standby is sure to hold every committed transaction, so the operator waits rather than promote. kubectl cnpg promote overrides this at the risk of losing data", q.R, q.W, q.N)
	}
	return q
}

func worseRepl(a, b string) string {
	rank := map[string]int{ReplOK: 0, ReplWarning: 1, ReplCritical: 2}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

func plural(names []string, noun string) string {
	if len(names) == 1 {
		return noun + " " + names[0]
	}
	return noun + "s " + strings.Join(names, ", ")
}

// ParseLSN parses a PostgreSQL LSN such as "0/3000060".
func ParseLSN(s string) (uint64, error) {
	hi, lo, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok {
		return 0, fmt.Errorf("LSN %q: want X/Y", s)
	}
	h, err := strconv.ParseUint(hi, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("LSN %q: %w", s, err)
	}
	l, err := strconv.ParseUint(lo, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("LSN %q: %w", s, err)
	}
	return h<<32 | l, nil
}

// HasReplicationProblem says whether the fleet should flag the cluster.
func (r *Replication) HasReplicationProblem() bool {
	return r != nil && r.Level != ReplOK
}

// DivergedRemedy is what to do about a diverged instance.
const DivergedRemedy = "A diverged instance holds WAL the primary never had, so it cannot follow the primary again and is never promoted. " +
	"The operator keeps it fenced. To get the standby back, rebuild it from the primary: remove its PGDATA PVC and pod " +
	"(cnpg-admin cluster destroy, or kubectl cnpg destroy). If the transactions past the fork matter, copy them out of its pg_wal first."

// DestroyCommand is the command that rebuilds an instance: cnpg-admin's
// cluster destroy, which does what kubectl cnpg destroy does.
func DestroyCommand(namespace, clusterName, instance string) string {
	id := strings.TrimPrefix(instance, clusterName+"-")
	return "cnpg-admin cluster destroy " + clusterName + " " + id + " -n " + namespace
}

// SpareText says how many more promotable standbys can be lost.
func (q *Quorum) SpareText() string {
	if q.Spare == 0 {
		return "losing one more promotable standby blocks automatic failover"
	}
	return fmt.Sprintf("%d more promotable standby(s) can be lost before automatic failover is blocked", q.Spare)
}

// Text describes a diverged instance in one line.
func (d Diverged) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "timeline %d, primary moved on to timeline %d", d.Timeline, d.PrimaryTimeline)
	if d.ForkLSN != "" {
		fmt.Fprintf(&b, " at %s", d.ForkLSN)
	} else {
		b.WriteString(" (its timeline is not an ancestor of the primary's)")
	}
	fmt.Fprintf(&b, "; replayed to %s", d.ReplayLSN)
	if d.ExtraWALBytes >= 0 {
		fmt.Fprintf(&b, " (%s past the fork)", Bytes(d.ExtraWALBytes))
	}
	if d.DetectedAt != nil {
		fmt.Fprintf(&b, "; detected %s", d.DetectedAt.UTC().Format("2006-01-02 15:04 UTC"))
	}
	if d.Parked {
		b.WriteString("; parked (fenced, PVC recorded)")
	}
	return b.String()
}

// Headline is the quorum check in a few words.
func (q *Quorum) Headline() string {
	switch {
	case q == nil:
		return "off"
	case q.Error != "":
		return "unknown"
	case q.Empty:
		return "failover blocked (quorum not filled in yet)"
	case !q.FailoverAllowed:
		return fmt.Sprintf("failover blocked (R%d+W%d ≤ N%d)", q.R, q.W, q.N)
	}
	return fmt.Sprintf("failover allowed (R%d+W%d > N%d)", q.R, q.W, q.N)
}

// Bytes formats a byte count with a binary unit.
func Bytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
