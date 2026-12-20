//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/web"
)

// TestWebAgainstAPIServer drives the web API the way the browser does, with
// two contexts on one API server: an admin, and a viewer whose RBAC only
// allows reads. RBAC must decide what each can do.
func TestWebAgainstAPIServer(t *testing.T) {
	c, adminKubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "databases"}}); err != nil {
		t.Fatal(err)
	}
	createCluster(t, c, "databases", "orders", 2, 2, cnpgv1.PhaseHealthy)

	// A read-only user for the second context.
	viewer := addViewer(t, c, adminKubeconfig)

	loader := kube.Loader{Kubeconfig: viewer}
	token := "integration-token"
	srv, err := web.New(web.Config{
		Contexts: []string{"test-cluster", "viewer"},
		List:     fleet.KubeLister(loader, fleet.Scope{AllNamespaces: true}),
		Connect:  loader.Connect,
		Timeout:  10 * time.Second,
		Token:    token,
		Version:  "test",
		Audit:    io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	hc := &http.Client{Jar: jar}

	// Open the startup link: the token becomes a cookie.
	res, err := hc.Get(ts.URL + "/?token=" + token)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 || res.Request.URL.RawQuery != "" {
		t.Fatalf("startup link: %d, ended at %s", res.StatusCode, res.Request.URL)
	}

	call := func(method, path string, body any, into any) int {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, r)
		if method != http.MethodGet {
			req.Header.Set("X-CNPG-Admin", "1")
			req.Header.Set("Origin", ts.URL)
		}
		res, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if into != nil {
			if err := json.Unmarshal(b, into); err != nil {
				t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, b)
			}
		}
		if res.StatusCode >= 400 {
			t.Logf("%s %s: %d %s", method, path, res.StatusCode, b)
		}
		return res.StatusCode
	}

	t.Run("fleet across both contexts", func(t *testing.T) {
		var f struct {
			Results []struct {
				Context  string `json:"context"`
				Error    string `json:"error"`
				Clusters []struct {
					Name   string `json:"name"`
					Health string `json:"health"`
				} `json:"clusters"`
			} `json:"results"`
		}
		if code := call("GET", "/api/fleet", nil, &f); code != 200 {
			t.Fatalf("fleet: %d", code)
		}
		if len(f.Results) != 2 {
			t.Fatalf("results = %+v", f.Results)
		}
		for _, r := range f.Results {
			if r.Error != "" || len(r.Clusters) != 1 || r.Clusters[0].Name != "orders" || r.Clusters[0].Health != "Healthy" {
				t.Fatalf("context %s: %+v", r.Context, r)
			}
		}
	})

	t.Run("detail", func(t *testing.T) {
		var d struct {
			Name     string `json:"name"`
			Primary  string `json:"primary"`
			Services struct {
				RW string `json:"rw"`
			} `json:"services"`
		}
		if code := call("GET", "/api/clusters/viewer/databases/orders", nil, &d); code != 200 || d.Primary != "orders-1" || d.Services.RW != "orders-rw" {
			t.Fatalf("detail: %d %+v", code, d)
		}
	})

	t.Run("access follows RBAC", func(t *testing.T) {
		var admin, view map[string]struct {
			Allowed bool `json:"allowed"`
		}
		call("GET", "/api/clusters/test-cluster/databases/orders/access", nil, &admin)
		call("GET", "/api/clusters/viewer/databases/orders/access", nil, &view)
		for _, k := range []string{"restore", "createDatabase", "dropDatabase", "createRole", "backup", "switchover", "scale", "logs", "appCredentials"} {
			if !admin[k].Allowed {
				t.Errorf("admin %s not allowed", k)
			}
			if view[k].Allowed {
				t.Errorf("viewer %s allowed", k)
			}
		}
		if !view["listBackups"].Allowed {
			t.Errorf("viewer cannot list backups: %+v", view)
		}
	})

	createBody := map[string]any{"action": "create", "create": map[string]any{"name": "shop", "owner": "app"}}

	t.Run("viewer cannot plan a change", func(t *testing.T) {
		var e struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		code := call("POST", "/api/clusters/viewer/databases/orders/databases/plan", createBody, &e)
		if code != http.StatusForbidden || !strings.Contains(e.Error, "RBAC") {
			t.Fatalf("viewer plan: %d %+v", code, e)
		}
	})

	t.Run("admin creates and drops a database", func(t *testing.T) {
		var p struct {
			ID      string `json:"id"`
			Confirm string `json:"confirm"`
		}
		if code := call("POST", "/api/clusters/test-cluster/databases/orders/databases/plan", createBody, &p); code != 200 {
			t.Fatalf("plan: %d", code)
		}
		var db cnpgv1.Database
		key := types.NamespacedName{Namespace: "databases", Name: "orders-shop"}
		if err := c.Get(ctx, key, &db); err == nil {
			t.Fatal("the dry run stored the database")
		}
		if code := call("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}, nil); code != 200 {
			t.Fatalf("apply: %d", code)
		}
		if err := c.Get(ctx, key, &db); err != nil {
			t.Fatalf("database not created: %v", err)
		}

		if code := call("POST", "/api/clusters/test-cluster/databases/orders/databases/plan", map[string]any{"action": "drop", "drop": map[string]any{"name": "shop"}}, &p); code != 200 || p.Confirm != "shop" {
			t.Fatalf("drop plan: %d %+v", code, p)
		}
		if code := call("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "nope"}, nil); code != http.StatusBadRequest {
			t.Fatalf("unconfirmed drop: %d", code)
		}
		if code := call("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "shop"}, nil); code != 200 {
			t.Fatalf("drop apply: %d", code)
		}
		// envtest runs no operator to remove finalizers, so the resource is
		// either gone or marked for deletion.
		err := c.Get(ctx, key, &db)
		if err == nil && db.DeletionTimestamp == nil {
			t.Fatalf("database not deleted: %+v", db.ObjectMeta)
		}
	})
}

// addViewer adds a user allowed to read CNPG resources and events and
// nothing else, and returns a kubeconfig with contexts test-cluster (admin)
// and viewer.
func addViewer(t *testing.T, c client.Client, adminKubeconfig string) string {
	t.Helper()
	ctx := context.Background()
	cr := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "cnpg-viewer"},
		Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{"postgresql.cnpg.io"}, Resources: []string{"*"}, Verbs: []string{"get", "list", "watch"}},
			{APIGroups: []string{""}, Resources: []string{"events", "namespaces"}, Verbs: []string{"get", "list"}},
		},
	}
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "cnpg-viewer"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cnpg-viewer"},
		Subjects:   []rbacv1.Subject{{Kind: "User", Name: "viewer", APIGroup: "rbac.authorization.k8s.io"}},
	}
	for _, o := range []client.Object{cr, crb} {
		if err := c.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	env := currentEnv(t)
	u, err := env.AddUser(envtest.User{Name: "viewer"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	vkc, err := u.KubeConfig()
	if err != nil {
		t.Fatal(err)
	}
	viewerCfg, err := clientcmd.Load(vkc)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := clientcmd.LoadFromFile(adminKubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range viewerCfg.AuthInfos {
		merged.AuthInfos["viewer"] = v
	}
	admin := merged.Contexts["test-cluster"]
	merged.Contexts["viewer"] = &clientcmdapi.Context{Cluster: admin.Cluster, AuthInfo: "viewer", Namespace: "databases"}
	path := filepath.Join(t.TempDir(), "kubeconfig-two-users")
	if err := clientcmd.WriteToFile(*merged, path); err != nil {
		t.Fatal(err)
	}
	return path
}
