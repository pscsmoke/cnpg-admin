package web

import (
	"context"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/fdw"
	"github.com/pscsmoke/cnpg-admin/internal/core/replication"
)

// logicalRoutes adds logical replication and foreign data endpoints under
// a cluster's path c.
func (s *Server) logicalRoutes(mux *http.ServeMux, c string) {
	mux.HandleFunc("GET "+c+"/logical", s.logical)
	mux.HandleFunc("POST "+c+"/publications/plan", s.planPublication)
	mux.HandleFunc("POST "+c+"/publications/{item}/drop/plan", s.planDropPublication)
	mux.HandleFunc("POST "+c+"/subscriptions/plan", s.planSubscription)
	mux.HandleFunc("POST "+c+"/subscriptions/{item}/drop/plan", s.planDropSubscription)
	mux.HandleFunc("GET "+c+"/foreign-data", s.foreignData)
	mux.HandleFunc("POST "+c+"/foreign-data/plan", s.planForeignData)
}

// logical reports the cluster's publications, subscriptions and sources.
func (s *Server) logical(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	o, err := replication.Get(ctx, c.Client, c.Context, r.PathValue("ns"), r.PathValue("name"))
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, o)
}

func (s *Server) planPublication(w http.ResponseWriter, r *http.Request) {
	var req replication.PublicationRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	req.Namespace, req.Cluster = r.PathValue("ns"), r.PathValue("name")
	s.planChange(w, r, "publication.create", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return replication.PlanPublication(ctx, c, req)
	})
}

func (s *Server) planSubscription(w http.ResponseWriter, r *http.Request) {
	var req replication.SubscriptionRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	req.Namespace, req.Cluster = r.PathValue("ns"), r.PathValue("name")
	s.planChange(w, r, "subscription.create", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return replication.PlanSubscription(ctx, c, req)
	})
}

// dropBody is the body of a drop: keepData leaves the object in PostgreSQL.
type dropBody struct {
	KeepData bool `json:"keepData,omitempty"`
}

func (s *Server) dropRequest(w http.ResponseWriter, r *http.Request) (replication.DropRequest, bool) {
	var b dropBody
	if err := decode(w, r, &b); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return replication.DropRequest{}, false
	}
	// The drop looks only among the URL's cluster's resources.
	return replication.DropRequest{Namespace: r.PathValue("ns"), Cluster: r.PathValue("name"), Name: r.PathValue("item"), KeepData: b.KeepData}, true
}

func (s *Server) planDropPublication(w http.ResponseWriter, r *http.Request) {
	req, ok := s.dropRequest(w, r)
	if !ok {
		return
	}
	s.planChange(w, r, "publication.drop", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return replication.PlanDropPublication(ctx, c, req)
	})
}

func (s *Server) planDropSubscription(w http.ResponseWriter, r *http.Request) {
	req, ok := s.dropRequest(w, r)
	if !ok {
		return
	}
	s.planChange(w, r, "subscription.drop", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return replication.PlanDropSubscription(ctx, c, req)
	})
}

// foreignData lists the cluster's Database resources with their wrappers
// and servers.
func (s *Server) foreignData(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	es, err := fdw.List(ctx, c.Client, c.Context, fdw.ListOptions{Namespace: r.PathValue("ns"), Cluster: r.PathValue("name")})
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, es)
}

// foreignDataChange is one change to a database's wrappers or servers.
type foreignDataChange struct {
	// Action is setFdw, setServer, removeFdw or removeServer.
	Action   string `json:"action"`
	Database string `json:"database"`
	Name     string `json:"name"`
	// Wrapper is the server's wrapper (setServer).
	Wrapper string `json:"fdw,omitempty"`
	// Handler, Validator, Owner and NoExtension go with setFdw.
	Handler     *string `json:"handler,omitempty"`
	Validator   *string `json:"validator,omitempty"`
	Owner       *string `json:"owner,omitempty"`
	NoExtension bool    `json:"noExtension,omitempty"`
	fdw.Change
}

func (s *Server) planForeignData(w http.ResponseWriter, r *http.Request) {
	var b foreignDataChange
	if err := decode(w, r, &b); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ns, cl := r.PathValue("ns"), r.PathValue("name")
	var kind string
	var build func(context.Context, client.Reader) (*change.Plan, error)
	switch b.Action {
	case "setFdw":
		req := fdw.WrapperRequest{Namespace: ns, Cluster: cl, Database: b.Database, Name: b.Name, Handler: b.Handler, Validator: b.Validator, Owner: b.Owner, NoExtension: b.NoExtension, Change: b.Change}
		kind, build = "fdw.set", func(ctx context.Context, c client.Reader) (*change.Plan, error) { return fdw.PlanWrapper(ctx, c, req) }
	case "setServer":
		req := fdw.ServerRequest{Namespace: ns, Cluster: cl, Database: b.Database, Name: b.Name, Wrapper: b.Wrapper, Change: b.Change}
		kind, build = "fdw.server.set", func(ctx context.Context, c client.Reader) (*change.Plan, error) { return fdw.PlanServer(ctx, c, req) }
	case "removeFdw":
		req := fdw.RemoveRequest{Namespace: ns, Cluster: cl, Database: b.Database, Name: b.Name}
		kind, build = "fdw.remove", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return fdw.PlanRemoveWrapper(ctx, c, req)
		}
	case "removeServer":
		req := fdw.RemoveRequest{Namespace: ns, Cluster: cl, Database: b.Database, Name: b.Name}
		kind, build = "fdw.server.remove", func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return fdw.PlanRemoveServer(ctx, c, req)
		}
	default:
		writeJSON(w, http.StatusBadRequest, apiError{Error: "action must be setFdw, setServer, removeFdw or removeServer"})
		return
	}
	if b.Action != "setFdw" && (b.Handler != nil || b.Validator != nil || b.Owner != nil || b.NoExtension) {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "handler, validator, owner and noExtension go with action setFdw"})
		return
	}
	s.planChange(w, r, kind, build)
}
