//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDatabaseAndRoleManagement(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "databases"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "databases", Name: "pg-main"},
		Spec: cnpgv1.ClusterSpec{
			Instances:            1,
			StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"},
			Managed: &cnpgv1.ManagedConfiguration{Roles: []cnpgv1.RoleConfiguration{
				{Name: "legacy", Login: true, Ensure: cnpgv1.EnsurePresent},
			}},
		},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig}
	getDB := func(name string) (*cnpgv1.Database, error) {
		var d cnpgv1.Database
		err := c.Get(ctx, types.NamespacedName{Namespace: "databases", Name: name}, &d)
		return &d, err
	}
	getRole := func(name string) (*cnpgv1.DatabaseRole, error) {
		var d cnpgv1.DatabaseRole
		err := c.Get(ctx, types.NamespacedName{Namespace: "databases", Name: name}, &d)
		return &d, err
	}
	managed := func(name string) *cnpgv1.RoleConfiguration {
		var got cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: "databases", Name: "pg-main"}, &got); err != nil {
			t.Fatal(err)
		}
		for _, r := range got.Spec.Managed.Roles {
			if r.Name == name {
				return &r
			}
		}
		return nil
	}

	// CNPG 1.31 added password generation to DatabaseRole; 1.30 has the
	// resource without it.
	crd := &unstructured.Unstructured{}
	crd.SetAPIVersion("apiextensions.k8s.io/v1")
	crd.SetKind("CustomResourceDefinition")
	if err := c.Get(ctx, types.NamespacedName{Name: "databaseroles.postgresql.cnpg.io"}, crd); err != nil {
		t.Fatal(err)
	}
	canGenerate := strings.Contains(mustJSON(t, crd.Object["spec"]), `"password":{`)

	t.Run("role create dry run writes nothing", func(t *testing.T) {
		out, errOut, err := run(t, append(k, "role", "create", "orders_app", "--cluster", "pg-main", "--login", "--dry-run", "-o", "yaml")...)
		if !canGenerate {
			if err == nil || !strings.Contains(err.Error(), "cannot generate role passwords") {
				t.Fatalf("want advice about password generation, got %v", err)
			}
			return
		}
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		var m struct {
			Kind string
			Spec struct {
				Name     string
				Login    bool
				Password struct{ Mode string }
			}
		}
		if err := yaml.Unmarshal([]byte(out), &m); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if m.Kind != "DatabaseRole" || m.Spec.Name != "orders_app" || !m.Spec.Login || m.Spec.Password.Mode != "generate" {
			t.Fatalf("manifest:\n%s", out)
		}
		if _, err := getRole("pg-main-orders-app"); !apierrors.IsNotFound(err) {
			t.Fatalf("dry run created the role: %v", err)
		}
	})

	t.Run("role create as DatabaseRole", func(t *testing.T) {
		args := append(k, "role", "create", "orders_app", "-c", "pg-main", "--login", "--in-role", "readers")
		if !canGenerate {
			args = append(args, "--password-secret", "orders-app-pg")
		}
		out, errOut, err := run(t, args...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		t.Logf("\n%s%s", out, errOut)
		r, err := getRole("pg-main-orders-app")
		if err != nil {
			t.Fatal(err)
		}
		if r.Spec.Name != "orders_app" || r.Spec.ClusterRef.Name != "pg-main" || len(r.Spec.InRoles) != 1 {
			t.Fatalf("spec = %+v", r.Spec)
		}
		if canGenerate && (r.Spec.Password == nil || r.Spec.Password.Mode != cnpgv1.PasswordModeGenerate) {
			t.Fatalf("spec = %+v", r.Spec)
		}
		if _, _, err := run(t, append(k, "role", "create", "orders_app", "-c", "pg-main")...); err == nil || !strings.Contains(err.Error(), "already declared") {
			t.Fatalf("second create: %v", err)
		}
	})

	t.Run("role create in cluster spec", func(t *testing.T) {
		_, errOut, err := run(t, append(k, "role", "create", "etl", "-c", "pg-main", "--login", "--in-cluster-spec", "--password-secret", "etl-pg")...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		r := managed("etl")
		if r == nil || r.PasswordSecret == nil || r.PasswordSecret.Name != "etl-pg" || !r.Login {
			t.Fatalf("etl = %+v", r)
		}
		if managed("legacy") == nil {
			t.Fatal("existing managed role was lost")
		}
	})

	t.Run("reserved role names are refused", func(t *testing.T) {
		if _, _, err := run(t, append(k, "role", "create", "pg_monitor_x", "-c", "pg-main")...); err == nil {
			t.Fatal("expected an error")
		}
	})

	t.Run("role list shows both kinds", func(t *testing.T) {
		out, _, err := run(t, append(k, "role", "list", "-c", "pg-main", "-o", "json")...)
		if err != nil {
			t.Fatal(err)
		}
		var rows []struct{ Name, Via, Status string }
		if err := json.Unmarshal([]byte(out), &rows); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		got := map[string]string{}
		for _, r := range rows {
			got[r.Name] = r.Via
		}
		if got["orders_app"] != "DatabaseRole" || got["etl"] != "Cluster" || got["legacy"] != "Cluster" {
			t.Fatalf("rows = %+v", rows)
		}
	})

	t.Run("database create", func(t *testing.T) {
		_, errOut, err := run(t, append(k, "database", "create", "orders", "-c", "pg-main", "--owner", "orders_app", "--extension", "pg_stat_statements", "--schema", "sales")...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		d, err := getDB("pg-main-orders")
		if err != nil {
			t.Fatal(err)
		}
		if d.Spec.Name != "orders" || d.Spec.Owner != "orders_app" || d.Spec.ReclaimPolicy != cnpgv1.DatabaseReclaimRetain || len(d.Spec.Extensions) != 1 || len(d.Spec.Schemas) != 1 {
			t.Fatalf("spec = %+v", d.Spec)
		}
		out, _, err := run(t, append(k, "database", "list")...)
		if err != nil || !strings.Contains(out, "orders_app") || !strings.Contains(out, "pg_stat_statements") {
			t.Fatalf("list: %v\n%s", err, out)
		}
	})

	t.Run("database create warns about an undeclared owner", func(t *testing.T) {
		out, _, err := run(t, append(k, "database", "create", "ghost", "-c", "pg-main", "--owner", "nobody", "--dry-run")...)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, `role "nobody" is not declared`) {
			t.Fatalf("output:\n%s", out)
		}
	})

	t.Run("role drop warns when it owns a database", func(t *testing.T) {
		out, _, err := run(t, append(k, "role", "drop", "orders_app", "-c", "pg-main", "--dry-run")...)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "owns declared database(s) orders") {
			t.Fatalf("output:\n%s", out)
		}
	})

	t.Run("database drop needs the typed name", func(t *testing.T) {
		_, _, err := runWithInput(t, "nope\n", append(k, "database", "drop", "orders", "-c", "pg-main")...)
		if err == nil || !strings.Contains(err.Error(), "not confirmed") {
			t.Fatalf("err = %v", err)
		}
		d, err := getDB("pg-main-orders")
		if err != nil {
			t.Fatalf("unconfirmed drop removed the database: %v", err)
		}
		if d.Spec.ReclaimPolicy != cnpgv1.DatabaseReclaimRetain {
			t.Fatal("unconfirmed drop changed the reclaim policy")
		}
	})

	t.Run("database drop", func(t *testing.T) {
		out, errOut, err := runWithInput(t, "orders\n", append(k, "database", "drop", "orders", "-c", "pg-main")...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		t.Logf("\n%s%s", out, errOut)
		if !strings.Contains(out, "set databaseReclaimPolicy: delete") {
			t.Fatalf("plan:\n%s", out)
		}
		if _, err := getDB("pg-main-orders"); !apierrors.IsNotFound(err) {
			t.Fatalf("database resource still there: %v", err)
		}
	})

	t.Run("role drop DatabaseRole", func(t *testing.T) {
		_, errOut, err := run(t, append(k, "role", "drop", "orders_app", "-c", "pg-main", "--yes")...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		if _, err := getRole("pg-main-orders-app"); !apierrors.IsNotFound(err) {
			t.Fatalf("DatabaseRole still there: %v", err)
		}
	})

	t.Run("role drop in cluster spec sets ensure absent", func(t *testing.T) {
		_, errOut, err := runWithInput(t, "etl\n", append(k, "role", "drop", "etl", "-c", "pg-main")...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		if r := managed("etl"); r == nil || r.Ensure != cnpgv1.EnsureAbsent {
			t.Fatalf("etl = %+v", r)
		}
	})

	t.Run("role drop --keep removes the entry", func(t *testing.T) {
		_, errOut, err := run(t, append(k, "role", "drop", "legacy", "-c", "pg-main", "--keep", "--yes")...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		if managed("legacy") != nil || managed("etl") == nil {
			t.Fatal("--keep removed the wrong entry")
		}
	})
}
