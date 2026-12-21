//go:build integration

package integration

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/cli"
)

func TestMonitoringSetup(t *testing.T) {
	if os.Getenv("PROMOP_CRDS") == "" {
		t.Skip("PROMOP_CRDS not set; run `make test-integration`")
	}
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "databases"}}); err != nil {
		t.Fatal(err)
	}
	createCluster(t, c, "databases", "orders", 2, 2, cnpgv1.PhaseHealthy)
	secure := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "databases", Name: "payments"},
		Spec: cnpgv1.ClusterSpec{
			Instances:            1,
			StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"},
			Monitoring:           &cnpgv1.MonitoringConfiguration{TLSConfig: &cnpgv1.ClusterMonitoringTLSConfiguration{Enabled: true}},
		},
	}
	if err := c.Create(ctx, secure); err != nil {
		t.Fatal(err)
	}
	// A kube-prometheus-stack style Prometheus that selects PodMonitors by
	// label.
	prom := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "monitoring.coreos.com/v1", "kind": "Prometheus",
		"metadata": map[string]any{"namespace": "databases", "name": "kps"},
		"spec":     map[string]any{"podMonitorSelector": map[string]any{"matchLabels": map[string]any{"release": "kps"}}},
	}}
	if err := c.Create(ctx, prom); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "--audit-log", "off", "--audit-events=false"}
	getPM := func(group, name string) *unstructured.Unstructured {
		t.Helper()
		pm := &unstructured.Unstructured{}
		pm.SetGroupVersionKind(schema.GroupVersionKind{Group: group, Version: "v1", Kind: "PodMonitor"})
		if err := c.Get(ctx, client.ObjectKey{Namespace: "databases", Name: name}, pm); err != nil {
			t.Fatalf("%s PodMonitor %s: %v", group, name, err)
		}
		return pm
	}

	t.Run("print picks the AKS add-on when its CRD is there", func(t *testing.T) {
		out, errOut, err := run(t, append(k, "monitoring", "setup", "-n", "databases")...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		if !strings.Contains(out, "apiVersion: azmonitoring.coreos.com/v1") || !strings.Contains(errOut, "ama-metrics-mtls-secret") {
			t.Fatalf("out:\n%s\nerr:\n%s", out, errOut)
		}
	})

	t.Run("podmonitor apply, twice", func(t *testing.T) {
		for i := 0; i < 2; i++ {
			_, errOut, err := run(t, append(k, "monitoring", "setup", "-n", "databases", "--target", "podmonitor", "--apply", "--yes")...)
			if err != nil {
				t.Fatalf("run %d: %v\n%s", i, err, errOut)
			}
		}
		pm := getPM("monitoring.coreos.com", "orders-metrics")
		if pm.GetLabels()["release"] != "kps" {
			t.Fatalf("selector label not added: %v", pm.GetLabels())
		}
		tls := getPM("monitoring.coreos.com", "payments-metrics")
		eps, _, _ := unstructured.NestedSlice(tls.Object, "spec", "podMetricsEndpoints")
		if eps[0].(map[string]any)["scheme"] != "https" {
			t.Fatalf("tls endpoint: %v", eps)
		}
	})

	t.Run("azure apply", func(t *testing.T) {
		_, errOut, err := run(t, append(k, "monitoring", "setup", "orders", "-n", "databases", "--target", "azure", "--apply", "--yes")...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		getPM("azmonitoring.coreos.com", "orders-metrics")
	})

	t.Run("otel collector for AMP", func(t *testing.T) {
		out, errOut, err := run(t, append(k, "monitoring", "setup", "-n", "databases", "--target", "otel", "--volume-stats",
			"--remote-write", "https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1/api/v1/remote_write",
			"--role-arn", "arn:aws:iam::123456789012:role/otel", "--apply", "--yes")...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		if !strings.Contains(out, "--metrics-url https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1") {
			t.Errorf("no query URL hint:\n%s", out)
		}
		var dep appsv1.Deployment
		if err := c.Get(ctx, client.ObjectKey{Namespace: "cnpg-monitoring", Name: "cnpg-admin-otel-collector"}, &dep); err != nil {
			t.Fatal(err)
		}
		if dep.Spec.Template.Spec.ServiceAccountName != "cnpg-admin-otel-collector" {
			t.Fatal(dep.Spec.Template.Spec.ServiceAccountName)
		}
	})

	t.Run("otel for every namespace, dry run", func(t *testing.T) {
		_, errOut, err := run(t, append(k, "monitoring", "setup", "-A", "--target", "otel", "--remote-write", "http://prometheus.monitoring:9090/api/v1/write", "--apply", "--dry-run")...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
	})

	t.Run("refuses objects it did not write", func(t *testing.T) {
		cm := &corev1.ConfigMap{}
		if err := c.Get(ctx, client.ObjectKey{Namespace: "cnpg-monitoring", Name: "cnpg-admin-otel-collector"}, cm); err != nil {
			t.Fatal(err)
		}
		cm.Labels = nil
		if err := c.Update(ctx, cm); err != nil {
			t.Fatal(err)
		}
		_, _, err := run(t, append(k, "monitoring", "setup", "-n", "databases", "--target", "otel", "--remote-write", "http://prom:9090/api/v1/write", "--apply", "--yes")...)
		if err == nil || !strings.Contains(err.Error(), "not written by cnpg-admin") {
			t.Fatalf("want refusal, got %v", err)
		}
	})

	t.Run("check reports missing metrics", func(t *testing.T) {
		_, _, err := run(t, append(k, "monitoring", "check", "-n", "databases")...)
		if !errors.Is(err, cli.ErrMonitoring) {
			t.Fatalf("want ErrMonitoring, got %v", err)
		}
	})
}
