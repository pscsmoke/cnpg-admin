package console

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"github.com/jackc/pgx/v5/pgconn"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/database"
	"github.com/pscsmoke/cnpg-admin/internal/core/support"
)

// operatorPod makes FindOperator answer with a version.
func operatorPod(version string) *corev1.Pod {
	p := pod("pg-1", true)
	p.Annotations = map[string]string{support.OperatorVersionAnnotation: version}
	return p
}

func db(name string, connect ...cnpgv1.UsageSpec) *cnpgv1.Database {
	d := &cnpgv1.Database{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-" + name}}
	d.Spec.ClusterRef.Name, d.Spec.Name, d.Spec.Owner = "pg", name, "app"
	if len(connect) > 0 {
		d.Spec.Permissions = &cnpgv1.DatabasePermissionsSpec{Connect: connect}
	}
	return d
}

func keyOf(name string) types.NamespacedName {
	return types.NamespacedName{Namespace: "db", Name: name}
}

// grants returns the verb per database the plan lets the role connect to.
func grants(t *testing.T, p *change.Plan) map[string]change.Verb {
	t.Helper()
	out := map[string]change.Verb{}
	for _, s := range p.Steps {
		d, ok := s.Object.(*cnpgv1.Database)
		if !ok {
			continue
		}
		c := d.Spec.Permissions.Connect
		if last := c[len(c)-1]; last.Name != DefaultRole || last.Type != cnpgv1.GrantUsageSpecType {
			t.Fatalf("%s: connect = %+v", d.Name, c)
		}
		out[d.Spec.Name] = s.Verb
	}
	return out
}

func TestSetupPlanGrantsConnect(t *testing.T) {
	ctx := context.Background()
	other := cnpgv1.UsageSpec{Name: "etl"}

	// 1.31: existing databases are patched, the application database declared.
	c := build(t, operatorPod("1.31.0"), db("orders"), db("sales", other))
	p, err := SetupPlan(ctx, c, "db", "pg")
	if err != nil {
		t.Fatal(err)
	}
	g := grants(t, p)
	if len(g) != 3 || g["orders"] != change.Patch || g["sales"] != change.Patch || g["app"] != change.Create {
		t.Fatalf("grants = %v", g)
	}
	for _, s := range p.Steps {
		if d, ok := s.Object.(*cnpgv1.Database); ok && d.Spec.Name == "app" && (d.Spec.ReclaimPolicy != cnpgv1.DatabaseReclaimRetain || d.Spec.Owner != "app") {
			t.Fatalf("app = %+v", d.Spec)
		}
	}

	// Older operators reject the field and do not need it.
	p, err = SetupPlan(ctx, build(t, operatorPod("1.30.3"), db("orders")), "db", "pg")
	if err != nil || len(grants(t, p)) != 0 {
		t.Fatalf("1.30: %+v %v", p, err)
	}

	// Unknown version: say so rather than guess.
	p, err = SetupPlan(ctx, build(t, db("orders")), "db", "pg")
	if err != nil || len(grants(t, p)) != 0 || !strings.Contains(strings.Join(p.Warnings, "\n"), "database grant") {
		t.Fatalf("unknown: %+v %v", p, err)
	}
}

func TestSetupPlanAgain(t *testing.T) {
	ctx := context.Background()
	grant := cnpgv1.UsageSpec{Name: DefaultRole}
	revoke := cnpgv1.UsageSpec{Name: DefaultRole, Type: cnpgv1.RevokeUsageSpecType}
	setUp := func(dbs ...*cnpgv1.Database) (*change.Plan, error) {
		c := build(t, operatorPod("1.31.0"), secret())
		var cl cnpgv1.Cluster
		if err := c.Get(ctx, keyOf("pg"), &cl); err != nil {
			t.Fatal(err)
		}
		cl.Spec.Managed = &cnpgv1.ManagedConfiguration{Roles: []cnpgv1.RoleConfiguration{{Name: DefaultRole}}}
		if err := c.Update(ctx, &cl); err != nil {
			t.Fatal(err)
		}
		for _, d := range dbs {
			if err := c.Create(ctx, d); err != nil {
				t.Fatal(err)
			}
		}
		if len(dbs) == 0 {
			// A database made after setup gets the grant from the start.
			return database.PlanCreate(ctx, c, database.CreateRequest{Namespace: "db", Cluster: "pg", Name: "late", Owner: "app"})
		}
		return SetupPlan(ctx, c, "db", "pg")
	}

	// Set up before the fix: only the missing grants are planned, and a
	// deliberate revoke is kept.
	p, err := setUp(db("app", grant), db("orders"), db("private", revoke))
	if err != nil {
		t.Fatal(err)
	}
	if g := grants(t, p); len(p.Steps) != 1 || g["orders"] != change.Patch {
		t.Fatalf("steps = %+v", p.Steps)
	}
	if !strings.Contains(strings.Join(p.Warnings, "\n"), "pg-private revokes") {
		t.Fatalf("warnings = %v", p.Warnings)
	}

	if _, err := setUp(db("app", grant)); err == nil || !strings.Contains(err.Error(), "already set up") {
		t.Fatalf("nothing missing: %v", err)
	}
	if p, err = setUp(); err != nil || grants(t, p)["late"] != change.Create {
		t.Fatalf("late: %+v %v", p, err)
	}
}

func TestFriendlyConnect(t *testing.T) {
	err := friendly(&pgconn.PgError{Code: "42501", Message: `permission denied for database "app"`, Detail: "User does not have CONNECT privilege."})
	if !strings.Contains(err.Error(), "console-setup") {
		t.Fatal(err)
	}
}
