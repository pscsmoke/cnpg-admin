package backup

import (
	"context"
	"fmt"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

// CreateRequest asks for an on-demand backup, as "kubectl cnpg backup" does.
type CreateRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Name of the Backup resource; empty means CLUSTER-YYYYMMDDHHMMSS.
	Name string `json:"name,omitempty"`
	// Method is plugin, barmanObjectStore or volumeSnapshot; empty picks
	// what the cluster is set up for.
	Method string `json:"method,omitempty"`
	// Plugin names the backup plugin for method plugin; empty means the
	// cluster's WAL archiver plugin.
	Plugin string `json:"plugin,omitempty"`
	// Target is primary or prefer-standby; empty keeps the cluster's.
	Target string `json:"target,omitempty"`
	// Online chooses a hot or cold volume snapshot; nil keeps the cluster's.
	Online *bool `json:"online,omitempty"`
}

// Methods lists the backup methods a cluster is configured for, best
// first, with the plugin name for plugin backups.
func Methods(cl *cnpgv1.Cluster) []Method {
	var out []Method
	for _, p := range cl.Spec.Plugins {
		if p.IsWALArchiver != nil && *p.IsWALArchiver && (p.Enabled == nil || *p.Enabled) {
			out = append(out, Method{Method: string(cnpgv1.BackupMethodPlugin), Plugin: p.Name})
		}
	}
	if b := cl.Spec.Backup; b != nil {
		if b.BarmanObjectStore != nil {
			out = append(out, Method{Method: string(cnpgv1.BackupMethodBarmanObjectStore)})
		}
		if b.VolumeSnapshot != nil {
			out = append(out, Method{Method: string(cnpgv1.BackupMethodVolumeSnapshot)})
		}
	}
	return out
}

// Method is one way a cluster can be backed up.
type Method struct {
	Method string `json:"method"`
	Plugin string `json:"plugin,omitempty"`
}

func (m Method) String() string {
	if m.Plugin != "" {
		return m.Method + " (" + m.Plugin + ")"
	}
	return m.Method
}

// PlanCreate plans a Backup resource; the operator takes the backup.
func PlanCreate(ctx context.Context, c client.Reader, req CreateRequest, now time.Time) (*change.Plan, error) {
	if req.Cluster == "" {
		return nil, fmt.Errorf("a cluster name is required")
	}
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Cluster}, &cl); err != nil {
		return nil, fmt.Errorf("reading cluster %s/%s: %w", req.Namespace, req.Cluster, err)
	}
	methods := Methods(&cl)
	if len(methods) == 0 {
		return nil, fmt.Errorf("cluster %s has no backup method configured (no Barman Cloud plugin, spec.backup.barmanObjectStore or spec.backup.volumeSnapshot)", cl.Name)
	}
	m, err := pickMethod(methods, req.Method, req.Plugin)
	if err != nil {
		return nil, err
	}
	switch req.Target {
	case "", string(cnpgv1.BackupTargetPrimary), string(cnpgv1.BackupTargetStandby):
	default:
		return nil, fmt.Errorf("target must be primary or prefer-standby, not %q", req.Target)
	}
	if req.Online != nil && m.Method != string(cnpgv1.BackupMethodVolumeSnapshot) {
		return nil, fmt.Errorf("online/offline applies to volume snapshot backups only")
	}
	name := req.Name
	if name == "" {
		name = cl.Name + "-" + now.UTC().Format("20060102150405")
	}
	if err := pgname.CheckResourceName(name); err != nil {
		return nil, fmt.Errorf("backup name: %w", err)
	}

	b := &cnpgv1.Backup{
		TypeMeta: metav1.TypeMeta{APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "Backup"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: cl.Namespace, Name: name,
			Labels: map[string]string{"cnpg.io/cluster": cl.Name},
		},
		Spec: cnpgv1.BackupSpec{
			Cluster: cnpgv1.LocalObjectReference{Name: cl.Name},
			Method:  cnpgv1.BackupMethod(m.Method),
			Target:  cnpgv1.BackupTarget(req.Target),
			Online:  req.Online,
		},
	}
	if m.Plugin != "" {
		b.Spec.PluginConfiguration = &cnpgv1.BackupPluginConfiguration{Name: m.Plugin}
	}

	p := &change.Plan{
		Action:    "backup.create",
		Target:    change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:     fmt.Sprintf("Back up cluster %s now", cl.Name),
		Steps:     []change.Step{{Verb: change.Create, Kind: "Backup", Object: b, Why: "request an on-demand backup; the operator takes it"}},
		Manifests: []any{b},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Backup", name)
	p.Add("Method", m.String())
	target := req.Target
	if target == "" {
		target = "cluster default"
		if cl.Spec.Backup != nil && cl.Spec.Backup.Target != "" {
			target += " (" + string(cl.Spec.Backup.Target) + ")"
		}
	}
	p.Add("Runs on", target)
	if req.Online != nil {
		p.Add("Snapshot", map[bool]string{true: "online (hot)", false: "offline (cold): the instance is stopped while it is taken"}[*req.Online])
	}
	if cl.Status.Phase != cnpgv1.PhaseHealthy {
		p.Warnings = append(p.Warnings, fmt.Sprintf("The cluster is not healthy right now (%q); the backup may fail.", cl.Status.Phase))
	}
	if running, err := List(ctx, c, ListOptions{Namespace: cl.Namespace, Cluster: cl.Name}); err == nil {
		for _, r := range running {
			if r.Phase != "" && !r.Completed() && r.Phase != string(cnpgv1.BackupPhaseFailed) {
				p.Warnings = append(p.Warnings, fmt.Sprintf("Backup %s is still %s; the operator runs one backup at a time.", r.Name, r.Phase))
				break
			}
		}
	}
	if len(methods) > 1 && req.Method == "" {
		var others []string
		for _, o := range methods[1:] {
			others = append(others, o.String())
		}
		p.Warnings = append(p.Warnings, "Also configured: "+strings.Join(others, ", ")+". Pick one with the method option.")
	}
	return p, nil
}

func pickMethod(methods []Method, method, plugin string) (Method, error) {
	if method == "" && plugin == "" {
		return methods[0], nil
	}
	if method == "" {
		method = string(cnpgv1.BackupMethodPlugin)
	}
	var names []string
	for _, m := range methods {
		names = append(names, m.String())
		if m.Method == method && (plugin == "" || m.Plugin == plugin) {
			return m, nil
		}
	}
	if method == string(cnpgv1.BackupMethodPlugin) && plugin != "" {
		// A backup plugin that is not the WAL archiver is still valid.
		return Method{Method: method, Plugin: plugin}, nil
	}
	switch method {
	case string(cnpgv1.BackupMethodPlugin), string(cnpgv1.BackupMethodBarmanObjectStore), string(cnpgv1.BackupMethodVolumeSnapshot):
		return Method{}, fmt.Errorf("the cluster is not configured for %s backups; it can use: %s", method, strings.Join(names, ", "))
	}
	return Method{}, fmt.Errorf("method must be plugin, barmanObjectStore or volumeSnapshot, not %q", method)
}
