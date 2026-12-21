package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/console"
	"github.com/pscsmoke/cnpg-admin/internal/core/inspect"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

// inspectTimeout bounds an inspection: one exec per instance and per
// database with declared objects.
const inspectTimeout = 45 * time.Second

// consoleMaxTimeout keeps a console statement inside the HTTP server's
// write timeout.
const consoleMaxTimeout = 60 * time.Second

func (s *Server) runner(c *kube.Clients) inspect.Runner {
	if s.cfg.Inspect != nil {
		return s.cfg.Inspect(c)
	}
	return inspect.NewExec(c.REST, c.Kubernetes)
}

func (s *Server) tunnel(c *kube.Clients) console.Tunnel {
	if s.cfg.Tunnel != nil {
		return s.cfg.Tunnel(c)
	}
	return &console.PortForward{Config: c.REST, Clientset: c.Kubernetes}
}

func inspectOptions(r *http.Request) inspect.Options {
	q := r.URL.Query()
	return inspect.Options{
		Namespace: r.PathValue("ns"), Cluster: r.PathValue("name"),
		Instance: q.Get("instance"), SkipObjects: q.Get("objects") == "false",
	}
}

func inspectStatus(err error) int {
	if errors.Is(err, inspect.ErrDenied) || errors.Is(err, console.ErrDenied) {
		return http.StatusForbidden
	}
	return http.StatusBadGateway
}

func (s *Server) inspect(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), inspectTimeout)
	defer cancel()
	rep, err := inspect.Inventory(ctx, c.Client, s.runner(c), inspectOptions(r))
	if err != nil {
		writeErr(w, err, inspectStatus(err))
		return
	}
	rep.Context = c.Context
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) inspectDatabase(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), inspectTimeout)
	defer cancel()
	d, err := inspect.DatabaseDetail(ctx, c.Client, s.runner(c), inspectOptions(r), r.PathValue("db"))
	if err != nil {
		writeErr(w, err, inspectStatus(err))
		return
	}
	d.Context = c.Context
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) planConsoleSetup(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ns, name := r.PathValue("ns"), r.PathValue("name")
	s.planChange(w, r, "console.setup", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return console.SetupPlan(ctx, c, ns, name)
	})
}

type consoleRequest struct {
	Database       string `json:"database"`
	SQL            string `json:"sql"`
	Instance       string `json:"instance,omitempty"`
	MaxRows        int    `json:"maxRows,omitempty"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty"`
}

func (s *Server) consoleQuery(w http.ResponseWriter, r *http.Request) {
	var body consoleRequest
	if err := decode(w, r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	timeout := time.Duration(body.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = console.DefaultTimeout
	}
	if timeout > consoleMaxTimeout {
		writeJSON(w, http.StatusBadRequest, apiError{Error: fmt.Sprintf("timeout must be at most %d seconds", int(consoleMaxTimeout.Seconds()))})
		return
	}
	req := console.Request{
		Namespace: r.PathValue("ns"), Cluster: r.PathValue("name"), Database: body.Database,
		SQL: body.SQL, Instance: body.Instance, MaxRows: body.MaxRows, Timeout: timeout,
	}
	if err := req.Check(); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout+30*time.Second)
	defer cancel()
	res, err := console.Run(ctx, c.Client, s.tunnel(c), s.cfg.Recorder, c, s.actor(r), req)
	outcome := "queried"
	if err != nil {
		outcome = "failed: " + err.Error()
	}
	s.audit.Printf("user=%q context=%q kind=console.query cluster=%s/%s database=%q sql=%q %s", identityName(r), c.Context, req.Namespace, req.Cluster, req.Database, req.SQL, outcome)
	if errors.Is(err, console.ErrNotSetUp) {
		writeJSON(w, http.StatusConflict, apiError{Error: err.Error(), Code: "notSetUp"})
		return
	}
	if err != nil {
		status := inspectStatus(err)
		if status == http.StatusBadGateway {
			// Most console errors are PostgreSQL refusing the statement.
			status = http.StatusUnprocessableEntity
		}
		writeErr(w, err, status)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, res)
}

// sessions returns pg_stat_activity: sessions, lock waits and long
// transactions. ?all=true reads every instance, ?idle=true keeps idle
// sessions, ?min=SECONDS drops shorter ones.
func (s *Server) sessions(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	opts := inspect.SessionOptions{Options: inspectOptions(r), AllInstances: q.Get("all") == "true", Idle: q.Get("idle") == "true"}
	if v := q.Get("min"); v != "" {
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "min is a number of seconds"})
			return
		}
		opts.MinSeconds = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), inspectTimeout)
	defer cancel()
	rep, err := inspect.ReadSessions(ctx, c.Client, s.runner(c), opts)
	if err != nil {
		writeErr(w, err, inspectStatus(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, rep)
}

// statements returns the heaviest statements from pg_stat_statements.
// ?order= total|mean|calls|io|rows, ?limit=, ?database=.
func (s *Server) statements(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	opts := inspect.StatementOptions{Options: inspectOptions(r), Database: q.Get("database"), Order: q.Get("order")}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "limit is a number"})
			return
		}
		opts.Limit = n
	}
	if _, ok := inspect.StatementOrders[opts.Order]; opts.Order != "" && !ok {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "order is total, mean, calls, io or rows"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), inspectTimeout)
	defer cancel()
	rep, err := inspect.TopStatements(ctx, c.Client, s.runner(c), opts)
	if err != nil {
		writeErr(w, err, inspectStatus(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, rep)
}
