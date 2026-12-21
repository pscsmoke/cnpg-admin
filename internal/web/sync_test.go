package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

func TestSyncRetentionAndBackupDelete(t *testing.T) {
	cl := opsCluster()
	cl.Spec.Instances = 3
	cl.Spec.MaxSyncReplicas, cl.Spec.MinSyncReplicas = 1, 1
	cl.Spec.Backup = &cnpgv1.BackupConfiguration{BarmanObjectStore: &cnpgv1.BarmanObjectStoreConfiguration{DestinationPath: "s3://b"}}
	other := pgCluster()
	other.Name = "other"
	at := metav1.NewTime(t0.Add(-72 * 3600e9))
	bk := func(name, clusterName string) *cnpgv1.Backup {
		return &cnpgv1.Backup{
			ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name},
			Spec:       cnpgv1.BackupSpec{Cluster: cnpgv1.LocalObjectReference{Name: clusterName}, Method: cnpgv1.BackupMethodBarmanObjectStore},
			Status:     cnpgv1.BackupStatus{Phase: cnpgv1.BackupPhaseFailed, StartedAt: &at},
		}
	}
	h := newHarness(t, cl, other, bk("pg-bad", "pg"), bk("other-1", "other"))
	ctx := context.Background()
	get := func() *cnpgv1.Cluster {
		var got cnpgv1.Cluster
		if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
			t.Fatal(err)
		}
		return &got
	}

	w := h.do("GET", "/api/clusters/prod/db/pg/sync", nil)
	if w.Code != 200 {
		t.Fatalf("sync: %d %s", w.Code, w.Body)
	}
	if s := decodeBody[cluster.Sync](t, w); !s.Enabled || s.MaxSyncReplicas != 1 || len(s.Warnings) == 0 {
		t.Fatalf("sync = %+v", s)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/sync/plan", map[string]any{"number": 1, "nodeFailureDomainKeys": []string{"topology.kubernetes.io/zone"}})
	if w.Code != 200 {
		t.Fatalf("sync plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "cluster.sync" || p.Confirm != "pg" {
		t.Fatalf("plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	if got := get(); got.Spec.MaxSyncReplicas != 0 || got.Spec.PostgresConfiguration.Synchronous == nil {
		t.Fatalf("after = %+v", got.Spec)
	}

	w = h.do("POST", "/api/clusters/prod/db/pg/retention/plan", map[string]any{"policy": "14d"})
	if w.Code != 200 {
		t.Fatalf("retention plan: %d %s", w.Code, w.Body)
	}
	p = decodeBody[planView](t, w)
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	if got := get(); got.Spec.Backup.RetentionPolicy != "14d" {
		t.Fatalf("retention = %q", got.Spec.Backup.RetentionPolicy)
	}

	// Another cluster's backup cannot be deleted through this cluster's URL.
	if w := h.do("POST", "/api/clusters/prod/db/pg/backups/delete/plan", map[string]any{"names": []string{"other-1"}}); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "only backups of cluster pg") {
		t.Fatalf("other cluster: %d %s", w.Code, w.Body)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/backups/delete/plan", map[string]any{"failed": true})
	if w.Code != 200 {
		t.Fatalf("delete plan: %d %s", w.Code, w.Body)
	}
	p = decodeBody[planView](t, w)
	if p.Kind != "backup.delete" || p.Confirm != "pg-bad" {
		t.Fatalf("plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg-bad"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var b cnpgv1.Backup
	if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-bad"}, &b); err == nil {
		t.Fatal("backup still there")
	}
}
