package otel

import (
	"context"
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

func fakeClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
}

func env(l []corev1.EnvVar) map[string]string {
	m := map[string]string{}
	for _, e := range l {
		m[e.Name] = e.Value
		if e.ValueFrom != nil {
			m[e.Name] = "ref:" + e.ValueFrom.FieldRef.FieldPath
		}
	}
	return m
}

func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		s    Settings
		want string
	}{
		{Settings{}, "endpoint"},
		{Settings{Endpoint: "otel:4317"}, "not an http"},
		{Settings{Endpoint: "https://otel:4317", Protocol: "udp"}, "protocol"},
		{Settings{Endpoint: "https://otel:4318", Insecure: true}, "only applies to gRPC"},
		{Settings{Endpoint: "http://otel:4318", CASecret: "ca"}, "CA only applies"},
		{Settings{Endpoint: "https://otel:4318", HeadersSecret: "Bad_Name"}, "secret"},
	} {
		_, err := tc.s.Check()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: err = %v, want %q", tc.s, err, tc.want)
		}
	}
	s := Settings{Endpoint: "https://otel:4317"}
	warn, err := s.Check()
	if err != nil || s.Protocol != ProtocolHTTP || !strings.Contains(strings.Join(warn, " "), "4317 is the usual OTLP/gRPC") {
		t.Fatalf("protocol %q warn %v err %v", s.Protocol, warn, err)
	}
}

func TestClusterSetAndOff(t *testing.T) {
	ctx := context.Background()
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{
			Instances: 3,
			Env:       []corev1.EnvVar{{Name: "TZ", Value: "UTC"}, {Name: "OTEL_TRACES_SAMPLER", Value: "always_off"}},
			EnvFrom:   []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "mine"}}}},
		},
	}
	c := fakeClient(t, cl)

	_, err := Plan(ctx, c, Request{Namespace: "db", Name: "pg", Off: true})
	if err == nil {
		t.Fatal("removed settings that are not there")
	}
	p, err := Plan(ctx, c, Request{Namespace: "db", Name: "pg", Settings: &Settings{
		Endpoint: "https://otel.obs.svc:4317", Protocol: "grpc", HeadersSecret: "otel-auth", CASecret: "otel-ca",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "Secret otel-auth does not exist") {
		t.Errorf("warnings = %v", p.Warnings)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	e := env(got.Spec.Env)
	if e["TZ"] != "UTC" || e["OTEL_TRACES_SAMPLER"] != "always_off" || e[EnvEndpoint] != "https://otel.obs.svc:4317" ||
		e[EnvProtocol] != "grpc" || e[EnvCertificate] != CAPath || e[EnvService] != "$(CLUSTER_NAME)" ||
		e[EnvResource] != "k8s.pod.name=$(POD_NAME),k8s.namespace.name=$(NAMESPACE)" {
		t.Fatalf("env = %v", e)
	}
	if len(got.Spec.EnvFrom) != 2 || got.Spec.EnvFrom[1].SecretRef.Name != "otel-auth" {
		t.Fatalf("envFrom = %+v", got.Spec.EnvFrom)
	}
	if clusterCA(&got.Spec) != "otel-ca" || got.Annotations[AnnotationHeaders] != "otel-auth" {
		t.Fatalf("ca %q annotations %v", clusterCA(&got.Spec), got.Annotations)
	}
	sh, err := Get(ctx, c, KindCluster, "db", "pg")
	if err != nil || !sh.Status.Enabled || sh.Status.HeadersSecret != "otel-auth" || sh.Status.CASecret != "otel-ca" || len(sh.Status.Other) != 1 {
		t.Fatalf("show = %+v, %v", sh, err)
	}

	// Same settings again: nothing to do.
	_, err = Plan(ctx, c, Request{Namespace: "db", Name: "pg", Settings: &Settings{
		Endpoint: "https://otel.obs.svc:4317", Protocol: "grpc", HeadersSecret: "otel-auth", CASecret: "otel-ca",
	}})
	if err == nil || !strings.Contains(err.Error(), "already has") {
		t.Fatalf("err = %v", err)
	}

	p, err = Plan(ctx, c, Request{Namespace: "db", Name: "pg", Off: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	got = cnpgv1.Cluster{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	e = env(got.Spec.Env)
	if len(e) != 2 || len(got.Spec.EnvFrom) != 1 || got.Spec.ProjectedVolumeTemplate != nil || got.Annotations[AnnotationHeaders] != "" {
		t.Fatalf("after off: env %v envFrom %+v pv %+v", e, got.Spec.EnvFrom, got.Spec.ProjectedVolumeTemplate)
	}
}

func TestPooler(t *testing.T) {
	ctx := context.Background()
	pl := &cnpgv1.Pooler{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-rw"},
		Spec:       cnpgv1.PoolerSpec{Cluster: cnpgv1.LocalObjectReference{Name: "pg"}, Type: "rw"},
	}
	c := fakeClient(t, pl)
	p, err := Plan(ctx, c, Request{Kind: KindPooler, Namespace: "db", Name: "pg-rw", Settings: &Settings{Endpoint: "https://otel:4318", CASecret: "otel-ca"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var got cnpgv1.Pooler
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-rw"}, &got); err != nil {
		t.Fatal(err)
	}
	ctr := poolerContainer(&got)
	if ctr == nil {
		t.Fatal("no pgbouncer container")
	}
	e := env(ctr.Env)
	if e[EnvPodName] != "ref:metadata.name" || e[EnvService] != "pg-rw" || e[EnvResource] != "k8s.pod.name=$(K8S_POD_NAME),k8s.namespace.name=$(K8S_NAMESPACE_NAME)" {
		t.Fatalf("env = %v", e)
	}
	if poolerCA(&got) != "otel-ca" || len(ctr.VolumeMounts) != 1 || ctr.VolumeMounts[0].MountPath != "/projected/otel" {
		t.Fatalf("ca = %q mounts %+v", poolerCA(&got), ctr.VolumeMounts)
	}
}
