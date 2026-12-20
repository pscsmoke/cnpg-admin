package support

import (
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

var now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func TestPostgresStatus(t *testing.T) {
	for _, tc := range []struct {
		version string
		level   Level
		text    string
	}{
		{"18.7", OK, "supported until 2030-11-14"},
		{"18", OK, "supported"},
		{"17.2", Warning, "behind the latest patch release 17.12"},
		{"15.20", OK, "until 2027-11-11"},
		{"14.25", Critical, "reached end of life on 2026-11-12"},
		{"9.6", Critical, "long past end of life"},
		{"20.1", Unknown, "newer than this build's release table"},
		{"", Unknown, "not known"},
	} {
		st := PostgresStatus(tc.version, now)
		if st.Level != tc.level || !strings.Contains(st.Text, tc.text) {
			t.Errorf("PostgresStatus(%q) = %s %q", tc.version, st.Level, st.Text)
		}
	}
	// 15 gets a warning once within 90 days of its end of life.
	if st := PostgresStatus("15.20", time.Date(2027, 9, 1, 0, 0, 0, 0, time.UTC)); st.Level != Warning || !strings.Contains(st.Text, "reaches end of life on 2027-11-11") {
		t.Errorf("15 near EOL = %s %q", st.Level, st.Text)
	}
}

func TestOperatorStatus(t *testing.T) {
	for _, tc := range []struct {
		version string
		level   Level
	}{
		{"1.31.0", OK},
		{"v1.30.3", Warning}, // EOL 2027-03-10 is within 90 days
		{"1.29.3", Critical},
		{"1.30.1", Warning},
		{"1.32.0", Unknown},
		{"1.20.6", Critical},
	} {
		if st := OperatorStatus(tc.version, now); st.Level != tc.level {
			t.Errorf("OperatorStatus(%q) = %s %q", tc.version, st.Level, st.Text)
		}
	}
}

func TestImageTagAndPostgresVersion(t *testing.T) {
	for in, want := range map[string]string{
		"ghcr.io/cloudnative-pg/postgresql:17.2-bookworm": "17.2-bookworm",
		"registry:5000/postgresql:16.4@sha256:abc":        "16.4",
		"registry:5000/postgresql@sha256:abc":             "",
		"ghcr.io/cloudnative-pg/cloudnative-pg:1.30.2":    "1.30.2",
	} {
		if got := ImageTag(in); got != want {
			t.Errorf("ImageTag(%q) = %q, want %q", in, got, want)
		}
	}
	cl := &cnpgv1.Cluster{Status: cnpgv1.ClusterStatus{Image: "ghcr.io/cloudnative-pg/postgresql:17.5-standard-trixie"}}
	if v, m := PostgresVersion(cl); v != "17.5" || m != 17 {
		t.Errorf("version = %q %d", v, m)
	}
	cl = &cnpgv1.Cluster{Status: cnpgv1.ClusterStatus{Image: "my/pg@sha256:abc", PGDataImageInfo: &cnpgv1.ImageInfo{MajorVersion: 16}}}
	if v, m := PostgresVersion(cl); v != "16" || m != 16 {
		t.Errorf("digest-only version = %q %d", v, m)
	}
}

func TestCertificates(t *testing.T) {
	soon := now.Add(3 * 24 * time.Hour).Format("2006-01-02 15:04:05 -0700 MST")
	later := now.Add(80 * 24 * time.Hour).Format("2006-01-02 15:04:05 -0700 MST")
	gone := now.Add(-time.Hour).Format(time.RFC3339)
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "pg"},
		Spec:       cnpgv1.ClusterSpec{Certificates: &cnpgv1.CertificatesConfiguration{ServerTLSSecret: "my-tls", ServerCASecret: "my-ca"}},
		Status: cnpgv1.ClusterStatus{Certificates: cnpgv1.CertificatesStatus{
			CertificatesConfiguration: cnpgv1.CertificatesConfiguration{ServerTLSSecret: "my-tls", ServerCASecret: "my-ca", ClientCASecret: "pg-ca", ReplicationTLSSecret: "pg-replication"},
			Expirations:               map[string]string{"my-tls": soon, "my-ca": gone, "pg-ca": later, "pg-replication": soon},
		}},
	}
	certs := Certificates(cl, now)
	if len(certs) != 4 || certs[0].Secret != "my-ca" || certs[0].Level != Critical || strings.HasSuffix(certs[0].Purpose, ", ") {
		t.Fatalf("certs = %+v", certs)
	}
	byName := map[string]Certificate{}
	for _, c := range certs {
		byName[c.Secret] = c
	}
	if c := byName["my-tls"]; c.Managed || c.Level != Critical || !strings.Contains(c.Text, "does not renew") {
		t.Errorf("user cert = %+v", c)
	}
	if c := byName["pg-replication"]; !c.Managed || c.Level != Warning || !strings.Contains(c.Text, "not renewed it yet") {
		t.Errorf("managed cert near expiry = %+v", c)
	}
	if c := byName["pg-ca"]; c.Level != OK {
		t.Errorf("managed cert = %+v", c)
	}
	r := CheckCluster(cl, nil, now)
	if r.CertLevel != Critical || r.Level != Critical || r.NextCertExpiry == nil {
		t.Errorf("report = %+v", r)
	}
}

func TestFindOperator(t *testing.T) {
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "cnpg-system", Name: "cnpg-controller-manager", Labels: map[string]string{"app.kubernetes.io/name": "cloudnative-pg"}},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{
			{Name: "manager", Image: "ghcr.io/cloudnative-pg/cloudnative-pg:1.31.0"},
		}}}},
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(dep).Build()
	op := FindOperator(context.Background(), c, "", now)
	if op.Version != "1.31.0" || op.Source != "deployment" || op.Status.Level != OK {
		t.Fatalf("op = %+v", op)
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-1",
		Labels: map[string]string{"cnpg.io/cluster": "pg"}, Annotations: map[string]string{OperatorVersionAnnotation: "1.29.1"}}}
	c = fake.NewClientBuilder().WithScheme(s).WithObjects(pod).Build()
	op = FindOperator(context.Background(), c, "db", now)
	if op.Version != "1.29.1" || op.Source != "pod annotation" || op.Status.Level != Critical {
		t.Fatalf("op from pod = %+v", op)
	}
	c = fake.NewClientBuilder().WithScheme(s).Build()
	if op = FindOperator(context.Background(), c, "db", now); op.Error == "" || op.Status.Level != Unknown {
		t.Fatalf("no operator = %+v", op)
	}
}
