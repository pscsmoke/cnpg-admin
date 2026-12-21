package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

const ext = "https://cnpg.example.com"

// fakeIdP is a minimal OIDC provider: discovery, keys and a token endpoint
// that checks PKCE and returns an ID token with the claims set by the test.
type fakeIdP struct {
	t      *testing.T
	srv    *httptest.Server
	key    *rsa.PrivateKey
	mu     sync.Mutex
	codes  map[string]codeGrant
	claims map[string]any // next ID token's claims, besides the standard ones
	now    func() time.Time
	// refresh, when set, is the refresh token handed out and honoured;
	// revoked makes the provider refuse it, down makes it fail to answer.
	refresh       string
	revoked, down bool
	refreshes     int
}

type codeGrant struct{ challenge, nonce string }

func newFakeIdP(t *testing.T, now func() time.Time) *fakeIdP {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeIdP{t: t, key: key, codes: map[string]codeGrant{}, now: now}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                p.srv.URL,
			"authorization_endpoint":                p.srv.URL + "/authorize",
			"token_endpoint":                        p.srv.URL + "/token",
			"jwks_uri":                              p.srv.URL + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		p.mu.Lock()
		g, ok := p.codes[r.Form.Get("code")]
		delete(p.codes, r.Form.Get("code"))
		claims := p.claims
		refresh, revoked, down := p.refresh, p.revoked, p.down
		isRefresh := r.Form.Get("grant_type") == "refresh_token"
		if isRefresh {
			p.refreshes++
		}
		p.mu.Unlock()
		if isRefresh && down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if isRefresh {
			ok = refresh != "" && !revoked && r.Form.Get("refresh_token") == refresh
		} else {
			ok = ok && base64.RawURLEncoding.EncodeToString(sum[:]) == g.challenge
		}
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
		std := jwt.Claims{Issuer: p.srv.URL, Subject: "sub-1", Audience: jwt.Audience{"cnpg-admin"}, IssuedAt: jwt.NewNumericDate(p.now()), Expiry: jwt.NewNumericDate(p.now().Add(time.Hour))}
		extra := map[string]any{}
		if !isRefresh {
			extra["nonce"] = g.nonce
		}
		for k, v := range claims {
			extra[k] = v
		}
		raw, err := jwt.Signed(signer).Claims(std).Claims(extra).Serialize()
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		out := map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 3600, "id_token": raw}
		if refresh != "" {
			out["refresh_token"] = refresh
		}
		json.NewEncoder(w).Encode(out)
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

// authorize plays the provider's sign-in page: it reads the request the
// server built and hands back a code.
func (p *fakeIdP) authorize(location string) (code, state string) {
	p.t.Helper()
	u, err := url.Parse(location)
	if err != nil || !strings.HasPrefix(location, p.srv.URL+"/authorize") {
		p.t.Fatalf("login redirect = %q", location)
	}
	q := u.Query()
	if q.Get("redirect_uri") != ext+"/auth/callback" || q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" || !strings.Contains(q.Get("scope"), "openid") {
		p.t.Fatalf("authorize request = %v", q)
	}
	code = "code-" + q.Get("state")[:8]
	p.mu.Lock()
	p.codes[code] = codeGrant{challenge: q.Get("code_challenge"), nonce: q.Get("nonce")}
	p.mu.Unlock()
	return code, q.Get("state")
}

type teamHarness struct {
	t   *testing.T
	srv *Server
	idp *fakeIdP
	as  []*kube.Impersonation // every impersonation ConnectAs/ListAs saw
	mu  sync.Mutex
	now time.Time
	log *bytes.Buffer
	// auditPath is the audit log file.
	auditPath string
}

func newTeamHarness(t *testing.T, mod func(*TeamConfig), objs ...client.Object) *teamHarness {
	t.Helper()
	s, _ := kube.Scheme()
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&cnpgv1.Cluster{}).Build()
	h := &teamHarness{t: t, now: t0, log: &bytes.Buffer{}, auditPath: filepath.Join(t.TempDir(), "audit.jsonl")}
	h.idp = newFakeIdP(t, func() time.Time { return h.now })
	tc := TeamConfig{Issuer: h.idp.srv.URL, ClientID: "cnpg-admin", ClientSecret: "s", ExternalURL: ext, UsernamePrefix: "oidc:", GroupsPrefix: "oidc:"}
	if mod != nil {
		mod(&tc)
	}
	record := func(as *kube.Impersonation) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.as = append(h.as, as)
	}
	srv, err := New(Config{
		Contexts: []string{"prod"},
		Team:     &tc,
		ListAs: func(as *kube.Impersonation) fleet.Lister {
			return func(ctx context.Context, kc string, now time.Time) ([]cluster.Summary, error) {
				record(as)
				return cluster.List(ctx, c, kc, cluster.ListOptions{}, now)
			}
		},
		ConnectAs: func(kc string, as *kube.Impersonation) (*kube.Clients, error) {
			record(as)
			return &kube.Clients{Context: kc, Client: c, Kubernetes: k8sfake.NewClientset()}, nil
		},
		Connect: func(string) (*kube.Clients, error) {
			t.Fatal("team mode used the server's own credentials")
			return nil, nil
		},
		Version:  "test",
		Audit:    h.log,
		Recorder: &audit.Recorder{Log: &audit.File{Path: h.auditPath}, Interface: audit.Web, Now: func() time.Time { return h.now }},
		Now:      func() time.Time { return h.now },
		Assets:   fstest.MapFS{"index.html": {Data: []byte("<html>app</html>")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.srv = srv
	return h
}

func (h *teamHarness) send(method, path string, cookies []*http.Cookie, body any) *httptest.ResponseRecorder {
	h.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, ext+path, bytes.NewReader(b))
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if method != http.MethodGet {
		req.Header.Set(csrfHeader, "1")
		req.Header.Set("Origin", ext)
	}
	w := httptest.NewRecorder()
	h.srv.ServeHTTP(w, req)
	return w
}

func cookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// signIn runs the whole browser flow and returns the session cookie.
func (h *teamHarness) signIn(claims map[string]any, next string) (*http.Cookie, *httptest.ResponseRecorder) {
	h.t.Helper()
	h.idp.mu.Lock()
	h.idp.claims = claims
	h.idp.mu.Unlock()
	w := h.send("GET", "/auth/login?next="+url.QueryEscape(next), nil, nil)
	if w.Code != http.StatusFound {
		h.t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	lc := cookie(w, loginCookie)
	if lc == nil || lc.SameSite != http.SameSiteLaxMode || !lc.Secure || !lc.HttpOnly {
		h.t.Fatalf("login cookie = %+v", lc)
	}
	code, state := h.idp.authorize(w.Header().Get("Location"))
	w = h.send("GET", "/auth/callback?code="+code+"&state="+state, []*http.Cookie{lc}, nil)
	return cookie(w, cookieName), w
}

func TestTeamSignInAndImpersonation(t *testing.T) {
	h := newTeamHarness(t, nil, pgCluster())

	if w := h.send("GET", "/api/session", nil, nil); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"login"`) {
		t.Fatalf("anonymous session: %d %s", w.Code, w.Body)
	}
	// The single-user token link does nothing in team mode.
	if w := h.send("GET", "/?token=anything", nil, nil); w.Code != http.StatusOK {
		t.Fatalf("token link in team mode: %d", w.Code)
	}

	sc, w := h.signIn(map[string]any{"email": "alice@example.com", "email_verified": true, "name": "Alice", "groups": []string{"dba", "eng"}}, "/#/cluster/prod/db/pg")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/#/cluster/prod/db/pg" {
		t.Fatalf("callback: %d %q %s", w.Code, w.Header().Get("Location"), w.Body)
	}
	if sc == nil || !sc.HttpOnly || !sc.Secure || sc.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie = %+v", sc)
	}
	alice := []*http.Cookie{sc}

	w = h.send("GET", "/api/session", alice, nil)
	s := decodeBody[struct {
		Mode     string   `json:"mode"`
		Identity Identity `json:"identity"`
	}](t, w)
	if s.Mode != "team" || s.Identity.User != "oidc:alice@example.com" || strings.Join(s.Identity.Groups, ",") != "oidc:dba,oidc:eng" || s.Identity.Name != "Alice" {
		t.Fatalf("session = %+v", s)
	}

	if w := h.send("GET", "/api/fleet", alice, nil); w.Code != 200 {
		t.Fatalf("fleet: %d %s", w.Code, w.Body)
	}
	if w := h.send("GET", "/api/clusters/prod/db/pg", alice, nil); w.Code != 200 {
		t.Fatalf("detail: %d %s", w.Code, w.Body)
	}
	h.mu.Lock()
	if len(h.as) != 2 {
		t.Fatalf("impersonations = %v", h.as)
	}
	for _, as := range h.as {
		if as == nil || as.User != "oidc:alice@example.com" || len(as.Groups) != 2 {
			t.Fatalf("impersonated %+v", as)
		}
	}
	h.mu.Unlock()

	// Alice plans a change; Bob cannot see, apply or cancel it.
	w = h.send("POST", "/api/clusters/prod/db/pg/scale/plan", alice, map[string]int{"instances": 3})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	bc, _ := h.signIn(map[string]any{"email": "bob@example.com"}, "/")
	bob := []*http.Cookie{bc}
	if w := h.send("GET", "/api/plans/"+p.ID, bob, nil); w.Code != http.StatusNotFound {
		t.Errorf("bob sees alice's plan: %d", w.Code)
	}
	if w := h.send("POST", "/api/plans/"+p.ID+"/apply", bob, map[string]string{}); w.Code != http.StatusNotFound {
		t.Errorf("bob applies alice's plan: %d", w.Code)
	}
	h.send("DELETE", "/api/plans/"+p.ID, bob, nil)
	if w := h.send("POST", "/api/plans/"+p.ID+"/apply", alice, map[string]string{}); w.Code != 200 {
		t.Fatalf("alice applies: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(h.log.String(), `user="oidc:alice@example.com"`) {
		t.Errorf("audit line lacks the user: %s", h.log)
	}
	recs, err := audit.Read(h.auditPath, audit.Filter{})
	if err != nil || len(recs) != 1 {
		t.Fatalf("audit records = %+v, %v", recs, err)
	}
	if a := recs[0].Actor; a.KubeUser != "oidc:alice@example.com" || a.Source != SourceOIDC || strings.Join(a.Groups, ",") != "oidc:dba,oidc:eng" {
		t.Errorf("audit actor = %+v", a)
	}

	// Sign out needs the CSRF header, then the session is gone.
	req := httptest.NewRequest("POST", ext+"/auth/logout", nil)
	req.AddCookie(sc)
	rw := httptest.NewRecorder()
	h.srv.ServeHTTP(rw, req)
	if rw.Code != http.StatusForbidden {
		t.Errorf("logout without CSRF header: %d", rw.Code)
	}
	if w := h.send("POST", "/auth/logout", alice, nil); w.Code != http.StatusNoContent {
		t.Fatalf("logout: %d", w.Code)
	}
	if w := h.send("GET", "/api/session", alice, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("after logout: %d", w.Code)
	}

	// Sessions expire.
	h.now = h.now.Add(defaultTTL)
	if w := h.send("GET", "/api/session", bob, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("expired session: %d", w.Code)
	}
}

func TestTeamSignInRefusals(t *testing.T) {
	h := newTeamHarness(t, func(c *TeamConfig) { c.AllowedGroups = []string{"dba"} })

	// A callback whose state was not started in this browser.
	w := h.send("GET", "/auth/login", nil, nil)
	code, state := h.idp.authorize(w.Header().Get("Location"))
	if w := h.send("GET", "/auth/callback?code="+code+"&state="+state, nil, nil); w.Code != http.StatusBadRequest {
		t.Errorf("no login cookie: %d", w.Code)
	}
	if w := h.send("GET", "/auth/callback?code="+code+"&state="+state, []*http.Cookie{{Name: loginCookie, Value: "other"}}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("other login cookie: %d", w.Code)
	}

	cases := []struct {
		name   string
		claims map[string]any
		want   string
	}{
		{"not in an allowed group", map[string]any{"email": "eve@example.com", "groups": []string{"eng"}}, "not in a group"},
		{"no username claim", map[string]any{"groups": []string{"dba"}}, "no &#34;email&#34; claim"},
		{"unverified email", map[string]any{"email": "eve@example.com", "email_verified": false, "groups": "dba"}, "not verified"},
		{"unverified email as a string", map[string]any{"email": "eve@example.com", "email_verified": "false", "groups": "dba"}, "not verified"},
	}
	for _, c := range cases {
		sc, w := h.signIn(c.claims, "/")
		if sc != nil || w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
	// A single string groups claim works.
	if sc, w := h.signIn(map[string]any{"email": "dan@example.com", "groups": "dba"}, "/"); sc == nil {
		t.Errorf("string groups claim: %d %s", w.Code, w.Body)
	}
}

func TestTeamRefusesSystemNames(t *testing.T) {
	h := newTeamHarness(t, func(c *TeamConfig) { c.UsernamePrefix, c.GroupsPrefix = "-", "-" })
	if sc, w := h.signIn(map[string]any{"email": "a@example.com", "groups": []string{"system:masters"}}, "/"); sc != nil || w.Code != http.StatusForbidden {
		t.Errorf("system:masters group: %d %s", w.Code, w.Body)
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{
		"":                "/",
		"/":               "/",
		"/#/cluster/a/b":  "/#/cluster/a/b",
		"//evil.example":  "/",
		"/\\evil.example": "/",
		"https://evil":    "/",
		"/auth/login":     "/",
	} {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

// Metrics collectors reuse recent readings and hold their clients, so each
// person gets their own.
func TestTeamMetricsCollectorsPerPerson(t *testing.T) {
	h := newTeamHarness(t, nil)
	req := func(user string) *http.Request {
		return withIdentity(httptest.NewRequest("GET", ext+"/", nil), &Identity{User: user, Source: SourceOIDC})
	}
	c := &kube.Clients{Context: "prod"}
	get := func(user string) *metrics.Collector {
		col, err := h.srv.collector(req(user), c)
		if err != nil {
			t.Fatal(err)
		}
		return col
	}
	a1, a2, b := get("alice"), get("alice"), get("bob")
	if a1 != a2 || a1 == b {
		t.Fatalf("collectors: alice %p %p, bob %p", a1, a2, b)
	}
}

// The audit file holds everyone's changes and RBAC does not cover it, so in
// team mode a person reads only their own records.
func TestTeamAuditLogShowsOnlyOwnRecords(t *testing.T) {
	h := newTeamHarness(t, nil, pgCluster())
	log := &audit.File{Path: h.auditPath}
	for _, u := range []string{"oidc:alice@example.com", "oidc:bob@example.com", "oidc:alice@example.com.evil"} {
		rec := audit.Record{ID: u, Time: h.now, Interface: audit.Web, Actor: audit.Actor{KubeUser: u, Source: SourceOIDC},
			Entry: audit.Entry{Action: "database.drop", Namespace: "secret-ns", Cluster: "pg", Title: "by " + u}, Result: audit.Applied}
		if err := log.Append(&rec); err != nil {
			t.Fatal(err)
		}
	}
	sc, _ := h.signIn(map[string]any{"email": "alice@example.com", "email_verified": true, "groups": []string{"dba"}}, "/")
	if sc == nil {
		t.Fatal("no session")
	}
	// A filter in the request cannot widen it.
	for _, path := range []string{"/api/audit", "/api/audit?actor=bob", "/api/audit?actor="} {
		w := h.send("GET", path, []*http.Cookie{sc}, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		if body := w.Body.String(); strings.Contains(body, "bob@example.com") || strings.Contains(body, ".evil") {
			t.Errorf("%s shows other people's records: %s", path, body)
		}
	}
	if w := h.send("GET", "/api/audit", []*http.Cookie{sc}, nil); !strings.Contains(w.Body.String(), "by oidc:alice@example.com") {
		t.Errorf("own record missing: %s", w.Body)
	}
	if w := h.send("GET", "/api/audit", nil, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous audit read: %d", w.Code)
	}
}

func TestTeamHTTPSSetsHSTS(t *testing.T) {
	h := newTeamHarness(t, nil)
	if w := h.send("GET", "/", nil, nil); w.Header().Get("Strict-Transport-Security") == "" {
		t.Error("no Strict-Transport-Security header behind an https external URL")
	}
}

// Both prefixes are required, since the server may impersonate anyone and a
// provider's name must not match an existing Kubernetes user or group.
func TestTeamRequiresPrefixes(t *testing.T) {
	idp := newFakeIdP(t, func() time.Time { return t0 })
	base := TeamConfig{Issuer: idp.srv.URL, ClientID: "cnpg-admin", ExternalURL: ext}
	for name, c := range map[string]struct {
		user, groups, claim string
		want                string
	}{
		"neither":             {"", "", "", "--oidc-username-prefix"},
		"no groups prefix":    {"oidc:", "", "", "--oidc-groups-prefix"},
		"no username prefix":  {"", "oidc:", "", "--oidc-username-prefix"},
		"both":                {"oidc:", "oidc:", "", ""},
		"explicitly none":     {"-", "-", "", ""},
		"groups switched off": {"oidc:", "", "-", ""},
	} {
		cfg := base
		cfg.UsernamePrefix, cfg.GroupsPrefix, cfg.GroupsClaim = c.user, c.groups, c.claim
		ta, err := newTeamAuth(context.Background(), cfg, func() time.Time { return t0 }, nil)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: error %v, want one naming %s", name, err, c.want)
		case c.want == "" && c.user == "-" && (ta.cfg.UsernamePrefix != "" || ta.cfg.GroupsPrefix != ""):
			t.Errorf("%s: \"-\" was kept as a prefix", name)
		}
	}
}

// A session is checked again with the provider: removing the person there,
// or from the allowed groups, ends it, and group changes take effect.
func TestTeamSessionIsRechecked(t *testing.T) {
	alice := func(groups ...string) map[string]any {
		return map[string]any{"email": "alice@example.com", "email_verified": true, "groups": groups}
	}
	start := func(t *testing.T) (*teamHarness, *http.Cookie) {
		h := newTeamHarness(t, func(c *TeamConfig) { c.AllowedGroups = []string{"dba"} })
		h.idp.refresh = "rt-1"
		sc, w := h.signIn(alice("dba"), "/")
		if sc == nil {
			t.Fatalf("sign-in: %d %s", w.Code, w.Body)
		}
		if sc.MaxAge != int(defaultTTL.Seconds()) {
			t.Fatalf("session with a refresh token lasts %ds, want the full TTL", sc.MaxAge)
		}
		return h, sc
	}
	session := func(h *teamHarness, sc *http.Cookie) *httptest.ResponseRecorder {
		return h.send("GET", "/api/session", []*http.Cookie{sc}, nil)
	}
	set := func(h *teamHarness, f func(p *fakeIdP)) {
		h.idp.mu.Lock()
		defer h.idp.mu.Unlock()
		f(h.idp)
	}

	t.Run("not before it is due, then groups are read afresh", func(t *testing.T) {
		h, sc := start(t)
		h.now = h.now.Add(defaultCheck - time.Minute)
		if w := session(h, sc); w.Code != http.StatusOK || h.idp.refreshes != 0 {
			t.Fatalf("early: %d, %d refreshes", w.Code, h.idp.refreshes)
		}
		set(h, func(p *fakeIdP) { p.claims = alice("dba", "oncall") })
		h.now = h.now.Add(2 * time.Minute)
		if w := session(h, sc); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "oidc:oncall") || h.idp.refreshes != 1 {
			t.Fatalf("after re-check: %d %s (%d refreshes)", w.Code, w.Body, h.idp.refreshes)
		}
		if session(h, sc); h.idp.refreshes != 1 {
			t.Errorf("re-checked again at once: %d refreshes", h.idp.refreshes)
		}
	})
	t.Run("removed at the provider", func(t *testing.T) {
		h, sc := start(t)
		set(h, func(p *fakeIdP) { p.revoked = true })
		h.now = h.now.Add(defaultCheck + time.Second)
		if w := session(h, sc); w.Code != http.StatusUnauthorized {
			t.Fatalf("revoked: %d %s", w.Code, w.Body)
		}
		set(h, func(p *fakeIdP) { p.revoked = false })
		if w := session(h, sc); w.Code != http.StatusUnauthorized {
			t.Errorf("the ended session came back: %d", w.Code)
		}
	})
	t.Run("removed from the allowed group", func(t *testing.T) {
		h, sc := start(t)
		set(h, func(p *fakeIdP) { p.claims = alice("eng") })
		h.now = h.now.Add(defaultCheck + time.Second)
		if w := session(h, sc); w.Code != http.StatusUnauthorized {
			t.Fatalf("no longer admitted: %d %s", w.Code, w.Body)
		}
	})
	t.Run("another identity", func(t *testing.T) {
		h, sc := start(t)
		set(h, func(p *fakeIdP) { p.claims = map[string]any{"email": "mallory@example.com", "groups": []string{"dba"}} })
		h.now = h.now.Add(defaultCheck + time.Second)
		if w := session(h, sc); w.Code != http.StatusUnauthorized {
			t.Fatalf("identity changed: %d %s", w.Code, w.Body)
		}
	})
	t.Run("provider unreachable", func(t *testing.T) {
		h, sc := start(t)
		set(h, func(p *fakeIdP) { p.down = true })
		h.now = h.now.Add(defaultCheck + time.Second)
		if w := session(h, sc); w.Code != http.StatusOK {
			t.Fatalf("a short outage ended the session: %d %s", w.Code, w.Body)
		}
		if session(h, sc); h.idp.refreshes != 1 {
			t.Errorf("retried at once: %d refreshes", h.idp.refreshes)
		}
		h.now = h.now.Add(recheckGrace)
		if w := session(h, sc); w.Code != http.StatusUnauthorized {
			t.Errorf("session outlived the grace period unchecked: %d", w.Code)
		}
	})
}

// Without a refresh token the provider cannot be asked again, so the
// sign-in is short and signing in again is the re-check.
func TestTeamSessionWithoutRefreshTokenIsShort(t *testing.T) {
	h := newTeamHarness(t, nil)
	sc, _ := h.signIn(map[string]any{"email": "alice@example.com", "email_verified": true, "groups": []string{"dba"}}, "/")
	if sc == nil || sc.MaxAge != int(NoRefreshTTL.Seconds()) {
		t.Fatalf("session cookie = %+v, want MaxAge %v", sc, NoRefreshTTL)
	}
	h.now = h.now.Add(NoRefreshTTL - time.Minute)
	if w := h.send("GET", "/api/session", []*http.Cookie{sc}, nil); w.Code != http.StatusOK {
		t.Errorf("before the cap: %d", w.Code)
	}
	h.now = h.now.Add(2 * time.Minute)
	if w := h.send("GET", "/api/session", []*http.Cookie{sc}, nil); w.Code != http.StatusUnauthorized {
		t.Errorf("after the cap: %d", w.Code)
	}
}
