package web

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

func TestLifecyclePlans(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-2"}}
	h := newHarness(t, opsCluster(), pod)
	ctx := context.Background()
	get := func() *cnpgv1.Cluster {
		var cl cnpgv1.Cluster
		if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &cl); err != nil {
			t.Fatal(err)
		}
		return &cl
	}
	plan := func(path string, body any, kind, confirm string) {
		t.Helper()
		w := h.do("POST", "/api/clusters/prod/db/pg/"+path, body)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		p := decodeBody[planView](t, w)
		if p.Kind != kind || p.Confirm != confirm {
			t.Fatalf("%s plan = %+v", path, p)
		}
		if confirm != "" {
			if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != http.StatusBadRequest {
				t.Fatalf("%s applied without the typed name: %d", path, w.Code)
			}
			p = decodeBody[planView](t, h.do("POST", "/api/clusters/prod/db/pg/"+path, body))
		}
		if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": confirm}); w.Code != 200 {
			t.Fatalf("%s apply: %d %s", path, w.Code, w.Body)
		}
	}

	plan("hibernate/plan", map[string]bool{"on": true}, "cluster.hibernate", "pg")
	if get().Annotations[cluster.HibernationAnnotation] != "on" {
		t.Fatal("not hibernated")
	}
	if w := h.do("POST", "/api/clusters/prod/db/pg/restart/plan", map[string]string{}); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "hibernated") {
		t.Fatalf("restart while hibernated: %d %s", w.Code, w.Body)
	}
	plan("hibernate/plan", map[string]bool{"on": false}, "cluster.hibernate", "")

	plan("fence/plan", map[string]any{"instance": "pg-2", "on": true}, "cluster.fence", "pg-2")
	d := decodeBody[cluster.Detail](t, h.do("GET", "/api/clusters/prod/db/pg", nil))
	if len(d.Fenced) != 1 || !d.Instances[1].Fenced {
		t.Fatalf("detail fenced = %v, instances = %+v", d.Fenced, d.Instances)
	}
	plan("fence/plan", map[string]any{"instance": "*", "on": false}, "cluster.fence", "")

	plan("restart/plan", map[string]string{}, "cluster.restart", "pg")
	if get().Annotations[cluster.RestartAnnotation] == "" {
		t.Fatal("no rolling restart")
	}
	plan("restart/plan", map[string]string{"instance": "pg-2"}, "cluster.restart", "pg-2")
	if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-2"}, &corev1.Pod{}); !apierrors.IsNotFound(err) {
		t.Fatalf("pod: %v", err)
	}

	if w := h.do("POST", "/api/clusters/prod/db/pg/replica/promote/plan", map[string]string{}); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "not a replica cluster") {
		t.Fatalf("promote: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/api/clusters/prod/db/pg/fence/plan", map[string]any{"instance": "pg-1", "bogus": 1}); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d %s", w.Code, w.Body)
	}
}

func TestPromoteReplicaClusterPlan(t *testing.T) {
	cl := opsCluster()
	cl.Spec.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Primary: "east", Source: "east"}
	h := newHarness(t, cl)
	token := base64.StdEncoding.EncodeToString([]byte(`{"latestCheckpointTimelineID":2}`))
	w := h.do("POST", "/api/clusters/prod/db/pg/replica/promote/plan", map[string]string{"token": token})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "cluster.replica.promote" || p.Confirm != "pg" || p.Destructive {
		t.Fatalf("plan = %+v", p)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/replica/promote/plan", map[string]bool{"withoutToken": true})
	if p := decodeBody[planView](t, w); !p.Destructive {
		t.Fatalf("without token should be destructive: %+v", p)
	}
	d := decodeBody[cluster.Detail](t, h.do("GET", "/api/clusters/prod/db/pg", nil))
	if !d.Replica || !d.Topology.Distributed || d.Topology.Primary != "east" {
		t.Fatalf("topology = %+v", d.Topology)
	}
}

func TestDestroyAndMaintenancePlans(t *testing.T) {
	owner := []metav1.OwnerReference{{APIVersion: "postgresql.cnpg.io/v1", Kind: "Cluster", Name: "pg", UID: "u", Controller: boolPtr(true)}}
	labels := map[string]string{cluster.InstanceNameLabel: "pg-2", cluster.ClusterLabel: "pg"}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-2", Labels: labels, OwnerReferences: owner}}
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-2", Labels: labels, OwnerReferences: owner}}
	h := newHarness(t, opsCluster(), pod, pvc)
	ctx := context.Background()

	w := h.do("POST", "/api/clusters/prod/db/pg/destroy/plan", map[string]any{"instance": "2"})
	if w.Code != 200 {
		t.Fatalf("destroy plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "instance.destroy" || p.Confirm != "pg-2" || !p.Destructive || len(p.Steps) != 2 {
		t.Fatalf("plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg-2"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-2"}, &corev1.PersistentVolumeClaim{}); !apierrors.IsNotFound(err) {
		t.Fatalf("pvc: %v", err)
	}

	w = h.do("POST", "/api/clusters/prod/db/pg/maintenance/plan", map[string]any{"inProgress": true, "reusePVC": false})
	if w.Code != 200 {
		t.Fatalf("maintenance plan: %d %s", w.Code, w.Body)
	}
	p = decodeBody[planView](t, w)
	if p.Kind != "cluster.maintenance" || p.Confirm != "pg" {
		t.Fatalf("plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	d := decodeBody[cluster.Detail](t, h.do("GET", "/api/clusters/prod/db/pg", nil))
	if !d.Maintenance.InProgress || d.Maintenance.ReusePVC {
		t.Fatalf("maintenance = %+v", d.Maintenance)
	}
}

func boolPtr(b bool) *bool { return &b }
