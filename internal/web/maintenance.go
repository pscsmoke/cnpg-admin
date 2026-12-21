package web

import (
	"context"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/maintenance"
)

// clusterDBMaintenance lists a cluster's maintenance schedules and runs.
func (s *Server) clusterDBMaintenance(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	runs, err := maintenance.List(ctx, c.Client, r.PathValue("ns"), r.PathValue("name"))
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	if runs == nil {
		runs = []maintenance.Run{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs, "tasks": maintenance.Tasks})
}

// planDBMaintenance plans a VACUUM, ANALYZE or REINDEX Job or CronJob.
func (s *Server) planDBMaintenance(w http.ResponseWriter, r *http.Request) {
	now := s.cfg.Now()
	lifecyclePlan(s, w, r, "maintenance.run",
		func(q *maintenance.Request, ns, name string) { q.Namespace, q.Cluster = ns, name },
		func(ctx context.Context, c client.Reader, q maintenance.Request) (*change.Plan, error) {
			return maintenance.Plan(ctx, c, q, now)
		})
}

type maintenanceDelete struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	Name      string `json:"name"`
}

// planDBMaintenanceDelete plans removing a maintenance Job or CronJob.
func (s *Server) planDBMaintenanceDelete(w http.ResponseWriter, r *http.Request) {
	lifecyclePlan(s, w, r, "maintenance.delete",
		func(q *maintenanceDelete, ns, name string) { q.Namespace, q.Cluster = ns, name },
		func(ctx context.Context, c client.Reader, q maintenanceDelete) (*change.Plan, error) {
			return maintenance.PlanDelete(ctx, c, q.Namespace, q.Cluster, q.Name)
		})
}
