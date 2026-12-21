package cluster

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func suggestion(a *Advice, name string) *Suggestion {
	for i := range a.Suggestions {
		if a.Suggestions[i].Name == name {
			return &a.Suggestions[i]
		}
	}
	return nil
}

func TestAdvise(t *testing.T) {
	cl := threeNodes()
	cl.Spec.Resources.Limits = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourceCPU: resource.MustParse("4")}
	cl.Spec.StorageConfiguration.Size = "100Gi"
	cl.Spec.PostgresConfiguration.Parameters = map[string]string{"effective_cache_size": "6GB", "random_page_cost": "1.1"}
	a, err := Advise(cl, "")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"shared_buffers": "2GB", "maintenance_work_mem": "512MB", "max_wal_size": "8GB"} {
		s := suggestion(a, name)
		if s == nil || s.Suggested != want {
			t.Errorf("%s = %+v, want %s", name, s, want)
		}
	}
	if s := suggestion(a, "shared_buffers"); !s.Default || s.Current != "128MB" {
		t.Errorf("shared_buffers = %+v", s)
	}
	if !contains(a.Fine, "effective_cache_size") || !contains(a.Fine, "random_page_cost") || !contains(a.Fine, "max_parallel_workers_per_gather") {
		t.Errorf("fine = %v", a.Fine)
	}
	if s := suggestion(a, "work_mem"); s == nil || s.Suggested != "10MB" {
		t.Errorf("work_mem = %+v", s)
	}
	req := a.Request([]string{"shared_buffers"})
	if len(req.Set) != 1 || req.Set["shared_buffers"] != "2GB" {
		t.Errorf("request = %+v", req)
	}
	c := opsClient(t, cl)
	p, err := PlanConfig(context.Background(), c, a.Request(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Diff) != len(a.Suggestions) {
		t.Errorf("diff = %d, suggestions %d", len(p.Diff), len(a.Suggestions))
	}
}

func TestAdviseSmallVolumeAndOLAP(t *testing.T) {
	cl := threeNodes()
	cl.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")}
	cl.Spec.StorageConfiguration.Size = "4Gi"
	a, err := Advise(cl, "olap")
	if err != nil {
		t.Fatal(err)
	}
	if !contains(a.Fine, "max_wal_size") {
		t.Errorf("max_wal_size should be capped to the 1GB default: %+v", a)
	}
	if s := suggestion(a, "default_statistics_target"); s == nil || s.Suggested != "500" {
		t.Errorf("stats = %+v", s)
	}
	if suggestion(a, "max_parallel_workers_per_gather") != nil {
		t.Error("parallel advice without a CPU figure")
	}
	if n := strings.Join(a.Notes, " "); !strings.Contains(n, "memory request") || !strings.Contains(n, "quarter of the 4Gi") {
		t.Errorf("notes = %v", a.Notes)
	}
	if _, err := Advise(threeNodes(), ""); err == nil || !strings.Contains(err.Error(), "no memory") {
		t.Errorf("err = %v", err)
	}
	if _, err := Advise(cl, "batch"); err == nil {
		t.Error("accepted an unknown workload")
	}
}
