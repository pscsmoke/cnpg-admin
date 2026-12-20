package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/credentials"
	"github.com/pscsmoke/cnpg-admin/internal/core/podlog"
)

func (s *Server) planBackup(w http.ResponseWriter, r *http.Request) {
	var req backup.CreateRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	req.Namespace, req.Cluster = r.PathValue("ns"), r.PathValue("name")
	now := s.cfg.Now()
	s.planChange(w, r, "backup.create", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return backup.PlanCreate(ctx, c, req, now)
	})
}

func (s *Server) planSwitchover(w http.ResponseWriter, r *http.Request) {
	var req cluster.SwitchoverRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	req.Namespace, req.Cluster = r.PathValue("ns"), r.PathValue("name")
	now := s.cfg.Now()
	s.planChange(w, r, "cluster.switchover", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return cluster.PlanSwitchover(ctx, c, req, now)
	})
}

func (s *Server) planScale(w http.ResponseWriter, r *http.Request) {
	var req cluster.ScaleRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	req.Namespace, req.Cluster = r.PathValue("ns"), r.PathValue("name")
	s.planChange(w, r, "cluster.scale", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return cluster.PlanScale(ctx, c, req)
	})
}

// logs returns the tail of one instance's log. The browser polls it.
func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := podlog.Request{Namespace: r.PathValue("ns"), Cluster: r.PathValue("name"), Instance: q.Get("instance"), Previous: q.Get("previous") == "true"}
	if t := q.Get("tail"); t != "" {
		n, err := strconv.ParseInt(t, 10, 64)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "tail must be a positive number of lines"})
			return
		}
		req.Tail = n
	}
	if v := q.Get("since"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "since must be a duration such as 10m"})
			return
		}
		req.Since = d
	}
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	if c.Kubernetes == nil {
		writeJSON(w, http.StatusNotImplemented, apiError{Error: "pod logs are not available for this context"})
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	res, err := podlog.Read(ctx, c.Kubernetes, c.Client, req, s.cfg.Now())
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res)
}

// credentials returns the connection details with the password masked.
func (s *Server) credentials(w http.ResponseWriter, r *http.Request) {
	u, err := credentials.ParseUser(r.URL.Query().Get("user"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	s.readCredentials(w, r, u, false)
}

type revealRequest struct {
	User string `json:"user"`
}

// revealCredentials returns the password too. It is a POST, so it needs the
// CSRF header like every change, and each reveal is written to the audit log.
func (s *Server) revealCredentials(w http.ResponseWriter, r *http.Request) {
	var req revealRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	u, err := credentials.ParseUser(req.User)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	s.readCredentials(w, r, u, true)
}

func (s *Server) readCredentials(w http.ResponseWriter, r *http.Request, u credentials.User, reveal bool) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	ns, name := r.PathValue("ns"), r.PathValue("name")
	cr, err := credentials.Get(ctx, c.Client, ns, name, u, reveal)
	if reveal {
		outcome := "revealed"
		if err != nil {
			outcome = "failed: " + err.Error()
		}
		s.audit.Printf("context=%q kind=credentials.reveal %q %s", c.Context, fmt.Sprintf("Show %s password of %s/%s", u, ns, name), outcome)
	}
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, cr)
}
