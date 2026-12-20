//go:build integration

package integration

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"

	"github.com/pscsmoke/cnpg-admin/internal/cli"
	"github.com/pscsmoke/cnpg-admin/internal/core/restore"
)

func runWithInput(t *testing.T, in string, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd := cli.NewRootCommand(&out, &errOut)
	cmd.SetIn(strings.NewReader(in))
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return out.String(), errOut.String(), err
}

func TestRestoreAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "databases"}}); err != nil {
		t.Fatal(err)
	}
	yes := true
	src := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "databases", Name: "orders"},
		Spec: cnpgv1.ClusterSpec{
			Instances:            3,
			StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"},
			Plugins: []cnpgv1.PluginConfiguration{{
				Name: restore.BarmanCloudPlugin, IsWALArchiver: &yes,
				Parameters: map[string]string{"barmanObjectName": "s3-store"},
			}},
		},
	}
	if err := c.Create(ctx, src); err != nil {
		t.Fatal(err)
	}
	bk := &cnpgv1.Backup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "databases", Name: "orders-nightly"},
		Spec: cnpgv1.BackupSpec{
			Cluster: cnpgv1.LocalObjectReference{Name: "orders"}, Method: cnpgv1.BackupMethodPlugin,
			PluginConfiguration: &cnpgv1.BackupPluginConfiguration{Name: restore.BarmanCloudPlugin},
		},
	}
	if err := c.Create(ctx, bk); err != nil {
		t.Fatal(err)
	}
	stopped := metav1.NewTime(time.Now().Add(-2 * time.Hour).Truncate(time.Second))
	bk.Status = cnpgv1.BackupStatus{Phase: cnpgv1.BackupPhaseCompleted, Method: cnpgv1.BackupMethodPlugin, BackupID: "20261220T010000", StoppedAt: &stopped}
	if err := c.Status().Update(ctx, bk); err != nil {
		t.Fatal(err)
	}
	k := []string{"--kubeconfig", kubeconfig}
	exists := func(name string) bool {
		var cl cnpgv1.Cluster
		return c.Get(ctx, types.NamespacedName{Namespace: "databases", Name: name}, &cl) == nil
	}

	t.Run("backup list", func(t *testing.T) {
		out, _, err := run(t, append(k, "backup", "list", "--cluster", "orders")...)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "orders-nightly") || !strings.Contains(out, "20261220T010000") {
			t.Fatalf("output:\n%s", out)
		}
	})

	t.Run("dry run prints an applyable manifest and creates nothing", func(t *testing.T) {
		target := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
		out, errOut, err := run(t, append(k, "cluster", "restore", "orders-pitr", "--from", "orders", "--target-time", target, "--dry-run", "-o", "yaml")...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		t.Logf("\n%s\n%s", errOut, out)
		var m restore.Manifest
		if err := yaml.Unmarshal([]byte(out), &m); err != nil {
			t.Fatal(err)
		}
		rec := m.Spec.Bootstrap.Recovery
		if m.Kind != "Cluster" || rec == nil || rec.Source != restore.SourceName || rec.RecoveryTarget.TargetTime != target {
			t.Fatalf("manifest = %+v", m)
		}
		if !strings.Contains(errOut, "Nothing was created") || exists("orders-pitr") {
			t.Fatal("dry run must not create")
		}
	})

	t.Run("wrong confirmation creates nothing", func(t *testing.T) {
		_, _, err := runWithInput(t, "orders\n", append(k, "cluster", "restore", "orders-copy", "--from", "orders")...)
		if err == nil || !strings.Contains(err.Error(), "not confirmed") || exists("orders-copy") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("typed confirmation creates the cluster from a Backup", func(t *testing.T) {
		_, errOut, err := runWithInput(t, "orders-copy\n", append(k, "cluster", "restore", "orders-copy", "--backup", "orders-nightly", "--instances", "1")...)
		if err != nil {
			t.Fatalf("%v\n%s", err, errOut)
		}
		var cl cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: "databases", Name: "orders-copy"}, &cl); err != nil {
			t.Fatal(err)
		}
		rec := cl.Spec.Bootstrap.Recovery
		if cl.Spec.Instances != 1 || rec.RecoveryTarget == nil || rec.RecoveryTarget.BackupID != "20261220T010000" {
			t.Fatalf("spec = %+v", cl.Spec)
		}
	})

	t.Run("existing cluster is never replaced", func(t *testing.T) {
		_, _, err := run(t, append(k, "cluster", "restore", "orders-copy", "--from", "orders", "--yes")...)
		if err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("err = %v", err)
		}
	})
}
