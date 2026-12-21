package web

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Team mode: one shared server that many people sign in to with their
// company identity provider (OIDC). The server holds credentials that may
// only impersonate; every Kubernetes call it makes for a person carries
// that person's user name and groups, so the API server applies their own
// RBAC and records them in its audit log.
//
// Flow: /auth/login sends the browser to the provider (authorization code
// with PKCE, state and nonce). /auth/callback checks the ID token, maps its
// claims to a Kubernetes user and groups, and starts a server-side session
// whose random id is the cookie. /auth/logout ends it. Sessions live in
// memory, so a restart signs everyone out and the server must run as one
// replica.
//
// A sign-in in progress is kept in the browser, not on the server: its
// state, nonce and PKCE verifier travel in an encrypted cookie. Anyone can
// call /auth/login without signing in, so keeping them in memory would let
// a flood of calls fill the table and lock everyone out.

// TeamConfig turns on team mode.
type TeamConfig struct {
	// Issuer is the OIDC issuer URL, as in the provider's discovery document.
	Issuer       string
	ClientID     string
	ClientSecret string
	// ExternalURL is the address people open, such as
	// https://cnpg-admin.example.com. The provider must allow
	// ExternalURL + "/auth/callback" as a redirect URI.
	ExternalURL string
	// Scopes are requested besides "openid". Default: profile, email.
	Scopes []string
	// UsernameClaim names the claim used as the Kubernetes user name.
	// Default "email". Match the API server's --oidc-username-claim (or
	// AKS/EKS identity mapping) so RoleBindings name the same people.
	UsernameClaim string
	// GroupsClaim names the claim holding group names. Default "groups";
	// "-" disables groups.
	GroupsClaim string
	// UsernamePrefix and GroupsPrefix are prepended, as the API server's
	// --oidc-username-prefix and --oidc-groups-prefix do.
	UsernamePrefix string
	GroupsPrefix   string
	// AllowedGroups, when set, admits only people in at least one of these
	// groups (claim values, before GroupsPrefix).
	AllowedGroups []string
	// SessionTTL is how long a sign-in lasts. Default 8h.
	SessionTTL time.Duration
	// HTTPClient talks to the provider; nil means http.DefaultClient.
	HTTPClient *http.Client
}

const (
	loginCookie   = "cnpg_admin_login"
	loginTTL      = 10 * time.Minute
	maxSessions   = 10000
	callbackPath  = "/auth/callback"
	defaultTTL    = 8 * time.Hour
	defaultClaim  = "email"
	defaultGroups = "groups"
)

// maxNext bounds the post-login path kept in the sign-in cookie.
const maxNext = 1024

// loginAttempt is a sign-in in progress, sealed into the login cookie.
type loginAttempt struct {
	State    string    `json:"s"`
	Nonce    string    `json:"n"`
	Verifier string    `json:"v"`
	Next     string    `json:"x"`
	Expires  time.Time `json:"e"`
}

type session struct {
	id      Identity
	expires time.Time
}

type teamAuth struct {
	cfg      TeamConfig
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	client   *http.Client
	secure   bool
	now      func() time.Time
	log      *log.Logger

	// seal encrypts login cookies with a key made at startup, so only
	// this process can write or read them.
	seal cipher.AEAD

	mu       sync.Mutex
	sessions map[string]*session // by cookie value
}

// newTeamAuth discovers the provider. It fails fast on a wrong issuer.
func newTeamAuth(ctx context.Context, cfg TeamConfig, now func() time.Time, logger *log.Logger) (*teamAuth, error) {
	if cfg.Issuer == "" || cfg.ClientID == "" {
		return nil, errors.New("team mode needs an OIDC issuer and client id")
	}
	ext, err := url.Parse(strings.TrimRight(cfg.ExternalURL, "/"))
	if err != nil || ext.Host == "" || (ext.Scheme != "https" && ext.Scheme != "http") {
		return nil, fmt.Errorf("team mode needs --external-url, the http(s) address people open (got %q)", cfg.ExternalURL)
	}
	if cfg.UsernameClaim == "" {
		cfg.UsernameClaim = defaultClaim
	}
	if cfg.GroupsClaim == "" {
		cfg.GroupsClaim = defaultGroups
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = defaultTTL
	}
	if cfg.Scopes == nil {
		cfg.Scopes = []string{"profile", "email"}
	}
	client := cfg.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	pctx := oidc.ClientContext(ctx, client)
	provider, err := oidc.NewProvider(pctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("OIDC issuer %s: %w", cfg.Issuer, err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	seal, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	scopes := append([]string{oidc.ScopeOpenID}, slices.DeleteFunc(slices.Clone(cfg.Scopes), func(s string) bool { return s == oidc.ScopeOpenID })...)
	return &teamAuth{
		cfg: cfg,
		oauth: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     provider.Endpoint(),
			RedirectURL:  ext.String() + callbackPath,
			Scopes:       scopes,
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID, Now: now}),
		client:   client,
		secure:   ext.Scheme == "https",
		now:      now,
		log:      logger,
		seal:     seal,
		sessions: map[string]*session{},
	}, nil
}

// externalHost is the Host the guard must accept.
func (t *teamAuth) externalHost() string {
	u, _ := url.Parse(t.oauth.RedirectURL)
	return u.Hostname()
}

func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// identity returns the signed-in person for a request, or nil.
func (t *teamAuth) identity(r *http.Request) *Identity {
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	s, ok := t.sessions[c.Value]
	if !ok {
		return nil
	}
	if !t.now().Before(s.expires) {
		delete(t.sessions, c.Value)
		return nil
	}
	id := s.id
	id.Groups = slices.Clone(s.id.Groups)
	return &id
}

// serveAuth handles /auth/*.
func (t *teamAuth) serveAuth(w http.ResponseWriter, r *http.Request, g *guard) {
	switch {
	case r.URL.Path == "/auth/login" && r.Method == http.MethodGet:
		t.login(w, r)
	case r.URL.Path == callbackPath && r.Method == http.MethodGet:
		t.callback(w, r)
	case r.URL.Path == "/auth/logout" && r.Method == http.MethodPost:
		if r.Header.Get(csrfHeader) == "" || !g.originOK(r) {
			writeJSON(w, http.StatusForbidden, apiError{Error: "cross-site request refused", Code: "csrf"})
			return
		}
		t.logout(w, r)
	default:
		http.NotFound(w, r)
	}
}

// sealAttempt encrypts a sign-in in progress for the login cookie.
func (t *teamAuth) sealAttempt(a loginAttempt) (string, error) {
	plain, err := json.Marshal(a)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, t.seal.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(t.seal.Seal(nonce, nonce, plain, []byte(loginCookie))), nil
}

// openAttempt reads a login cookie this process wrote; ok is false for
// anything else, including one from before a restart.
func (t *teamAuth) openAttempt(v string) (loginAttempt, bool) {
	var a loginAttempt
	raw, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil || len(raw) < t.seal.NonceSize() {
		return a, false
	}
	n := t.seal.NonceSize()
	plain, err := t.seal.Open(nil, raw[:n], raw[n:], []byte(loginCookie))
	if err != nil || json.Unmarshal(plain, &a) != nil {
		return a, false
	}
	return a, true
}

// safeNext keeps a post-login redirect on this server.
func safeNext(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") || strings.HasPrefix(next, "/auth/") {
		return "/"
	}
	return next
}

func (t *teamAuth) login(w http.ResponseWriter, r *http.Request) {
	state, err1 := randomString(24)
	nonce, err2 := randomString(24)
	if err := errors.Join(err1, err2); err != nil {
		http.Error(w, "could not start sign-in", http.StatusInternalServerError)
		return
	}
	verifier := oauth2.GenerateVerifier()
	next := safeNext(r.URL.Query().Get("next"))
	if len(next) > maxNext {
		next = "/"
	}
	sealed, err := t.sealAttempt(loginAttempt{State: state, Nonce: nonce, Verifier: verifier, Next: next, Expires: t.now().Add(loginTTL)})
	if err != nil {
		http.Error(w, "could not start sign-in", http.StatusInternalServerError)
		return
	}
	// Lax, not Strict: the provider sends the browser back with a
	// cross-site navigation, and this cookie must come with it. It binds
	// the callback to the browser that started the sign-in.
	http.SetCookie(w, &http.Cookie{Name: loginCookie, Value: sealed, Path: callbackPath, MaxAge: int(loginTTL.Seconds()), HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: t.secure})
	http.Redirect(w, r, t.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce)), http.StatusFound)
}

func (t *teamAuth) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	http.SetCookie(w, &http.Cookie{Name: loginCookie, Value: "", Path: callbackPath, MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: t.secure})
	if e := q.Get("error"); e != "" {
		t.fail(w, http.StatusUnauthorized, "The identity provider refused the sign-in: "+e+" "+q.Get("error_description"))
		return
	}
	state := q.Get("state")
	c, err := r.Cookie(loginCookie)
	if state == "" || err != nil {
		t.fail(w, http.StatusBadRequest, "This sign-in was not started in this browser, or it took too long.")
		return
	}
	attempt, ok := t.openAttempt(c.Value)
	if !ok || subtle.ConstantTimeCompare([]byte(attempt.State), []byte(state)) != 1 {
		t.fail(w, http.StatusBadRequest, "This sign-in was not started in this browser, or it took too long.")
		return
	}
	if t.now().After(attempt.Expires) {
		t.fail(w, http.StatusBadRequest, "This sign-in expired.")
		return
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(r.Context(), t.client), 30*time.Second)
	defer cancel()
	tok, err := t.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(attempt.Verifier))
	if err != nil {
		t.log.Printf("team sign-in: code exchange failed: %v", err)
		t.fail(w, http.StatusBadGateway, "Could not complete the sign-in with the identity provider.")
		return
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		t.fail(w, http.StatusBadGateway, "The identity provider returned no ID token.")
		return
	}
	idt, err := t.verifier.Verify(ctx, raw)
	if err != nil {
		t.log.Printf("team sign-in: ID token rejected: %v", err)
		t.fail(w, http.StatusUnauthorized, "The identity provider's ID token was not valid.")
		return
	}
	if idt.Nonce != attempt.Nonce {
		t.fail(w, http.StatusUnauthorized, "The ID token does not belong to this sign-in.")
		return
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		t.fail(w, http.StatusBadGateway, "Could not read the ID token.")
		return
	}
	id, err := t.mapClaims(claims)
	if err != nil {
		t.log.Printf("team sign-in refused (sub %v): %v", claims["sub"], err)
		t.fail(w, http.StatusForbidden, err.Error())
		return
	}
	sid, err := randomString(32)
	if err != nil {
		t.fail(w, http.StatusInternalServerError, "Could not start a session.")
		return
	}
	now := t.now()
	t.mu.Lock()
	for k, s := range t.sessions {
		if !now.Before(s.expires) {
			delete(t.sessions, k)
		}
	}
	if len(t.sessions) >= maxSessions {
		t.mu.Unlock()
		t.fail(w, http.StatusServiceUnavailable, "Too many people are signed in.")
		return
	}
	t.sessions[sid] = &session{id: *id, expires: now.Add(t.cfg.SessionTTL)}
	t.mu.Unlock()
	t.log.Printf("team sign-in: %s", id.impersonation())
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: sid, Path: "/", MaxAge: int(t.cfg.SessionTTL.Seconds()), HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: t.secure})
	http.Redirect(w, r, attempt.Next, http.StatusSeeOther)
}

// mapClaims turns ID token claims into the identity to impersonate, the
// way the API server's OIDC authenticator would.
func (t *teamAuth) mapClaims(claims map[string]any) (*Identity, error) {
	user, _ := claims[t.cfg.UsernameClaim].(string)
	if user == "" {
		return nil, fmt.Errorf("your ID token has no %q claim, which this server uses as your Kubernetes user name", t.cfg.UsernameClaim)
	}
	if t.cfg.UsernameClaim == "email" {
		// Present and anything but true is unverified. Some providers send
		// the string "false", which must not pass as verified.
		if v, ok := claims["email_verified"]; ok && v != true && v != "true" {
			return nil, errors.New("your email address is not verified with the identity provider")
		}
	}
	var groups []string
	if t.cfg.GroupsClaim != "-" {
		switch v := claims[t.cfg.GroupsClaim].(type) {
		case string:
			groups = []string{v}
		case []any:
			for _, g := range v {
				if s, ok := g.(string); ok && s != "" {
					groups = append(groups, s)
				}
			}
		}
	}
	if len(t.cfg.AllowedGroups) > 0 && !slices.ContainsFunc(groups, func(g string) bool { return slices.Contains(t.cfg.AllowedGroups, g) }) {
		return nil, errors.New("you are not in a group allowed to use this dashboard")
	}
	id := &Identity{User: t.cfg.UsernamePrefix + user, Source: SourceOIDC}
	for _, g := range groups {
		id.Groups = append(id.Groups, t.cfg.GroupsPrefix+g)
	}
	id.Email, _ = claims["email"].(string)
	id.Name, _ = claims["name"].(string)
	// Never let a token claim a system identity the API server reserves.
	if strings.HasPrefix(id.User, "system:") || slices.ContainsFunc(id.Groups, func(g string) bool { return strings.HasPrefix(g, "system:") }) {
		return nil, errors.New("your identity maps to a reserved Kubernetes system: name; set a username or groups prefix")
	}
	return id, nil
}

func (t *teamAuth) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		t.mu.Lock()
		delete(t.sessions, c.Value)
		t.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: t.secure})
	w.WriteHeader(http.StatusNoContent)
}

// fail shows a plain page with a way to try again.
func (t *teamAuth) fail(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>Sign-in failed</title><body><h1>Sign-in failed</h1><p>%s</p><p><a href="/auth/login">Try again</a></p></body>`, htmlEscape(msg))
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;").Replace(s)
}
