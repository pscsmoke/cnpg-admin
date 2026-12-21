package web

import (
	"context"
	"fmt"
	"net/http"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/pscsmoke/cnpg-admin/internal/core/access"
	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/capability"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/credentials"
	"github.com/pscsmoke/cnpg-admin/internal/core/database"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/restore"
	"github.com/pscsmoke/cnpg-admin/internal/core/role"
)

// readTimeout bounds one read against one context.
const readTimeout = 20 * time.Second

func (s *Server) routes(mux router) {
	mux.HandleFunc("GET /api/session", s.session)
	mux.HandleFunc("GET /api/fleet", s.fleet)
	mux.HandleFunc("GET /api/contexts/{ctx}/capabilities", s.capabilities)
	mux.HandleFunc("GET /api/contexts/{ctx}/namespaces/{ns}/create-options", s.createOptions)
	mux.HandleFunc("POST /api/contexts/{ctx}/namespaces/{ns}/clusters/plan", s.planCreateCluster)
	mux.HandleFunc("GET /api/contexts/{ctx}/namespaces/{ns}/catalogs", s.catalogs)
	mux.HandleFunc("POST /api/contexts/{ctx}/namespaces/{ns}/catalogs/plan", s.planCatalog)

	const c = "/api/clusters/{ctx}/{ns}/{name}"
	mux.HandleFunc("GET "+c, s.clusterDetail)
	mux.HandleFunc("GET "+c+"/backups", s.backups)
	mux.HandleFunc("GET "+c+"/databases", s.databases)
	mux.HandleFunc("GET "+c+"/roles", s.roles)
	mux.HandleFunc("GET "+c+"/access", s.access)

	mux.HandleFunc("POST "+c+"/restore/plan", s.planRestore)
	mux.HandleFunc("POST "+c+"/databases/plan", s.planDatabase)
	mux.HandleFunc("POST "+c+"/roles/plan", s.planRole)

	// Day-to-day operations.
	mux.HandleFunc("POST "+c+"/backup/plan", s.planBackup)
	mux.HandleFunc("GET "+c+"/backup-health", s.backupHealth)
	mux.HandleFunc("POST "+c+"/schedules/plan", s.planScheduleCreate)
	mux.HandleFunc("POST "+c+"/schedules/{schedule}/plan", s.planScheduleChange)
	mux.HandleFunc("GET "+c+"/targets", s.targets)
	mux.HandleFunc("POST "+c+"/targets/plan", s.planTargetCreate)
	mux.HandleFunc("POST "+c+"/targets/{store}/plan", s.planTargetChange)
	mux.HandleFunc("POST "+c+"/target/attach/plan", s.planTargetAttach)
	mux.HandleFunc("POST "+c+"/target/detach/plan", s.planTargetDetach)
	mux.HandleFunc("POST "+c+"/target/migrate/plan", s.planTargetMigrate)
	mux.HandleFunc("POST "+c+"/reload/plan", s.planReload)
	mux.HandleFunc("POST "+c+"/switchover/plan", s.planSwitchover)
	mux.HandleFunc("POST "+c+"/scale/plan", s.planScale)
	mux.HandleFunc("GET "+c+"/config", s.clusterConfig)
	mux.HandleFunc("POST "+c+"/config/plan", s.planConfig)
	mux.HandleFunc("GET "+c+"/tuning", s.clusterTuning)
	mux.HandleFunc("GET "+c+"/sync", s.clusterSync)
	mux.HandleFunc("POST "+c+"/sync/plan", s.planSync)
	mux.HandleFunc("GET "+c+"/services", s.clusterServices)
	mux.HandleFunc("POST "+c+"/services/plan", s.planService)
	mux.HandleFunc("GET "+c+"/slots", s.clusterSlots)
	mux.HandleFunc("POST "+c+"/slots/plan", s.planSlots)
	mux.HandleFunc("GET "+c+"/extensions", s.clusterExtensions)
	mux.HandleFunc("POST "+c+"/extensions/plan", s.planExtension)
	mux.HandleFunc("POST "+c+"/extensions/remove/plan", s.planRemoveExtension)
	mux.HandleFunc("GET "+c+"/db-maintenance", s.clusterDBMaintenance)
	mux.HandleFunc("POST "+c+"/db-maintenance/plan", s.planDBMaintenance)
	mux.HandleFunc("POST "+c+"/db-maintenance/delete/plan", s.planDBMaintenanceDelete)
	mux.HandleFunc("GET "+c+"/scheduling", s.clusterScheduling)
	mux.HandleFunc("POST "+c+"/scheduling/plan", s.planScheduling)
	mux.HandleFunc("POST "+c+"/catalog/use/plan", s.planCatalogUse)
	mux.HandleFunc("POST "+c+"/retention/plan", s.planRetention)
	mux.HandleFunc("POST "+c+"/backups/delete/plan", s.planBackupDelete)
	mux.HandleFunc("POST "+c+"/hibernate/plan", s.planHibernate)
	mux.HandleFunc("POST "+c+"/fence/plan", s.planFence)
	mux.HandleFunc("POST "+c+"/restart/plan", s.planRestart)
	mux.HandleFunc("POST "+c+"/destroy/plan", s.planDestroy)
	mux.HandleFunc("POST "+c+"/maintenance/plan", s.planMaintenance)
	mux.HandleFunc("POST "+c+"/replica/promote/plan", s.planPromote)
	mux.HandleFunc("POST "+c+"/replica/demote/plan", s.planDemote)
	mux.HandleFunc("GET "+c+"/poolers", s.poolers)
	mux.HandleFunc("POST "+c+"/poolers/plan", s.planPoolerCreate)
	mux.HandleFunc("POST "+c+"/poolers/{pooler}/plan", s.planPoolerChange)
	mux.HandleFunc("GET "+c+"/version", s.version)
	mux.HandleFunc("POST "+c+"/upgrade/plan", s.planUpgrade)
	s.logicalRoutes(mux, c)
	mux.HandleFunc("GET "+c+"/logs", s.logs)
	mux.HandleFunc("POST "+c+"/delete/plan", s.planDelete)
	mux.HandleFunc("GET "+c+"/report", s.diagnostics)
	mux.HandleFunc("GET "+c+"/metrics", s.clusterMetrics)
	mux.HandleFunc("GET "+c+"/forecast", s.clusterForecast)
	mux.HandleFunc("POST "+c+"/monitoring/setup", s.monitoringSetup)
	mux.HandleFunc("POST "+c+"/monitoring/plan", s.planMonitoring)
	mux.HandleFunc("GET "+c+"/monitoring/check", s.monitoringCheck)
	mux.HandleFunc("GET /api/contexts/{ctx}/metrics", s.fleetMetrics)
	mux.HandleFunc("GET /api/contexts/{ctx}/alerts", s.contextAlerts)
	mux.HandleFunc("GET "+c+"/inspect", s.inspect)
	mux.HandleFunc("GET "+c+"/inspect/databases/{db}", s.inspectDatabase)
	mux.HandleFunc("GET "+c+"/sessions", s.sessions)
	mux.HandleFunc("GET "+c+"/statements", s.statements)
	mux.HandleFunc("POST "+c+"/console/setup/plan", s.planConsoleSetup)
	mux.HandleFunc("POST "+c+"/console/query", s.consoleQuery)
	mux.HandleFunc("GET "+c+"/client-certs", s.clientCerts)
	mux.HandleFunc("POST "+c+"/client-certs/plan", s.planClientCert)
	mux.HandleFunc("POST "+c+"/client-certs/{secret}/plan", s.planClientCertChange)
	mux.HandleFunc("POST "+c+"/client-certs/{secret}/bundle", s.clientCertBundle)
	mux.HandleFunc("GET "+c+"/credentials", s.credentials)
	mux.HandleFunc("POST "+c+"/credentials/reveal", s.revealCredentials)
	s.extraRoutes(mux, c)

	// Audit: what cnpg-admin changed, and statements inside PostgreSQL.
	mux.HandleFunc("GET /api/audit", s.auditLog)
	mux.HandleFunc("GET /api/audit/verify", s.auditVerify)
	mux.HandleFunc("GET /api/contexts/{ctx}/audit-events", s.auditEvents)
	mux.HandleFunc("GET "+c+"/query-audit", s.queryAudit)
	mux.HandleFunc("POST "+c+"/query-audit/plan", s.planQueryAudit)
	mux.HandleFunc("GET "+c+"/query-audit/logs", s.queryAuditLogs)

	mux.HandleFunc("GET /api/plans/{id}", s.getPlan)
	mux.HandleFunc("POST /api/plans/{id}/apply", s.applyPlan)
	mux.HandleFunc("DELETE /api/plans/{id}", s.cancelPlan)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, apiError{Error: "no such API endpoint", Code: "notFound"})
	})
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	mode := "single"
	if s.team {
		mode = "team"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":  s.cfg.Version,
		"contexts": s.cfg.Contexts,
		"planTTL":  PlanTTL.Seconds(),
		"mode":     mode,
		"identity": identityOf(r),
		"auditLog": s.auditPath(),
	})
}

// lister returns the fleet lister acting for the request's person.
func (s *Server) lister(r *http.Request) fleet.Lister {
	if s.team {
		return s.cfg.ListAs(identityOf(r).impersonation())
	}
	return s.cfg.List
}

// identityName names who a request acts for, in stderr audit lines.
func identityName(r *http.Request) string {
	id := identityOf(r)
	if id == nil || id.User == "" {
		return "unknown"
	}
	return id.User
}

// fleetResult is one context in the fleet view.
type fleetResult struct {
	Context  string            `json:"context"`
	Clusters []cluster.Summary `json:"clusters"`
	Error    string            `json:"error,omitempty"`
	TookMS   int64             `json:"tookMs"`
}

func (s *Server) fleet(w http.ResponseWriter, r *http.Request) {
	contexts := s.cfg.Contexts
	if want := r.URL.Query()["context"]; len(want) > 0 {
		contexts = nil
		for _, c := range want {
			if !s.contexts[c] {
				writeJSON(w, http.StatusBadRequest, apiError{Error: fmt.Sprintf("context %q is not served", c)})
				return
			}
			contexts = append(contexts, c)
		}
	}
	snap := fleet.Fetch(r.Context(), contexts, s.lister(r), fleet.Options{Timeout: s.cfg.Timeout}, s.cfg.Now())
	out := make([]fleetResult, 0, len(snap.Results))
	for _, res := range snap.Results {
		fr := fleetResult{Context: res.Context, Clusters: res.Clusters, TookMS: res.Took.Milliseconds()}
		if fr.Clusters == nil {
			fr.Clusters = []cluster.Summary{}
		}
		if res.Err != nil {
			fr.Error = res.Err.Error()
		}
		out = append(out, fr)
	}
	writeJSON(w, http.StatusOK, map[string]any{"at": snap.At, "results": out, "counts": snap.Counts()})
}

// connect resolves the {ctx} path value to clients, refusing contexts the
// server was not started with.
func (s *Server) connect(w http.ResponseWriter, r *http.Request) (*kube.Clients, bool) {
	kc := r.PathValue("ctx")
	if !s.contexts[kc] {
		writeJSON(w, http.StatusNotFound, apiError{Error: fmt.Sprintf("context %q is not served; restart with --context to add it", kc), Code: "notFound"})
		return nil, false
	}
	var c *kube.Clients
	var err error
	if s.team {
		// Every call acts as the signed-in person; never with the
		// server's own credentials.
		as := identityOf(r).impersonation()
		if as == nil {
			writeJSON(w, http.StatusUnauthorized, apiError{Error: "not signed in", Code: "login"})
			return nil, false
		}
		c, err = s.cfg.ConnectAs(kc, as)
	} else {
		c, err = s.cfg.Connect(kc)
	}
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return nil, false
	}
	return c, true
}

func readCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), readTimeout)
}

func (s *Server) capabilities(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	rep, err := capability.Discover(c.Discovery)
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) clusterDetail(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	d, err := cluster.Get(ctx, c.Client, c.Context, r.PathValue("ns"), r.PathValue("name"), s.cfg.Now())
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (s *Server) backups(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	items, err := backup.List(ctx, c.Client, backup.ListOptions{Namespace: r.PathValue("ns"), Cluster: r.PathValue("name")})
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(items))
}

func (s *Server) databases(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	items, err := database.List(ctx, c.Client, database.ListOptions{Namespace: r.PathValue("ns"), Cluster: r.PathValue("name")})
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(items))
}

func (s *Server) roles(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	items, err := role.List(ctx, c.Client, role.ListOptions{Namespace: r.PathValue("ns"), Cluster: r.PathValue("name")})
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, nonNil(items))
}

func (s *Server) access(w http.ResponseWriter, r *http.Request) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	ns, name := r.PathValue("ns"), r.PathValue("name")
	appSecret, superSecret := "", ""
	var cl cnpgv1.Cluster
	if err := c.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &cl); err == nil {
		appSecret, _ = credentials.SecretName(&cl, credentials.App)
		if superSecret, err = credentials.SecretName(&cl, credentials.Superuser); err != nil {
			superSecret = "-"
		}
	}
	writeJSON(w, http.StatusOK, access.Review(ctx, c.Client, access.ClusterChecks(ns, name, appSecret, superSecret)))
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// planRestore builds a restore of this cluster into a new one and has the
// API server check it.
func (s *Server) planRestore(w http.ResponseWriter, r *http.Request) {
	var req restore.Request
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	req.Namespace = r.PathValue("ns")
	req.SourceCluster = r.PathValue("name")
	ctx, cancel := readCtx(r)
	defer cancel()
	p, err := restore.Build(ctx, c.Client, req, s.cfg.Now())
	if err != nil {
		writeErr(w, err, http.StatusUnprocessableEntity)
		return
	}
	if err := restore.Create(ctx, c.Client, p, true); err != nil {
		writeErr(w, fmt.Errorf("the API server rejected the plan: %w", err), http.StatusUnprocessableEntity)
		return
	}
	cl := p.Cluster
	v := planView{
		Context: c.Context,
		Kind:    "restore",
		Title:   fmt.Sprintf("Restore %s into new cluster %s", req.SourceCluster, cl.Name),
		Details: []change.Detail{
			{Label: "New cluster", Value: fmt.Sprintf("%s/%s, %d instance(s), %s storage", cl.Namespace, cl.Name, cl.Spec.Instances, orDefault(cl.Spec.StorageConfiguration.Size))},
			{Label: "Image", Value: imageOf(p)},
			{Label: "From", Value: p.From},
			{Label: "Base backup", Value: p.Base},
			{Label: "WAL replay", Value: orDefault(p.WAL)},
			{Label: "Stop at", Value: p.Target},
		},
		Steps:    []stepView{{Verb: "create", Kind: "Cluster", Namespace: cl.Namespace, Name: cl.Name, Why: "create the restored cluster; the source is not changed"}},
		Warnings: nonNil(p.Warnings),
		Confirm:  cl.Name,
		Manifest: toYAML(p.Manifest()),
		Done:     fmt.Sprintf("Created cluster %s/%s. The operator restores it next; it appears in the fleet view.", cl.Namespace, cl.Name),
	}
	s.store(w, r, &pending{view: v, entry: p.AuditEntry(req.SourceCluster), clients: c, apply: func(ctx context.Context) error {
		return restore.Create(ctx, c.Client, p, false)
	}})
}

// databaseRequest is a create or a drop.
type databaseRequest struct {
	Action      string                      `json:"action"` // create, drop or permissions
	Create      *database.CreateRequest     `json:"create,omitempty"`
	Drop        *database.DropRequest       `json:"drop,omitempty"`
	Permissions *database.PermissionRequest `json:"permissions,omitempty"`
}

func (s *Server) planDatabase(w http.ResponseWriter, r *http.Request) {
	var req databaseRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var build func(ctx context.Context, c client.Reader) (*change.Plan, error)
	switch {
	case req.Action == "create" && req.Create != nil:
		cr := *req.Create
		cr.Namespace, cr.Cluster = ns, name
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return database.PlanCreate(ctx, c, cr)
		}
	case req.Action == "drop" && req.Drop != nil:
		dr := *req.Drop
		dr.Namespace, dr.Cluster = ns, name
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) { return database.PlanDrop(ctx, c, dr) }
	case req.Action == "permissions" && req.Permissions != nil:
		pr := *req.Permissions
		pr.Namespace, pr.Cluster = ns, name
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return database.PlanPermissions(ctx, c, pr)
		}
	default:
		writeJSON(w, http.StatusBadRequest, apiError{Error: `action must be "create" with create, "drop" with drop, or "permissions" with permissions`})
		return
	}
	s.planChange(w, r, "database."+req.Action, build)
}

// roleRequest is a create or a drop.
type roleRequest struct {
	Action string              `json:"action"`
	Create *role.CreateRequest `json:"create,omitempty"`
	Drop   *role.DropRequest   `json:"drop,omitempty"`
}

func (s *Server) planRole(w http.ResponseWriter, r *http.Request) {
	var req roleRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ns, name := r.PathValue("ns"), r.PathValue("name")
	var build func(ctx context.Context, c client.Reader) (*change.Plan, error)
	switch {
	case req.Action == "create" && req.Create != nil:
		cr := *req.Create
		cr.Namespace, cr.Cluster = ns, name
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) { return role.PlanCreate(ctx, c, cr) }
	case req.Action == "drop" && req.Drop != nil:
		dr := *req.Drop
		dr.Namespace, dr.Cluster = ns, name
		build = func(ctx context.Context, c client.Reader) (*change.Plan, error) { return role.PlanDrop(ctx, c, dr) }
	default:
		writeJSON(w, http.StatusBadRequest, apiError{Error: `action must be "create" with create, or "drop" with drop`})
		return
	}
	s.planChange(w, r, "role."+req.Action, build)
}

// planChange builds a change.Plan, dry-runs it and stores it.
func (s *Server) planChange(w http.ResponseWriter, r *http.Request, kind string, build func(context.Context, client.Reader) (*change.Plan, error)) {
	c, ok := s.connect(w, r)
	if !ok {
		return
	}
	ctx, cancel := readCtx(r)
	defer cancel()
	p, err := build(ctx, c.Client)
	if err != nil {
		writeErr(w, err, http.StatusUnprocessableEntity)
		return
	}
	if err := p.Apply(ctx, c.Client, true); err != nil {
		writeErr(w, fmt.Errorf("the API server rejected the change: %w", err), http.StatusUnprocessableEntity)
		return
	}
	v := planView{
		Context:     c.Context,
		Kind:        kind,
		Title:       p.Title,
		Details:     p.Details,
		Diff:        p.Diff,
		Warnings:    nonNil(p.Warnings),
		Destructive: p.Destructive,
		Confirm:     p.Confirm,
		Done:        "Done. The operator applies it next; the list refreshes to show its status.",
	}
	if v.Details == nil {
		v.Details = []change.Detail{}
	}
	for _, st := range p.Steps {
		v.Steps = append(v.Steps, stepView{Verb: string(st.Verb), Kind: st.Kind, Namespace: st.Object.GetNamespace(), Name: st.Object.GetName(), Why: st.Why})
	}
	switch len(p.Manifests) {
	case 0:
	case 1:
		v.Manifest = toYAML(p.Manifests[0])
	default:
		v.Manifest = toYAML(p.Manifests)
	}
	s.store(w, r, &pending{view: v, entry: audit.EntryOf(p), clients: c, apply: func(ctx context.Context) error { return p.Apply(ctx, c.Client, false) }})
}

func (s *Server) store(w http.ResponseWriter, r *http.Request, p *pending) {
	// A plan acts with its creator's clients, so only its creator may see,
	// apply or cancel it.
	p.owner = owner(r)
	if p.view.Steps == nil {
		p.view.Steps = []stepView{}
	}
	v, err := s.plans.put(p)
	if err != nil {
		writeErr(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) getPlan(w http.ResponseWriter, r *http.Request) {
	p, ok := s.plans.peek(r.PathValue("id"), owner(r))
	if !ok {
		writeJSON(w, http.StatusNotFound, apiError{Error: "plan not found or expired; plan the change again", Code: "notFound"})
		return
	}
	writeJSON(w, http.StatusOK, p.view)
}

func (s *Server) cancelPlan(w http.ResponseWriter, r *http.Request) {
	s.plans.drop(r.PathValue("id"), owner(r))
	w.WriteHeader(http.StatusNoContent)
}

type applyRequest struct {
	// Confirm is what the person typed; it must match the plan's Confirm.
	Confirm string `json:"confirm"`
}

// applyPlan carries out a checked plan exactly as it was shown.
func (s *Server) applyPlan(w http.ResponseWriter, r *http.Request) {
	var req applyRequest
	if err := decode(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	id := r.PathValue("id")
	p, ok := s.plans.peek(id, owner(r))
	if !ok {
		writeJSON(w, http.StatusNotFound, apiError{Error: "plan not found or expired; nothing was changed, plan the change again", Code: "notFound"})
		return
	}
	if p.view.Confirm != "" && req.Confirm != p.view.Confirm {
		writeJSON(w, http.StatusBadRequest, apiError{Error: fmt.Sprintf("type %q to confirm; nothing was changed", p.view.Confirm), Code: "notConfirmed"})
		return
	}
	// Take it only now, so a mistyped confirmation can be retried, but a
	// second press of Apply finds nothing.
	if p, ok = s.plans.take(id, owner(r)); !ok {
		writeJSON(w, http.StatusNotFound, apiError{Error: "plan was already applied or expired", Code: "notFound"})
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
	defer cancel()
	err := s.cfg.Recorder.Do(ctx, p.clients, s.actor(r), p.entry, p.apply)
	outcome := "applied"
	if err != nil {
		outcome = "failed: " + err.Error()
	}
	s.audit.Printf("user=%q context=%q kind=%s %q %s", identityName(r), p.view.Context, p.view.Kind, p.view.Title, outcome)
	if err != nil {
		writeErr(w, err, http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": p.view.Done})
}

func toYAML(v any) string {
	b, err := yaml.Marshal(v)
	if err != nil {
		return "# could not render: " + err.Error()
	}
	return string(b)
}

func orDefault(s string) string {
	if s == "" {
		return "default"
	}
	return s
}

func imageOf(p *restore.Plan) string {
	sp := p.Cluster.Spec
	switch {
	case sp.ImageName != "":
		return sp.ImageName
	case sp.ImageCatalogRef != nil:
		return fmt.Sprintf("%s %s, major %d", sp.ImageCatalogRef.Kind, sp.ImageCatalogRef.Name, sp.ImageCatalogRef.Major)
	}
	return "operator default"
}
