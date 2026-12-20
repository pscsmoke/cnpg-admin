package web

import (
	"context"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

// clusterConfig returns a cluster's parameters, resources and volume sizes,
// with the parameter catalog of its PostgreSQL version for the editor.
func (s *Server) clusterConfig(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	cfg, err := cluster.GetConfig(ctx, c.Client, r.PathValue("ns"), r.PathValue("name"))
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

// planConfig plans an edit of parameters, resources or volume sizes.
func (s *Server) planConfig(w http.ResponseWriter, r *http.Request) {
	lifecyclePlan(s, w, r, "cluster.config",
		func(q *cluster.ConfigRequest, ns, name string) { q.Namespace, q.Cluster = ns, name },
		func(ctx context.Context, c client.Reader, q cluster.ConfigRequest) (*change.Plan, error) {
			return cluster.PlanConfig(ctx, c, q)
		})
}
