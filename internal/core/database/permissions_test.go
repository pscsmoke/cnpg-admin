package database

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestPlanPermissions(t *testing.T) {
	ctx := context.Background()
	d := db("pg-orders", "orders", "")
	d.Spec.Schemas = []cnpgv1.SchemaSpec{{DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: "sales", Ensure: cnpgv1.EnsurePresent}}}
	c := newClient(t, cluster(), d)

	p, err := PlanPermissions(ctx, c, PermissionRequest{Namespace: "db", Cluster: "pg", Database: "orders", Privileges: []string{"CONNECT", "temporary"}, Roles: []string{"orders_app"}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Destructive || len(p.Diff) != 2 || p.Action != "database.grant" {
		t.Fatalf("plan = %+v", p)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	// Revoke from public; revoke on a schema.
	p, err = PlanPermissions(ctx, c, PermissionRequest{Namespace: "db", Cluster: "pg", Database: "orders", Privileges: []string{"connect"}, Roles: []string{"PUBLIC", "orders_app"}, Revoke: true})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || p.Confirm != "orders" || len(p.Diff) != 2 || p.Diff[1].From != "grant" {
		t.Fatalf("plan = %+v", p)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	p, err = PlanPermissions(ctx, c, PermissionRequest{Namespace: "db", Cluster: "pg", Database: "orders", Schema: "sales", Privileges: []string{"usage", "create"}, Roles: []string{"reporting"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "reporting is not declared") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var got cnpgv1.Database
	_ = c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-orders"}, &got)
	var gs []string
	for _, g := range Grants(&got) {
		gs = append(gs, g.Schema+"/"+g.Privilege+"/"+g.Role+"/"+g.Type)
	}
	want := "/connect/orders_app/revoke,/connect/public/revoke,/temporary/orders_app/grant,sales/usage/reporting/grant,sales/create/reporting/grant"
	if strings.Join(gs, ",") != want {
		t.Fatalf("grants = %v", gs)
	}

	for name, tc := range map[string]struct {
		req  PermissionRequest
		want string
	}{
		"same":       {PermissionRequest{Database: "orders", Privileges: []string{"temporary"}, Roles: []string{"orders_app"}}, "nothing to change"},
		"bad priv":   {PermissionRequest{Database: "orders", Privileges: []string{"usage"}, Roles: []string{"x"}}, "does not apply to a database"},
		"schema":     {PermissionRequest{Database: "orders", Schema: "nope", Privileges: []string{"usage"}, Roles: []string{"x"}}, "not declared"},
		"no roles":   {PermissionRequest{Database: "orders", Privileges: []string{"connect"}}, "at least one role"},
		"no db":      {PermissionRequest{Database: "nope", Privileges: []string{"connect"}, Roles: []string{"x"}}, "no Database resource"},
		"bad schema": {PermissionRequest{Database: "orders", Schema: "sales", Privileges: []string{"temporary"}, Roles: []string{"x"}}, "does not apply to a schema"},
	} {
		tc.req.Namespace, tc.req.Cluster = "db", "pg"
		if _, err := PlanPermissions(ctx, c, tc.req); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
