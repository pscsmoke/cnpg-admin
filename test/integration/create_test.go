//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// TestCreateClusterAgainstAPIServer plans and creates clusters through the
// CLI against a real API server with the CNPG CRDs, so strict field
// validation checks every field the presets set.
func TestCreateClusterAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "create"}}); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "create"}

	// The richest preset, dry run with YAML: nothing is stored.
	args := append([]string{"cluster", "create", "orders", "--preset", "ha-sync", "--pg-version", "18", "--cpu", "2", "--memory", "4Gi",
		"--database", "orders", "--backup", "volumeSnapshot", "--schedule", "@daily", "--immediate", "--dry-run", "-o", "yaml"}, k...)
	out, errOut, err := run(t, args...)
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, errOut)
	}
	for _, want := range []string{"kind: Cluster", "kind: ScheduledBackup", "dataDurability: required", "podAntiAffinityType: required", "primaryUpdateMethod: switchover"} {
		if !strings.Contains(out, want) {
			t.Fatalf("yaml lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(errOut, "Create cluster orders in create (HA with synchronous replication) (dry run)") {
		t.Fatalf("summary:\n%s", errOut)
	}
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "create", Name: "orders"}, &cl); err == nil {
		t.Fatal("dry run created the cluster")
	}

	// A wrong confirmation creates nothing; the right one creates both.
	args = append([]string{"cluster", "create", "orders", "--preset", "ha", "--backup", "volumeSnapshot", "--schedule", "0 0 3 * * *"}, k...)
	if _, _, err := runWithInput(t, "order\n", args...); err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("wrong confirmation: %v", err)
	}
	if _, errOut, err := runWithInput(t, "orders\n", args...); err != nil {
		t.Fatalf("create: %v\n%s", err, errOut)
	} else if !strings.Contains(errOut, `Type "orders" to create it`) {
		t.Fatalf("prompt:\n%s", errOut)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "create", Name: "orders"}, &cl); err != nil {
		t.Fatal(err)
	}
	if cl.Spec.Instances != 3 || cl.Spec.WalStorage == nil || cl.Spec.Backup.VolumeSnapshot == nil || cl.Annotations["cnpg-admin.io/preset"] != "ha" {
		t.Fatalf("cluster = %+v", cl.Spec)
	}
	var sb cnpgv1.ScheduledBackup
	if err := c.Get(ctx, types.NamespacedName{Namespace: "create", Name: "orders-backup"}, &sb); err != nil || sb.Spec.Method != cnpgv1.BackupMethodVolumeSnapshot {
		t.Fatalf("schedule = %+v, %v", sb.Spec, err)
	}

	// The name is now taken.
	if _, _, err := run(t, append([]string{"cluster", "create", "orders", "--yes"}, k...)...); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("taken: %v", err)
	}
	// A plugin backup needs the ObjectStore type, which is not installed here.
	if _, _, err := run(t, append([]string{"cluster", "create", "x", "--backup", "plugin", "--object-store", "s3"}, k...)...); err == nil || !strings.Contains(err.Error(), "Barman Cloud plugin is not installed") {
		t.Fatalf("no plugin: %v", err)
	}
	// Dev with defaults and --yes.
	if _, errOut, err := run(t, append([]string{"cluster", "create", "scratch", "--yes"}, k...)...); err != nil {
		t.Fatalf("dev: %v\n%s", err, errOut)
	}
}
