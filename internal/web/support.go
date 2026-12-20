package web

import (
	"context"
	"net/http"
	"strconv"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/report"
)

// planDelete plans deleting a cluster. The person types NAMESPACE/NAME to
// apply it, and the apply is audited like every change.
func (s *Server) planDelete(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	s.planChange(w, r, "cluster.delete", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return cluster.PlanDelete(ctx, c, cluster.DeleteRequest{Namespace: ns, Cluster: name})
	})
}

// diagnostics returns the diagnostics report as a download: Markdown by
// default, or JSON with format=json. logs=false leaves the logs out.
func (s *Server) diagnostics(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	format := q.Get("format")
	if format != "" && format != "md" && format != "json" {
		writeJSON(w, http.StatusBadRequest, apiError{Error: `format must be "md" or "json"`})
		return
	}
	opts := report.Options{}
	if q.Get("logs") == "false" {
		opts.LogTail = -1
	} else if t := q.Get("tail"); t != "" {
		n, err := strconv.ParseInt(t, 10, 64)
		if err != nil || n < 1 || n > 2000 {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "tail must be 1 to 2000 lines per instance"})
			return
		}
		opts.LogTail = n
	}
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	rep, err := report.Collect(ctx, c.Client, c.Kubernetes, c.Context, r.PathValue("ns"), r.PathValue("name"), opts, s.cfg.Now())
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if format == "json" {
		w.Header().Set("Content-Disposition", `attachment; filename="`+rep.Filename("json")+`"`)
		writeJSON(w, http.StatusOK, rep)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+rep.Filename("md")+`"`)
	_, _ = w.Write([]byte(rep.Markdown()))
}
