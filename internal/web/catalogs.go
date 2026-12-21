package web

import (
	"context"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/catalog"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

type catalogsView struct {
	Catalogs []catalog.Catalog `json:"catalogs"`
	Notes    []string          `json:"notes,omitempty"`
}

// catalogs lists the ImageCatalogs of the namespace and every
// ClusterImageCatalog, with who uses each.
func (s *Server) catalogs(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	cats, notes, err := catalog.List(ctx, c.Client, r.PathValue("ns"))
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	if cats == nil {
		cats = []catalog.Catalog{}
	}
	writeJSON(w, http.StatusOK, catalogsView{Catalogs: cats, Notes: notes})
}

// planCatalog plans a change to a catalog: create, set or remove an entry,
// set or remove a component image, or delete it.
func (s *Server) planCatalog(w http.ResponseWriter, r *http.Request) {
	var req catalog.Request
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	req.Namespace = r.PathValue("ns")
	s.planChange(w, r, "catalog."+req.Action, func(ctx context.Context, c client.Reader) (*change.Plan, error) {
		return catalog.Plan(ctx, c, req)
	})
}

// planCatalogUse moves the cluster in the URL onto a catalog.
func (s *Server) planCatalogUse(w http.ResponseWriter, r *http.Request) {
	lifecyclePlan(s, w, r, "cluster.catalog",
		func(q *catalog.UseRequest, ns, name string) { q.Namespace, q.Cluster = ns, name },
		catalog.PlanUse)
}
