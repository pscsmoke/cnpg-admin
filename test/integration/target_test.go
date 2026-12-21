//go:build integration

package integration

import (
	"context"
	"os"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

// TestBackupTargetsAgainstAPIServer creates, edits, attaches, migrates and
// deletes Barman Cloud plugin ObjectStores through the CLI against a real
// API server with the CNPG CRDs and the plugin's ObjectStore CRD, so strict
// field validation checks every spec this tool writes. It also reloads a
// cluster, sets in-place resize, and grants database privileges.
func TestBackupTargetsAgainstAPIServer(t *testing.T) {
	crd := os.Getenv("BARMAN_CRD")
	if crd == "" {
		t.Skip("BARMAN_CRD not set; run `make test-integration`")
	}
	c, kubeconfig := startAPIServerWith(t, crd)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "bt"}}); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig, "-n", "bt"}
	createCluster(t, c, "bt", "pg", 2, 2, cnpgv1.PhaseHealthy)
	old := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "bt", Name: "old"},
		Spec: cnpgv1.ClusterSpec{Instances: 1, StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}, Backup: &cnpgv1.BackupConfiguration{
			RetentionPolicy: "14d",
			BarmanObjectStore: &cnpgv1.BarmanObjectStoreConfiguration{
				DestinationPath: "s3://bucket/old",
				BarmanCredentials: cnpgv1.BarmanCredentials{AWS: &cnpgv1.S3Credentials{
					AccessKeyIDReference:     &cnpgv1.SecretKeySelector{LocalObjectReference: cnpgv1.LocalObjectReference{Name: "aws"}, Key: "ACCESS_KEY_ID"},
					SecretAccessKeyReference: &cnpgv1.SecretKeySelector{LocalObjectReference: cnpgv1.LocalObjectReference{Name: "aws"}, Key: "ACCESS_SECRET_KEY"},
				}},
				Wal: &cnpgv1.WalBackupConfiguration{Compression: "gzip"},
			},
		}},
	}
	if err := c.Create(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, &cnpgv1.ScheduledBackup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "bt", Name: "old-nightly"},
		Spec:       cnpgv1.ScheduledBackupSpec{Schedule: "@daily", Cluster: cnpgv1.LocalObjectReference{Name: "old"}, Method: cnpgv1.BackupMethodBarmanObjectStore},
	}); err != nil {
		t.Fatal(err)
	}

	// Create with keys from the environment: Secret + ObjectStore; the
	// values never reach the output.
	t.Setenv("ACCESS_KEY_ID", "AKIAEXAMPLE")
	t.Setenv("ACCESS_SECRET_KEY", "very-secret-value")
	out, errOut, err := run(t, append([]string{"backup", "target", "create", "s3-main", "--destination", "s3://acme/prod", "--credentials-from-env", "--retention", "30d", "--wal-compression", "zstd", "--encryption", "AES256"}, k...)...)
	if err != nil {
		t.Fatalf("create: %v\n%s%s", err, out, errOut)
	}
	if strings.Contains(out+errOut, "very-secret-value") || strings.Contains(out+errOut, "AKIAEXAMPLE") {
		t.Fatalf("credential leaked:\n%s%s", out, errOut)
	}
	var sec corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: "bt", Name: "s3-main-creds"}, &sec); err != nil || string(sec.Data["ACCESS_SECRET_KEY"]) != "very-secret-value" {
		t.Fatalf("secret: %v", err)
	}
	out, _, err = run(t, append([]string{"backup", "target", "create", "s3-main", "--destination", "s3://acme/prod", "-o", "yaml", "--dry-run", "--secret", "s3-main-creds"}, k...)...)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second create: %v\n%s", err, out)
	}
	// Workload identity and Azure/GCS shapes pass the plugin's schema.
	for _, args := range [][]string{
		{"azure", "--destination", "https://acct.blob.core.windows.net/pg/prod", "--auth", "azure-ad"},
		{"gcs", "--destination", "gs://acme/pg", "--auth", "gke", "--data-compression", "snappy"},
		{"minio", "--destination", "s3://pg/b", "--endpoint", "https://minio.minio:9000", "--endpoint-ca", "minio-ca", "--auth", "iam"},
	} {
		if _, errOut, err := run(t, append(append([]string{"backup", "target", "create"}, args...), k...)...); err != nil {
			t.Fatalf("create %s: %v\n%s", args[0], err, errOut)
		}
	}

	// Edit: compression; credentials rotate in place.
	t.Setenv("ACCESS_SECRET_KEY", "rotated")
	if _, errOut, err := run(t, append([]string{"backup", "target", "edit", "s3-main", "--data-compression", "zstd", "--credentials-from-env", "--yes"}, k...)...); err != nil {
		t.Fatalf("edit: %v\n%s", err, errOut)
	}
	_ = c.Get(ctx, types.NamespacedName{Namespace: "bt", Name: "s3-main-creds"}, &sec)
	if string(sec.Data["ACCESS_SECRET_KEY"]) != "rotated" {
		t.Fatal("secret not rotated")
	}

	// Attach to a cluster, then list and show.
	if _, errOut, err := run(t, append([]string{"backup", "target", "attach", "pg", "--store", "s3-main", "--yes"}, k...)...); err != nil {
		t.Fatalf("attach: %v\n%s", err, errOut)
	}
	var pg cnpgv1.Cluster
	_ = c.Get(ctx, types.NamespacedName{Namespace: "bt", Name: "pg"}, &pg)
	if s, _ := backup.StoreFor(&pg); s != "s3-main" {
		t.Fatalf("plugins = %+v", pg.Spec.Plugins)
	}
	out, errOut, err = run(t, append([]string{"backup", "target", "list"}, k...)...)
	if err != nil || !strings.Contains(out, "s3://acme/prod") || !strings.Contains(out, "s3/keys (s3-main-creds)") || !strings.Contains(errOut, "bt/old (s3://bucket/old)") {
		t.Fatalf("list: %v\n%s%s", err, out, errOut)
	}
	out, _, err = run(t, append([]string{"backup", "target", "show", "s3-main"}, k...)...)
	if err != nil || !strings.Contains(out, "WAL zstd, base backups zstd") || !strings.Contains(out, "Clusters:") {
		t.Fatalf("show: %v\n%s", err, out)
	}
	if _, _, err := run(t, append([]string{"backup", "target", "delete", "s3-main", "--yes"}, k...)...); err == nil || !strings.Contains(err.Error(), "used by pg") {
		t.Fatalf("delete in use: %v", err)
	}

	// Migrate the in-core cluster.
	if _, errOut, err := run(t, append([]string{"backup", "target", "migrate", "old", "--yes"}, k...)...); err != nil {
		t.Fatalf("migrate: %v\n%s", err, errOut)
	}
	_ = c.Get(ctx, types.NamespacedName{Namespace: "bt", Name: "old"}, old)
	if old.Spec.Backup != nil && old.Spec.Backup.BarmanObjectStore != nil {
		t.Fatal("in-core config left")
	}
	store := &unstructured.Unstructured{}
	store.SetGroupVersionKind(backup.ObjectStoreGVK)
	if err := c.Get(ctx, types.NamespacedName{Namespace: "bt", Name: "old-store"}, store); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := unstructured.NestedString(store.Object, "spec", "retentionPolicy"); r != "14d" {
		t.Fatalf("store = %v", store.Object)
	}
	var sb cnpgv1.ScheduledBackup
	_ = c.Get(ctx, types.NamespacedName{Namespace: "bt", Name: "old-nightly"}, &sb)
	if sb.Spec.Method != cnpgv1.BackupMethodPlugin {
		t.Fatalf("schedule = %+v", sb.Spec)
	}

	// Detach, then delete.
	if _, errOut, err := run(t, append([]string{"backup", "target", "detach", "pg", "--yes"}, k...)...); err != nil {
		t.Fatalf("detach: %v\n%s", err, errOut)
	}
	if _, errOut, err := run(t, append([]string{"backup", "target", "delete", "s3-main", "--yes"}, k...)...); err != nil {
		t.Fatalf("delete: %v\n%s", err, errOut)
	}

	// Reload and in-place resize.
	if _, errOut, err := run(t, append([]string{"cluster", "reload", "pg"}, k...)...); err != nil {
		t.Fatalf("reload: %v\n%s", err, errOut)
	}
	_ = c.Get(ctx, types.NamespacedName{Namespace: "bt", Name: "pg"}, &pg)
	if pg.Annotations[cluster.ReloadAnnotation] == "" {
		t.Fatal("reload annotation missing")
	}
	// resourcesUpdateStrategy and database permissions arrived in CNPG 1.31.
	clusterCRD := &unstructured.Unstructured{}
	clusterCRD.SetAPIVersion("apiextensions.k8s.io/v1")
	clusterCRD.SetKind("CustomResourceDefinition")
	if err := c.Get(ctx, types.NamespacedName{Name: "clusters.postgresql.cnpg.io"}, clusterCRD); err != nil {
		t.Fatal(err)
	}
	is131 := strings.Contains(mustJSON(t, clusterCRD.Object["spec"]), `"resourcesUpdateStrategy":{`)
	out, errOut, err = run(t, append([]string{"cluster", "config", "set", "pg", "--resources-update-strategy", "inPlace", "--cpu-request", "2", "--yes"}, k...)...)
	if !is131 {
		if err == nil || !strings.Contains(err.Error(), "in-place resize needs CNPG 1.31") {
			t.Fatalf("want advice about CNPG 1.31, got %v", err)
		}
		return
	}
	if err != nil || !strings.Contains(out, "[in-place resize]") {
		t.Fatalf("in place: %v\n%s%s", err, out, errOut)
	}
	_ = c.Get(ctx, types.NamespacedName{Namespace: "bt", Name: "pg"}, &pg)
	if pg.Spec.ResourcesUpdateStrategy != cnpgv1.ResourcesUpdateStrategyInPlace {
		t.Fatalf("strategy = %q", pg.Spec.ResourcesUpdateStrategy)
	}

	// Database permissions.
	if err := c.Create(ctx, &cnpgv1.Database{
		ObjectMeta: metav1.ObjectMeta{Namespace: "bt", Name: "pg-orders"},
		Spec: cnpgv1.DatabaseSpec{ClusterRef: corev1.LocalObjectReference{Name: "pg"}, Name: "orders", Owner: "app",
			Schemas: []cnpgv1.SchemaSpec{{DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: "sales", Ensure: cnpgv1.EnsurePresent}}}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, errOut, err := run(t, append([]string{"database", "grant", "orders", "--cluster", "pg", "--privilege", "connect,temporary", "--role", "app"}, k...)...); err != nil {
		t.Fatalf("grant: %v\n%s", err, errOut)
	}
	if _, errOut, err := run(t, append([]string{"database", "revoke", "orders", "--cluster", "pg", "--privilege", "connect", "--role", "public", "--yes"}, k...)...); err != nil {
		t.Fatalf("revoke: %v\n%s", err, errOut)
	}
	if _, errOut, err := run(t, append([]string{"database", "grant", "orders", "--cluster", "pg", "--schema", "sales", "--privilege", "usage", "--role", "app"}, k...)...); err != nil {
		t.Fatalf("schema grant: %v\n%s", err, errOut)
	}
	out, _, err = run(t, append([]string{"database", "grants", "orders", "--cluster", "pg"}, k...)...)
	if err != nil || !strings.Contains(out, "public") || !strings.Contains(out, "schema sales") {
		t.Fatalf("grants: %v\n%s", err, out)
	}
}
