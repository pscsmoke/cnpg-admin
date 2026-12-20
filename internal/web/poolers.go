package web

import (
	"context"
	"fmt"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/pooler"
)

// poolers lists the cluster's Poolers.
func (s *Server) poolers(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	items, err := pooler.List(ctx, c.Client, c.Context, pooler.ListOptions{Namespace: r.PathValue("ns"), Cluster: r.PathValue("name")}, s.cfg.Now())
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(items))
}

func (s *Server) planPoolerCreate(w http.ResponseWriter, r *http.Request) {
	var req pooler.CreateRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	req.Namespace, req.Cluster = r.PathValue("ns"), r.PathValue("name")
	s.planChange(w, r, "pooler.create", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return pooler.PlanCreate(ctx, c, req)
	})
}

// poolerChange is the body of a change to one pooler: an action and, for
// edit, the fields to change.
type poolerChange struct {
	// Action is edit, pause, resume or delete.
	Action string `json:"action"`
	pooler.EditRequest
}

func (s *Server) planPoolerChange(w http.ResponseWriter, r *http.Request) {
	var req poolerChange
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ns, clusterName, name := r.PathValue("ns"), r.PathValue("name"), r.PathValue("pooler")
	req.Namespace, req.Name = ns, name
	var build func(context.Context, client.Reader) (*change.Plan, error)
	switch req.Action {
	case "edit":
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return pooler.PlanEdit(ctx, c, req.EditRequest)
		}
	case "pause", "resume":
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return pooler.PlanPause(ctx, c, ns, name, req.Action == "pause")
		}
	case "delete":
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return pooler.PlanDelete(ctx, c, ns, name)
		}
	default:
		writeJSON(w, http.StatusBadRequest, apiError{Error: "action must be edit, pause, resume or delete"})
		return
	}
	s.planChange(w, r, "pooler."+req.Action, func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		// The URL names the cluster; refuse a pooler of another one.
		items, err := pooler.List(ctx, c, "", pooler.ListOptions{Namespace: ns, Cluster: clusterName}, s.cfg.Now())
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			if it.Name == name {
				return build(ctx, c)
			}
		}
		return nil, fmt.Errorf("cluster %s has no pooler %s", clusterName, name)
	})
}

// version reports the PostgreSQL version and image source of a cluster.
func (s *Server) version(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	info, _, err := cluster.Versions(ctx, c.Client, r.PathValue("ns"), r.PathValue("name"))
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// upgradeRequest is an in-place upgrade or, with method "import", a new
// cluster that imports this one.
type upgradeRequest struct {
	Method string `json:"method,omitempty"` // inPlace (default) or import
	cluster.UpgradeRequest
	NewName   string   `json:"newName,omitempty"`
	Databases []string `json:"databases,omitempty"`
}

func (s *Server) planUpgrade(w http.ResponseWriter, r *http.Request) {
	var req upgradeRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ns, name := r.PathValue("ns"), r.PathValue("name")
	now := s.cfg.Now()
	switch req.Method {
	case "", "inPlace":
		up := req.UpgradeRequest
		up.Namespace, up.Cluster = ns, name
		if req.NewName != "" || len(req.Databases) > 0 {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "newName and databases go with method import"})
			return
		}
		s.planChange(w, r, "cluster.upgrade", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanUpgrade(ctx, c, up, now)
		})
	case "import":
		if req.Major != 0 || req.ServerName != "" {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "method import takes image or version, not major or serverName"})
			return
		}
		ir := cluster.ImportUpgradeRequest{Namespace: ns, Cluster: name, NewName: req.NewName, Image: req.Image, Version: req.Version, Databases: req.Databases}
		s.planChange(w, r, "cluster.upgrade.import", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return cluster.PlanImportUpgrade(ctx, c, ir)
		})
	default:
		writeJSON(w, http.StatusBadRequest, apiError{Error: `method must be "inPlace" or "import"`})
	}
}
