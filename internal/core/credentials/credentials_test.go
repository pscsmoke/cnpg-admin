package credentials

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func TestGet(t *testing.T) {
	ctx := context.Background()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	pw := "s3cr/t+pw"
	secret := func(name string, data map[string]string) *corev1.Secret {
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name}, Data: map[string][]byte{}}
		for k, v := range data {
			sec.Data[k] = []byte(v)
		}
		return sec
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		&cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"}},
		&cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "su"}, Spec: cnpgv1.ClusterSpec{EnableSuperuserAccess: ptr.To(true)}},
		secret("pg-app", map[string]string{
			"username": "app", "password": pw, "host": "pg-rw", "port": "5432", "dbname": "app",
			"uri":      "postgresql://app:s3cr%2Ft+pw@pg-rw.db:5432/app",
			"jdbc-uri": "jdbc:postgresql://pg-rw.db:5432/app?password=s3cr%2Ft%2Bpw&user=app",
		}),
		secret("su-superuser", map[string]string{"username": "postgres", "password": pw}),
	).Build()

	m, err := Get(ctx, c, "db", "pg", App, false)
	if err != nil {
		t.Fatal(err)
	}
	if m.Revealed || m.Password != Mask || strings.Contains(m.URI, "s3cr") || strings.Contains(m.JDBCURI, "s3cr") || !strings.Contains(m.URI, "app:"+Mask+"@pg-rw") {
		t.Fatalf("masked = %+v", m)
	}
	r, err := Get(ctx, c, "db", "pg", App, true)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Revealed || r.Password != pw || r.Database != "app" {
		t.Fatalf("revealed = %+v", r)
	}
	if _, err := Get(ctx, c, "db", "pg", Superuser, true); err == nil || !strings.Contains(err.Error(), "superuser access is off") {
		t.Fatalf("err = %v", err)
	}
	su, err := Get(ctx, c, "db", "su", Superuser, false)
	if err != nil {
		t.Fatal(err)
	}
	if su.Username != "postgres" || su.Password != Mask || su.Host != "su-rw" || su.Port != "5432" {
		t.Fatalf("superuser = %+v", su)
	}
}
