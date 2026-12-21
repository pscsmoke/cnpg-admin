package web

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

// clusterSync returns a cluster's synchronous replication settings and the
// failure-domain labels of its instances.
func (s *Server) clusterSync(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	sy, err := cluster.GetSync(ctx, c.Client, r.PathValue("ns"), r.PathValue("name"))
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, sy)
}

// planSync plans an edit of spec.postgresql.synchronous.
func (s *Server) planSync(w http.ResponseWriter, r *http.Request) {
	lifecyclePlan(s, w, r, "cluster.sync",
		func(q *cluster.SyncRequest, ns, name string) { q.Namespace, q.Cluster = ns, name },
		cluster.PlanSync)
}

// retentionBody sets or removes the retention policy of the cluster in the
// URL (on its ObjectStore or, for in-core Barman Cloud, on the cluster).
type retentionBody struct {
	Policy string `json:"policy"`
	Remove bool   `json:"remove"`
}

func (s *Server) planRetention(w http.ResponseWriter, r *http.Request) {
	var body retentionBody
	if err := decode(w, r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	req := backup.RetentionRequest{Namespace: r.PathValue("ns"), Cluster: r.PathValue("name"), Policy: body.Policy, Remove: body.Remove}
	now := s.cfg.Now()
	s.planChange(w, r, "backup.retention", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return backup.PlanRetention(ctx, c, req, now)
	})
}

// backupDeleteBody picks Backups of the cluster in the URL: by name, or
// with failed / olderThanDays.
type backupDeleteBody struct {
	Names         []string `json:"names"`
	Failed        bool     `json:"failed"`
	OlderThanDays int      `json:"olderThanDays"`
}

func (s *Server) planBackupDelete(w http.ResponseWriter, r *http.Request) {
	var body backupDeleteBody
	if err := decode(w, r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ns, name := r.PathValue("ns"), r.PathValue("name")
	req := backup.DeleteRequest{Namespace: ns, Names: body.Names}
	if len(body.Names) == 0 {
		req.Cluster, req.Failed, req.OlderThan = name, body.Failed, time.Duration(body.OlderThanDays)*24*time.Hour
	}
	now := s.cfg.Now()
	s.planChange(w, r, "backup.delete", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		p, err := backup.PlanDelete(ctx, c, req, now)
		if err != nil {
			return nil, err
		}
		// The URL names the cluster; refuse backups of another one.
		if p.Target.Cluster != name {
			return nil, fmt.Errorf("only backups of cluster %s can be deleted here", name)
		}
		return p, nil
	})
}

// clusterServices lists the cluster's default and additional Services.
func (s *Server) clusterServices(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	sv, err := cluster.GetServices(ctx, c.Client, r.PathValue("ns"), r.PathValue("name"))
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, sv)
}

// planService plans adding, removing, turning off or on a Service
// (spec.managed.services).
func (s *Server) planService(w http.ResponseWriter, r *http.Request) {
	var req cluster.ServiceRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	req.Namespace, req.Cluster = r.PathValue("ns"), r.PathValue("name")
	kind := "cluster.service"
	if req.Action != "add" && req.Action != "" {
		kind += "." + req.Action
	}
	s.planChange(w, r, kind, func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return cluster.PlanService(ctx, c, req)
	})
}

// clusterSlots returns the cluster's replication slot settings.
func (s *Server) clusterSlots(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	sl, err := cluster.GetSlots(ctx, c.Client, r.PathValue("ns"), r.PathValue("name"))
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, sl)
}

// planSlots plans a change to spec.replicationSlots.
func (s *Server) planSlots(w http.ResponseWriter, r *http.Request) {
	lifecyclePlan(s, w, r, "cluster.slots",
		func(q *cluster.SlotsRequest, ns, name string) { q.Namespace, q.Cluster = ns, name },
		cluster.PlanSlots)
}

// clusterScheduling returns where the cluster's instances run and the
// settings that decide it.
func (s *Server) clusterScheduling(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	sc, err := cluster.GetScheduling(ctx, c.Client, r.PathValue("ns"), r.PathValue("name"))
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, sc)
}

// planScheduling plans a change to the cluster's scheduling settings.
func (s *Server) planScheduling(w http.ResponseWriter, r *http.Request) {
	lifecyclePlan(s, w, r, "cluster.scheduling",
		func(q *cluster.SchedulingRequest, ns, name string) { q.Namespace, q.Cluster = ns, name },
		cluster.PlanScheduling)
}

// clusterTuning suggests PostgreSQL parameters for ?workload= (default
// oltp); applying goes through the config plan.
func (s *Server) clusterTuning(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	a, err := cluster.GetTuningAdvice(ctx, c.Client, r.PathValue("ns"), r.PathValue("name"), r.URL.Query().Get("workload"))
	if err != nil {
		writeErr(w, err, http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// clusterExtensions returns the cluster's image volume extensions.
func (s *Server) clusterExtensions(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	x, err := cluster.GetExtensions(ctx, c.Client, r.PathValue("ns"), r.PathValue("name"))
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, x)
}

// planExtension plans adding or changing an extension image.
func (s *Server) planExtension(w http.ResponseWriter, r *http.Request) {
	lifecyclePlan(s, w, r, "cluster.extension.set",
		func(q *cluster.ExtensionRequest, ns, name string) { q.Namespace, q.Cluster = ns, name },
		cluster.PlanExtension)
}

// planRemoveExtension plans removing an extension image.
func (s *Server) planRemoveExtension(w http.ResponseWriter, r *http.Request) {
	lifecyclePlan(s, w, r, "cluster.extension.remove",
		func(q *cluster.RemoveExtensionRequest, ns, name string) { q.Namespace, q.Cluster = ns, name },
		cluster.PlanRemoveExtension)
}
