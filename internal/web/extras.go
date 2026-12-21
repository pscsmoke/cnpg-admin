package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/bench"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
	"github.com/pscsmoke/cnpg-admin/internal/core/operator"
	"github.com/pscsmoke/cnpg-admin/internal/core/otel"
	"github.com/pscsmoke/cnpg-admin/internal/core/pooler"
	"github.com/pscsmoke/cnpg-admin/internal/core/replica"
)

// operatorHTTP fetches release lists and manifests; tests replace it.
var operatorHTTP operator.HTTPDoer

// extraRoutes adds replica cluster creation, log export settings, pooler
// stats, benchmarks and the operator page.
func (s *Server) extraRoutes(mux *http.ServeMux, c string) {
	mux.HandleFunc("POST "+c+"/replica/create/plan", s.planReplicaCreate)
	mux.HandleFunc("GET "+c+"/otel", s.otelShow(otel.KindCluster))
	mux.HandleFunc("POST "+c+"/otel/plan", s.planOTel(otel.KindCluster))
	mux.HandleFunc("GET "+c+"/poolers/{pooler}/stats", s.poolerStats)
	mux.HandleFunc("GET "+c+"/poolers/{pooler}/otel", s.otelShow(otel.KindPooler))
	mux.HandleFunc("POST "+c+"/poolers/{pooler}/otel/plan", s.planOTel(otel.KindPooler))
	mux.HandleFunc("POST "+c+"/bench/pgbench/plan", s.planPgbench)
	mux.HandleFunc("GET /api/contexts/{ctx}/operator", s.operatorStatus)
	mux.HandleFunc("POST /api/contexts/{ctx}/operator/manifest", s.operatorManifest)
}

// planReplicaCreate plans a replica cluster of the cluster in the URL, in
// the same Kubernetes cluster.
func (s *Server) planReplicaCreate(w http.ResponseWriter, r *http.Request) {
	var req replica.CreateRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ns := r.PathValue("ns")
	if req.Namespace == "" {
		req.Namespace = ns
	}
	req.Source = replica.Source{Namespace: ns, Name: r.PathValue("name")}
	s.planChange(w, r, "replica.create", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return replica.PlanCreate(ctx, c, req)
	})
}

func (s *Server) otelShow(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := s.connect(w, r)
		if !ok {
			return
		}
		ctx, cancel := readCtx(r)
		defer cancel()
		name := r.PathValue("name")
		if kind == otel.KindPooler {
			name = r.PathValue("pooler")
		}
		sh, err := otel.Get(ctx, c.Client, kind, r.PathValue("ns"), name)
		if err != nil {
			writeErr(w, err, http.StatusBadGateway)
			return
		}
		writeJSON(w, http.StatusOK, sh)
	}
}

// otelBody is the body of a log export change: settings, or off.
type otelBody struct {
	Settings *otel.Settings `json:"settings,omitempty"`
	Off      bool           `json:"off,omitempty"`
}

func (s *Server) planOTel(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body otelBody
		if err := decode(w, r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
			return
		}
		req := otel.Request{Kind: kind, Namespace: r.PathValue("ns"), Name: r.PathValue("name"), Settings: body.Settings, Off: body.Off}
		action := "cluster.otel"
		if kind == otel.KindPooler {
			req.Name, action = r.PathValue("pooler"), "pooler.otel"
		}
		s.planChange(w, r, action, func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			if kind == otel.KindPooler {
				if err := poolerOf(ctx, c, req.Namespace, r.PathValue("name"), req.Name); err != nil {
					return nil, err
				}
			}
			return otel.Plan(ctx, c, req)
		})
	}
}

// poolerOf refuses a pooler that does not belong to the cluster in the URL.
func poolerOf(ctx context.Context, c client.Reader, ns, clusterName, name string) error {
	items, err := pooler.List(ctx, c, "", pooler.ListOptions{Namespace: ns, Cluster: clusterName}, time.Time{})
	if err != nil {
		return err
	}
	for _, it := range items {
		if it.Name == name {
			return nil
		}
	}
	return fmt.Errorf("cluster %s has no pooler %s", clusterName, name)
}

func (s *Server) poolerStats(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	ns, name := r.PathValue("ns"), r.PathValue("pooler")
	if err := poolerOf(ctx, c.Client, ns, r.PathValue("name"), name); err != nil {
		writeErr(w, err, http.StatusNotFound)
		return
	}
	st, err := pooler.ReadStats(ctx, c.Client, metrics.ProxySource{Kubernetes: c.Kubernetes}, ns, name, s.cfg.Now())
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// pgbenchBody is the web form of a pgbench run.
type pgbenchBody struct {
	Init     bool   `json:"init,omitempty"`
	Scale    int    `json:"scale,omitempty"`
	Clients  int    `json:"clients,omitempty"`
	Threads  int    `json:"threads,omitempty"`
	Duration string `json:"duration,omitempty"`
	ReadOnly bool   `json:"readOnly,omitempty"`
	Database string `json:"database,omitempty"`
}

func (s *Server) planPgbench(w http.ResponseWriter, r *http.Request) {
	var body pgbenchBody
	if err := decode(w, r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	req := bench.PgbenchRequest{
		Namespace: r.PathValue("ns"), Cluster: r.PathValue("name"),
		Init: body.Init, Scale: body.Scale, Clients: body.Clients, Threads: body.Threads, ReadOnly: body.ReadOnly, Database: body.Database,
	}
	if body.Duration != "" {
		d, err := time.ParseDuration(body.Duration)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "duration must be like 60s or 5m"})
			return
		}
		req.Duration = d
	}
	s.planChange(w, r, "bench.pgbench", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return bench.PlanPgbench(ctx, c, req, s.cfg.Now())
	})
}

func (s *Server) operatorStatus(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	in := operator.Inspect(ctx, c.Client, s.cfg.Now())
	latest, note, err := operator.ResolveVersion(ctx, operatorHTTP, "")
	out := map[string]any{"installed": in, "latest": latest, "note": note}
	if err != nil {
		out["note"] = err.Error()
	}
	writeJSON(w, http.StatusOK, out)
}

// manifestBody asks for an operator manifest.
type manifestBody struct {
	Version         string         `json:"version,omitempty"`
	Namespace       string         `json:"namespace,omitempty"`
	Replicas        int32          `json:"replicas,omitempty"`
	WatchNamespaces []string       `json:"watchNamespaces,omitempty"`
	InPlaceUpdates  *bool          `json:"inPlaceUpdates,omitempty"`
	ControlPlane    *bool          `json:"controlPlane,omitempty"`
	OTel            *otel.Settings `json:"otel,omitempty"`
	// KeepOTel keeps the installed operator's log export when OTel is nil.
	KeepOTel bool `json:"keepOTel,omitempty"`
}

// operatorManifest writes the install or upgrade manifest, keeping the
// installed operator's settings unless the body changes them.
func (s *Server) operatorManifest(w http.ResponseWriter, r *http.Request) {
	var body manifestBody
	if err := decode(w, r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	in := operator.Inspect(ctx, c.Client, s.cfg.Now())
	o := operator.Options{Namespace: body.Namespace, Replicas: body.Replicas, OTel: body.OTel}
	if in.Found {
		if o.Namespace == "" {
			o.Namespace = in.Namespace
		}
		if o.Replicas == 0 && in.Replicas > 1 {
			o.Replicas = in.Replicas
		}
		o.ControlPlane = in.ControlPlane
		if len(in.Config) > 0 {
			o.Config = map[string]string{}
			for k, v := range in.Config {
				o.Config[k] = v
			}
		}
		if o.OTel == nil && body.KeepOTel {
			o.OTel = in.OTel
		}
	}
	if body.ControlPlane != nil {
		o.ControlPlane = *body.ControlPlane
	}
	if body.WatchNamespaces != nil {
		if o.Config == nil {
			o.Config = map[string]string{}
		}
		delete(o.Config, operator.KeyWatchNamespace)
		if len(body.WatchNamespaces) > 0 {
			o.Config[operator.KeyWatchNamespace] = strings.Join(body.WatchNamespaces, ",")
		}
	}
	if body.InPlaceUpdates != nil {
		if o.Config == nil {
			o.Config = map[string]string{}
		}
		o.Config[operator.KeyInPlaceUpdates] = fmt.Sprint(*body.InPlaceUpdates)
	}
	if o.OTel != nil {
		st := *o.OTel
		if _, err := st.Check(); err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: err.Error()})
			return
		}
		o.OTel = &st
	}
	version, note, err := operator.ResolveVersion(ctx, operatorHTTP, body.Version)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: err.Error()})
		return
	}
	raw, err := operator.Fetch(ctx, operatorHTTP, version)
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	res, err := operator.Generate(raw, o)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version": version, "note": note, "options": o, "result": res,
		"upgrade": operator.PlanUpgrade(in, version, o, s.cfg.Now()),
		"yaml":    string(res.YAML),
	})
}
