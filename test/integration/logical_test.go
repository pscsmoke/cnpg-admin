//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// TestLogicalReplicationAndFDWAgainstAPIServer runs publications,
// subscriptions, wrappers and servers through the CLI against a real API
// server with the CNPG CRDs, so strict field validation checks every field.
func TestLogicalReplicationAndFDWAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "logical"}}); err != nil {
		t.Fatal(err)
	}
	createCluster(t, c, "logical", "src", 1, 1, cnpgv1.PhaseHealthy)
	createCluster(t, c, "logical", "dst", 1, 1, cnpgv1.PhaseHealthy)
	k := []string{"--kubeconfig", kubeconfig, "-n", "logical"}
	must := func(args ...string) string {
		t.Helper()
		out, errOut, err := run(t, append(args, k...)...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, errOut)
		}
		return out + errOut
	}

	must("publication", "create", "orders_pub", "-c", "src", "-d", "app", "--table", "sales.orders(id, total)", "--table", "only sales.items", "--param", "publish=insert,update", "--yes")
	must("publication", "create", "audit_pub", "-c", "src", "-d", "app", "--schema", "audit,billing", "--table", "public.events", "--yes")
	must("publication", "create", "all_pub", "-c", "src", "-d", "app", "--all-tables", "--reclaim", "delete", "--yes")
	must("subscription", "create", "orders_sub", "-c", "dst", "-d", "app", "--publication", "orders_pub", "--from-cluster", "src", "--param", "copy_data=false", "--yes")
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "logical", Name: "dst"}, &cl); err != nil || len(cl.Spec.ExternalClusters) != 1 || cl.Spec.ExternalClusters[0].ConnectionParameters["host"] != "src-rw.logical.svc" {
		t.Fatalf("externalClusters = %+v, %v", cl.Spec.ExternalClusters, err)
	}
	if out := must("subscription", "list"); !strings.Contains(out, "orders_sub") || !strings.Contains(out, "src-rw.logical.svc") {
		t.Fatalf("list:\n%s", out)
	}
	if out := must("publication", "list", "-c", "src"); !strings.Contains(out, "all tables") || !strings.Contains(out, "sales.orders(id, total), only sales.items") {
		t.Fatalf("list:\n%s", out)
	}
	must("subscription", "drop", "orders_sub", "-c", "dst", "--yes")
	must("publication", "drop", "orders_pub", "-c", "src", "--keep", "--yes")

	// FDWs and servers on a Database resource.
	must("database", "create", "shop", "-c", "src", "--owner", "app", "--yes")
	must("fdw", "set", "postgres_fdw", "-c", "src", "-d", "shop", "--grant", "app", "--option", "x=1", "--yes")
	must("foreign-server", "set", "remote", "-c", "src", "-d", "shop", "--fdw", "postgres_fdw", "--option", "host=db.example.com", "--option", "dbname=shop", "--grant", "app", "--yes")
	must("foreign-server", "set", "remote", "-c", "src", "-d", "shop", "--remove-option", "dbname", "--revoke", "public", "--yes")
	if _, _, err := run(t, append([]string{"foreign-server", "set", "remote", "-c", "src", "-d", "shop", "--option", "password=x", "--yes"}, k...)...); err == nil || !strings.Contains(err.Error(), "user mapping") {
		t.Fatalf("password option: %v", err)
	}
	var d cnpgv1.Database
	if err := c.Get(ctx, types.NamespacedName{Namespace: "logical", Name: "src-shop"}, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Spec.FDWs) != 1 || len(d.Spec.Servers) != 1 || len(d.Spec.Extensions) != 1 || d.Spec.Servers[0].Options[0].Ensure != cnpgv1.EnsureAbsent {
		t.Fatalf("database spec = %+v", d.Spec)
	}
	if out := must("fdw", "list", "-c", "src"); !strings.Contains(out, "remote") || !strings.Contains(out, "+app") {
		t.Fatalf("fdw list:\n%s", out)
	}
	must("foreign-server", "remove", "remote", "-c", "src", "-d", "shop", "--yes")
	must("fdw", "remove", "postgres_fdw", "-c", "src", "-d", "shop", "--yes")
}
