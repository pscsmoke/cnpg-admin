package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

func TestServicesAPI(t *testing.T) {
	h := newHarness(t, opsCluster())
	ctx := context.Background()
	w := h.do("GET", "/api/clusters/prod/db/pg/services", nil)
	if w.Code != 200 {
		t.Fatalf("services: %d %s", w.Code, w.Body)
	}
	if s := decodeBody[cluster.ServiceSet](t, w); len(s.Services) != 3 || s.Services[0].Name != "pg-rw" {
		t.Fatalf("services = %+v", s)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/services/plan", map[string]any{"action": "add", "name": "pg-ext", "sourceRanges": []string{"10.0.0.0/8"}})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "cluster.service" || p.Destructive {
		t.Fatalf("plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var got cnpgv1.Cluster
	if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	if a := got.Spec.Managed.Services.Additional; len(a) != 1 || a[0].ServiceTemplate.ObjectMeta.Name != "pg-ext" {
		t.Fatalf("additional = %+v", a)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/services/plan", map[string]any{"action": "remove", "name": "pg-ext"})
	if p := decodeBody[planView](t, w); w.Code != 200 || p.Kind != "cluster.service.remove" || p.Confirm != "pg-ext" {
		t.Fatalf("remove plan: %d %+v", w.Code, p)
	}
	if w := h.do("POST", "/api/clusters/prod/db/pg/services/plan", map[string]any{"action": "disable", "name": "rw"}); w.Code != 422 {
		t.Fatalf("disable rw: %d %s", w.Code, w.Body)
	}
}

func TestSlotsAPI(t *testing.T) {
	cl := opsCluster()
	cl.Spec.Instances = 3
	cl.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:17.5"
	h := newHarness(t, cl)
	w := h.do("GET", "/api/clusters/prod/db/pg/slots", nil)
	if s := decodeBody[cluster.Slots](t, w); w.Code != 200 || !s.HighAvailability || s.Major != 17 {
		t.Fatalf("slots: %d %s", w.Code, w.Body)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/slots/plan", map[string]any{"synchronizeLogicalDecoding": true})
	p := decodeBody[planView](t, w)
	if w.Code != 200 || p.Kind != "cluster.slots" || len(p.Diff) != 2 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var got cnpgv1.Cluster
	if err := h.c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Spec.ReplicationSlots.HighAvailability.SynchronizeLogicalDecoding {
		t.Fatalf("slots = %+v", got.Spec.ReplicationSlots)
	}
}

func TestSchedulingAPI(t *testing.T) {
	cl := opsCluster()
	cl.Spec.Instances = 3
	h := newHarness(t, cl)
	w := h.do("GET", "/api/clusters/prod/db/pg/scheduling", nil)
	if s := decodeBody[cluster.Scheduling](t, w); w.Code != 200 || s.AntiAffinity != "preferred" || !s.PDB {
		t.Fatalf("scheduling: %d %s", w.Code, w.Body)
	}
	w = h.do("POST", "/api/clusters/prod/db/pg/scheduling/plan", map[string]any{"antiAffinity": "required", "zoneSpread": "preferred"})
	p := decodeBody[planView](t, w)
	if w.Code != 200 || p.Kind != "cluster.scheduling" || p.Confirm != "pg" || len(p.Diff) != 2 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var got cnpgv1.Cluster
	if err := h.c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Affinity.PodAntiAffinityType != cnpgv1.PodAntiAffinityTypeRequired || len(got.Spec.TopologySpreadConstraints) != 1 {
		t.Fatalf("spec = %+v %+v", got.Spec.Affinity, got.Spec.TopologySpreadConstraints)
	}
}

func TestTuningAPI(t *testing.T) {
	cl := opsCluster()
	h := newHarness(t, cl)
	if w := h.do("GET", "/api/clusters/prod/db/pg/tuning", nil); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "no memory") {
		t.Fatalf("without memory: %d %s", w.Code, w.Body)
	}
	cl2 := opsCluster()
	cl2.Name = "big"
	cl2.Spec.Resources.Limits = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("16Gi")}
	h = newHarness(t, cl2)
	w := h.do("GET", "/api/clusters/prod/db/big/tuning?workload=olap", nil)
	if a := decodeBody[cluster.Advice](t, w); w.Code != 200 || a.Workload != "olap" || len(a.Suggestions) == 0 {
		t.Fatalf("advice: %d %s", w.Code, w.Body)
	}
}

func TestExtensionsAPI(t *testing.T) {
	cl := pgCluster()
	cl.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:18.1-minimal-trixie"
	h := newHarness(t, cl)
	base := "/api/clusters/prod/db/pg/extensions"
	w := h.do("GET", base, nil)
	if x := decodeBody[cluster.Extensions](t, w); w.Code != 200 || !x.Supported || x.Major != 18 {
		t.Fatalf("get: %d %s", w.Code, w.Body)
	}
	w = h.do("POST", base+"/plan", map[string]any{"name": "pgvector", "image": "ghcr.io/cloudnative-pg/pgvector:0.8.1-18-trixie"})
	p := decodeBody[planView](t, w)
	if w.Code != 200 || p.Kind != "cluster.extension.set" {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	w = h.do("GET", base, nil)
	if x := decodeBody[cluster.Extensions](t, w); len(x.Items) != 1 || x.Items[0].Name != "pgvector" {
		t.Fatalf("after: %s", w.Body)
	}
	w = h.do("POST", base+"/remove/plan", map[string]any{"name": "pgvector"})
	if p := decodeBody[planView](t, w); w.Code != 200 || p.Kind != "cluster.extension.remove" {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
}
