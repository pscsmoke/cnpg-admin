package cluster

import (
	"context"
	"fmt"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// ReloadAnnotation changed on the Cluster makes the operator run a
// reconciliation, as "kubectl cnpg reload" does (utils.ClusterReloadAnnotationName).
const ReloadAnnotation = "cnpg.io/reloadedAt"

// ReloadRequest asks the operator to reconcile a cluster again.
type ReloadRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
}

// PlanReload plans what "kubectl cnpg reload" does: set cnpg.io/reloadedAt
// to the current time. The operator reconciles the cluster and the instance
// managers reread their configuration, which picks up changed Secrets and
// ConfigMaps (certificates, passwords, ldap settings) without a restart.
func PlanReload(ctx context.Context, c client.Reader, req ReloadRequest, now time.Time) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	if Hibernating(cl) {
		return nil, fmt.Errorf("cluster %s is hibernated; wake it up first", cl.Name)
	}
	value := now.UTC().Format(time.RFC3339)
	patch, err := annotationPatch(cl, ReloadAnnotation, &value)
	if err != nil {
		return nil, err
	}
	p := &change.Plan{
		Action: "cluster.reload",
		Target: change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:  "Reload cluster " + cl.Name,
		Steps: []change.Step{{Verb: change.Patch, Kind: "Cluster", Object: withAnnotation(cl, ReloadAnnotation, &value), Patch: patch,
			Why: fmt.Sprintf("set annotation %s=%s, as kubectl cnpg reload does", ReloadAnnotation, value)}},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Effect", "the operator reconciles the cluster and each instance rereads its configuration, Secrets and ConfigMaps; nothing restarts")
	if prev := cl.Annotations[ReloadAnnotation]; prev != "" {
		p.Add("Last reload", prev)
	}
	p.Warnings = append(p.Warnings, "A parameter that needs a restart is not applied by a reload; the Config tab shows which ones are pending.")
	return p, nil
}
