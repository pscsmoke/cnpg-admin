package cluster

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func node(name, zone string, labels map[string]string, taints ...corev1.Taint) *corev1.Node {
	l := map[string]string{ZoneKey: zone}
	for k, v := range labels {
		l[k] = v
	}
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: l}, Spec: corev1.NodeSpec{Taints: taints}}
}

func placedPod(name, nodeName string) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, Labels: map[string]string{"cnpg.io/cluster": "pg", "cnpg.io/podRole": "instance"}},
		Spec: corev1.PodSpec{NodeName: nodeName}}
}

func TestScheduling(t *testing.T) {
	ctx := context.Background()
	taint := corev1.Taint{Key: "dedicated", Value: "postgres", Effect: corev1.TaintEffectNoSchedule}
	c := opsClient(t, threeNodes(),
		node("n1", "a", map[string]string{"pool": "db"}, taint), node("n2", "a", map[string]string{"pool": "db"}, taint), node("n3", "b", nil),
		placedPod("pg-1", "n3"), placedPod("pg-2", "n3"), placedPod("pg-3", "n3"))
	s, err := GetScheduling(ctx, c, "db", "pg")
	if err != nil {
		t.Fatal(err)
	}
	if s.AntiAffinity != "preferred" || !s.PDB || s.MatchingNodes != 1 || len(s.Placement) != 3 || !s.Placement[0].Primary {
		t.Fatalf("scheduling = %+v", s)
	}
	w := strings.Join(s.Warnings, " ")
	if !strings.Contains(w, "share node n3") || !strings.Contains(w, "one zone") || !strings.Contains(w, "Only 1 node") {
		t.Fatalf("warnings = %v", s.Warnings)
	}

	sel := map[string]string{"pool": "db"}
	tol := []string{"dedicated=postgres:NoSchedule"}
	req := SchedulingRequest{Namespace: "db", Cluster: "pg", AntiAffinity: sp("required"), NodeSelector: &sel, Tolerations: &tol,
		ZoneSpread: sp("preferred"), PrimaryUpdateMethod: sp("switchover"), PDB: sp(false)}
	p, err := PlanScheduling(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "pg" || len(p.Diff) != 6 {
		t.Fatalf("diff = %+v", p.Diff)
	}
	pw := strings.Join(p.Warnings, " ")
	if !strings.Contains(pw, "Only 2 node(s)") || !strings.Contains(pw, "PodDisruptionBudget") {
		t.Fatalf("warnings = %v", p.Warnings)
	}
	applyBoth(t, c, p)
	got := reread(t, c, "pg")
	a := got.Spec.Affinity
	if a.PodAntiAffinityType != "required" || a.NodeSelector["pool"] != "db" || len(a.Tolerations) != 1 || a.Tolerations[0].Operator != corev1.TolerationOpEqual ||
		len(got.Spec.TopologySpreadConstraints) != 1 || got.Spec.PrimaryUpdateMethod != cnpgv1.PrimaryUpdateMethodSwitchover || *got.Spec.EnablePDB {
		t.Fatalf("spec = %+v", got.Spec)
	}
	s, _ = GetScheduling(ctx, c, "db", "pg")
	if s.ZoneSpread != "preferred" || s.MatchingNodes != 2 || s.Tolerations[0] != "dedicated=postgres:NoSchedule" {
		t.Fatalf("scheduling = %+v", s)
	}

	// Clearing: the spread constraint someone else wrote stays.
	got.Spec.TopologySpreadConstraints = append(got.Spec.TopologySpreadConstraints, corev1.TopologySpreadConstraint{MaxSkew: 2, TopologyKey: "kubernetes.io/hostname", WhenUnsatisfiable: corev1.ScheduleAnyway})
	if err := c.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	empty := map[string]string{}
	none := []string{}
	p, err = PlanScheduling(ctx, c, SchedulingRequest{Namespace: "db", Cluster: "pg", NodeSelector: &empty, Tolerations: &none, ZoneSpread: sp("off"), AntiAffinity: sp("off")})
	if err != nil {
		t.Fatal(err)
	}
	applyBoth(t, c, p)
	got = reread(t, c, "pg")
	if len(got.Spec.Affinity.NodeSelector) != 0 || len(got.Spec.Affinity.Tolerations) != 0 || len(got.Spec.TopologySpreadConstraints) != 1 ||
		got.Spec.TopologySpreadConstraints[0].MaxSkew != 2 || *got.Spec.Affinity.EnablePodAntiAffinity {
		t.Fatalf("spec = %+v", got.Spec)
	}

	for _, tc := range []struct {
		req  SchedulingRequest
		want string
	}{
		{SchedulingRequest{AntiAffinity: sp("sometimes")}, "anti-affinity"},
		{SchedulingRequest{Tolerations: &[]string{"x:Never"}}, "effect"},
		{SchedulingRequest{Tolerations: &[]string{"=v"}}, "taint key"},
		{SchedulingRequest{PriorityClassName: sp("Bad Name")}, "priority class"},
		{SchedulingRequest{PDB: sp(false)}, "nothing to change"},
	} {
		tc.req.Namespace, tc.req.Cluster = "db", "pg"
		_, err := PlanScheduling(ctx, c, tc.req)
		wantErr(t, err, tc.want)
	}
}

func TestParseToleration(t *testing.T) {
	for in, want := range map[string]string{
		"dedicated=postgres:NoSchedule": "dedicated=postgres:NoSchedule",
		"gpu:noexecute":                 "gpu:NoExecute",
		"spot":                          "spot",
		"spot=true":                     "spot=true",
	} {
		tt, err := ParseToleration(in)
		if err != nil || FormatToleration(tt) != want {
			t.Fatalf("%s -> %+v %v", in, tt, err)
		}
	}
}

func sp[T any](v T) *T { return &v }
