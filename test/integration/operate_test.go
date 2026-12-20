//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

// TestOperationsAgainstAPIServer runs switchover, scale, on-demand backup
// and credentials through the CLI against a real API server with the CNPG
// CRDs, so the status subresource patch, the JSON-patch tests and strict
// field validation are checked by Kubernetes itself. There is no operator,
// so nothing acts on the changes.
func TestOperationsAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ops"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ops", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{
			Instances:             3,
			StorageConfiguration:  cnpgv1.StorageConfiguration{Size: "1Gi"},
			EnableSuperuserAccess: ptr.To(true),
			Plugins:               []cnpgv1.PluginConfiguration{{Name: "barman-cloud.cloudnative-pg.io", IsWALArchiver: ptr.To(true), Parameters: map[string]string{"barmanObjectName": "store"}}},
		},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	cl.Status = cnpgv1.ClusterStatus{
		Phase: cnpgv1.PhaseHealthy, Instances: 3, ReadyInstances: 3,
		CurrentPrimary: "pg-1", TargetPrimary: "pg-1",
		InstanceNames:   []string{"pg-1", "pg-2", "pg-3"},
		InstancesStatus: map[cnpgv1.PodStatus][]string{cnpgv1.PodHealthy: {"pg-1", "pg-2", "pg-3"}},
	}
	if err := c.Status().Update(ctx, cl); err != nil {
		t.Fatal(err)
	}
	get := func() *cnpgv1.Cluster {
		var got cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: "ops", Name: "pg"}, &got); err != nil {
			t.Fatal(err)
		}
		return &got
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "ops"}

	// Switchover: without --to it lists the candidates.
	if _, _, err := run(t, append([]string{"cluster", "switchover", "pg"}, k...)...); err == nil || !strings.Contains(err.Error(), "pg-2, pg-3") {
		t.Fatalf("err = %v", err)
	}
	out, _, err := run(t, append([]string{"cluster", "switchover", "pg", "--to", "pg-2", "--dry-run"}, k...)...)
	if err != nil || !strings.Contains(out, "Switch over cluster pg to pg-2 (dry run)") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if got := get().Status.TargetPrimary; got != "pg-1" {
		t.Fatalf("dry run changed targetPrimary to %q", got)
	}
	if _, _, err := runWithInput(t, "pg-3\n", append([]string{"cluster", "promote", "pg", "--to", "pg-2"}, k...)...); err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("wrong confirmation: %v", err)
	}
	if _, errOut, err := runWithInput(t, "pg-2\n", append([]string{"cluster", "switchover", "pg", "--to", "pg-2"}, k...)...); err != nil {
		t.Fatalf("switchover: %v\n%s", err, errOut)
	}
	st := get().Status
	if st.TargetPrimary != "pg-2" || st.Phase != cnpgv1.PhaseSwitchover || st.TargetPrimaryTimestamp == "" || st.CurrentPrimary != "pg-1" {
		t.Fatalf("status = %+v", st)
	}

	// Scale down asks for the cluster name; up does not.
	if _, _, err := runWithInput(t, "nope\n", append([]string{"cluster", "scale", "pg", "--instances", "2"}, k...)...); err == nil {
		t.Fatal("scale down went ahead without confirmation")
	}
	if get().Spec.Instances != 3 {
		t.Fatal("instances changed without confirmation")
	}
	if _, errOut, err := runWithInput(t, "pg\n", append([]string{"cluster", "scale", "pg", "--instances", "2"}, k...)...); err != nil {
		t.Fatalf("scale down: %v\n%s", err, errOut)
	}
	if _, errOut, err := run(t, append([]string{"cluster", "scale", "pg", "--instances", "4"}, k...)...); err != nil {
		t.Fatalf("scale up: %v\n%s", err, errOut)
	}
	if got := get().Spec.Instances; got != 4 {
		t.Fatalf("instances = %d", got)
	}

	// On-demand backup through the plugin.
	out, _, err = run(t, append([]string{"backup", "create", "pg", "--name", "pg-manual", "--dry-run", "-o", "yaml"}, k...)...)
	if err != nil || !strings.Contains(out, "method: plugin") || !strings.Contains(out, "name: barman-cloud.cloudnative-pg.io") {
		t.Fatalf("backup dry run: %v\n%s", err, out)
	}
	if _, errOut, err := run(t, append([]string{"backup", "create", "pg", "--name", "pg-manual"}, k...)...); err != nil {
		t.Fatalf("backup: %v\n%s", err, errOut)
	}
	var b cnpgv1.Backup
	if err := c.Get(ctx, types.NamespacedName{Namespace: "ops", Name: "pg-manual"}, &b); err != nil || b.Spec.Cluster.Name != "pg" {
		t.Fatalf("backup = %+v, %v", b.Spec, err)
	}
	if _, _, err := run(t, append([]string{"backup", "create", "pg", "--method", "volumeSnapshot"}, k...)...); err == nil || !strings.Contains(err.Error(), "not configured for volumeSnapshot") {
		t.Fatalf("err = %v", err)
	}

	// Credentials: masked unless --reveal.
	for _, s := range []*corev1.Secret{
		{ObjectMeta: metav1.ObjectMeta{Namespace: "ops", Name: "pg-app"}, StringData: map[string]string{"username": "app", "password": "hunter2", "host": "pg-rw", "port": "5432", "dbname": "app", "uri": "postgresql://app:hunter2@pg-rw.ops:5432/app"}},
		{ObjectMeta: metav1.ObjectMeta{Namespace: "ops", Name: "pg-superuser"}, StringData: map[string]string{"username": "postgres", "password": "s3cret"}},
	} {
		if err := c.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	out, errOut, err := run(t, append([]string{"cluster", "credentials", "pg"}, k...)...)
	if err != nil || strings.Contains(out, "hunter2") || !strings.Contains(out, "app:********@pg-rw") || !strings.Contains(errOut, "--reveal") {
		t.Fatalf("masked: %v\n%s\n%s", err, out, errOut)
	}
	out, _, err = run(t, append([]string{"cluster", "credentials", "pg", "--reveal", "-o", "json"}, k...)...)
	var cr struct{ Password, URI string }
	if err != nil || json.Unmarshal([]byte(out), &cr) != nil || cr.Password != "hunter2" {
		t.Fatalf("revealed: %v\n%s", err, out)
	}
	out, _, err = run(t, append([]string{"cluster", "credentials", "pg", "--superuser", "--reveal"}, k...)...)
	if err != nil || !strings.Contains(out, "s3cret") || !strings.Contains(out, "postgres") {
		t.Fatalf("superuser: %v\n%s", err, out)
	}
}
