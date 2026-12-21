package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Single-user mode (the default) is described below. Team mode (team.go)
// replaces the token with OIDC sign-in and keeps the Host and CSRF checks.
//
// The web server runs as the person who started it, with their kubeconfig.
// Anyone who can call its API can act on their clusters, so every API call
// must prove it comes from them:
//
//   - The startup link carries a random token. Opening it swaps the token
//     for an HttpOnly, SameSite=Strict cookie and drops it from the URL.
//   - Every /api call needs that cookie.
//   - The Host header must name this server, which defeats DNS rebinding.
//   - Changes (POST, DELETE) also need the X-CNPG-Admin header and, when the
//     browser sends one, an Origin of this server, which defeats CSRF.

const (
	cookieName = "cnpg_admin_session"
	// csrfHeader must be on every change. Browsers do not let another site
	// set it without a CORS preflight, which this server never grants.
	csrfHeader = "X-CNPG-Admin"
)

// NewToken returns a random session token.
func NewToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

type guard struct {
	token string
	hosts map[string]bool // allowed Host header hostnames, lower case
	// local is the identity of every request in single-user mode.
	local *Identity
	// team, when set, replaces the token with OIDC sessions.
	team *teamAuth
	// https is true when people reach the server over HTTPS (team mode
	// with an https external URL); browsers are then told to keep to it.
	https bool
}

func newGuard(token string, allowedHosts []string) *guard {
	g := &guard{token: token, hosts: map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true}}
	for _, h := range allowedHosts {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			g.hosts[h] = true
		}
	}
	return g
}

func hostname(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.ToLower(strings.Trim(h, "[]"))
	}
	return strings.ToLower(strings.Trim(hostport, "[]"))
}

func (g *guard) hostOK(r *http.Request) bool { return g.hosts[hostname(r.Host)] }

func (g *guard) tokenOK(t string) bool {
	return t != "" && subtle.ConstantTimeCompare([]byte(t), []byte(g.token)) == 1
}

func (g *guard) cookieOK(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	return err == nil && g.tokenOK(c.Value)
}

// originOK accepts a missing Origin (same-origin GETs, non-browser clients
// that already passed the header and cookie checks) or one naming this host.
func (g *guard) originOK(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// wrap applies the checks above. Static files are served to anyone who
// passes the Host check; they hold no data.
func (g *guard) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		securityHeaders(w)
		if g.https {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		if !g.hostOK(r) {
			http.Error(w, "unexpected Host header; open the link cnpg-admin printed, or pass --allowed-host", http.StatusMisdirectedRequest)
			return
		}
		if g.team != nil && strings.HasPrefix(r.URL.Path, "/auth/") {
			g.team.serveAuth(w, r, g)
			return
		}
		// Swap a token in the URL for a cookie, then reload without it.
		if t := r.URL.Query().Get("token"); g.team == nil && t != "" && !strings.HasPrefix(r.URL.Path, "/api/") {
			if !g.tokenOK(t) {
				http.Error(w, "this link's token is not valid for this server; open the newest link cnpg-admin printed", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: cookieName, Value: g.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil})
			q := r.URL.Query()
			q.Del("token")
			u := *r.URL
			u.RawQuery = q.Encode()
			http.Redirect(w, r, u.RequestURI(), http.StatusSeeOther)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			// Scripts authenticate with a header instead of the cookie. A
			// header is never sent by a browser on its own, so such requests
			// need no cross-site checks.
			if raw, ok := bearer(r); ok {
				if g.team != nil {
					id, err := g.team.bearerIdentity(r, raw)
					if err != nil {
						g.team.log.Printf("API bearer token refused: %v", err)
						writeJSON(w, http.StatusUnauthorized, apiError{Error: "bearer token refused: send an ID token the identity provider issued to this dashboard", Code: "unauthenticated"})
						return
					}
					r = withIdentity(r, id)
				} else {
					if !g.tokenOK(raw) {
						writeJSON(w, http.StatusUnauthorized, apiError{Error: "bearer token refused: use the token cnpg-admin serve printed (or set with --token)", Code: "unauthenticated"})
						return
					}
					r = withIdentity(r, g.local)
				}
				next.ServeHTTP(w, r)
				return
			}
			if g.team != nil {
				id := g.team.identity(r)
				if id == nil {
					writeJSON(w, http.StatusUnauthorized, apiError{Error: "not signed in", Code: "login"})
					return
				}
				r = withIdentity(r, id)
			} else {
				if !g.cookieOK(r) {
					writeJSON(w, http.StatusUnauthorized, apiError{Error: "not signed in: open the link cnpg-admin printed when it started", Code: "unauthenticated"})
					return
				}
				r = withIdentity(r, g.local)
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				if r.Header.Get(csrfHeader) == "" || !g.originOK(r) {
					writeJSON(w, http.StatusForbidden, apiError{Error: "cross-site request refused", Code: "csrf"})
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// csp is the Content-Security-Policy. A nonce, set only on the page
// itself, lets the frontend's UI library add the few <style> elements it
// needs (scroll locking under dialogs); nothing else may inject styles.
func csp(nonce string) string {
	style := "style-src 'self'"
	if nonce != "" {
		style += " 'nonce-" + nonce + "'"
	}
	return "default-src 'self'; img-src 'self' data:; " + style + "; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"
}

func securityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", csp(""))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	// The startup link carries the token; never leak it in a Referer.
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
}

// bearer returns the token of an "Authorization: Bearer" header.
func bearer(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		t := strings.TrimSpace(h[7:])
		return t, t != ""
	}
	return "", false
}
