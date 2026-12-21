//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/cli"
)

// TestQuickWinsAgainstAPIServer runs the support check, the diagnostics
// report and cluster delete through the CLI against a real API server with
// the CNPG CRDs. There is no operator or kubelet, so the status is written
// by the test and logs cannot be read.
func TestQuickWinsAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	for _, ns := range []string{"qw", "cnpg-system"} {
		if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
			t.Fatal(err)
		}
	}
	labels := map[string]string{"app.kubernetes.io/name": "cloudnative-pg"}
	if err := c.Create(ctx, &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "cnpg-system", Name: "cnpg-controller-manager", Labels: labels},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "manager", Image: "ghcr.io/cloudnative-pg/cloudnative-pg:1.29.3"}}},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(3 * 24 * time.Hour).UTC().Format("2006-01-02 15:04:05 -0700 MST")
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "qw", Name: "pg"},
		Spec:       cnpgv1.ClusterSpec{Instances: 2, StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	cl.Status = cnpgv1.ClusterStatus{
		Phase: cnpgv1.PhaseHealthy, Instances: 2, ReadyInstances: 2,
		CurrentPrimary: "pg-1", TargetPrimary: "pg-1",
		InstanceNames:   []string{"pg-1", "pg-2"},
		InstancesStatus: map[cnpgv1.PodStatus][]string{cnpgv1.PodHealthy: {"pg-1", "pg-2"}},
		Image:           "ghcr.io/cloudnative-pg/postgresql:16.2",
		Certificates: cnpgv1.CertificatesStatus{
			CertificatesConfiguration: cnpgv1.CertificatesConfiguration{ServerCASecret: "pg-ca", ServerTLSSecret: "pg-server"},
			Expirations:               map[string]string{"pg-ca": expires, "pg-server": expires},
		},
	}
	if err := c.Status().Update(ctx, cl); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, &cnpgv1.ScheduledBackup{ObjectMeta: metav1.ObjectMeta{Namespace: "qw", Name: "nightly"},
		Spec: cnpgv1.ScheduledBackupSpec{Schedule: "0 0 0 * * *", Cluster: cnpgv1.LocalObjectReference{Name: "pg"}}}); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "qw"}

	// Check: operator 1.29 is past end of life, PostgreSQL 16.2 is behind,
	// operator-managed certificates inside the renewal window.
	out, errOut, err := run(t, append([]string{"cluster", "check", "--fail-on", "critical"}, k...)...)
	if !errors.Is(err, cli.ErrHealth) || !strings.Contains(out, "CRITICAL") || !strings.Contains(out, "1.29.3 (EOL)") || !strings.Contains(out, "16.2 (!)") {
		t.Fatalf("check: %v\n%s\n%s", err, out, errOut)
	}
	if !strings.Contains(errOut, "Deployment cnpg-system/cnpg-controller-manager") {
		t.Errorf("operator line missing:\n%s", errOut)
	}
	out, _, err = run(t, append([]string{"cluster", "check", "pg", "-o", "json"}, k...)...)
	if err != nil {
		t.Fatal(err)
	}
	var rep struct {
		Level        string `json:"level"`
		Certificates []struct {
			Secret string `json:"secret"`
			Level  string `json:"level"`
		} `json:"certificates"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil || rep.Level != "critical" || len(rep.Certificates) != 2 || rep.Certificates[0].Level != "warning" {
		t.Fatalf("check json: %v %+v\n%s", err, rep, out)
	}

	// Report: Markdown, with the logs it could not read noted.
	out, errOut, err = run(t, append([]string{"cluster", "report", "pg"}, k...)...)
	if err != nil || !strings.Contains(out, "# Diagnostics report: cluster qw/pg") || !strings.Contains(out, "CloudNativePG 1.29 reached end of life") {
		t.Fatalf("report: %v\n%s\n%s", err, out, errOut)
	}

	// Delete: dry run, a wrong confirmation, then for real.
	out, _, err = run(t, append([]string{"cluster", "delete", "pg", "--dry-run"}, k...)...)
	if err != nil || !strings.Contains(out, "Delete cluster pg and all its data (dry run)") || !strings.Contains(out, "ScheduledBackup: nightly") {
		t.Fatalf("delete dry run: %v\n%s", err, out)
	}
	if _, _, err := runWithInput(t, "pg\n", append([]string{"cluster", "delete", "pg"}, k...)...); err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("name without namespace confirmed the delete: %v", err)
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "qw", Name: "pg"}, &got); err != nil {
		t.Fatalf("cluster gone after a refused delete: %v", err)
	}
	if _, errOut, err := runWithInput(t, "qw/pg\n", append([]string{"cluster", "delete", "pg"}, k...)...); err != nil || !strings.Contains(errOut, `Type "qw/pg" to delete it`) {
		t.Fatalf("delete: %v\n%s", err, errOut)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "qw", Name: "pg"}, &got); !apierrors.IsNotFound(err) {
		t.Fatalf("cluster still there: %v", err)
	}
}
