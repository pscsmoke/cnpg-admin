package cluster

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

func TestPlanDelete(t *testing.T) {
	ctx := context.Background()
	pg := threeNodes()
	pg.UID = "uid-pg"
	pvc := func(name string) *corev1.PersistentVolumeClaim {
		return &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, Labels: map[string]string{"cnpg.io/cluster": "pg"}},
			Spec: corev1.PersistentVolumeClaimSpec{Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")}}},
		}
	}
	follower := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-dr"},
		Spec: cnpgv1.ClusterSpec{Instances: 1, ExternalClusters: []cnpgv1.ExternalCluster{
			{Name: "src", ConnectionParameters: map[string]string{"host": "pg-rw.db.svc"}}}},
	}
	sched := &cnpgv1.ScheduledBackup{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "nightly"},
		Spec: cnpgv1.ScheduledBackupSpec{Schedule: "0 0 0 * * *", Cluster: cnpgv1.LocalObjectReference{Name: "pg"}}}
	owned := &cnpgv1.Backup{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "owned",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "postgresql.cnpg.io/v1", Kind: "Cluster", Name: "pg", UID: "uid-pg"}}},
		Spec: cnpgv1.BackupSpec{Cluster: cnpgv1.LocalObjectReference{Name: "pg"}}}
	kept := &cnpgv1.Backup{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "kept"},
		Spec: cnpgv1.BackupSpec{Cluster: cnpgv1.LocalObjectReference{Name: "pg"}}}
	c := opsClient(t, pg, follower, pvc("pg-1"), pvc("pg-2"), sched, owned, kept)

	p, err := PlanDelete(ctx, c, DeleteRequest{Namespace: "db", Cluster: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || p.Confirm != "db/pg" || len(p.Steps) != 1 || p.Steps[0].Verb != change.Delete || p.Steps[0].Object.GetUID() != "uid-pg" {
		t.Fatalf("plan = %+v", p)
	}
	text := planText(p)
	for _, want := range []string{"2 PersistentVolumeClaim(s) deleted, 20Gi", "ScheduledBackup: nightly", "Backup: kept", "cannot be undone",
		"No backup is configured", "Cluster pg-dr replicates or bootstraps from this cluster", "ScheduledBackups that name it stay"} {
		if !strings.Contains(text, want) {
			t.Errorf("plan lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "owned") {
		t.Errorf("an owned Backup is listed as kept:\n%s", text)
	}

	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var gone cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &gone); err == nil {
		t.Fatal("cluster still there")
	}
	if _, err := PlanDelete(ctx, c, DeleteRequest{Namespace: "db", Cluster: "pg"}); err == nil {
		t.Fatal("planning to delete a missing cluster worked")
	}
}

func planText(p *change.Plan) string {
	var b strings.Builder
	b.WriteString(p.Title + "\n")
	for _, d := range p.Details {
		b.WriteString(d.Label + ": " + d.Value + "\n")
	}
	for _, w := range p.Warnings {
		b.WriteString("! " + w + "\n")
	}
	return b.String()
}
