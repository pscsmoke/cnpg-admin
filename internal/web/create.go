package web

import (
	"context"
	"net/http"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/provision"
)

// createOptions tells the new cluster form what it can offer in a
// namespace, and whether RBAC lets the person create clusters there.
func (s *Server) createOptions(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ns := strings.TrimSpace(r.PathValue("ns"))
	ctx, cancel := readCtx(r)
	defer cancel()
	writeJSON(w, http.StatusOK, provision.ReadOptions(ctx, c.Client, ns))
}

// planCreateCluster plans a new cluster; applying it needs the cluster's
// name typed back.
func (s *Server) planCreateCluster(w http.ResponseWriter, r *http.Request) {
	var req provision.Request
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	req.Namespace = r.PathValue("ns")
	now := s.cfg.Now()
	s.planChange(w, r, "cluster.create", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return provision.Build(ctx, c, req, now)
	})
}
