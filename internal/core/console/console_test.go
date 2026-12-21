package console

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func pod(name string, ready bool) *corev1.Pod {
	st := corev1.ConditionFalse
	if ready {
		st = corev1.ConditionTrue
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, Labels: map[string]string{"cnpg.io/cluster": "pg"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "postgres"}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: st}}},
	}
}

func build(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"}, Status: cnpgv1.ClusterStatus{CurrentPrimary: "pg-1"}}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(append([]client.Object{cl}, objs...)...).Build()
}

func secret() *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: SecretName("pg")}, Type: corev1.SecretTypeBasicAuth,
		Data: map[string][]byte{"username": []byte(DefaultRole), "password": []byte("pw")}}
}

func TestSetupPlan(t *testing.T) {
	c := build(t)
	p, err := SetupPlan(context.Background(), c, "db", "pg")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 2 || p.Steps[0].Kind != "Secret" || p.Manifests != nil || p.Action != "console.setup" {
		t.Fatalf("plan = %+v", p)
	}
	s := p.Steps[0].Object.(*corev1.Secret)
	if len(s.StringData["password"]) < 30 || s.StringData["username"] != DefaultRole {
		t.Fatalf("secret = %+v", s.StringData)
	}
	cl := p.Steps[1].Object.(*cnpgv1.Cluster)
	r := cl.Spec.Managed.Roles[0]
	if r.Name != DefaultRole || !r.Login || r.Superuser || r.PasswordSecret.Name != s.Name || strings.Join(r.InRoles, ",") != "pg_read_all_data,pg_read_all_stats" {
		t.Fatalf("role = %+v", r)
	}
	for _, w := range p.Warnings {
		if strings.Contains(w, "does not exist yet") {
			t.Fatalf("stale warning %q", w)
		}
	}

	// An existing Secret is reused.
	p, err = SetupPlan(context.Background(), build(t, secret()), "db", "pg")
	if err != nil || len(p.Steps) != 1 {
		t.Fatalf("with secret: %+v %v", p, err)
	}
}

func TestResolve(t *testing.T) {
	ctx := context.Background()
	req := Request{Namespace: "db", Cluster: "pg", Database: "app", SQL: "select 1"}
	if _, err := Resolve(ctx, build(t, pod("pg-1", true)), req); err == nil || !strings.Contains(err.Error(), "console-setup") {
		t.Fatalf("no secret: %v", err)
	}
	c := build(t, secret(), pod("pg-1", true), pod("pg-2", false), pod("pg-3", true))
	tg, err := Resolve(ctx, c, req)
	if err != nil || tg.Pod != "pg-3" || tg.Primary || tg.Password != "pw" {
		t.Fatalf("replica first: %+v %v", tg, err)
	}
	tg, err = Resolve(ctx, build(t, secret(), pod("pg-1", true)), req)
	if err != nil || tg.Pod != "pg-1" || !tg.Primary {
		t.Fatalf("primary only: %+v %v", tg, err)
	}
	req.Instance = "pg-2"
	if _, err := Resolve(ctx, c, req); err == nil {
		t.Fatal("unready instance accepted")
	}
}

func TestCheck(t *testing.T) {
	r := Request{Namespace: "db", Cluster: "pg", Database: "app", SQL: "  select 1 "}
	if err := r.Check(); err != nil || r.SQL != "select 1" || r.MaxRows != DefaultMaxRows || r.Timeout != DefaultTimeout {
		t.Fatalf("%+v %v", r, err)
	}
	r.MaxRows = MaxRows + 1
	if r.Check() == nil {
		t.Fatal("too many rows accepted")
	}
	if (&Request{Namespace: "db", Cluster: "pg", SQL: "x"}).Check() == nil {
		t.Fatal("no database accepted")
	}
}
