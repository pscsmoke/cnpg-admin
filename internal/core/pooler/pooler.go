// Package pooler reads and plans changes to CNPG Pooler resources: PgBouncer
// deployments in front of a cluster's rw, ro or r service. The operator owns
// the Deployment and Service; this package only writes the Pooler.
package pooler

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

// Pooler is one Pooler resource as the interfaces show it.
type Pooler struct {
	Context   string `json:"context,omitempty"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Cluster   string `json:"cluster"`
	// Type is the cluster service it sits in front of: rw, ro or r.
	Type string `json:"type"`
	// Instances is the wanted number of PgBouncer pods; Ready is what the
	// operator reports.
	Instances int32  `json:"instances"`
	Ready     int32  `json:"ready"`
	PoolMode  string `json:"poolMode"`
	Paused    bool   `json:"paused"`
	// Phase is active, paused, inactive or failed (CNPG 1.31+); empty on
	// older operators.
	Phase       string            `json:"phase,omitempty"`
	PhaseReason string            `json:"phaseReason,omitempty"`
	Error       string            `json:"error,omitempty"`
	Image       string            `json:"image,omitempty"`
	Parameters  map[string]string `json:"parameters,omitempty"`
	PgHBA       []string          `json:"pgHBA,omitempty"`
	// AuthQuery is true when a custom auth query and secret are set instead
	// of the operator's automatic integration.
	CustomAuth bool `json:"customAuth"`
	// Service is the Service clients connect to: the pooler's own name.
	Service string        `json:"service"`
	Created time.Time     `json:"created"`
	Age     time.Duration `json:"-"`
}

// State is a one-word state for a pooler.
func (p Pooler) State() string {
	switch {
	case p.Error != "" || p.Phase == string(cnpgv1.PoolerPhaseFailed):
		return "failed"
	case p.Paused:
		return "paused"
	case p.Phase == string(cnpgv1.PoolerPhaseInactive):
		return "inactive"
	case p.Ready < p.Instances:
		return "starting"
	}
	return "active"
}

// ListOptions narrows a list. Empty fields match everything.
type ListOptions struct {
	Namespace string
	Cluster   string
}

// List returns the Poolers by namespace, cluster and name.
func List(ctx context.Context, c client.Reader, kubeContext string, opts ListOptions, now time.Time) ([]Pooler, error) {
	var list cnpgv1.PoolerList
	var lo []client.ListOption
	if opts.Namespace != "" {
		lo = append(lo, client.InNamespace(opts.Namespace))
	}
	if err := c.List(ctx, &list, lo...); err != nil {
		return nil, err
	}
	out := make([]Pooler, 0, len(list.Items))
	for i := range list.Items {
		p := &list.Items[i]
		if opts.Cluster != "" && p.Spec.Cluster.Name != opts.Cluster {
			continue
		}
		out = append(out, Summarize(p, kubeContext, now))
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.Cluster != b.Cluster {
			return a.Cluster < b.Cluster
		}
		return a.Name < b.Name
	})
	return out, nil
}

// Summarize turns one Pooler resource into a Pooler.
func Summarize(p *cnpgv1.Pooler, kubeContext string, now time.Time) Pooler {
	s := Pooler{
		Context:     kubeContext,
		Namespace:   p.Namespace,
		Name:        p.Name,
		Cluster:     p.Spec.Cluster.Name,
		Type:        string(p.Spec.Type),
		Instances:   ptr.Deref(p.Spec.Instances, 1),
		Ready:       p.Status.Instances,
		Phase:       string(p.Status.Phase),
		PhaseReason: p.Status.PhaseReason,
		Error:       p.Status.Error,
		Image:       p.Status.Image,
		Service:     p.Name,
		Created:     p.CreationTimestamp.Time,
		Age:         now.Sub(p.CreationTimestamp.Time),
	}
	if s.Type == "" {
		s.Type = string(cnpgv1.PoolerTypeRW)
	}
	if pb := p.Spec.PgBouncer; pb != nil {
		s.PoolMode = string(pb.PoolMode)
		s.Paused = ptr.Deref(pb.Paused, false)
		s.Parameters = pb.Parameters
		s.PgHBA = pb.PgHBA
		s.CustomAuth = pb.AuthQuerySecret != nil || pb.AuthQuery != ""
	}
	if s.PoolMode == "" {
		s.PoolMode = string(cnpgv1.PgBouncerPoolModeSession)
	}
	return s
}

func get(ctx context.Context, c client.Reader, namespace, name string) (*cnpgv1.Pooler, error) {
	if name == "" {
		return nil, fmt.Errorf("a pooler name is required")
	}
	var p cnpgv1.Pooler
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &p); err != nil {
		return nil, fmt.Errorf("reading Pooler %s/%s: %w", namespace, name, err)
	}
	return &p, nil
}

// CreateRequest asks for a new Pooler.
type CreateRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Name of the Pooler and of its Service; empty means CLUSTER-pooler-TYPE.
	Name string `json:"name,omitempty"`
	// Type is rw (default), ro or r.
	Type string `json:"type,omitempty"`
	// Instances is the number of PgBouncer pods; 0 means 1.
	Instances int32 `json:"instances,omitempty"`
	// PoolMode is session (default) or transaction.
	PoolMode   string            `json:"poolMode,omitempty"`
	Parameters map[string]string `json:"parameters,omitempty"`
	// Paused creates it paused: PgBouncer holds new client connections.
	Paused bool `json:"paused,omitempty"`
}

func checkType(t string) error {
	switch cnpgv1.PoolerType(t) {
	case "", cnpgv1.PoolerTypeRW, cnpgv1.PoolerTypeRO, cnpgv1.PoolerTypeR:
		return nil
	}
	return fmt.Errorf("pooler type must be rw, ro or r, not %q", t)
}

func checkMode(m string) error {
	switch cnpgv1.PgBouncerPoolMode(m) {
	case "", cnpgv1.PgBouncerPoolModeSession, cnpgv1.PgBouncerPoolModeTransaction:
		return nil
	}
	return fmt.Errorf("pool mode must be session or transaction, not %q", m)
}

func typeWords(t string) string {
	switch cnpgv1.PoolerType(t) {
	case cnpgv1.PoolerTypeRO:
		return "ro: read-only, replicas only"
	case cnpgv1.PoolerTypeR:
		return "r: read, any instance including the primary"
	}
	return "rw: read-write, the primary"
}

func modeWords(m string) string {
	if cnpgv1.PgBouncerPoolMode(m) == cnpgv1.PgBouncerPoolModeTransaction {
		return "transaction: a server connection per transaction"
	}
	return "session: a server connection per client session"
}

// PlanCreate plans a new Pooler for a cluster.
func PlanCreate(ctx context.Context, c client.Reader, req CreateRequest) (*change.Plan, error) {
	if req.Cluster == "" {
		return nil, fmt.Errorf("a cluster name is required")
	}
	if err := checkType(req.Type); err != nil {
		return nil, err
	}
	if err := checkMode(req.PoolMode); err != nil {
		return nil, err
	}
	if req.Instances < 0 {
		return nil, fmt.Errorf("instances must be 1 or more")
	}
	typ := req.Type
	if typ == "" {
		typ = string(cnpgv1.PoolerTypeRW)
	}
	mode := req.PoolMode
	if mode == "" {
		mode = string(cnpgv1.PgBouncerPoolModeSession)
	}
	instances := req.Instances
	if instances == 0 {
		instances = 1
	}
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Cluster}, &cl); err != nil {
		return nil, fmt.Errorf("reading cluster %s/%s: %w", req.Namespace, req.Cluster, err)
	}
	name := req.Name
	if name == "" {
		name = cl.Name + "-pooler-" + typ
	}
	if err := pgname.CheckResourceName(name); err != nil {
		return nil, fmt.Errorf("pooler name: %w", err)
	}
	for _, svc := range []string{"rw", "ro", "r", "any"} {
		if name == cl.Name+"-"+svc {
			return nil, fmt.Errorf("pooler name %s is taken by the cluster's own %s service; pick another name", name, svc)
		}
	}
	for k := range req.Parameters {
		if strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("a PgBouncer parameter needs a name")
		}
	}
	po := &cnpgv1.Pooler{
		TypeMeta: metav1.TypeMeta{APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "Pooler"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: cl.Namespace, Name: name,
			Labels: map[string]string{"cnpg.io/cluster": cl.Name},
		},
		Spec: cnpgv1.PoolerSpec{
			Cluster:   cnpgv1.LocalObjectReference{Name: cl.Name},
			Type:      cnpgv1.PoolerType(typ),
			Instances: ptr.To(instances),
			PgBouncer: &cnpgv1.PgBouncerSpec{
				PoolMode:   cnpgv1.PgBouncerPoolMode(mode),
				Parameters: req.Parameters,
			},
		},
	}
	if req.Paused {
		po.Spec.PgBouncer.Paused = ptr.To(true)
	}
	p := &change.Plan{
		Title:     fmt.Sprintf("Create pooler %s for cluster %s", name, cl.Name),
		Steps:     []change.Step{{Verb: change.Create, Kind: "Pooler", Object: po, Why: "the operator creates the PgBouncer Deployment and Service"}},
		Manifests: []any{po},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Pooler", name)
	p.Add("Service", fmt.Sprintf("%s.%s:5432 (clients connect here)", name, cl.Namespace))
	p.Add("Routes to", typeWords(typ))
	p.Add("Pool mode", modeWords(mode))
	p.Add("Instances", fmt.Sprintf("%d PgBouncer pod(s)", instances))
	if len(req.Parameters) > 0 {
		p.Add("Parameters", paramWords(req.Parameters))
	}
	if req.Paused {
		p.Add("Paused", "yes: clients wait until you resume it")
	}
	p.Warnings = append(p.Warnings, createWarnings(ctx, c, &cl, typ, mode, instances)...)
	return p, nil
}

func createWarnings(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster, typ, mode string, instances int32) []string {
	var w []string
	if typ == string(cnpgv1.PoolerTypeRO) && cl.Spec.Instances < 2 {
		w = append(w, fmt.Sprintf("Cluster %s has %d instance(s), so there is no replica for an ro pooler to reach; clients get errors until you scale up.", cl.Name, cl.Spec.Instances))
	}
	if mode == string(cnpgv1.PgBouncerPoolModeTransaction) {
		w = append(w, "Transaction mode breaks session state: SET, advisory locks, LISTEN/NOTIFY, WITH HOLD cursors and temporary tables do not carry over between transactions. Protocol-level prepared statements need max_prepared_statements (PgBouncer 1.21+).")
	}
	if instances == 1 {
		w = append(w, "One PgBouncer pod is a single point of failure for clients that use it; 2 or more is usual in production.")
	}
	w = append(w, "Clients reach the database through the pooler only after you point them at the new service; the cluster's own services keep working.")
	if others, err := List(ctx, c, "", ListOptions{Namespace: cl.Namespace, Cluster: cl.Name}, time.Time{}); err == nil {
		for _, o := range others {
			if o.Type == typ {
				w = append(w, fmt.Sprintf("Pooler %s already serves the %s service of this cluster.", o.Name, typ))
				break
			}
		}
	}
	return w
}

func paramWords(m map[string]string) string {
	keys := slices.Sorted(maps.Keys(m))
	var s []string
	for _, k := range keys {
		s = append(s, k+"="+m[k])
	}
	return strings.Join(s, ", ")
}

// EditRequest changes a Pooler. Nil fields and empty maps leave things as
// they are.
type EditRequest struct {
	Namespace string  `json:"-"`
	Name      string  `json:"-"`
	Instances *int32  `json:"instances,omitempty"`
	PoolMode  *string `json:"poolMode,omitempty"`
	// Set adds or changes PgBouncer parameters; Unset removes them.
	Set   map[string]string `json:"set,omitempty"`
	Unset []string          `json:"unset,omitempty"`
	// Paused pauses (true) or resumes (false) PgBouncer.
	Paused *bool `json:"paused,omitempty"`
}

// PlanEdit plans a patch to a Pooler. The patch carries the resourceVersion,
// so it fails if someone changed the pooler since it was read.
func PlanEdit(ctx context.Context, c client.Reader, req EditRequest) (*change.Plan, error) {
	po, err := get(ctx, c, req.Namespace, req.Name)
	if err != nil {
		return nil, err
	}
	before := Summarize(po, "", time.Time{})
	after := po.DeepCopy()
	after.Status = cnpgv1.PoolerStatus{}
	after.ManagedFields = nil
	if after.Spec.PgBouncer == nil {
		after.Spec.PgBouncer = &cnpgv1.PgBouncerSpec{}
	}
	pb := after.Spec.PgBouncer
	var changes []change.Detail
	add := func(label, from, to string) {
		if from != to {
			changes = append(changes, change.Detail{Label: label, Value: from + " → " + to})
		}
	}
	var warnings []string
	if req.Instances != nil {
		n := *req.Instances
		if n < 0 {
			return nil, fmt.Errorf("instances must be 0 or more")
		}
		after.Spec.Instances = ptr.To(n)
		add("Instances", fmt.Sprint(before.Instances), fmt.Sprint(n))
		if n == 0 {
			warnings = append(warnings, "With 0 instances no PgBouncer pod runs: clients that use this pooler cannot connect. To hold connections briefly instead, pause it.")
		}
	}
	if req.PoolMode != nil {
		if err := checkMode(*req.PoolMode); err != nil {
			return nil, err
		}
		pb.PoolMode = cnpgv1.PgBouncerPoolMode(*req.PoolMode)
		to := *req.PoolMode
		if to == "" {
			to = string(cnpgv1.PgBouncerPoolModeSession)
		}
		add("Pool mode", before.PoolMode, to)
		if to == string(cnpgv1.PgBouncerPoolModeTransaction) && before.PoolMode != to {
			warnings = append(warnings, "Transaction mode breaks session state (SET, advisory locks, LISTEN/NOTIFY, temporary tables); check the applications that use this pooler first.")
		}
	}
	if len(req.Set) > 0 || len(req.Unset) > 0 {
		params := maps.Clone(pb.Parameters)
		if params == nil {
			params = map[string]string{}
		}
		for _, k := range req.Unset {
			if _, ok := params[k]; !ok {
				return nil, fmt.Errorf("pooler %s has no parameter %q to unset", po.Name, k)
			}
			if _, ok := req.Set[k]; ok {
				return nil, fmt.Errorf("parameter %q is both set and unset", k)
			}
			add("Parameter "+k, params[k], "(default)")
			delete(params, k)
		}
		for _, k := range slices.Sorted(maps.Keys(req.Set)) {
			if strings.TrimSpace(k) == "" {
				return nil, fmt.Errorf("a PgBouncer parameter needs a name")
			}
			old, ok := params[k]
			if !ok {
				old = "(default)"
			}
			add("Parameter "+k, old, req.Set[k])
			params[k] = req.Set[k]
		}
		if len(params) == 0 {
			params = nil
		}
		pb.Parameters = params
	}
	if req.Paused != nil {
		pb.Paused = ptr.To(*req.Paused)
		add("Paused", yesNo(before.Paused), yesNo(*req.Paused))
	}
	if len(changes) == 0 {
		return nil, fmt.Errorf("nothing to change in pooler %s", po.Name)
	}
	title := "Edit pooler " + po.Name
	if len(changes) == 1 && req.Paused != nil {
		title = map[bool]string{true: "Pause", false: "Resume"}[*req.Paused] + " pooler " + po.Name
	}
	var fields []string
	for _, ch := range changes {
		fields = append(fields, strings.ToLower(ch.Label))
	}
	p := &change.Plan{
		Title: title,
		Steps: []change.Step{{
			Verb: change.Patch, Kind: "Pooler", Object: after,
			Patch: client.MergeFromWithOptions(po, client.MergeFromWithOptimisticLock{}),
			Why:   "change " + strings.Join(fields, ", "),
		}},
		Manifests: []any{after},
	}
	p.Add("Cluster", po.Namespace+"/"+po.Spec.Cluster.Name)
	p.Add("Pooler", fmt.Sprintf("%s (%s)", po.Name, before.Type))
	p.Details = append(p.Details, changes...)
	if req.Paused != nil && *req.Paused {
		p.Confirm = po.Name
		p.Warnings = append(p.Warnings,
			"PgBouncer waits for running queries to finish, closes its server connections and holds every new client query until you resume it. Clients see this as a hang, and give up after query_wait_timeout (120s by default) or their own timeout.",
			"Use it for short maintenance only, such as a switchover or restart behind the pooler.")
	}
	if req.Instances != nil && *req.Instances < before.Instances {
		p.Confirm = po.Name
		warnings = append(warnings, "Clients connected to the PgBouncer pods that go away lose their connection and reconnect to the others.")
	}
	if req.PoolMode != nil || len(req.Set) > 0 || len(req.Unset) > 0 {
		warnings = append(warnings, "The operator reloads PgBouncer with the new settings; some settings (such as listen and TLS ones) need the pods restarted, which the operator does by rolling the Deployment.")
	}
	p.Warnings = append(p.Warnings, warnings...)
	return p, nil
}

// PlanPause plans pausing (true) or resuming a pooler.
func PlanPause(ctx context.Context, c client.Reader, namespace, name string, pause bool) (*change.Plan, error) {
	po, err := get(ctx, c, namespace, name)
	if err != nil {
		return nil, err
	}
	paused := po.Spec.PgBouncer != nil && ptr.Deref(po.Spec.PgBouncer.Paused, false)
	if paused == pause {
		return nil, fmt.Errorf("pooler %s is already %s", name, map[bool]string{true: "paused", false: "running"}[pause])
	}
	return PlanEdit(ctx, c, EditRequest{Namespace: namespace, Name: name, Paused: &pause})
}

// PlanDelete plans deleting a Pooler. The operator removes its Deployment
// and Service with it.
func PlanDelete(ctx context.Context, c client.Reader, namespace, name string) (*change.Plan, error) {
	po, err := get(ctx, c, namespace, name)
	if err != nil {
		return nil, err
	}
	s := Summarize(po, "", time.Time{})
	p := &change.Plan{
		Title:       "Delete pooler " + po.Name,
		Confirm:     po.Name,
		Destructive: true,
		Steps:       []change.Step{{Verb: change.Delete, Kind: "Pooler", Object: po.DeepCopy(), Why: "the operator removes the PgBouncer Deployment and Service with it"}},
	}
	p.Add("Cluster", po.Namespace+"/"+po.Spec.Cluster.Name)
	p.Add("Pooler", fmt.Sprintf("%s (%s, %d pod(s), %s mode)", po.Name, s.Type, s.Instances, s.PoolMode))
	p.Add("Service", fmt.Sprintf("%s.%s is removed", po.Name, po.Namespace))
	p.Warnings = append(p.Warnings,
		fmt.Sprintf("Every client connected through %s loses its connection, and new connections to that service fail. Point applications at another pooler or at the cluster's %s-%s service first.", po.Name, po.Spec.Cluster.Name, s.Type),
		"The database and its data are not touched.")
	return p, nil
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
