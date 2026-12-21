package monitoring

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

func testClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
}

func pgCluster(ns, name string, tls bool, ttl time.Duration) *cnpgv1.Cluster {
	cl := &cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	cl.Spec.Monitoring = &cnpgv1.MonitoringConfiguration{TLSConfig: &cnpgv1.ClusterMonitoringTLSConfiguration{Enabled: tls}}
	if ttl > 0 {
		cl.Spec.Monitoring.MetricsQueriesTTL = &metav1.Duration{Duration: ttl}
	}
	cl.Status.InstanceNames = []string{name + "-2", name + "-1"}
	return cl
}

func read(t *testing.T, c client.Reader, ns string, names ...string) []Cluster {
	t.Helper()
	cs, err := ReadClusters(context.Background(), c, ns, names)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func find(t *testing.T, s *Setup, kind, ns, name string) *unstructured.Unstructured {
	t.Helper()
	for _, o := range s.Objects {
		if o.GetKind() == kind && o.GetNamespace() == ns && o.GetName() == name {
			return o
		}
	}
	t.Fatalf("no %s %s/%s in %d objects", kind, ns, name, len(s.Objects))
	return nil
}

func TestReadClusters(t *testing.T) {
	c := testClient(t, pgCluster("db", "b", true, 0), pgCluster("db", "a", false, time.Minute), pgCluster("other", "c", false, 0))
	cs := read(t, c, "db")
	if len(cs) != 2 || cs[0].Name != "a" || cs[1].Name != "b" {
		t.Fatalf("clusters: %+v", cs)
	}
	if !cs[1].TLS || cs[1].CASecret != "b-ca" || cs[1].ServerName != "b-rw" || cs[0].TTL != time.Minute {
		t.Fatalf("details: %+v", cs)
	}
	if cs[0].Instances[0] != "a-1" {
		t.Fatalf("instances not sorted: %v", cs[0].Instances)
	}
	if all := read(t, c, ""); len(all) != 3 {
		t.Fatalf("all namespaces: %d", len(all))
	}
	if _, err := ReadClusters(context.Background(), c, "empty", nil); err == nil {
		t.Fatal("no clusters should fail")
	}
}

func TestPodMonitor(t *testing.T) {
	c := testClient(t, pgCluster("db", "pg", false, 0), pgCluster("db", "secure", true, 0))
	s, err := Generate(Request{Namespace: "db", Target: PodMonitor, Labels: map[string]string{"release": "kps"}}, read(t, c, "db"))
	if err != nil {
		t.Fatal(err)
	}
	pm := find(t, s, "PodMonitor", "db", "pg-metrics")
	if pm.GetAPIVersion() != "monitoring.coreos.com/v1" || pm.GetLabels()["release"] != "kps" || pm.GetLabels()[ManagedByLabel] != ManagedBy {
		t.Fatalf("podmonitor: %v", pm.Object)
	}
	eps, _, _ := unstructured.NestedSlice(pm.Object, "spec", "podMetricsEndpoints")
	ep := eps[0].(map[string]any)
	if ep["port"] != "metrics" || ep["interval"] != "30s" || ep["scheme"] != nil {
		t.Fatalf("endpoint: %v", ep)
	}
	sec := find(t, s, "PodMonitor", "db", "secure-metrics")
	eps, _, _ = unstructured.NestedSlice(sec.Object, "spec", "podMetricsEndpoints")
	ep = eps[0].(map[string]any)
	ca, _, _ := unstructured.NestedString(ep, "tlsConfig", "ca", "secret", "name")
	if ep["scheme"] != "https" || ca != "secure-ca" {
		t.Fatalf("tls endpoint: %v", ep)
	}
	if len(s.Files) != 1 || !strings.Contains(s.Files[0].Content, "---\n") {
		t.Fatalf("files: %+v", s.Files)
	}
}

func TestAzurePodMonitor(t *testing.T) {
	c := testClient(t, pgCluster("db", "secure", true, 0))
	s, err := Generate(Request{Namespace: "db", Target: Azure}, read(t, c, "db"))
	if err != nil {
		t.Fatal(err)
	}
	pm := find(t, s, "PodMonitor", "db", "secure-metrics")
	if pm.GetAPIVersion() != "azmonitoring.coreos.com/v1" {
		t.Fatal(pm.GetAPIVersion())
	}
	y, _ := yaml.Marshal(pm.Object)
	for _, want := range []string{"targetLabel: namespace", "targetLabel: pod", "ama-metrics-mtls-secret", "key: db-secure-ca.crt"} {
		if !strings.Contains(string(y), want) {
			t.Errorf("missing %q in\n%s", want, y)
		}
	}
	if !strings.Contains(strings.Join(s.Notes, "\n"), "kubectl create secret generic ama-metrics-mtls-secret -n kube-system") {
		t.Errorf("notes: %v", s.Notes)
	}
}

func TestOTelAWS(t *testing.T) {
	c := testClient(t, pgCluster("db", "pg", false, 45*time.Second), pgCluster("db", "secure", true, 0))
	req := Request{
		Namespace:   "db",
		Target:      OTel,
		RemoteWrite: "https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1/api/v1/remote_write",
		RoleARN:     "arn:aws:iam::123456789012:role/otel",
		VolumeStats: true,
	}
	s, err := Generate(req, read(t, c, "db"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Interval != "45s" || s.QueryURL != "https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1" {
		t.Fatalf("interval %s, query %s", s.Interval, s.QueryURL)
	}
	sa := find(t, s, "ServiceAccount", DefaultCollectorNamespace, collectorName)
	if sa.GetAnnotations()["eks.amazonaws.com/role-arn"] != req.RoleARN {
		t.Fatal(sa.GetAnnotations())
	}
	find(t, s, "Role", "db", collectorName)
	find(t, s, "RoleBinding", "db", collectorName)
	find(t, s, "ClusterRole", "", collectorName+"-kubelet")
	cm := find(t, s, "ConfigMap", DefaultCollectorNamespace, collectorName)
	conf, _, _ := unstructured.NestedString(cm.Object, "data", "config.yaml")
	for _, want := range []string{"sigv4auth:", "region: eu-west-1", "authenticator: sigv4auth", "job_name: cloudnative-pg\n", "job_name: cloudnative-pg-db-secure", "server_name: secure-rw", "ca_file: /etc/cnpg-ca/db-secure/ca.crt", "/api/v1/nodes/$$1/proxy/metrics", "regex: db/pg\n", "kubelet_volume_stats_(used|capacity)_bytes"} {
		if !strings.Contains(conf, want) {
			t.Errorf("config is missing %q:\n%s", want, conf)
		}
	}
	dep := find(t, s, "Deployment", DefaultCollectorNamespace, collectorName)
	vols, _, _ := unstructured.NestedSlice(dep.Object, "spec", "template", "spec", "volumes")
	if len(vols) != 2 {
		t.Fatalf("volumes: %v", vols)
	}
	if os.Getenv("MONITORING_DUMP") != "" {
		t.Log(s.Files[0].Content)
	}
	if out := os.Getenv("MONITORING_OTEL_CONFIG"); out != "" {
		if err := os.WriteFile(out, []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOTelPrometheusAllNamespaces(t *testing.T) {
	c := testClient(t, pgCluster("a", "pg", false, 0), pgCluster("b", "secure", true, 0))
	s, err := Generate(Request{Target: OTel, RemoteWrite: "http://prometheus.monitoring:9090/api/v1/write", TokenSecret: "rw-token"}, read(t, c, ""))
	if err != nil {
		t.Fatal(err)
	}
	find(t, s, "ClusterRole", "", collectorName)
	find(t, s, "ClusterRoleBinding", "", collectorName)
	conf := s.Files[1].Content
	for _, want := range []string{"regex: .+", "regex: b/secure\n", "action: drop", "bearertokenauth:", "filename: /var/run/secrets/remote-write/token"} {
		if !strings.Contains(conf, want) {
			t.Errorf("config is missing %q:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "namespaces:") && strings.Contains(conf, "job_name: cloudnative-pg\n    kubernetes_sd_configs:\n    - namespaces") {
		t.Error("all-namespace job should not limit namespaces")
	}
	if out := os.Getenv("MONITORING_OTEL_CONFIG_PROM"); out != "" {
		if err := os.WriteFile(out, []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if s.QueryURL != "http://prometheus.monitoring:9090" {
		t.Fatal(s.QueryURL)
	}
}

func TestGenerateErrors(t *testing.T) {
	cs := []Cluster{{Namespace: "db", Name: "pg"}}
	for name, req := range map[string]Request{
		"no url":      {Target: OTel},
		"azure rw":    {Target: OTel, RemoteWrite: "https://ws.westeurope.prometheus.monitor.azure.com/api/v1/write"},
		"bad url":     {Target: OTel, RemoteWrite: "ftp://x"},
		"bad target":  {Target: "nope"},
		"bad label":   {Target: PodMonitor, Labels: map[string]string{"no spaces": "x"}},
		"aws + token": {Target: OTel, RemoteWrite: "https://aps-workspaces.us-east-1.amazonaws.com/workspaces/w/api/v1/remote_write", TokenSecret: "t"},
	} {
		if _, err := Generate(req, cs); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestScrapeConfig(t *testing.T) {
	c := testClient(t, pgCluster("db", "pg", false, 0))
	s, err := Generate(Request{Namespace: "db", Clusters: []string{"pg"}, Target: ScrapeConfig}, read(t, c, "db", "pg"))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Objects) != 0 || len(s.Files) != 1 || !strings.HasPrefix(s.Files[0].Content, "scrape_configs:") {
		t.Fatalf("setup: %+v", s)
	}
	if _, err := PlanApply(context.Background(), c, s); err == nil {
		t.Fatal("a scrape config has nothing to apply")
	}
}

func TestPlanApply(t *testing.T) {
	ctx := context.Background()
	c := testClient(t, pgCluster("db", "pg", false, 0))
	s, err := Generate(Request{Namespace: "db", Target: OTel, RemoteWrite: "http://prom:9090/api/v1/write"}, read(t, c, "db"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := PlanApply(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range p.Steps {
		if st.Verb != change.Create {
			t.Fatalf("first run should only create: %v", st)
		}
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	// A second run updates what the first wrote and keeps the Namespace.
	p, err = PlanApply(ctx, c, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range p.Steps {
		if st.Verb != change.Update || st.Kind == "Namespace" {
			t.Fatalf("second run: %v %s", st.Verb, st.Kind)
		}
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	// Something of the same name not written by cnpg-admin stops it.
	pm := &unstructured.Unstructured{}
	pm.SetGroupVersionKind(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ConfigMap"})
	if err := c.Get(ctx, client.ObjectKey{Namespace: DefaultCollectorNamespace, Name: collectorName}, pm); err != nil {
		t.Fatal(err)
	}
	pm.SetLabels(nil)
	if err := c.Update(ctx, pm); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanApply(ctx, c, s); err == nil || !strings.Contains(err.Error(), "not written by cnpg-admin") {
		t.Fatalf("want refusal, got %v", err)
	}
}

func TestDiscover(t *testing.T) {
	d := k8sfake.NewClientset().Discovery()
	e := Discover(context.Background(), d, nil)
	if e.Default() != ScrapeConfig {
		t.Fatalf("nothing installed: %v", e.Default())
	}
	if (Environment{PodMonitor: true, AzurePodMonitor: true}).Default() != Azure {
		t.Fatal("azure first")
	}
	if (Environment{PodMonitor: true}).Default() != PodMonitor {
		t.Fatal("podmonitor")
	}
}

type fakeSource struct {
	kind string
	raws map[string]metrics.Raw
	err  error
}

func (f fakeSource) Read(_ context.Context, t metrics.Target) (metrics.Raw, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.raws[t.Pod], nil
}

func (f fakeSource) Describe() metrics.SourceInfo { return metrics.SourceInfo{Kind: f.kind} }

func TestCheck(t *testing.T) {
	up := func(v float64) metrics.Raw {
		return metrics.Raw{"cnpg_collector_up": {{Value: v}}}
	}
	cs := []Cluster{{Namespace: "db", Name: "pg", Instances: []string{"pg-1", "pg-2"}}}
	r := Check(context.Background(), fakeSource{kind: "exporter", raws: map[string]metrics.Raw{"pg-1": up(1), "pg-2": up(0)}}, cs)
	if !r.OK || !r.Instances[0].Up || r.Instances[1].Up || !r.Instances[1].Found {
		t.Fatalf("exporter: %+v", r)
	}
	r = Check(context.Background(), fakeSource{kind: "prometheus", raws: map[string]metrics.Raw{"pg-1": up(1)}}, cs)
	if r.OK || r.Instances[1].Found || len(r.Hints) != 2 {
		t.Fatalf("backend: %+v", r)
	}
	r = Check(context.Background(), fakeSource{kind: "exporter", err: errors.New("forbidden")}, cs)
	if r.OK || r.Instances[0].Error == "" {
		t.Fatalf("error: %+v", r)
	}
}
