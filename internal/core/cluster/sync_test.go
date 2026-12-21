package cluster

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

func intp(v int) *int             { return &v }
func listp(v ...string) *[]string { return &v }

func instancePod(name, node, zone string) *corev1.Pod {
	labels := map[string]string{"cnpg.io/cluster": "pg", "cnpg.io/podRole": "instance"}
	if zone != "" {
		labels["topology.kubernetes.io/zone"] = zone
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, Labels: labels},
		Spec:       corev1.PodSpec{NodeName: node},
	}
}

func getPG(t *testing.T, c client.Reader) *cnpgv1.Cluster {
	t.Helper()
	var cl cnpgv1.Cluster
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "db", Name: "pg"}, &cl); err != nil {
		t.Fatal(err)
	}
	return &cl
}

func TestPlanSyncTurnOnAndEdit(t *testing.T) {
	ctx := context.Background()
	cl := threeNodes()
	c := opsClient(t, cl, instancePod("pg-1", "n1", "a"), instancePod("pg-2", "n2", "b"), instancePod("pg-3", "n3", "a"))

	s, err := GetSync(ctx, c, "db", "pg")
	if err != nil {
		t.Fatal(err)
	}
	if s.Enabled || !strings.HasPrefix(s.Summary, "asynchronous") || len(s.Domains) != 1 || s.Domains[0].Values["pg-2"] != "b" {
		t.Fatalf("sync = %+v", s)
	}

	p, err := PlanSync(ctx, c, SyncRequest{Namespace: "db", Cluster: "pg", Number: intp(1), PodFailureDomainKeys: listp("topology.kubernetes.io/zone")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.Title, "Turn on") || p.Confirm != "pg" || len(p.Diff) != 3 {
		t.Fatalf("plan = %+v diff %+v", p, p.Diff)
	}
	for _, d := range p.Diff {
		if d.Effect != change.Reload {
			t.Errorf("%s effect = %q", d.Field, d.Effect)
		}
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	got := getPG(t, c).Spec.PostgresConfiguration.Synchronous
	if got == nil || got.Method != cnpgv1.SynchronousReplicaConfigurationMethodAny || got.Number != 1 || got.PodFailureDomainKeys[0] != "topology.kubernetes.io/zone" {
		t.Fatalf("synchronous = %+v", got)
	}

	// Two in other zones are needed for number 2; only pg-2 differs from pg-1.
	p, err = PlanSync(ctx, c, SyncRequest{Namespace: "db", Cluster: "pg", Number: intp(2), DataDurability: strp("preferred")})
	if err != nil {
		t.Fatal(err)
	}
	if w := strings.Join(p.Warnings, "\n"); !strings.Contains(w, "Only 1 standby(s) are in a different failure domain") || strings.Contains(w, "writes stop whenever") {
		t.Fatalf("warnings = %s", w)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if got := getPG(t, c).Spec.PostgresConfiguration.Synchronous; got.Number != 2 || got.DataDurability != cnpgv1.DataDurabilityLevelPreferred || len(got.PodFailureDomainKeys) != 1 {
		t.Fatalf("synchronous = %+v", got)
	}
	// A plan made against number 1 no longer applies.
	if err := p.Apply(ctx, c, false); err == nil {
		t.Fatal("stale plan applied")
	}

	// Turn it off.
	p, err = PlanSync(ctx, c, SyncRequest{Namespace: "db", Cluster: "pg", Disable: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.Title, "Turn off") || !strings.Contains(strings.Join(p.Warnings, " "), "can lose") {
		t.Fatalf("plan = %+v", p)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if getPG(t, c).Spec.PostgresConfiguration.Synchronous != nil {
		t.Fatal("still synchronous")
	}
}

func TestPlanSyncMigratesLegacyFields(t *testing.T) {
	ctx := context.Background()
	cl := threeNodes()
	cl.Spec.MinSyncReplicas, cl.Spec.MaxSyncReplicas = 1, 2
	c := opsClient(t, cl)

	s, err := GetSync(ctx, c, "db", "pg")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Enabled || len(s.Warnings) == 0 || s.Warnings[0] != LegacySyncWarning {
		t.Fatalf("sync = %+v", s)
	}
	p, err := PlanSync(ctx, c, SyncRequest{Namespace: "db", Cluster: "pg", FailoverQuorum: boolp(true)})
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]change.FieldChange{}
	for _, d := range p.Diff {
		fields[d.Field] = d
	}
	if fields["postgresql.synchronous.number"].To != "2" || fields["postgresql.synchronous.dataDurability"].To != "preferred" ||
		!fields["minSyncReplicas"].Removed || !fields["maxSyncReplicas"].Removed || fields["postgresql.synchronous.failoverQuorum"].Effect != change.None {
		t.Fatalf("diff = %+v", p.Diff)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	got := getPG(t, c)
	if got.Spec.MinSyncReplicas != 0 || got.Spec.MaxSyncReplicas != 0 || got.Spec.PostgresConfiguration.Synchronous == nil || !got.Spec.PostgresConfiguration.Synchronous.FailoverQuorum {
		t.Fatalf("spec = %+v", got.Spec)
	}
}

func TestPlanSyncRefusals(t *testing.T) {
	ctx := context.Background()
	one := threeNodes()
	one.Name, one.Spec.Instances = "solo", 1
	cl := threeNodes()
	cl.Spec.PostgresConfiguration.Synchronous = &cnpgv1.SynchronousReplicaConfiguration{Method: "any", Number: 1}
	c := opsClient(t, cl, one)
	for want, req := range map[string]SyncRequest{
		"nothing to change":              {Cluster: "pg"},
		"already has":                    {Cluster: "pg", Number: intp(1)},
		"cannot wait for 3":              {Cluster: "pg", Number: intp(3)},
		"at least 1":                     {Cluster: "pg", Number: intp(0)},
		"use any (quorum) or first":      {Cluster: "pg", Method: strp("all")},
		"use required or preferred":      {Cluster: "pg", DataDurability: strp("strict")},
		"cannot both be set":             {Cluster: "pg", PodFailureDomainKeys: listp("a"), NodeFailureDomainKeys: listp("b")},
		"without standbyNamesPre":        {Cluster: "pg", DataDurability: strp("preferred"), StandbyNamesPre: listp("ext")},
		"give it alone":                  {Cluster: "pg", Disable: true, Number: intp(1)},
		"one instance":                   {Cluster: "solo", Number: intp(1)},
		"maxStandbyNamesFromCluster (0)": {Cluster: "pg", MaxStandbyNamesFromCluster: intp(0)},
	} {
		req.Namespace = "db"
		if _, err := PlanSync(ctx, c, req); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", want, err)
		}
	}
	// Every standby synchronous with required durability: allowed, warned.
	p, err := PlanSync(ctx, c, SyncRequest{Namespace: "db", Cluster: "pg", Number: intp(2)})
	if err != nil || !strings.Contains(strings.Join(p.Warnings, " "), "writes stop whenever any standby is down") {
		t.Fatalf("plan = %+v, %v", p, err)
	}
}

func boolp(b bool) *bool { return &b }
