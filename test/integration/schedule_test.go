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

// TestSchedulesAgainstAPIServer creates, edits, suspends and deletes a
// ScheduledBackup through the CLI against a real API server with the CNPG
// CRDs, and checks backup health. The Barman Cloud plugin's ObjectStore CRD
// is not installed, which health must survive.
func TestSchedulesAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "sched"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "sched", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{
			Instances:            1,
			StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"},
			Plugins:              []cnpgv1.PluginConfiguration{{Name: "barman-cloud.cloudnative-pg.io", IsWALArchiver: ptr.To(true), Parameters: map[string]string{"barmanObjectName": "store"}}},
			Backup:               &cnpgv1.BackupConfiguration{VolumeSnapshot: &cnpgv1.VolumeSnapshotConfiguration{}},
		},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	cl.Status = cnpgv1.ClusterStatus{
		Phase: cnpgv1.PhaseHealthy, Instances: 1, ReadyInstances: 1, CurrentPrimary: "pg-1",
		Conditions: []metav1.Condition{{
			Type: string(cnpgv1.ConditionContinuousArchiving), Status: metav1.ConditionFalse,
			Reason: "ContinuousArchivingFailing", Message: "access denied", LastTransitionTime: metav1.Now(),
		}},
	}
	if err := c.Status().Update(ctx, cl); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "sched"}
	get := func(name string) *cnpgv1.ScheduledBackup {
		var sb cnpgv1.ScheduledBackup
		if err := c.Get(ctx, types.NamespacedName{Namespace: "sched", Name: name}, &sb); err != nil {
			t.Fatal(err)
		}
		return &sb
	}

	// Health before any schedule: WAL failing is critical; --fail-on trips.
	out, _, err := run(t, append([]string{"backup", "health"}, k...)...)
	if err != nil || !strings.Contains(out, "CRITICAL") || !strings.Contains(out, "WAL archiving is failing (access denied)") {
		t.Fatalf("health: %v\n%s", err, out)
	}
	if _, _, err := run(t, append([]string{"backup", "health", "--fail-on", "critical"}, k...)...); err == nil || !strings.Contains(err.Error(), "backup health check failed") {
		t.Fatalf("--fail-on: %v", err)
	}

	// Five-field cron is refused with a hint.
	if _, _, err := run(t, append([]string{"backup", "schedule", "create", "pg", "--schedule", "0 2 * * *"}, k...)...); err == nil || !strings.Contains(err.Error(), `"0 0 2 * * *"`) {
		t.Fatalf("five fields: %v", err)
	}
	out, _, err = run(t, append([]string{"backup", "schedule", "create", "pg", "--schedule", "0 0 2 * * *", "--owner", "self", "--dry-run"}, k...)...)
	if err != nil || !strings.Contains(out, "Schedule backups of cluster pg (dry run)") || !strings.Contains(out, "02:00:00 UTC") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if _, errOut, err := run(t, append([]string{"backup", "schedule", "create", "pg", "--schedule", "0 0 2 * * *", "--owner", "self"}, k...)...); err != nil {
		t.Fatalf("create: %v\n%s", err, errOut)
	}
	sb := get("pg-backup")
	if sb.Spec.Method != cnpgv1.BackupMethodPlugin || sb.Spec.PluginConfiguration.Name != "barman-cloud.cloudnative-pg.io" || sb.Spec.BackupOwnerReference != "self" {
		t.Fatalf("spec = %+v", sb.Spec)
	}
	if _, _, err := run(t, append([]string{"backup", "schedule", "create", "pg", "--name", "pg-snap", "--schedule", "@every 6h", "--method", "volumeSnapshot", "--online"}, k...)...); err != nil {
		t.Fatalf("create snapshots: %v", err)
	}

	// Edit through a merge patch with strict validation.
	if _, errOut, err := run(t, append([]string{"backup", "schedule", "edit", "pg-backup", "--schedule", "0 30 1 * * *", "--target", "primary", "-y"}, k...)...); err != nil {
		t.Fatalf("edit: %v\n%s", err, errOut)
	}
	if sb = get("pg-backup"); sb.Spec.Schedule != "0 30 1 * * *" || sb.Spec.Target != cnpgv1.BackupTargetPrimary {
		t.Fatalf("after edit = %+v", sb.Spec)
	}

	// Suspend asks for the name; resume does not.
	if _, _, err := runWithInput(t, "nope\n", append([]string{"backup", "schedule", "suspend", "pg-backup"}, k...)...); err == nil || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("suspend without confirmation: %v", err)
	}
	if _, _, err := runWithInput(t, "pg-backup\n", append([]string{"backup", "schedule", "suspend", "pg-backup"}, k...)...); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	if !*get("pg-backup").Spec.Suspend {
		t.Fatal("not suspended")
	}
	out, _, err = run(t, append([]string{"backup", "schedule", "list"}, k...)...)
	if err != nil || !strings.Contains(out, "suspended") || !strings.Contains(out, "pg-snap") {
		t.Fatalf("list: %v\n%s", err, out)
	}
	if _, _, err := run(t, append([]string{"backup", "schedule", "resume", "pg-backup"}, k...)...); err != nil {
		t.Fatalf("resume: %v", err)
	}

	// Health for one cluster, as JSON.
	out, _, err = run(t, append([]string{"backup", "health", "pg", "-o", "json"}, k...)...)
	if err != nil {
		t.Fatalf("health json: %v\n%s", err, out)
	}
	var h struct {
		Level           string `json:"level"`
		ActiveSchedules int    `json:"activeSchedules"`
		WAL             struct{ State string }
		MaxAgeSeconds   int64 `json:"maxAgeSeconds"`
	}
	if err := json.Unmarshal([]byte(out), &h); err != nil {
		t.Fatal(err)
	}
	if h.Level != "critical" || h.ActiveSchedules != 2 || h.WAL.State != "failing" || h.MaxAgeSeconds != 9*3600 {
		t.Fatalf("health = %+v", h)
	}

	// Delete asks for the name.
	if _, _, err := runWithInput(t, "pg-snap\n", append([]string{"backup", "schedule", "delete", "pg-snap"}, k...)...); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "sched", Name: "pg-snap"}, &cnpgv1.ScheduledBackup{}); err == nil {
		t.Fatal("pg-snap still exists")
	}
}
