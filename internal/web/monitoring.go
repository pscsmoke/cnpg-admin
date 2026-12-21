package web

import (
	"context"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/monitoring"
)

// setupView is a generated monitoring setup and what the cluster runs.
type setupView struct {
	Environment monitoring.Environment `json:"environment"`
	Targets     []monitoring.Target    `json:"targets"`
	Setup       *monitoring.Setup      `json:"setup,omitempty"`
	// Error says why the setup could not be generated, such as a missing
	// remote-write URL; the environment is still filled in.
	Error string `json:"error,omitempty"`
}

// monitoringRequest decodes a setup request for the cluster in the path.
func monitoringRequest(w http.ResponseWriter, r *http.Request) (monitoring.Request, bool) {
	var req monitoring.Request
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return req, false
	}
	req.Namespace, req.Clusters = r.PathValue("ns"), []string{r.PathValue("name")}
	return req, true
}

// monitoringSetup previews the configuration for one cluster. An empty
// target means the one that fits what the cluster runs.
func (s *Server) monitoringSetup(w http.ResponseWriter, r *http.Request) {
	req, ok := monitoringRequest(w, r)
	if !ok {
		return
	}
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	setup, env, err := monitoring.Prepare(ctx, c.Client, c.Discovery, req)
	v := setupView{Environment: env, Targets: monitoring.Targets, Setup: setup}
	if err != nil {
		v.Error = err.Error()
	}
	writeJSON(w, http.StatusOK, v)
}

// planMonitoring plans applying a setup. The target is required and the
// labels come from the request as the preview showed them, so the plan
// does what the person saw.
func (s *Server) planMonitoring(w http.ResponseWriter, r *http.Request) {
	req, ok := monitoringRequest(w, r)
	if !ok {
		return
	}
	if req.Target == "" {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "pick a target"})
		return
	}
	s.planChange(w, r, "monitoring.setup", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		setup, _, err := monitoring.Prepare(ctx, c, nil, req)
		if err != nil {
			return nil, err
		}
		return monitoring.PlanApply(ctx, c, setup)
	})
}

// monitoringCheck reports whether the metrics source has every instance.
func (s *Server) monitoringCheck(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	clusters, err := monitoring.ReadClusters(ctx, c.Client, r.PathValue("ns"), []string{r.PathValue("name")})
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	col, err := s.collector(r, c)
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	if err := s.metricsAllowed(ctx, r, c, col, r.PathValue("ns")); err != nil {
		metricsErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, monitoring.Check(ctx, col.Source, clusters))
}
