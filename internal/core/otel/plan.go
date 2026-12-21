package otel

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/support"
)

// Kinds of component.
const (
	KindCluster = "Cluster"
	KindPooler  = "Pooler"
)

// Request asks to set (Settings) or remove (Off) the log export settings of
// a Cluster or a Pooler.
type Request struct {
	Kind      string    `json:"kind"`
	Namespace string    `json:"namespace"`
	Name      string    `json:"name"`
	Settings  *Settings `json:"settings,omitempty"`
	Off       bool      `json:"off,omitempty"`
}

// Show is a component's current settings.
type Show struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Status    Status `json:"status"`
	// CASecret is read from the projected volume (Cluster) or volumes
	// (Pooler).
	Operator support.Operator `json:"operator"`
	Note     string           `json:"note,omitempty"`
}

// Get reads the current settings.
func Get(ctx context.Context, c client.Reader, kind, namespace, name string) (*Show, error) {
	s := &Show{Kind: kind, Namespace: namespace, Name: name}
	switch kind {
	case KindCluster, "":
		s.Kind = KindCluster
		cl, err := getCluster(ctx, c, namespace, name)
		if err != nil {
			return nil, err
		}
		s.Status = Read(cl.Spec.Env, cl.Spec.EnvFrom, cl.Annotations[AnnotationHeaders])
		s.Status.CASecret = clusterCA(&cl.Spec)
	case KindPooler:
		pl, err := getPooler(ctx, c, namespace, name)
		if err != nil {
			return nil, err
		}
		ctr := poolerContainer(pl)
		if ctr != nil {
			s.Status = Read(ctr.Env, ctr.EnvFrom, pl.Annotations[AnnotationHeaders])
		}
		s.Status.CASecret = poolerCA(pl)
	default:
		return nil, fmt.Errorf("kind %q: Cluster or Pooler", kind)
	}
	if s.Status.FromConfig && !s.Status.Enabled {
		s.Note = "envFrom refers to a ConfigMap or Secret, which may set OTEL_* variables this cannot see"
	}
	s.Operator = support.FindOperator(ctx, c, namespace, time.Now())
	return s, nil
}

// Plan builds the change.
func Plan(ctx context.Context, c client.Reader, req Request) (*change.Plan, error) {
	if req.Off == (req.Settings != nil) {
		return nil, fmt.Errorf("pass the settings or turn the export off, not both")
	}
	var warn []string
	if req.Settings != nil {
		s := *req.Settings
		w, err := s.Check()
		if err != nil {
			return nil, err
		}
		warn = w
		req.Settings = &s
	}
	var p *change.Plan
	var err error
	switch req.Kind {
	case KindCluster, "":
		p, err = planCluster(ctx, c, req)
	case KindPooler:
		p, err = planPooler(ctx, c, req)
	default:
		return nil, fmt.Errorf("kind %q: Cluster or Pooler", req.Kind)
	}
	if err != nil {
		return nil, err
	}
	p.Warnings = append(p.Warnings, warn...)
	if req.Settings != nil {
		op := support.FindOperator(ctx, c, req.Namespace, time.Now())
		if op.Version != "" && olderThan(op.Version, MinOperator) {
			p.Warnings = append(p.Warnings, fmt.Sprintf("The operator is %s; OTLP log export needs CloudNativePG %s or later, so these variables do nothing until it is upgraded.", op.Version, MinOperator))
		}
		for _, n := range []string{req.Settings.HeadersSecret, req.Settings.CASecret} {
			if n == "" {
				continue
			}
			var sec corev1.Secret
			if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: n}, &sec); apierrors.IsNotFound(err) {
				p.Warnings = append(p.Warnings, fmt.Sprintf("Secret %s does not exist in %s yet; the pods will not start until it does.", n, req.Namespace))
			}
		}
	}
	return p, nil
}

func olderThan(v, min string) bool {
	parse := func(s string) (int, int) {
		parts := strings.SplitN(strings.TrimPrefix(s, "v"), ".", 3)
		if len(parts) < 2 {
			return 0, 0
		}
		a, _ := strconv.Atoi(parts[0])
		b, _ := strconv.Atoi(parts[1])
		return a, b
	}
	a1, b1 := parse(v)
	a2, b2 := parse(min)
	return a1 < a2 || (a1 == a2 && b1 < b2)
}

func getCluster(ctx context.Context, c client.Reader, ns, name string) (*cnpgv1.Cluster, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &cl); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("cluster %s/%s not found", ns, name)
		}
		return nil, err
	}
	return &cl, nil
}

func getPooler(ctx context.Context, c client.Reader, ns, name string) (*cnpgv1.Pooler, error) {
	var pl cnpgv1.Pooler
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &pl); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("pooler %s/%s not found", ns, name)
		}
		return nil, err
	}
	return &pl, nil
}

func clusterCA(s *cnpgv1.ClusterSpec) string {
	if s.ProjectedVolumeTemplate == nil {
		return ""
	}
	for _, src := range s.ProjectedVolumeTemplate.Sources {
		if src.Secret == nil {
			continue
		}
		for _, it := range src.Secret.Items {
			if it.Path == "otel/ca.crt" {
				return src.Secret.Name
			}
		}
	}
	return ""
}

func planCluster(ctx context.Context, c client.Reader, req Request) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Name)
	if err != nil {
		return nil, err
	}
	prev := cl.Annotations[AnnotationHeaders]
	cur := Read(cl.Spec.Env, cl.Spec.EnvFrom, prev)
	if req.Off && !cur.Enabled && prev == "" && clusterCA(&cl.Spec) == "" {
		return nil, fmt.Errorf("cluster %s has no log export settings to remove", cl.Name)
	}
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	after.Spec.Env, after.Spec.EnvFrom = Apply(Target{
		Env: cl.Spec.Env, EnvFrom: cl.Spec.EnvFrom, PrevHeaders: prev,
		PodVar: "POD_NAME", NamespaceVar: "NAMESPACE",
	}, req.Settings, "$(CLUSTER_NAME)")

	// The CA, through the projected volume.
	var pv *corev1.ProjectedVolumeSource
	if cl.Spec.ProjectedVolumeTemplate != nil {
		pv = cl.Spec.ProjectedVolumeTemplate.DeepCopy()
		var keep []corev1.VolumeProjection
		for _, src := range pv.Sources {
			if src.Secret != nil && len(src.Secret.Items) == 1 && src.Secret.Items[0].Path == "otel/ca.crt" {
				continue
			}
			keep = append(keep, src)
		}
		pv.Sources = keep
	}
	if req.Settings != nil && req.Settings.CASecret != "" {
		if pv == nil {
			pv = &corev1.ProjectedVolumeSource{}
		}
		pv.Sources = append(pv.Sources, corev1.VolumeProjection{Secret: &corev1.SecretProjection{
			LocalObjectReference: corev1.LocalObjectReference{Name: req.Settings.CASecret},
			Items:                []corev1.KeyToPath{{Key: "ca.crt", Path: "otel/ca.crt"}},
		}})
	}
	if pv != nil && len(pv.Sources) == 0 {
		pv = nil
	}
	after.Spec.ProjectedVolumeTemplate = pv
	if after.Annotations == nil {
		after.Annotations = map[string]string{}
	}
	if req.Settings != nil && req.Settings.HeadersSecret != "" {
		after.Annotations[AnnotationHeaders] = req.Settings.HeadersSecret
	} else {
		delete(after.Annotations, AnnotationHeaders)
	}

	diff := Diff(cl.Spec.Env, after.Spec.Env, cl.Spec.EnvFrom, after.Spec.EnvFrom, "", change.Rolling)
	if a, b := clusterCA(&cl.Spec), clusterCA(&after.Spec); a != b {
		diff = append(diff, change.FieldChange{Field: "projectedVolumeTemplate (CA)", From: a, To: b, Removed: b == "", Effect: change.Rolling})
	}
	if len(diff) == 0 {
		return nil, fmt.Errorf("cluster %s already has these log export settings", cl.Name)
	}
	p := &change.Plan{
		Action:  "cluster.otel",
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Confirm: cl.Name,
		Diff:    diff,
		Steps: []change.Step{{
			Verb: change.Patch, Kind: "Cluster", Object: after,
			Patch: client.MergeFromWithOptions(cl, client.MergeFromWithOptimisticLock{}),
			Why:   "set spec.env, spec.envFrom and spec.projectedVolumeTemplate; the operator rolls the instances to pick them up",
		}},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	if req.Off {
		p.Title = "Stop exporting logs of cluster " + cl.Name + " over OpenTelemetry"
		p.Add("Export", "off: logs go to standard output only")
	} else {
		p.Title = "Export logs of cluster " + cl.Name + " over OpenTelemetry"
		describe(p, req.Settings)
	}
	p.Warnings = append(p.Warnings, "Changing spec.env rolls the instances one at a time, replicas first and then the primary (a switchover or restart, as primaryUpdateMethod says).")
	return p, nil
}

func describe(p *change.Plan, s *Settings) {
	p.Add("Collector", s.Endpoint+" ("+s.Protocol+")")
	p.Add("Headers", orElse(s.HeadersSecret, "none")+map[bool]string{true: " (Secret, through envFrom)", false: ""}[s.HeadersSecret != ""])
	switch {
	case s.CASecret != "":
		p.Add("TLS", "CA from Secret "+s.CASecret+", mounted at "+CAPath)
	case s.Insecure:
		p.Add("TLS", "none (insecure)")
	default:
		p.Add("TLS", "system CAs")
	}
}

func orElse(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// poolerContainer returns the pgbouncer container of the Pooler template.
func poolerContainer(pl *cnpgv1.Pooler) *corev1.Container {
	if pl.Spec.Template == nil {
		return nil
	}
	for i := range pl.Spec.Template.Spec.Containers {
		if pl.Spec.Template.Spec.Containers[i].Name == "pgbouncer" {
			return &pl.Spec.Template.Spec.Containers[i]
		}
	}
	return nil
}

func poolerCA(pl *cnpgv1.Pooler) string {
	if pl.Spec.Template == nil {
		return ""
	}
	for _, v := range pl.Spec.Template.Spec.Volumes {
		if v.Name == CAVolume && v.Secret != nil {
			return v.Secret.SecretName
		}
	}
	return ""
}

func planPooler(ctx context.Context, c client.Reader, req Request) (*change.Plan, error) {
	pl, err := getPooler(ctx, c, req.Namespace, req.Name)
	if err != nil {
		return nil, err
	}
	prev := pl.Annotations[AnnotationHeaders]
	after := pl.DeepCopy()
	after.Status = cnpgv1.PoolerStatus{}
	after.ManagedFields = nil
	if after.Spec.Template == nil {
		after.Spec.Template = &cnpgv1.PodTemplateSpec{}
	}
	ctr := poolerContainer(after)
	if ctr == nil {
		if req.Off {
			return nil, fmt.Errorf("pooler %s has no log export settings to remove", pl.Name)
		}
		after.Spec.Template.Spec.Containers = append(after.Spec.Template.Spec.Containers, corev1.Container{Name: "pgbouncer"})
		ctr = &after.Spec.Template.Spec.Containers[len(after.Spec.Template.Spec.Containers)-1]
	}
	beforeEnv, beforeFrom := ctr.Env, ctr.EnvFrom
	cur := Read(beforeEnv, beforeFrom, prev)
	if req.Off && !cur.Enabled && prev == "" && poolerCA(pl) == "" {
		return nil, fmt.Errorf("pooler %s has no log export settings to remove", pl.Name)
	}
	ctr.Env, ctr.EnvFrom = Apply(Target{
		Env: beforeEnv, EnvFrom: beforeFrom, PrevHeaders: prev, PodIdentity: true,
		PodVar: EnvPodName, NamespaceVar: EnvNamespace,
	}, req.Settings, pl.Name)

	// The CA volume and its mount.
	ps := &after.Spec.Template.Spec
	var vols []corev1.Volume
	for _, v := range ps.Volumes {
		if v.Name != CAVolume {
			vols = append(vols, v)
		}
	}
	var mounts []corev1.VolumeMount
	for _, m := range ctr.VolumeMounts {
		if m.Name != CAVolume {
			mounts = append(mounts, m)
		}
	}
	if req.Settings != nil && req.Settings.CASecret != "" {
		vols = append(vols, corev1.Volume{Name: CAVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: req.Settings.CASecret, Items: []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}},
		}}})
		mounts = append(mounts, corev1.VolumeMount{Name: CAVolume, MountPath: "/projected/otel", ReadOnly: true})
	}
	ps.Volumes, ctr.VolumeMounts = vols, mounts
	if after.Annotations == nil {
		after.Annotations = map[string]string{}
	}
	if req.Settings != nil && req.Settings.HeadersSecret != "" {
		after.Annotations[AnnotationHeaders] = req.Settings.HeadersSecret
	} else {
		delete(after.Annotations, AnnotationHeaders)
	}

	diff := Diff(beforeEnv, ctr.Env, beforeFrom, ctr.EnvFrom, "template.pgbouncer.", change.Rolling)
	if a, b := poolerCA(pl), poolerCA(after); a != b {
		diff = append(diff, change.FieldChange{Field: "template.volumes." + CAVolume, From: a, To: b, Removed: b == "", Effect: change.Rolling})
	}
	if len(diff) == 0 {
		return nil, fmt.Errorf("pooler %s already has these log export settings", pl.Name)
	}
	p := &change.Plan{
		Action:  "pooler.otel",
		Target:  change.Target{Namespace: pl.Namespace, Cluster: pl.Spec.Cluster.Name},
		Confirm: pl.Name,
		Diff:    diff,
		Steps: []change.Step{{
			Verb: change.Patch, Kind: "Pooler", Object: after,
			Patch: client.MergeFromWithOptions(pl, client.MergeFromWithOptimisticLock{}),
			Why:   "set the pgbouncer container's env, envFrom and CA volume; the PgBouncer pods roll",
		}},
	}
	p.Add("Pooler", pl.Namespace+"/"+pl.Name)
	if req.Off {
		p.Title = "Stop exporting logs of pooler " + pl.Name + " over OpenTelemetry"
		p.Add("Export", "off: logs go to standard output only")
	} else {
		p.Title = "Export logs of pooler " + pl.Name + " over OpenTelemetry"
		describe(p, req.Settings)
	}
	p.Warnings = append(p.Warnings, "Changing the pod template rolls the PgBouncer pods; clients connected to a pod being replaced reconnect.")
	return p, nil
}
