package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func (h *harness) bearer(method, path, tok string, body any) *httptest.ResponseRecorder {
	h.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:8484"+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	h.srv.ServeHTTP(w, req)
	return w
}

func TestAPIv1WithBearerToken(t *testing.T) {
	h := newHarness(t, opsCluster())
	w := h.bearer("GET", "/api/v1/clusters/prod/db/pg/config", token, nil)
	if w.Code != 200 || w.Header().Get("API-Version") != "v1" {
		t.Fatalf("v1 config: %d %s", w.Code, w.Body)
	}
	if w := h.bearer("GET", "/api/v1/clusters/prod/db/pg/config", "wrong", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", w.Code)
	}
	// A script needs no CSRF header: plan and apply with the bearer token.
	w = h.bearer("POST", "/api/v1/clusters/prod/db/pg/config/plan", token, map[string]any{"set": map[string]string{"work_mem": "16MB"}})
	p := decodeBody[planView](t, w)
	if w.Code != 200 || p.ID == "" {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	if w := h.bearer("POST", "/api/v1/plans/"+p.ID+"/apply", token, map[string]string{"confirm": p.Confirm}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	if w := h.bearer("GET", "/api/v1/nope", token, nil); w.Code != http.StatusNotFound {
		t.Fatalf("unknown: %d", w.Code)
	}
	// A cookie without the CSRF header is still refused for writes.
	req := httptest.NewRequest("POST", "http://127.0.0.1:8484/api/v1/clusters/prod/db/pg/config/plan", strings.NewReader("{}"))
	req.AddCookie(&http.Cookie{Name: cookieName, Value: token})
	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cookie without csrf: %d", rec.Code)
	}
	w = h.bearer("GET", "/api/v1/openapi.json", token, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"openapi": "3.1.0"`) {
		t.Fatalf("openapi: %d", w.Code)
	}
}

func TestOpenAPICoversEveryRoute(t *testing.T) {
	b, err := OpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	(&Server{}).routes(rec)
	for _, r := range rec.routes {
		p := "/api/v1/" + strings.TrimPrefix(r.path, "/api/")
		if _, ok := doc.Paths[p][strings.ToLower(r.method)]; !ok {
			t.Errorf("%s %s missing", r.method, p)
		}
	}
	if len(rec.routes) < 90 {
		t.Errorf("only %d routes recorded", len(rec.routes))
	}
	committed, err := os.ReadFile("../../docs/reference/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(committed), bytes.TrimSpace(b)) {
		t.Error("docs/reference/openapi.json is stale: run make docs")
	}
}

func (p *fakeIdP) mint(claims map[string]any, audience string) string {
	signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: p.key}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
	std := jwt.Claims{Issuer: p.srv.URL, Subject: "sub-1", Audience: jwt.Audience{audience}, IssuedAt: jwt.NewNumericDate(p.now()), Expiry: jwt.NewNumericDate(p.now().Add(time.Hour))}
	raw, err := jwt.Signed(signer).Claims(std).Claims(claims).Serialize()
	if err != nil {
		p.t.Fatal(err)
	}
	return raw
}

func TestTeamBearerIDToken(t *testing.T) {
	h := newTeamHarness(t, nil, opsCluster())
	call := func(tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", ext+"/api/v1/clusters/prod/db/pg/config", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		h.srv.ServeHTTP(w, req)
		return w
	}
	good := h.idp.mint(map[string]any{"email": "ana@example.com", "email_verified": true, "groups": []string{"dba"}}, "cnpg-admin")
	if w := call(good); w.Code != 200 {
		t.Fatalf("id token: %d %s", w.Code, w.Body)
	}
	h.mu.Lock()
	last := h.as[len(h.as)-1]
	h.mu.Unlock()
	if last.User != "oidc:ana@example.com" {
		t.Fatalf("impersonated %+v", last)
	}
	if w := call(h.idp.mint(map[string]any{"email": "ana@example.com"}, "other-client")); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong audience: %d", w.Code)
	}
	if w := call("not-a-jwt"); w.Code != http.StatusUnauthorized {
		t.Fatalf("garbage: %d", w.Code)
	}
}
