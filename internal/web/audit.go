package web

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/podlog"
)

// actor is who made a request, for the audit log. In single-user mode that
// is the kubeconfig user (the recorder asks the API server) and the browser
// address. In team mode it is the signed-in person, as impersonated: the
// recorder's own lookup would cache one answer per context, so it is
// skipped by setting KubeUser.
func (s *Server) actor(r *http.Request) audit.Actor {
	a := audit.Actor{Remote: r.RemoteAddr}
	if id := identityOf(r); id != nil && id.Source == SourceOIDC {
		a.KubeUser = id.User
		a.Groups = append([]string(nil), id.Groups...)
		a.Source = SourceOIDC
	}
	return a
}

func (s *Server) auditPath() string {
	if r := s.cfg.Recorder; r != nil && r.Log != nil {
		return r.Log.Path
	}
	return ""
}

// auditLog lists the local audit log, newest first, with filters.
func (s *Server) auditLog(w http.ResponseWriter, r *http.Request) {
	path := s.auditPath()
	if path == "" {
		writeJSON(w, http.StatusOK, map[string]any{"path": "", "records": []audit.Record{}})
		return
	}
	q := r.URL.Query()
	f := audit.Filter{
		Action: q.Get("action"), Context: q.Get("context"), Namespace: q.Get("namespace"), Cluster: q.Get("cluster"),
		Actor: q.Get("actor"), Result: q.Get("result"), Interface: q.Get("via"), Limit: 500,
	}
	if s.team {
		// The file holds every person's changes in every namespace, and
		// Kubernetes RBAC does not cover it. In team mode each person
		// sees their own records; the shared view is the cluster's
		// Events, which RBAC does cover.
		id := identityOf(r)
		if id == nil || id.User == "" {
			writeJSON(w, http.StatusUnauthorized, apiError{Error: "not signed in", Code: "login"})
			return
		}
		f.KubeUser = id.User
	}
	if v := q.Get("since"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "since must be a duration such as 24h"})
			return
		}
		f.Since = s.cfg.Now().Add(-d)
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "limit must be a positive number"})
			return
		}
		f.Limit = min(n, 5000)
	}
	recs, err := audit.Read(path, f)
	if err != nil {
		writeErr(w, err, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"path": path, "records": recs})
}

// auditVerify checks the log's hash chain.
func (s *Server) auditVerify(w http.ResponseWriter, _ *http.Request) {
	path := s.auditPath()
	if path == "" {
		writeJSON(w, http.StatusNotFound, apiError{Error: "the audit log is off", Code: "notFound"})
		return
	}
	rep, last, err := audit.Verify(path, s.cfg.Recorder.Log.Key)
	if err != nil {
		writeErr(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"report": rep, "lastHash": last})
}

// auditEvents lists the audit Events in one context, from every admin.
func (s *Server) auditEvents(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	if c.Kubernetes == nil {
		writeJSON(w, http.StatusNotImplemented, apiError{Error: "events are not available for this context"})
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	evs, err := audit.ListEvents(ctx, c, r.URL.Query().Get("namespace"))
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, evs)
}

func (s *Server) queryAudit(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	q, err := cluster.GetQueryAudit(ctx, c.Client, r.PathValue("ns"), r.PathValue("name"))
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": q, "classes": cluster.AuditClasses, "defaultClasses": cluster.DefaultAuditClasses})
}

func (s *Server) planQueryAudit(w http.ResponseWriter, r *http.Request) {
	lifecyclePlan(s, w, r, "cluster.query-audit",
		func(q *cluster.QueryAuditRequest, ns, name string) { q.Namespace, q.Cluster = ns, name },
		func(ctx context.Context, c client.Reader, q cluster.QueryAuditRequest) (*change.Plan, error) {
			return cluster.PlanQueryAudit(ctx, c, q)
		})
}

// queryAuditLogs reads pgaudit lines from the instances' logs.
func (s *Server) queryAuditLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := podlog.AuditRequest{
		Namespace: r.PathValue("ns"), Cluster: r.PathValue("name"), Instance: q.Get("instance"), Limit: 500,
		Filter: podlog.AuditFilter{User: q.Get("user"), Database: q.Get("database"), Class: q.Get("class"), Command: strings.TrimSpace(q.Get("command")), Contains: q.Get("contains")},
	}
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
			writeJSON(w, http.StatusBadRequest, apiError{Error: "since must be a duration such as 1h"})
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
	res, err := podlog.ReadAudit(ctx, c.Kubernetes, c.Client, req, s.cfg.Now())
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res)
}
