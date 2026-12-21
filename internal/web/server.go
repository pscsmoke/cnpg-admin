// Package web is the web interface: a JSON API over the shared core plus the
// browser app, embedded in the binary. It runs locally with the person's
// kubeconfig, so Kubernetes RBAC decides what it can do, exactly as for the
// CLI and TUI. Every change is planned, checked by the API server in a dry
// run, shown, and applied only when the person confirms it.
package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/console"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/inspect"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

// Config wires the server to the core.
type Config struct {
	// Contexts are the kubeconfig contexts the server reads and may change.
	// Requests naming any other context are refused.
	Contexts []string
	// List reads the clusters of one context for the fleet view.
	List fleet.Lister
	// Connect returns clients for one context.
	Connect func(kubeContext string) (*kube.Clients, error)
	// Timeout bounds each context in the fleet view.
	Timeout time.Duration
	// Token is the session secret from the startup link (single-user mode).
	Token string
	// LocalUser names the person who started the server in single-user
	// mode, for the audit trail. Their kubeconfig decides what they can do.
	LocalUser string

	// Team, when set, turns on team mode: people sign in with OIDC and every
	// Kubernetes call impersonates them. Token, List and Connect are then
	// unused; ListAs and ConnectAs are required.
	Team *TeamConfig
	// ConnectAs returns clients for one context that impersonate a person.
	ConnectAs func(kubeContext string, as *kube.Impersonation) (*kube.Clients, error)
	// ListAs returns a fleet lister that impersonates a person.
	ListAs func(as *kube.Impersonation) fleet.Lister
	// AllowedHosts are extra Host header names to accept besides loopback,
	// for when the server is reached by another name.
	AllowedHosts []string
	Version      string
	// Audit receives one line per applied change. Nil means stderr.
	Audit io.Writer
	// Recorder writes the audit log (file and Events). Nil records only
	// the lines on Audit.
	Recorder *audit.Recorder
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Assets overrides the embedded frontend (tests).
	Assets fs.FS
	// MetricsSource picks where a context's metrics come from: a query
	// backend or, when nil, each pod's exporter through the pod proxy.
	MetricsSource func(context.Context, *kube.Clients) (metrics.Source, error)
	// Inspect returns how read-only inspection queries reach PostgreSQL;
	// nil means psql over pods/exec.
	Inspect func(*kube.Clients) inspect.Runner
	// Tunnel returns how the query console reaches PostgreSQL; nil means
	// pods/portforward.
	Tunnel func(*kube.Clients) console.Tunnel
}

// Server is the web interface.
type Server struct {
	cfg      Config
	contexts map[string]bool
	plans    *planStore
	audit    *log.Logger
	handler  http.Handler
	team     bool
	metrics  collectors
}

// New builds the server.
func New(cfg Config) (*Server, error) {
	if cfg.Team == nil && cfg.Token == "" {
		return nil, errors.New("web: a session token is required")
	}
	if cfg.Team != nil && (cfg.ConnectAs == nil || cfg.ListAs == nil) {
		return nil, errors.New("web: team mode needs ConnectAs and ListAs")
	}
	if len(cfg.Contexts) == 0 {
		return nil, errors.New("web: no contexts to serve")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Audit == nil {
		cfg.Audit = os.Stderr
	}
	if cfg.Assets == nil {
		cfg.Assets = assets()
	}
	s := &Server{
		cfg:      cfg,
		contexts: map[string]bool{},
		plans:    newPlanStore(cfg.Now),
		audit:    log.New(cfg.Audit, "audit: ", log.LstdFlags),
	}
	for _, c := range cfg.Contexts {
		s.contexts[c] = true
	}
	mux := http.NewServeMux()
	s.routes(mux)
	mux.HandleFunc("GET /api/v1/openapi.json", s.openAPI)
	mux.Handle("/api/v1/", v1(mux))
	mux.Handle("/", spa(cfg.Assets))
	g := newGuard(cfg.Token, cfg.AllowedHosts)
	g.local = &Identity{User: cfg.LocalUser, Source: SourceKubeconfig}
	if cfg.Team != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		t, err := newTeamAuth(ctx, *cfg.Team, cfg.Now, s.audit)
		if err != nil {
			return nil, err
		}
		g.team = t
		g.https = t.secure
		g.hosts[strings.ToLower(t.externalHost())] = true
	}
	s.team = g.team != nil
	s.handler = g.wrap(mux)
	return s, nil
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.handler.ServeHTTP(w, r) }

// spa serves the frontend, falling back to index.html for app routes.
func spa(files fs.FS) http.Handler {
	fileServer := http.FileServerFS(files)
	gz := &gzipAssets{files: files}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		p := strings.TrimPrefix(r.URL.Path, "/")
		if _, err := fs.Stat(files, p); p == "" || p == "index.html" || err != nil {
			servePage(w, r, files)
			return
		}
		if !gz.serve(w, r, p) {
			fileServer.ServeHTTP(w, r)
		}
	})
}

// noncePlaceholder in index.html is replaced with each response's CSP nonce.
const noncePlaceholder = "__CSP_NONCE__"

// servePage writes index.html with a fresh style nonce in its CSP header
// and in the page, where the frontend hands it to its UI library.
func servePage(w http.ResponseWriter, r *http.Request, files fs.FS) {
	page, err := fs.ReadFile(files, "index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	b := make([]byte, 18)
	if _, err := rand.Read(b); err != nil {
		http.Error(w, "no randomness", http.StatusInternalServerError)
		return
	}
	nonce := base64.StdEncoding.EncodeToString(b)
	page = bytes.ReplaceAll(page, []byte(noncePlaceholder), []byte(nonce))
	h := w.Header()
	h.Set("Content-Security-Policy", csp(nonce))
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(page)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(page)
	}
}

// apiError is every error body.
type apiError struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr maps an error to a status: Kubernetes API errors keep theirs,
// anything else gets fallback.
func writeErr(w http.ResponseWriter, err error, fallback int) {
	status, code := fallback, ""
	var se apierrors.APIStatus
	switch {
	case apierrors.IsForbidden(err):
		status, code = http.StatusForbidden, "forbidden"
	case apierrors.IsNotFound(err):
		status, code = http.StatusNotFound, "notFound"
	case apierrors.IsConflict(err), apierrors.IsAlreadyExists(err):
		status, code = http.StatusConflict, "conflict"
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		status, code = http.StatusUnprocessableEntity, "invalid"
	case errors.Is(err, context.DeadlineExceeded):
		status, code = http.StatusGatewayTimeout, "timeout"
	case errors.As(err, &se):
		if c := int(se.Status().Code); c >= 400 {
			status = c
		}
	}
	writeJSON(w, status, apiError{Error: err.Error(), Code: code})
}

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("reading request: %w", err)
	}
	return nil
}
