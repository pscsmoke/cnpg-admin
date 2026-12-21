//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/cli"
)

func TestAlertsAgainstAPIServer(t *testing.T) {
	if os.Getenv("PROMOP_CRDS") == "" {
		t.Skip("PROMOP_CRDS not set; run `make test-integration`")
	}
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "alerting"}}); err != nil {
		t.Fatal(err)
	}
	createCluster(t, c, "alerting", "orders", 3, 3, cnpgv1.PhaseHealthy)
	createCluster(t, c, "alerting", "dev", 1, 1, cnpgv1.PhaseHealthy)
	prom := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "monitoring.coreos.com/v1", "kind": "Prometheus",
		"metadata": map[string]any{"namespace": "alerting", "name": "kps"},
		"spec":     map[string]any{"ruleSelector": map[string]any{"matchLabels": map[string]any{"release": "kps"}}},
	}}
	if err := c.Create(ctx, prom); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "--audit-log", "off", "--audit-events=false", "-n", "alerting"}

	out, errOut, err := run(t, append(k, "alerts", "rules", "--format", "rules")...)
	if err != nil || !strings.Contains(out, "CNPGNoStandbyStreaming") || !strings.Contains(out, `pod=~"(orders)-[0-9]+"`) {
		t.Fatalf("rules: %v\n%s%s", err, out, errOut)
	}
	for i := 0; i < 2; i++ { // create, then update
		if out, errOut, err := run(t, append(k, "alerts", "rules", "--apply", "--yes", "--alert-label", "team=dba")...); err != nil {
			t.Fatalf("apply %d: %v\n%s%s", i, err, out, errOut)
		}
	}
	pr := &unstructured.Unstructured{}
	pr.SetGroupVersionKind(schema.GroupVersionKind{Group: "monitoring.coreos.com", Version: "v1", Kind: "PrometheusRule"})
	if err := c.Get(ctx, client.ObjectKey{Namespace: "alerting", Name: "cnpg-admin-alerts"}, pr); err != nil {
		t.Fatal(err)
	}
	if pr.GetLabels()["release"] != "kps" {
		t.Fatalf("labels = %v", pr.GetLabels())
	}
	rules, _, _ := unstructured.NestedSlice(pr.Object, "spec", "groups")
	if len(rules) != 1 {
		t.Fatalf("groups = %v", rules)
	}

	// alerts list reads ALERTS from a Prometheus-compatible backend.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		res := []any{}
		labels := map[string]string{"alertname": "CNPGVolumeFull", "severity": "critical", "namespace": "alerting", "cnpg_cluster": "orders", "persistentvolumeclaim": "orders-1", "source": "cnpg-admin"}
		if strings.HasPrefix(q, "ALERTS_FOR_STATE") {
			res = append(res, map[string]any{"metric": labels, "value": []any{1766300000.0, "1766296400"}})
		} else {
			l := map[string]string{"alertstate": "firing", "__name__": "ALERTS"}
			for k, v := range labels {
				l[k] = v
			}
			res = append(res, map[string]any{"metric": l, "value": []any{1766300000.0, "1"}})
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": res}})
	}))
	defer srv.Close()
	out, errOut, err = run(t, append(k, "alerts", "list", "--metrics-url", srv.URL, "--fail-on", "critical")...)
	if !errors.Is(err, cli.ErrAlerts) || !strings.Contains(out, "CNPGVolumeFull") || !strings.Contains(out, "orders") || !strings.Contains(out, "cnpg-admin cluster forecast orders -n alerting") {
		t.Fatalf("list: %v\n%s%s", err, out, errOut)
	}
	// Without a backend it says what it needs.
	if _, errOut, err := run(t, append(k, "alerts", "list")...); err == nil || !strings.Contains(err.Error()+errOut, "metrics backend") {
		t.Fatalf("no backend: %v %s", err, errOut)
	}
}
