package web

import (
	"context"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

// targets lists the ObjectStores in the cluster's namespace and the
// clusters there still on in-core Barman Cloud.
func (s *Server) targets(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	t, err := backup.ListTargets(ctx, c.Client, r.PathValue("ns"))
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) planTargetCreate(w http.ResponseWriter, r *http.Request) {
	var req backup.StoreRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	req.Namespace = r.PathValue("ns")
	s.planChange(w, r, "objectstore.create", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return backup.PlanCreateStore(ctx, c, req)
	})
}

// targetChange is the body of a change to one ObjectStore: edit (with the
// fields to change) or delete.
type targetChange struct {
	Action string `json:"action"`
	backup.StoreEdit
}

func (s *Server) planTargetChange(w http.ResponseWriter, r *http.Request) {
	var req targetChange
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ns, store := r.PathValue("ns"), r.PathValue("store")
	req.Namespace, req.Name = ns, store
	switch req.Action {
	case "edit":
		s.planChange(w, r, "objectstore.edit", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanEditStore(ctx, c, req.StoreEdit)
		})
	case "delete":
		s.planChange(w, r, "objectstore.delete", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanDeleteStore(ctx, c, ns, store)
		})
	default:
		writeJSON(w, http.StatusBadRequest, apiError{Error: `action must be "edit" or "delete"`})
	}
}

func (s *Server) planTargetAttach(w http.ResponseWriter, r *http.Request) {
	lifecyclePlan(s, w, r, "objectstore.attach",
		func(q *backup.AttachRequest, ns, name string) { q.Namespace, q.Cluster = ns, name },
		backup.PlanAttach)
}

func (s *Server) planTargetDetach(w http.ResponseWriter, r *http.Request) {
	lifecyclePlan(s, w, r, "objectstore.detach",
		func(q *backup.DetachRequest, ns, name string) { q.Namespace, q.Cluster = ns, name },
		backup.PlanDetach)
}

func (s *Server) planTargetMigrate(w http.ResponseWriter, r *http.Request) {
	lifecyclePlan(s, w, r, "objectstore.migrate",
		func(q *backup.MigrateRequest, ns, name string) { q.Namespace, q.Cluster = ns, name },
		backup.PlanMigrate)
}

func (s *Server) planReload(w http.ResponseWriter, r *http.Request) {
	now := s.cfg.Now()
	lifecyclePlan(s, w, r, "cluster.reload",
		func(q *cluster.ReloadRequest, ns, name string) { q.Namespace, q.Cluster = ns, name },
		func(ctx context.Context, c client.Reader, q cluster.ReloadRequest) (*change.Plan, error) {
			return cluster.PlanReload(ctx, c, q, now)
		})
}
