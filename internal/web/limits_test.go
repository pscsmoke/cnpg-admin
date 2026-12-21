package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

// backendSource stands in for a query backend: it is read with the
// server's own credentials, whoever asks.
type backendSource struct{ reads int }

func (b *backendSource) Read(context.Context, metrics.Target) (metrics.Raw, error) {
	b.reads++
	return metrics.Raw{"cnpg_collector_up": {{Value: 1}}}, nil
}
func (*backendSource) Describe() metrics.SourceInfo { return metrics.SourceInfo{Kind: "prometheus"} }

// In team mode a query backend is read with the server's credentials, so
// the server itself must ask whether the person may read metrics there.
func TestTeamBackendMetricsNeedThePersonsOwnAccess(t *testing.T) {
	h := newTeamHarness(t, nil)
	src := &backendSource{}
	h.srv.cfg.MetricsSource = func(context.Context, *kube.Clients) (metrics.Source, error) { return src, nil }
	allowed := map[string]bool{"oidc:alice@example.com": true}
	s, _ := kube.Scheme()
	h.srv.cfg.ConnectAs = func(kc string, as *kube.Impersonation) (*kube.Clients, error) {
		c := fake.NewClientBuilder().WithScheme(s).WithObjects(pgCluster()).WithStatusSubresource(&cnpgv1.Cluster{}).
			WithInterceptorFuncs(interceptor.Funcs{Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if r, ok := obj.(*authv1.SelfSubjectAccessReview); ok {
					a := r.Spec.ResourceAttributes
					r.Status.Allowed = allowed[as.User] && a.Verb == "get" && a.Resource == "pods" && a.Subresource == "proxy" && a.Namespace == "db"
					return nil
				}
				return cl.Create(ctx, obj, opts...)
			}}).Build()
		return &kube.Clients{Context: kc, Client: c, Kubernetes: k8sfake.NewClientset()}, nil
	}
	alice, _ := h.signIn(map[string]any{"email": "alice@example.com", "email_verified": true, "groups": []string{"dba"}}, "/")
	bob, _ := h.signIn(map[string]any{"email": "bob@example.com", "email_verified": true, "groups": []string{"dba"}}, "/")
	if alice == nil || bob == nil {
		t.Fatal("no session")
	}
	const path = "/api/clusters/prod/db/pg/metrics"
	if w := h.send("GET", path, []*http.Cookie{bob}, nil); w.Code != http.StatusForbidden {
		t.Errorf("bob, without pods/proxy: %d %s", w.Code, w.Body)
	}
	if w := h.send("GET", "/api/clusters/prod/db/pg/monitoring/check", []*http.Cookie{bob}, nil); w.Code == http.StatusOK {
		t.Errorf("bob's monitoring check read the backend: %s", w.Body)
	}
	if w := h.send("GET", "/api/contexts/prod/metrics?cluster=db/pg", []*http.Cookie{bob}, nil); !strings.Contains(w.Body.String(), `"forbidden"`) {
		t.Errorf("bob's fleet metrics: %d %s", w.Code, w.Body)
	}
	if src.reads != 0 {
		t.Fatalf("the backend was read %d time(s) for someone without access", src.reads)
	}
	if w := h.send("GET", path, []*http.Cookie{alice}, nil); w.Code != http.StatusOK || src.reads == 0 {
		t.Errorf("alice, with pods/proxy: %d %s (reads %d)", w.Code, w.Body, src.reads)
	}
}

// Sign-ins in progress live in the browser's cookie, so any number of
// /auth/login calls leaves nothing on the server and locks nobody out.
func TestTeamLoginKeepsNoServerState(t *testing.T) {
	h := newTeamHarness(t, nil)
	for range 500 {
		if w := h.send("GET", "/auth/login", nil, nil); w.Code != http.StatusFound {
			t.Fatalf("login: %d", w.Code)
		}
	}
	sc, w := h.signIn(map[string]any{"email": "alice@example.com", "email_verified": true, "groups": []string{"dba"}}, "/")
	if sc == nil {
		t.Fatalf("sign-in after many logins: %d %s", w.Code, w.Body)
	}

	// A cookie this server did not write, or one edited on the way, is refused.
	w = h.send("GET", "/auth/login", nil, nil)
	lc := cookie(w, loginCookie)
	code, state := h.idp.authorize(w.Header().Get("Location"))
	for name, v := range map[string]string{"plain state": state, "edited": lc.Value[:len(lc.Value)-2] + "AA", "empty": ""} {
		bad := &http.Cookie{Name: loginCookie, Value: v}
		if w := h.send("GET", "/auth/callback?code="+code+"&state="+state, []*http.Cookie{bad}, nil); w.Code != http.StatusBadRequest {
			t.Errorf("%s login cookie: %d", name, w.Code)
		}
	}
	// An attempt older than its lifetime is refused even with its cookie.
	h.now = h.now.Add(loginTTL + time.Second)
	if w := h.send("GET", "/auth/callback?code="+code+"&state="+state, []*http.Cookie{lc}, nil); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "expired") {
		t.Errorf("expired sign-in: %d %s", w.Code, w.Body)
	}
}

func TestPlanStoreCapsPlansPerOwner(t *testing.T) {
	now := t0
	s := newPlanStore(func() time.Time { return now })
	var first string
	for i := range maxPlansPerOwner + 5 {
		now = now.Add(time.Second)
		v, err := s.put(&pending{owner: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = v.ID
		}
	}
	other, _ := s.put(&pending{owner: "bob"})
	if len(s.plans) != maxPlansPerOwner+1 {
		t.Errorf("%d plans kept, want %d", len(s.plans), maxPlansPerOwner+1)
	}
	if _, ok := s.peek(first, "alice"); ok {
		t.Error("alice's oldest plan was kept past the cap")
	}
	if _, ok := s.peek(other.ID, "bob"); !ok {
		t.Error("bob's plan was dropped for alice's")
	}
}

func TestMetricsCollectorsAreDroppedWhenIdle(t *testing.T) {
	h := newTeamHarness(t, nil)
	req := func(user string) *http.Request {
		return withIdentity(httptest.NewRequest("GET", ext+"/", nil), &Identity{User: user, Source: SourceOIDC})
	}
	c := &kube.Clients{Context: "prod"}
	a1, _ := h.srv.collector(req("alice"), c)
	h.now = h.now.Add(collectorIdle / 2)
	b, _ := h.srv.collector(req("bob"), c)
	h.now = h.now.Add(collectorIdle/2 + time.Minute)
	if b2, _ := h.srv.collector(req("bob"), c); b2 != b {
		t.Error("a collector in use was dropped")
	}
	if len(h.srv.metrics.set) != 1 {
		t.Errorf("%d collectors kept, want only bob's", len(h.srv.metrics.set))
	}
	if a2, _ := h.srv.collector(req("alice"), c); a2 == a1 {
		t.Error("alice's idle collector was kept")
	}
}
