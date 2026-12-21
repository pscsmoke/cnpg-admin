//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

// TestSyncAgainstAPIServer turns synchronous replication on, edits it with
// failure-domain keys, migrates the deprecated fields and turns it off,
// through the CLI against a real API server, so strict field validation and
// the CRD's own rules check every patch.
func TestSyncAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "sync"}}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pg", "legacy"} {
		cl := &cnpgv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: "sync", Name: name},
			Spec:       cnpgv1.ClusterSpec{Instances: 3, StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}},
		}
		if name == "legacy" {
			cl.Spec.MinSyncReplicas, cl.Spec.MaxSyncReplicas = 1, 2
		}
		if err := c.Create(ctx, cl); err != nil {
			t.Fatal(err)
		}
	}
	get := func(name string) *cnpgv1.Cluster {
		var got cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: "sync", Name: name}, &got); err != nil {
			t.Fatal(err)
		}
		return &got
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "sync", "--yes"}

	out, _, err := run(t, append([]string{"cluster", "sync", "show", "pg"}, k[:4]...)...)
	if err != nil || !strings.Contains(out, "asynchronous") {
		t.Fatalf("show: %v\n%s", err, out)
	}
	// Failure-domain keys arrived in CNPG 1.31; 1.30 refuses them, and
	// the error says to upgrade.
	crd := &unstructured.Unstructured{}
	crd.SetAPIVersion("apiextensions.k8s.io/v1")
	crd.SetKind("CustomResourceDefinition")
	if err := c.Get(ctx, types.NamespacedName{Name: "clusters.postgresql.cnpg.io"}, crd); err != nil {
		t.Fatal(err)
	}
	hasKeys := strings.Contains(mustJSON(t, crd.Object["spec"]), `"podFailureDomainKeys"`)
	on := []string{"cluster", "sync", "set", "pg", "--number", "1", "--failover-quorum"}
	if !hasKeys {
		_, _, err := run(t, append(append(on, "--pod-failure-domain-keys", "topology.kubernetes.io/zone"), k...)...)
		if err == nil || !strings.Contains(err.Error(), "predates failure-domain keys") {
			t.Fatalf("keys on an older CNPG: %v", err)
		}
	} else {
		on = append(on, "--pod-failure-domain-keys", "topology.kubernetes.io/zone")
	}
	out, errOut, err := run(t, append(on, k...)...)
	if err != nil {
		t.Fatalf("turn on: %v\n%s\n%s", err, out, errOut)
	}
	sy := get("pg").Spec.PostgresConfiguration.Synchronous
	if sy == nil || sy.Number != 1 || sy.Method != "any" || !sy.FailoverQuorum || (hasKeys && sy.PodFailureDomainKeys[0] != "topology.kubernetes.io/zone") {
		t.Fatalf("synchronous = %+v", sy)
	}
	edit := []string{"cluster", "sync", "set", "pg", "--number", "2", "--durability", "preferred"}
	if hasKeys {
		edit = append(edit, "--pod-failure-domain-keys", "none")
	}
	if _, _, err := run(t, append(edit, k...)...); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if sy := get("pg").Spec.PostgresConfiguration.Synchronous; sy.Number != 2 || sy.DataDurability != "preferred" || len(sy.PodFailureDomainKeys) != 0 {
		t.Fatalf("synchronous = %+v", sy)
	}

	out, _, err = run(t, append([]string{"cluster", "sync", "show", "legacy"}, k[:4]...)...)
	if err != nil || !strings.Contains(out, "deprecated") {
		t.Fatalf("show legacy: %v\n%s", err, out)
	}
	if _, errOut, err := run(t, append([]string{"cluster", "sync", "set", "legacy", "--failover-quorum"}, k...)...); err != nil {
		t.Fatalf("migrate: %v\n%s", err, errOut)
	}
	lg := get("legacy")
	if lg.Spec.MinSyncReplicas != 0 || lg.Spec.MaxSyncReplicas != 0 || lg.Spec.PostgresConfiguration.Synchronous == nil || lg.Spec.PostgresConfiguration.Synchronous.Number != 2 {
		t.Fatalf("legacy after = %+v / %+v", lg.Spec.PostgresConfiguration.Synchronous, lg.Spec)
	}

	if _, _, err := run(t, append([]string{"cluster", "sync", "set", "pg", "--disable"}, k...)...); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if get("pg").Spec.PostgresConfiguration.Synchronous != nil {
		t.Fatal("still synchronous")
	}
}

// TestRetentionAndBackupDeleteAgainstAPIServer sets the in-core retention
// policy and deletes Backup records through the CLI. (The plugin's
// ObjectStore CRD is not installed here; unit tests cover that path.)
func TestRetentionAndBackupDeleteAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ret"}}); err != nil {
		t.Fatal(err)
	}
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ret", Name: "pg"},
		Spec: cnpgv1.ClusterSpec{Instances: 1, StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"},
			Backup: &cnpgv1.BackupConfiguration{BarmanObjectStore: &cnpgv1.BarmanObjectStoreConfiguration{DestinationPath: "s3://bucket/pg"}}},
	}
	if err := c.Create(ctx, cl); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "ret", "--yes"}
	if _, errOut, err := run(t, append([]string{"backup", "retention", "pg", "30d"}, k...)...); err != nil {
		t.Fatalf("retention: %v\n%s", err, errOut)
	}
	var got cnpgv1.Cluster
	_ = c.Get(ctx, types.NamespacedName{Namespace: "ret", Name: "pg"}, &got)
	if got.Spec.Backup.RetentionPolicy != "30d" {
		t.Fatalf("retention = %q", got.Spec.Backup.RetentionPolicy)
	}
	if _, _, err := run(t, append([]string{"backup", "retention", "pg", "30h"}, k...)...); err == nil {
		t.Fatal("bad policy accepted")
	}

	for _, name := range []string{"pg-a", "pg-b"} {
		b := &cnpgv1.Backup{ObjectMeta: metav1.ObjectMeta{Namespace: "ret", Name: name},
			Spec: cnpgv1.BackupSpec{Cluster: cnpgv1.LocalObjectReference{Name: "pg"}, Method: cnpgv1.BackupMethodBarmanObjectStore}}
		if err := c.Create(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	out, _, err := run(t, append([]string{"backup", "delete", "pg-a", "--dry-run"}, k...)...)
	if err != nil || !strings.Contains(out, "Delete backup pg-a of cluster pg") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if _, errOut, err := run(t, append([]string{"backup", "delete", "pg-a"}, k...)...); err != nil {
		t.Fatalf("delete: %v\n%s", err, errOut)
	}
	var list cnpgv1.BackupList
	_ = c.List(ctx, &list)
	if len(list.Items) != 1 || list.Items[0].Name != "pg-b" {
		t.Fatalf("left = %v", list.Items)
	}
}
