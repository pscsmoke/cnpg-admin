package cluster

import (
	"context"
	"fmt"
	"net"
	"slices"
	"sort"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// ServiceSet describes how clients reach a cluster: the three default
// Services the operator creates (rw, r, ro), the ones turned off with
// spec.managed.services.disabledDefaultServices, and the additional
// Services declared in spec.managed.services.additional, such as a
// LoadBalancer for clients outside Kubernetes.
type ServiceSet struct {
	Namespace string          `json:"namespace"`
	Cluster   string          `json:"cluster"`
	Services  []ServiceStatus `json:"services"`
	Warnings  []string        `json:"warnings,omitempty"`
}

// ServiceStatus is one Service of the cluster, as declared and as it is.
type ServiceStatus struct {
	Name string `json:"name"`
	// Selector is rw (the primary), r (any instance) or ro (replicas only).
	Selector string `json:"selector"`
	// Default is true for the three Services the operator always creates
	// unless turned off.
	Default bool `json:"default"`
	// Enabled is false for a default Service listed in
	// disabledDefaultServices.
	Enabled bool `json:"enabled"`
	// Type is the declared type (additional Services) or the live one.
	Type           string            `json:"type"`
	UpdateStrategy string            `json:"updateStrategy,omitempty"`
	Annotations    map[string]string `json:"annotations,omitempty"`
	SourceRanges   []string          `json:"sourceRanges,omitempty"`
	// Exists is true when the Service object is there now.
	Exists bool `json:"exists"`
	// Addresses are where clients connect: the cluster IP, the load
	// balancer's IPs or hostnames, and node ports.
	Addresses []string `json:"addresses,omitempty"`
	// Pending is true for a LoadBalancer still waiting for an address.
	Pending bool `json:"pending,omitempty"`
}

var serviceSelectors = []string{"rw", "r", "ro"}

func selectorWords(sel string) string {
	switch sel {
	case "rw":
		return "the primary (read-write)"
	case "r":
		return "any instance (read)"
	case "ro":
		return "replicas only (read-only)"
	}
	return sel
}

// GetServices lists a cluster's Services, declared and live. Services it
// cannot read (no RBAC) are shown as declared only.
func GetServices(ctx context.Context, c client.Reader, namespace, name string) (*ServiceSet, error) {
	cl, err := getCluster(ctx, c, namespace, name)
	if err != nil {
		return nil, err
	}
	out := &ServiceSet{Namespace: cl.Namespace, Cluster: cl.Name}
	ms := managedServices(cl)
	for _, sel := range serviceSelectors {
		s := ServiceStatus{Name: cl.Name + "-" + sel, Selector: sel, Default: true, Enabled: true}
		if slices.Contains(ms.DisabledDefaultServices, cnpgv1.ServiceSelectorType(sel)) {
			s.Enabled = false
		}
		out.Services = append(out.Services, s)
	}
	for _, a := range ms.Additional {
		spec := a.ServiceTemplate.Spec
		s := ServiceStatus{
			Name: a.ServiceTemplate.ObjectMeta.Name, Selector: string(a.SelectorType), Enabled: true,
			Type: string(spec.Type), UpdateStrategy: string(a.UpdateStrategy),
			Annotations: a.ServiceTemplate.ObjectMeta.Annotations, SourceRanges: spec.LoadBalancerSourceRanges,
		}
		if s.Type == "" {
			s.Type = string(corev1.ServiceTypeClusterIP)
		}
		out.Services = append(out.Services, s)
	}
	for i := range out.Services {
		s := &out.Services[i]
		var svc corev1.Service
		err := c.Get(ctx, types.NamespacedName{Namespace: cl.Namespace, Name: s.Name}, &svc)
		if err != nil {
			if !apierrors.IsNotFound(err) && i == 0 {
				out.Warnings = append(out.Warnings, "Could not read the live Services ("+err.Error()+"); showing what the cluster declares.")
			}
			continue
		}
		s.Exists = true
		if s.Type == "" || s.Default {
			s.Type = string(svc.Spec.Type)
		}
		s.Addresses, s.Pending = serviceAddresses(&svc)
	}
	for _, s := range out.Services {
		if !s.Default && exposed(s.Type) && len(s.SourceRanges) == 0 {
			out.Warnings = append(out.Warnings, fmt.Sprintf("Service %s is a %s with no source ranges: anyone who can reach it can try to log in.", s.Name, s.Type))
		}
	}
	return out, nil
}

func managedServices(cl *cnpgv1.Cluster) cnpgv1.ManagedServices {
	if cl.Spec.Managed == nil || cl.Spec.Managed.Services == nil {
		return cnpgv1.ManagedServices{}
	}
	return *cl.Spec.Managed.Services
}

func exposed(t string) bool {
	return t == string(corev1.ServiceTypeLoadBalancer) || t == string(corev1.ServiceTypeNodePort)
}

func serviceAddresses(svc *corev1.Service) (addrs []string, pending bool) {
	port := int32(5432)
	if len(svc.Spec.Ports) > 0 {
		port = svc.Spec.Ports[0].Port
	}
	if ip := svc.Spec.ClusterIP; ip != "" && ip != corev1.ClusterIPNone {
		addrs = append(addrs, net.JoinHostPort(ip, fmt.Sprint(port))+" (in cluster)")
	}
	switch svc.Spec.Type {
	case corev1.ServiceTypeLoadBalancer:
		for _, in := range svc.Status.LoadBalancer.Ingress {
			host := in.IP
			if in.Hostname != "" {
				host = in.Hostname
			}
			if host != "" {
				addrs = append(addrs, net.JoinHostPort(host, fmt.Sprint(port)))
			}
		}
		pending = len(svc.Status.LoadBalancer.Ingress) == 0
	case corev1.ServiceTypeNodePort:
		for _, p := range svc.Spec.Ports {
			if p.NodePort != 0 {
				addrs = append(addrs, fmt.Sprintf("<any node>:%d", p.NodePort))
			}
		}
	}
	return addrs, pending
}

// ServiceRequest changes one of a cluster's Services.
type ServiceRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Action is "add" (or replace an additional Service of that name),
	// "remove" (an additional Service), "disable" or "enable" (the default
	// r or ro Service).
	Action string `json:"action"`
	// Name is the Service name for add and remove. For disable and enable
	// it is r or ro (the full name, CLUSTER-r, works too).
	Name string `json:"name"`
	// Selector is rw, r or ro: which instances the Service sends clients
	// to. Default rw.
	Selector string `json:"selector,omitempty"`
	// Type is LoadBalancer (default), NodePort or ClusterIP.
	Type string `json:"type,omitempty"`
	// Annotations go on the Service, such as a cloud provider's internal
	// load balancer annotation.
	Annotations map[string]string `json:"annotations,omitempty"`
	// SourceRanges limits which client networks a LoadBalancer accepts
	// (CIDRs).
	SourceRanges []string `json:"sourceRanges,omitempty"`
	// ExternalTrafficPolicy is Cluster or Local (keeps client source IPs).
	ExternalTrafficPolicy string `json:"externalTrafficPolicy,omitempty"`
	// UpdateStrategy is patch (default) or replace.
	UpdateStrategy string `json:"updateStrategy,omitempty"`
}

// internalLBAnnotations are the usual annotations that make a cloud load
// balancer private, offered as a hint.
var internalLBAnnotations = map[string]string{
	"aws":   "service.beta.kubernetes.io/aws-load-balancer-scheme=internal",
	"azure": "service.beta.kubernetes.io/azure-load-balancer-internal=true",
	"gcp":   "networking.gke.io/load-balancer-type=Internal",
}

// InternalLBHint names the annotations that keep a cloud load balancer
// inside the network.
func InternalLBHint() string {
	keys := make([]string, 0, len(internalLBAnnotations))
	for k := range internalLBAnnotations {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, k+": "+internalLBAnnotations[k])
	}
	return strings.Join(parts, "; ")
}

// PlanService plans a change to spec.managed.services. Each change is a
// JSON patch that touches only its own list entry, after testing that the
// entry is still where it was read, so concurrent edits of other entries
// are kept.
func PlanService(ctx context.Context, c client.Reader, req ServiceRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(req.Action) {
	case "add", "set":
		return planAddService(ctx, c, cl, req)
	case "remove", "delete":
		return planRemoveService(cl, req)
	case "disable", "enable":
		return planDefaultService(cl, req, strings.ToLower(req.Action) == "disable")
	}
	return nil, fmt.Errorf("action %q: use add, remove, disable or enable", req.Action)
}

func servicePlan(cl *cnpgv1.Cluster, action, title string, ops []jsonPatchOp, next cnpgv1.ManagedServices) (*change.Plan, error) {
	patch, err := jsonPatch(ops...)
	if err != nil {
		return nil, err
	}
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	if after.Spec.Managed == nil {
		after.Spec.Managed = &cnpgv1.ManagedConfiguration{}
	}
	after.Spec.Managed.Services = &next
	p := &change.Plan{
		Action:    action,
		Target:    change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:     title,
		Steps:     []change.Step{{Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch}},
		Manifests: []any{after},
		Explain:   explainServices,
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	return p, nil
}

// parentOps adds /spec/managed and /spec/managed/services when missing, so
// a later op can add to a list under them.
func parentOps(cl *cnpgv1.Cluster, list string) []jsonPatchOp {
	switch {
	case cl.Spec.Managed == nil:
		return []jsonPatchOp{{Op: "add", Path: "/spec/managed", Value: map[string]any{"services": map[string]any{list: []any{}}}}}
	case cl.Spec.Managed.Services == nil:
		return []jsonPatchOp{{Op: "add", Path: "/spec/managed/services", Value: map[string]any{list: []any{}}}}
	}
	ms := cl.Spec.Managed.Services
	if (list == "additional" && ms.Additional == nil) || (list == "disabledDefaultServices" && ms.DisabledDefaultServices == nil) {
		return []jsonPatchOp{{Op: "add", Path: "/spec/managed/services/" + list, Value: []any{}}}
	}
	return nil
}

func planAddService(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster, req ServiceRequest) (*change.Plan, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, fmt.Errorf("a Service name is required, such as %s-external", cl.Name)
	}
	if errs := validation.IsDNS1035Label(name); len(errs) > 0 {
		return nil, fmt.Errorf("service name %q: %s", name, strings.Join(errs, "; "))
	}
	for _, sel := range serviceSelectors {
		if name == cl.Name+"-"+sel {
			return nil, fmt.Errorf("%s is the name of a default Service; pick another name", name)
		}
	}
	sel := strings.ToLower(strings.TrimSpace(req.Selector))
	if sel == "" {
		sel = "rw"
	}
	if !slices.Contains(serviceSelectors, sel) {
		return nil, fmt.Errorf("selector %q: use rw (primary), r (any instance) or ro (replicas)", req.Selector)
	}
	typ := corev1.ServiceTypeLoadBalancer
	switch strings.ToLower(req.Type) {
	case "", "loadbalancer", "lb":
	case "nodeport":
		typ = corev1.ServiceTypeNodePort
	case "clusterip":
		typ = corev1.ServiceTypeClusterIP
	default:
		return nil, fmt.Errorf("type %q: use LoadBalancer, NodePort or ClusterIP", req.Type)
	}
	var ranges []string
	for _, r := range req.SourceRanges {
		if r = strings.TrimSpace(r); r == "" {
			continue
		}
		if _, _, err := net.ParseCIDR(r); err != nil {
			return nil, fmt.Errorf("source range %q is not a CIDR such as 203.0.113.0/24", r)
		}
		ranges = append(ranges, r)
	}
	if len(ranges) > 0 && typ != corev1.ServiceTypeLoadBalancer {
		return nil, fmt.Errorf("source ranges apply only to a LoadBalancer")
	}
	var etp corev1.ServiceExternalTrafficPolicy
	switch strings.ToLower(req.ExternalTrafficPolicy) {
	case "":
	case "cluster":
		etp = corev1.ServiceExternalTrafficPolicyCluster
	case "local":
		etp = corev1.ServiceExternalTrafficPolicyLocal
	default:
		return nil, fmt.Errorf("external traffic policy %q: use Cluster or Local", req.ExternalTrafficPolicy)
	}
	if etp != "" && typ == corev1.ServiceTypeClusterIP {
		return nil, fmt.Errorf("external traffic policy applies only to a LoadBalancer or NodePort")
	}
	strategy := cnpgv1.ServiceUpdateStrategy(cnpgv1.ServiceUpdateStrategyPatch)
	switch strings.ToLower(req.UpdateStrategy) {
	case "", "patch":
	case "replace":
		strategy = cnpgv1.ServiceUpdateStrategyReplace
	default:
		return nil, fmt.Errorf("update strategy %q: use patch or replace", req.UpdateStrategy)
	}
	for k := range req.Annotations {
		if errs := validation.IsQualifiedName(k); len(errs) > 0 {
			return nil, fmt.Errorf("annotation %q: %s", k, strings.Join(errs, "; "))
		}
	}

	ms := managedServices(cl)
	idx := -1
	for i, a := range ms.Additional {
		if a.ServiceTemplate.ObjectMeta.Name == name {
			idx = i
		}
	}
	if idx < 0 {
		// Refuse to take over a Service someone else made.
		var svc corev1.Service
		if err := c.Get(ctx, types.NamespacedName{Namespace: cl.Namespace, Name: name}, &svc); err == nil {
			return nil, fmt.Errorf("a Service named %s already exists in %s and is not one of this cluster's; pick another name", name, cl.Namespace)
		}
	}
	svc := cnpgv1.ManagedService{
		SelectorType:   cnpgv1.ServiceSelectorType(sel),
		UpdateStrategy: strategy,
		ServiceTemplate: cnpgv1.ServiceTemplateSpec{
			ObjectMeta: cnpgv1.Metadata{Name: name, Annotations: req.Annotations},
			Spec:       corev1.ServiceSpec{Type: typ, LoadBalancerSourceRanges: ranges, ExternalTrafficPolicy: etp},
		},
	}
	next := *ms.DeepCopy()
	ops := parentOps(cl, "additional")
	title := fmt.Sprintf("Add %s Service %s to cluster %s", typ, name, cl.Name)
	var diff []change.FieldChange
	if idx >= 0 {
		cur := ms.Additional[idx]
		ops = append(ops,
			jsonPatchOp{Op: "test", Path: fmt.Sprintf("/spec/managed/services/additional/%d/serviceTemplate/metadata/name", idx), Value: name},
			jsonPatchOp{Op: "replace", Path: fmt.Sprintf("/spec/managed/services/additional/%d", idx), Value: svc})
		next.Additional[idx] = svc
		title = fmt.Sprintf("Change Service %s of cluster %s", name, cl.Name)
		diff = serviceDiff(cur, svc)
		if len(diff) == 0 {
			return nil, fmt.Errorf("nothing to change: Service %s already has these settings", name)
		}
	} else {
		ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/managed/services/additional/-", Value: svc})
		next.Additional = append(next.Additional, svc)
	}
	p, err := servicePlan(cl, "cluster.service", title, ops, next)
	if err != nil {
		return nil, err
	}
	p.Diff = diff
	p.Steps[0].Why = "declare the Service in spec.managed.services.additional; the operator creates and keeps it"
	p.Add("Service", name)
	p.Add("Sends clients to", selectorWords(sel))
	p.Add("Type", string(typ))
	if len(ranges) > 0 {
		p.Add("Source ranges", strings.Join(ranges, ", "))
	}
	if etp != "" {
		p.Add("External traffic policy", string(etp))
	}
	if len(req.Annotations) > 0 {
		var a []string
		for k, v := range req.Annotations {
			a = append(a, k+"="+v)
		}
		sort.Strings(a)
		p.Add("Annotations", strings.Join(a, ", "))
	}
	p.Add("Update strategy", string(strategy))
	if typ == corev1.ServiceTypeLoadBalancer && len(ranges) == 0 {
		p.Warnings = append(p.Warnings, "No source ranges: anyone who can reach the load balancer can try to log in, and pg_hba and passwords are the only guard. Give source ranges, or make the load balancer internal ("+InternalLBHint()+").")
	}
	if typ == corev1.ServiceTypeNodePort {
		p.Warnings = append(p.Warnings, "A NodePort opens the port on every node; check the nodes' firewall.")
	}
	if strategy == cnpgv1.ServiceUpdateStrategyReplace {
		p.Warnings = append(p.Warnings, "With update strategy replace, the operator deletes and recreates the Service on every change: clients lose the connection and a LoadBalancer may get a new address.")
	}
	if idx >= 0 && strategy != cnpgv1.ServiceUpdateStrategyReplace && ms.Additional[idx].ServiceTemplate.Spec.Type != typ {
		p.Warnings = append(p.Warnings, "Changing the type of an existing Service: some changes (such as LoadBalancer to ClusterIP) can only be made by replacing it; use update strategy replace if the operator reports an error.")
	}
	if sel != "rw" {
		p.Warnings = append(p.Warnings, "Writes fail through this Service when it reaches a replica; point applications that write at an rw Service.")
	}
	return p, nil
}

func serviceDiff(a, b cnpgv1.ManagedService) []change.FieldChange {
	f := func(m cnpgv1.ManagedService) map[string]string {
		out := map[string]string{
			"selectorType":          string(m.SelectorType),
			"updateStrategy":        string(m.UpdateStrategy),
			"type":                  string(m.ServiceTemplate.Spec.Type),
			"sourceRanges":          strings.Join(m.ServiceTemplate.Spec.LoadBalancerSourceRanges, ", "),
			"externalTrafficPolicy": string(m.ServiceTemplate.Spec.ExternalTrafficPolicy),
		}
		var a []string
		for k, v := range m.ServiceTemplate.ObjectMeta.Annotations {
			a = append(a, k+"="+v)
		}
		sort.Strings(a)
		out["annotations"] = strings.Join(a, ", ")
		if out["updateStrategy"] == "" {
			out["updateStrategy"] = "patch"
		}
		return out
	}
	from, to := f(a), f(b)
	var diff []change.FieldChange
	for _, k := range []string{"selectorType", "type", "sourceRanges", "externalTrafficPolicy", "annotations", "updateStrategy"} {
		if from[k] != to[k] {
			diff = append(diff, change.FieldChange{Field: k, From: from[k], To: to[k], Removed: to[k] == "", Effect: change.None,
				Note: "the operator updates the Service"})
		}
	}
	return diff
}

func planRemoveService(cl *cnpgv1.Cluster, req ServiceRequest) (*change.Plan, error) {
	name := strings.TrimSpace(req.Name)
	ms := managedServices(cl)
	idx := -1
	for i, a := range ms.Additional {
		if a.ServiceTemplate.ObjectMeta.Name == name {
			idx = i
		}
	}
	if idx < 0 {
		for _, sel := range serviceSelectors {
			if name == cl.Name+"-"+sel || name == sel {
				return nil, fmt.Errorf("%s is a default Service; turn it off with disable instead (only r and ro can be)", name)
			}
		}
		return nil, fmt.Errorf("cluster %s declares no additional Service named %q", cl.Name, name)
	}
	cur := ms.Additional[idx]
	next := *ms.DeepCopy()
	next.Additional = slices.Delete(next.Additional, idx, idx+1)
	ops := []jsonPatchOp{
		{Op: "test", Path: fmt.Sprintf("/spec/managed/services/additional/%d/serviceTemplate/metadata/name", idx), Value: name},
		{Op: "remove", Path: fmt.Sprintf("/spec/managed/services/additional/%d", idx)},
	}
	p, err := servicePlan(cl, "cluster.service.remove", fmt.Sprintf("Remove Service %s from cluster %s", name, cl.Name), ops, next)
	if err != nil {
		return nil, err
	}
	p.Destructive = true
	p.Confirm = name
	p.Steps[0].Why = "remove it from spec.managed.services.additional; the operator deletes the Service"
	p.Add("Service", name)
	p.Add("Type", string(cur.ServiceTemplate.Spec.Type))
	p.Warnings = append(p.Warnings, "Clients that connect through "+name+" lose access, and a LoadBalancer's address is released (a new one may differ).")
	return p, nil
}

func planDefaultService(cl *cnpgv1.Cluster, req ServiceRequest, disable bool) (*change.Plan, error) {
	sel := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(req.Name)), cl.Name+"-")
	if sel == "rw" {
		return nil, fmt.Errorf("the rw Service cannot be turned off: the operator and replicas need it")
	}
	if sel != "r" && sel != "ro" {
		return nil, fmt.Errorf("%q: only the default r and ro Services can be turned off or on", req.Name)
	}
	ms := managedServices(cl)
	idx := slices.Index(ms.DisabledDefaultServices, cnpgv1.ServiceSelectorType(sel))
	svcName := cl.Name + "-" + sel
	next := *ms.DeepCopy()
	var ops []jsonPatchOp
	var p *change.Plan
	var err error
	if disable {
		if idx >= 0 {
			return nil, fmt.Errorf("service %s is already turned off", svcName)
		}
		ops = append(parentOps(cl, "disabledDefaultServices"), jsonPatchOp{Op: "add", Path: "/spec/managed/services/disabledDefaultServices/-", Value: sel})
		next.DisabledDefaultServices = append(next.DisabledDefaultServices, cnpgv1.ServiceSelectorType(sel))
		p, err = servicePlan(cl, "cluster.service.disable", fmt.Sprintf("Turn off Service %s", svcName), ops, next)
		if err != nil {
			return nil, err
		}
		p.Destructive = true
		p.Confirm = svcName
		p.Steps[0].Why = "list " + sel + " in spec.managed.services.disabledDefaultServices; the operator deletes the Service"
		p.Warnings = append(p.Warnings, fmt.Sprintf("Clients that connect to %s (%s) lose access. Check application connection strings and poolers first.", svcName, selectorWords(sel)))
	} else {
		if idx < 0 {
			return nil, fmt.Errorf("service %s is already on", svcName)
		}
		ops = []jsonPatchOp{
			{Op: "test", Path: fmt.Sprintf("/spec/managed/services/disabledDefaultServices/%d", idx), Value: sel},
			{Op: "remove", Path: fmt.Sprintf("/spec/managed/services/disabledDefaultServices/%d", idx)},
		}
		next.DisabledDefaultServices = slices.Delete(next.DisabledDefaultServices, idx, idx+1)
		p, err = servicePlan(cl, "cluster.service.enable", fmt.Sprintf("Turn on Service %s", svcName), ops, next)
		if err != nil {
			return nil, err
		}
		p.Steps[0].Why = "remove " + sel + " from spec.managed.services.disabledDefaultServices; the operator creates the Service again"
	}
	p.Add("Service", svcName)
	p.Add("Sends clients to", selectorWords(sel))
	return p, nil
}

func explainServices(err error) error {
	if strings.Contains(err.Error(), "unknown field") && strings.Contains(err.Error(), "services") {
		return fmt.Errorf("%w (the installed CNPG predates spec.managed.services; upgrade CNPG to 1.24 or later)", err)
	}
	return err
}
