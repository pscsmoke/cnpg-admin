package web

import (
	"context"
	"fmt"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// backupHealth grades one cluster's backups.
func (s *Server) backupHealth(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	h, err := backup.CheckCluster(ctx, c.Client, r.PathValue("ns"), r.PathValue("name"), s.cfg.Now(), backup.HealthOptions{})
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, h)
}

func (s *Server) planScheduleCreate(w http.ResponseWriter, r *http.Request) {
	var req backup.ScheduleRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	req.Namespace, req.Cluster = r.PathValue("ns"), r.PathValue("name")
	now := s.cfg.Now()
	s.planChange(w, r, "schedule.create", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return backup.PlanCreateSchedule(ctx, c, req, now)
	})
}

// scheduleChange is the body of a change to one schedule: an action and,
// for edit, the fields to change.
type scheduleChange struct {
	// Action is edit, suspend, resume or delete.
	Action string `json:"action"`
	backup.ScheduleEdit
}

func (s *Server) planScheduleChange(w http.ResponseWriter, r *http.Request) {
	var req scheduleChange
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ns, clusterName, name := r.PathValue("ns"), r.PathValue("name"), r.PathValue("schedule")
	req.Namespace, req.Name = ns, name
	now := s.cfg.Now()
	kind := "schedule." + req.Action
	var build func(context.Context, client.Reader) (*change.Plan, error)
	switch req.Action {
	case "edit":
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanEditSchedule(ctx, c, req.ScheduleEdit, now)
		}
	case "suspend", "resume":
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanSuspendSchedule(ctx, c, ns, name, req.Action == "suspend", now)
		}
	case "delete":
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return backup.PlanDeleteSchedule(ctx, c, ns, name)
		}
	default:
		writeJSON(w, http.StatusBadRequest, apiError{Error: "action must be edit, suspend, resume or delete"})
		return
	}
	s.planChange(w, r, kind, func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		// The URL names the cluster; refuse a schedule of another one.
		items, err := backup.ListSchedules(ctx, c, backup.ListOptions{Namespace: ns, Cluster: clusterName}, now)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			if it.Name == name {
				return build(ctx, c)
			}
		}
		return nil, fmt.Errorf("cluster %s has no backup schedule %s", clusterName, name)
	})
}
