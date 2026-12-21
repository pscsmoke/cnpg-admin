package role

import (
	"context"
	"errors"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func newClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&cnpgv1.Cluster{}).Build()
}

func cluster() *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{Managed: &cnpgv1.ManagedConfiguration{Roles: []cnpgv1.RoleConfiguration{
			{Name: "legacy", Login: true, Ensure: cnpgv1.EnsurePresent},
			{Name: "old", Ensure: cnpgv1.EnsureAbsent},
			{Name: "broken", Login: true},
		}}},
		Status: cnpgv1.ClusterStatus{ManagedRolesStatus: cnpgv1.ManagedRoles{
			ByStatus:        map[cnpgv1.RoleStatus][]string{cnpgv1.RoleStatusReconciled: {"legacy"}},
			CannotReconcile: map[string][]string{"broken": {"owns objects"}},
		}},
	}
}

func dbRole(name, pgName string) *cnpgv1.DatabaseRole {
	return &cnpgv1.DatabaseRole{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name},
		Spec: cnpgv1.DatabaseRoleSpec{
			RoleConfiguration: cnpgv1.RoleConfiguration{Name: pgName, Login: true},
			ClusterRef:        corev1.LocalObjectReference{Name: "pg"},
			Password:          &cnpgv1.PasswordConfiguration{Mode: cnpgv1.PasswordModeGenerate},
		},
	}
}

func TestList(t *testing.T) {
	c := newClient(t, cluster(), dbRole("pg-app", "app"))
	got, err := List(context.Background(), c, ListOptions{Namespace: "db"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"app": StatusPending, "broken": StatusFailed, "legacy": StatusApplied, "old": StatusAbsent}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for _, s := range got {
		if want[s.Name] != s.Status {
			t.Errorf("%s status = %s, want %s", s.Name, s.Status, want[s.Name])
		}
	}
	if got[0].Name != "app" || got[0].Via != ViaDatabaseRole || got[0].Password != "generated, secret pg-app-password" {
		t.Fatalf("app = %+v", got[0])
	}
}

func TestPlanCreate(t *testing.T) {
	ctx := context.Background()
	c := newClient(t, cluster(), dbRole("pg-app", "app"))
	limit := int64(5)

	p, err := PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg", Name: "alice", Login: true, InRoles: []string{"readers"}, ConnectionLimit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	d := p.Steps[0].Object.(*cnpgv1.DatabaseRole)
	if d.Name != "pg-alice" || d.Spec.Password == nil || d.Spec.Password.Mode != cnpgv1.PasswordModeGenerate || d.Spec.ConnectionLimit != 5 || d.Spec.Ensure != "" {
		t.Fatalf("role = %+v", d.Spec)
	}
	// The explanation only rewrites the error an older CNPG gives.
	if err := p.Explain(errors.New(`unknown field "spec.password"`)); !strings.Contains(err.Error(), "--password-secret") {
		t.Fatalf("explain = %v", err)
	}

	// A group role gets no password.
	p, err = PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg", Name: "readers"})
	if err != nil || p.Steps[0].Object.(*cnpgv1.DatabaseRole).Spec.Password != nil || p.Explain != nil {
		t.Fatalf("plan = %+v, err %v", p, err)
	}

	// Re-declaring an absent managed role in the spec replaces its entry.
	p, err = PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg", Name: "old", InClusterSpec: true, Login: true, PasswordSecret: "old-pg"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &cl); err != nil {
		t.Fatal(err)
	}
	if n := len(cl.Spec.Managed.Roles); n != 3 || cl.Spec.Managed.Roles[1].Ensure != cnpgv1.EnsurePresent || !cl.Spec.Managed.Roles[1].Login {
		t.Fatalf("roles = %+v", cl.Spec.Managed.Roles)
	}
	if !strings.Contains(strings.Join(p.Warnings, "\n"), "does not exist yet") {
		t.Fatalf("warnings = %v", p.Warnings)
	}

	zero := int64(0)
	for name, req := range map[string]CreateRequest{
		"postgres":          {Name: "postgres"},
		"cnpg prefix":       {Name: "cnpg_x"},
		"in spec already":   {Name: "legacy"},
		"in spec as CR":     {Name: "legacy", InClusterSpec: true},
		"DatabaseRole dup":  {Name: "app"},
		"two passwords":     {Name: "z", GeneratePassword: true, NoPassword: true},
		"generate in spec":  {Name: "z", InClusterSpec: true, GeneratePassword: true},
		"member of itself":  {Name: "z", InRoles: []string{"z"}},
		"zero conn limit":   {Name: "z", ConnectionLimit: &zero},
		"bad valid-until":   {Name: "z", ValidUntil: "tomorrow"},
		"resource for spec": {Name: "z", InClusterSpec: true, ResourceName: "x"},
	} {
		req.Namespace, req.Cluster = "db", "pg"
		if _, err := PlanCreate(ctx, c, req); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestPlanDrop(t *testing.T) {
	ctx := context.Background()
	owned := &cnpgv1.Database{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-orders"},
		Spec:       cnpgv1.DatabaseSpec{ClusterRef: corev1.LocalObjectReference{Name: "pg"}, Name: "orders", Owner: "app"},
	}
	c := newClient(t, cluster(), dbRole("pg-app", "app"), owned)

	p, err := PlanDrop(ctx, c, DropRequest{Namespace: "db", Cluster: "pg", Name: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || len(p.Steps) != 2 || p.Steps[0].Object.(*cnpgv1.DatabaseRole).Spec.ReclaimPolicy != cnpgv1.DatabaseRoleReclaimDelete {
		t.Fatalf("plan = %+v", p)
	}
	if !strings.Contains(strings.Join(p.Warnings, "\n"), "owns declared database(s) orders") {
		t.Fatalf("warnings = %v", p.Warnings)
	}

	p, err = PlanDrop(ctx, c, DropRequest{Namespace: "db", Cluster: "pg", Name: "legacy"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var cl cnpgv1.Cluster
	_ = c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &cl)
	if cl.Spec.Managed.Roles[0].Ensure != cnpgv1.EnsureAbsent {
		t.Fatalf("roles = %+v", cl.Spec.Managed.Roles)
	}
	if _, err := PlanDrop(ctx, c, DropRequest{Namespace: "db", Cluster: "pg", Name: "legacy"}); err == nil {
		t.Fatal("dropping an absent role again should say so")
	}

	p, err = PlanDrop(ctx, c, DropRequest{Namespace: "db", Cluster: "pg", Name: "old", Keep: true})
	if err != nil || p.Destructive {
		t.Fatalf("plan = %+v, err %v", p, err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	_ = c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &cl)
	if len(cl.Spec.Managed.Roles) != 2 || cl.Spec.Managed.Roles[1].Name != "broken" {
		t.Fatalf("roles = %+v", cl.Spec.Managed.Roles)
	}
	if _, err := PlanDrop(ctx, c, DropRequest{Namespace: "db", Cluster: "pg", Name: "nobody"}); err == nil {
		t.Fatal("expected not declared")
	}
}

func TestPlanCreateClientCert(t *testing.T) {
	c := newClient(t, cluster())
	ctx := context.Background()
	p, err := PlanCreate(ctx, c, CreateRequest{Namespace: "db", Cluster: "pg", Name: "alice", Login: true, ClientCert: true})
	if err != nil {
		t.Fatal(err)
	}
	d := p.Steps[0].Object.(*cnpgv1.DatabaseRole)
	if d.Spec.ClientCertificate == nil || !*d.Spec.ClientCertificate.Enabled {
		t.Fatalf("clientCertificate not set: %+v", d.Spec)
	}
	if err := p.Explain(errors.New(`unknown field "spec.clientCertificate"`)); !strings.Contains(err.Error(), "1.31") {
		t.Errorf("explain: %v", err)
	}
	if err := p.Explain(errors.New(`unknown field "spec.password"`)); !strings.Contains(err.Error(), "generate role passwords") {
		t.Errorf("explain password: %v", err)
	}
	for _, bad := range []CreateRequest{
		{Namespace: "db", Cluster: "pg", Name: "bob", ClientCert: true},
		{Namespace: "db", Cluster: "pg", Name: "bob", Login: true, ClientCert: true, InClusterSpec: true, PasswordSecret: "x"},
	} {
		if _, err := PlanCreate(ctx, c, bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}
