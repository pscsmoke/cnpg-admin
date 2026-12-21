//go:build integration

package integration

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	"github.com/pscsmoke/cnpg-admin/internal/core/access"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

// TestTeamModeImpersonation checks team mode against a real API server:
// cnpg-admin's own user holds only the impersonator role from
// deploy/team-mode/rbac.yaml, and each person's RBAC decides what they see.
func TestTeamModeImpersonation(t *testing.T) {
	c, adminKubeconfig := startAPIServer(t)
	ctx := context.Background()
	for _, ns := range []string{"databases", "other"} {
		if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
			t.Fatal(err)
		}
	}
	createCluster(t, c, "databases", "orders", 1, 1, cnpgv1.PhaseHealthy)
	createCluster(t, c, "other", "billing", 1, 1, cnpgv1.PhaseHealthy)

	// The shipped RBAC: impersonator role and binding, and the example
	// RoleBinding for group oidc:dba in "databases". The service account
	// subject is swapped for the test user that plays cnpg-admin.
	applyTeamRBAC(t, c)
	// envtest runs no controller manager, so the aggregated "edit" role the
	// example binds to stays empty; the test binds its own instead.
	editor := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: "cnpg-test-edit"},
		Rules:      []rbacv1.PolicyRule{{APIGroups: []string{"postgresql.cnpg.io"}, Resources: []string{"*"}, Verbs: []string{"*"}}},
	}
	if err := c.Create(ctx, editor); err != nil {
		t.Fatal(err)
	}

	l := kube.Loader{Kubeconfig: serverKubeconfig(t, adminKubeconfig)}

	// Its own credentials cannot read clusters.
	own, err := l.Connect("test-cluster")
	if err != nil {
		t.Fatal(err)
	}
	if err := own.Client.List(ctx, &cnpgv1.ClusterList{}, client.InNamespace("databases")); !apierrors.IsForbidden(err) {
		t.Fatalf("server's own credentials listed clusters: %v", err)
	}

	alice := &kube.Impersonation{User: "oidc:alice@example.com", Groups: []string{"oidc:dba"}}
	bob := &kube.Impersonation{User: "oidc:bob@example.com", Groups: []string{"oidc:eng"}}

	now := time.Now()
	got, err := fleet.ListInContextAs(ctx, l, "test-cluster", fleet.Scope{Namespace: "databases"}, alice, now)
	if err != nil || len(got) != 1 || got[0].Name != "orders" {
		t.Fatalf("alice in databases: %v %v", got, err)
	}
	if _, err := fleet.ListInContextAs(ctx, l, "test-cluster", fleet.Scope{Namespace: "other"}, alice, now); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("alice in other: %v", err)
	}
	if _, err := fleet.ListInContextAs(ctx, l, "test-cluster", fleet.Scope{Namespace: "databases"}, bob, now); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("bob in databases: %v", err)
	}

	// Access reviews answer for the impersonated person, so the web UI
	// greys out the right buttons.
	ac, err := l.ConnectAs("test-cluster", alice)
	if err != nil {
		t.Fatal(err)
	}
	res := access.Review(ctx, ac.Client, access.ClusterChecks("databases", "orders", "orders-app", "orders-superuser"))
	allowed := 0
	for _, r := range res {
		if r.Allowed {
			allowed++
		}
	}
	if allowed == 0 {
		t.Fatalf("alice's access review allowed nothing: %+v", res)
	}
	bc, _ := l.ConnectAs("test-cluster", bob)
	for k, r := range access.Review(ctx, bc.Client, access.ClusterChecks("databases", "orders", "orders-app", "orders-superuser")) {
		if r.Allowed {
			t.Errorf("bob allowed %s", k)
		}
	}
}

// applyTeamRBAC creates deploy/team-mode/rbac.yaml's RBAC objects, binding
// the impersonator role to the test user "cnpg-admin".
func applyTeamRBAC(t *testing.T, c client.Client) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "deploy", "team-mode", "rbac.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range strings.Split(string(b), "\n---\n") {
		var meta struct{ Kind string }
		if err := yaml.Unmarshal([]byte(doc), &meta); err != nil {
			t.Fatal(err)
		}
		var obj client.Object
		switch meta.Kind {
		case "ClusterRole":
			obj = &rbacv1.ClusterRole{}
		case "ClusterRoleBinding":
			obj = &rbacv1.ClusterRoleBinding{}
		case "RoleBinding":
			obj = &rbacv1.RoleBinding{}
		default:
			continue
		}
		if err := yaml.UnmarshalStrict([]byte(doc), obj); err != nil {
			t.Fatalf("%s: %v", meta.Kind, err)
		}
		if crb, ok := obj.(*rbacv1.ClusterRoleBinding); ok {
			crb.Subjects = []rbacv1.Subject{{Kind: "User", Name: "cnpg-admin", APIGroup: "rbac.authorization.k8s.io"}}
		}
		if rb, ok := obj.(*rbacv1.RoleBinding); ok {
			rb.RoleRef.Name = "cnpg-test-edit"
		}
		if err := c.Create(context.Background(), obj); err != nil {
			t.Fatalf("%s: %v", meta.Kind, err)
		}
	}
}

// serverKubeconfig returns a kubeconfig whose "test-cluster" context is the
// unprivileged user "cnpg-admin".
func serverKubeconfig(t *testing.T, adminKubeconfig string) string {
	t.Helper()
	u, err := currentEnv(t).AddUser(envtest.User{Name: "cnpg-admin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	kc, err := u.KubeConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.Load(kc)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := clientcmd.LoadFromFile(adminKubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range cfg.AuthInfos {
		merged.AuthInfos["cnpg-admin"] = v
	}
	admin := merged.Contexts["test-cluster"]
	merged.Contexts["test-cluster"] = &clientcmdapi.Context{Cluster: admin.Cluster, AuthInfo: "cnpg-admin", Namespace: "databases"}
	path := filepath.Join(t.TempDir(), "kubeconfig-server")
	if err := clientcmd.WriteToFile(*merged, path); err != nil {
		t.Fatal(err)
	}
	return path
}
