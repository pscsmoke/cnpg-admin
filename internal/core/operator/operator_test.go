package operator

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/otel"
)

func load(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/cnpg-1.31.0-small.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func docs(t *testing.T, b []byte) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, d := range strings.Split(string(b), "\n---\n") {
		var m map[string]any
		if err := yaml.Unmarshal([]byte(d), &m); err != nil {
			t.Fatal(err)
		}
		meta := m["metadata"].(map[string]any)
		out[m["kind"].(string)+"/"+meta["name"].(string)] = m
	}
	return out
}

func TestGenerateDefaultsKeepManifest(t *testing.T) {
	res, err := Generate(load(t), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Image != "ghcr.io/cloudnative-pg/cloudnative-pg:1.31.0" || res.Kinds["Deployment"] != 1 || res.Kinds["CustomResourceDefinition"] != 1 {
		t.Fatalf("result = %+v", res)
	}
	d := docs(t, res.YAML)
	if _, ok := d["Namespace/cnpg-system"]; !ok {
		t.Fatal("namespace renamed without being asked")
	}
	if _, ok := d["ConfigMap/"+ConfigName]; ok {
		t.Fatal("config map added without settings")
	}
}

func TestGenerateCustomised(t *testing.T) {
	res, err := Generate(load(t), Options{
		Namespace: "postgres-operator", Replicas: 2, ControlPlane: true,
		Config: map[string]string{KeyWatchNamespace: "db,dr", KeyInPlaceUpdates: "true"},
		OTel:   &otel.Settings{Endpoint: "https://otel.obs.svc:4317", Protocol: "grpc", HeadersSecret: "otel-auth", CASecret: "otel-ca"},
	})
	if err != nil {
		t.Fatal(err)
	}
	d := docs(t, res.YAML)
	if _, ok := d["Namespace/postgres-operator"]; !ok {
		t.Fatalf("namespace not renamed: %v", keys(d))
	}
	dep := d["Deployment/"+DeploymentName]
	if dep["metadata"].(map[string]any)["namespace"] != "postgres-operator" {
		t.Fatal("deployment namespace")
	}
	spec := dep["spec"].(map[string]any)
	if spec["replicas"].(float64) != 2 {
		t.Fatalf("replicas = %v", spec["replicas"])
	}
	pod := spec["template"].(map[string]any)["spec"].(map[string]any)
	if len(pod["tolerations"].([]any)) == 0 || pod["affinity"] == nil {
		t.Fatal("control-plane placement missing")
	}
	mgr := pod["containers"].([]any)[0].(map[string]any)
	envText, _ := yaml.Marshal(mgr["env"])
	for _, want := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "https://otel.obs.svc:4317", "OTEL_EXPORTER_OTLP_CERTIFICATE", "cnpg-operator", "OPERATOR_IMAGE_NAME"} {
		if !strings.Contains(string(envText), want) {
			t.Errorf("env lacks %s:\n%s", want, envText)
		}
	}
	if mgr["envFrom"] == nil || pod["volumes"] == nil {
		t.Fatal("headers secret or CA volume missing")
	}
	for k, m := range d {
		switch {
		case strings.HasPrefix(k, "ClusterRoleBinding/"):
			for _, s := range m["subjects"].([]any) {
				if s.(map[string]any)["namespace"] != "postgres-operator" {
					t.Errorf("%s subject namespace = %v", k, s)
				}
			}
		case strings.HasSuffix(strings.SplitN(k, "/", 2)[0], "WebhookConfiguration"):
			for _, w := range m["webhooks"].([]any) {
				ns := w.(map[string]any)["clientConfig"].(map[string]any)["service"].(map[string]any)["namespace"]
				if ns != "postgres-operator" {
					t.Errorf("%s webhook namespace = %v", k, ns)
				}
			}
		}
	}
	cm := d["ConfigMap/"+ConfigName]
	if cm == nil || cm["data"].(map[string]any)[KeyWatchNamespace] != "db,dr" {
		t.Fatalf("config map = %v", cm)
	}
}

func TestGenerateRejects(t *testing.T) {
	if _, err := Generate(load(t), Options{Namespace: "Bad_NS"}); err == nil {
		t.Error("bad namespace accepted")
	}
	if _, err := Generate([]byte("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: x\n"), Options{}); err == nil || !strings.Contains(err.Error(), "no cnpg-controller-manager") {
		t.Errorf("err = %v", err)
	}
}

func keys(m map[string]map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

type fakeHTTP struct {
	body   string
	status int
}

func (f fakeHTTP) Do(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: f.status, Status: http.StatusText(f.status), Body: io.NopCloser(bytes.NewBufferString(f.body))}, nil
}

func TestResolveVersion(t *testing.T) {
	ctx := context.Background()
	gh := fakeHTTP{status: 200, body: `[{"tag_name":"v1.31.1"},{"tag_name":"v1.32.0-rc1","prerelease":true},{"tag_name":"v1.31.0"},{"tag_name":"v1.30.4"}]`}
	for want, in := range map[string]string{"1.31.1": "", "1.30.4": "1.30", "1.29.9": "1.29.9"} {
		got, _, err := ResolveVersion(ctx, gh, in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %s", in, got, err, want)
		}
	}
	if _, _, err := ResolveVersion(ctx, gh, "1.2.3.4"); err == nil {
		t.Error("bad version accepted")
	}
	got, note, err := ResolveVersion(ctx, fakeHTTP{status: 403}, "1.30")
	if err != nil || got == "" || !strings.Contains(note, "support table") {
		t.Errorf("fallback: %q %q %v", got, note, err)
	}
}

func TestInspectAndPlanUpgrade(t *testing.T) {
	ctx := context.Background()
	s, _ := kube.Scheme()
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "cnpg-system", Name: DeploymentName, Labels: map[string]string{"app.kubernetes.io/name": "cloudnative-pg"}},
		Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](2), Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "manager", Image: "ghcr.io/cloudnative-pg/cloudnative-pg:1.30.2",
				Env: []corev1.EnvVar{{Name: otel.EnvEndpoint, Value: "https://otel:4318"}}}},
		}}},
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "cnpg-system", Name: ConfigName}, Data: map[string]string{KeyWatchNamespace: "db"}}
	cl := func(name string, n int, sup bool, barman bool) *cnpgv1.Cluster {
		c := &cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name}, Spec: cnpgv1.ClusterSpec{Instances: n}}
		if sup {
			c.Spec.PrimaryUpdateStrategy = cnpgv1.PrimaryUpdateStrategySupervised
		}
		if barman {
			c.Spec.Backup = &cnpgv1.BackupConfiguration{BarmanObjectStore: &cnpgv1.BarmanObjectStoreConfiguration{DestinationPath: "s3://x"}}
		}
		return c
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(dep, cm, cl("a", 3, true, false), cl("b", 1, false, true), cl("c", 3, false, false)).Build()
	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	in := Inspect(ctx, c, now)
	if !in.Found || in.Version != "1.30.2" || in.Replicas != 2 || in.Config[KeyWatchNamespace] != "db" || in.OTel == nil || in.Clusters.Total != 3 {
		t.Fatalf("installed = %+v", in)
	}
	u := PlanUpgrade(in, "1.32.0", Options{Namespace: "cnpg-system", Config: in.Config}, now)
	all := strings.Join(append(u.Warnings, u.Notes...), "\n")
	if u.Kind != "upgrade" || u.From != "1.30.2" {
		t.Fatalf("upgrade = %+v", u)
	}
	for _, want := range []string{"db/a", "db/b", "removes the in-core Barman", "all 3 clusters roll", "--in-place-updates"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in:\n%s", want, all)
		}
	}
	if len(u.ReleaseNotes) != 1 || !strings.Contains(u.ReleaseNotes[0], "v1.31") {
		t.Errorf("release notes = %v", u.ReleaseNotes)
	}
	u = PlanUpgrade(in, "1.29.0", Options{Namespace: "other"}, now)
	all = strings.Join(u.Warnings, "\n")
	if u.Kind != "downgrade" || !strings.Contains(all, "does not support downgrades") || !strings.Contains(all, "two operators") {
		t.Errorf("downgrade = %+v", u)
	}
}
