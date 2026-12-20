package cluster

import (
	"bytes"
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

func strp(s string) *string { return &s }

func configured() *cnpgv1.Cluster {
	cl := threeNodes()
	cl.Status.InstancesStatus = map[cnpgv1.PodStatus][]string{cnpgv1.PodHealthy: {"pg-1", "pg-2", "pg-3"}}
	cl.Status.PGDataImageInfo = &cnpgv1.ImageInfo{MajorVersion: 17}
	cl.Spec.StorageConfiguration.StorageClass = strp("fast")
	cl.Spec.PostgresConfiguration.Parameters = map[string]string{"work_mem": "4MB", "max_connections": "200"}
	cl.Spec.Resources = corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")}}
	return cl
}

func TestRestartNeeded(t *testing.T) {
	for _, tc := range []struct {
		name  string
		major int
		want  bool
	}{
		{"shared_buffers", 17, true},
		{"work_mem", 17, false},
		{"autovacuum_max_workers", 17, true},
		{"autovacuum_max_workers", 18, false}, // reloadable from 18
		{"io_method", 18, true},
		{"made_up", 17, false},
	} {
		if got := RestartNeeded(tc.name, tc.major); got != tc.want {
			t.Errorf("RestartNeeded(%s, %d) = %v, want %v", tc.name, tc.major, got, tc.want)
		}
	}
	if paramKnown("io_method", 17) || !paramKnown("io_method", 18) || !paramKnown("pg_stat_statements.max", 17) {
		t.Error("paramKnown is wrong about version-specific or extension parameters")
	}
}

func TestPlanConfigParameters(t *testing.T) {
	ctx := context.Background()
	c := opsClient(t, configured())
	p, err := PlanConfig(ctx, c, ConfigRequest{Namespace: "db", Cluster: "pg",
		Set:   map[string]string{"work_mem": "16MB", "shared_buffers": "512MB", "max_connections": "200"},
		Unset: []string{"max_connections"}})
	if err == nil || !strings.Contains(err.Error(), "both set and unset") {
		t.Fatalf("err = %v", err)
	}
	p, err = PlanConfig(ctx, c, ConfigRequest{Namespace: "db", Cluster: "pg",
		Set: map[string]string{"work_mem": "16MB", "shared_buffers": "512MB"}, Unset: []string{"max_connections"}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "pg" || len(p.Diff) != 3 || p.Action != "cluster.config" || p.Target.Cluster != "pg" {
		t.Fatalf("confirm %q, diff %+v", p.Confirm, p.Diff)
	}
	byField := map[string]change.FieldChange{}
	for _, d := range p.Diff {
		byField[d.Field] = d
	}
	if d := byField["postgresql.parameters.shared_buffers"]; d.Effect != change.Restart || d.From != "" || d.To != "512MB" {
		t.Errorf("shared_buffers: %+v", d)
	}
	if d := byField["postgresql.parameters.work_mem"]; d.Effect != change.Reload || d.From != "4MB" {
		t.Errorf("work_mem: %+v", d)
	}
	if d := byField["postgresql.parameters.max_connections"]; !d.Removed || d.Effect != change.Restart {
		t.Errorf("max_connections: %+v", d)
	}
	if !strings.Contains(detail(p.Details, "Takes effect"), "restart of all 3") {
		t.Errorf("takes effect: %q", detail(p.Details, "Takes effect"))
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "restarts in place") {
		t.Errorf("warnings: %v", p.Warnings)
	}
	var buf bytes.Buffer
	change.WriteDiff(&buf, p.Diff)
	if !strings.Contains(buf.String(), "+ postgresql.parameters.shared_buffers  512MB  [restart]") || !strings.Contains(buf.String(), "(unset)  [restart]") {
		t.Errorf("diff text:\n%s", buf.String())
	}

	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"work_mem": "16MB", "shared_buffers": "512MB"}
	if len(got.Spec.PostgresConfiguration.Parameters) != 2 || got.Spec.PostgresConfiguration.Parameters["work_mem"] != "16MB" || got.Spec.PostgresConfiguration.Parameters["shared_buffers"] != "512MB" {
		t.Errorf("parameters = %v, want %v", got.Spec.PostgresConfiguration.Parameters, want)
	}
	// The plan was checked against the old parameters, so it is refused now.
	if err := p.Apply(ctx, c, false); err == nil {
		t.Error("applying a stale plan succeeded")
	}
}

func TestPlanConfigReloadOnly(t *testing.T) {
	ctx := context.Background()
	p, err := PlanConfig(ctx, opsClient(t, configured()), ConfigRequest{Namespace: "db", Cluster: "pg", Set: map[string]string{"log_min_duration_statement": "250ms"}})
	if err != nil {
		t.Fatal(err)
	}
	if detail(p.Details, "Takes effect") != "configuration reload, no restart" || len(p.Warnings) != 0 {
		t.Errorf("takes effect %q, warnings %v", detail(p.Details, "Takes effect"), p.Warnings)
	}
}

func TestPlanConfigRefusals(t *testing.T) {
	ctx := context.Background()
	c := opsClient(t, configured())
	for want, req := range map[string]ConfigRequest{
		"managed by the operator":          {Set: map[string]string{"archive_command": "/bin/true"}},
		"shared_preload_libraries":         {Set: map[string]string{"shared_preload_libraries": "pg_cron"}},
		"not a parameter of PostgreSQL 17": {Set: map[string]string{"io_method": "worker"}},
		"not a PostgreSQL parameter name":  {Set: map[string]string{"Work-Mem": "1MB"}},
		"nothing to unset":                 {Unset: []string{"shared_buffers"}},
		"nothing to change":                {Set: map[string]string{"work_mem": "4MB"}},
		"cannot shrink":                    {StorageSize: "512Mi"},
		"no separate WAL volume":           {WALStorageSize: "2Gi"},
		"above its limit":                  {Limits: ResourceEdit{Memory: strp("512Mi")}},
		"not a quantity":                   {Requests: ResourceEdit{CPU: strp("lots")}},
	} {
		req.Namespace, req.Cluster = "db", "pg"
		if _, err := PlanConfig(ctx, c, req); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: err = %v, want %q", req, err, want)
		}
	}
	// An extension parameter and an explicitly allowed unknown name pass.
	if _, err := PlanConfig(ctx, c, ConfigRequest{Namespace: "db", Cluster: "pg", Set: map[string]string{"pg_stat_statements.max": "10000"}}); err != nil {
		t.Error(err)
	}
	if _, err := PlanConfig(ctx, c, ConfigRequest{Namespace: "db", Cluster: "pg", Set: map[string]string{"io_method": "worker"}, AllowUnknown: true}); err != nil {
		t.Error(err)
	}
}

func TestPlanConfigResourcesAndStorage(t *testing.T) {
	ctx := context.Background()
	sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "fast"}, Provisioner: "x"}
	c := opsClient(t, configured(), sc)
	p, err := PlanConfig(ctx, c, ConfigRequest{Namespace: "db", Cluster: "pg",
		Requests:    ResourceEdit{CPU: strp("500m"), Memory: strp("2Gi")},
		Limits:      ResourceEdit{Memory: strp("2Gi")},
		StorageSize: "5Gi"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Diff) != 4 {
		t.Fatalf("diff = %+v", p.Diff)
	}
	if te := detail(p.Details, "Takes effect"); !strings.Contains(te, "rolling update of all 3") || !strings.Contains(te, "volumes grow online") {
		t.Errorf("takes effect %q", te)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "does not allow volume expansion") {
		t.Errorf("warnings: %v", p.Warnings)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var got cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	r := got.Spec.Resources
	if r.Requests.Cpu().String() != "500m" || r.Requests.Memory().String() != "2Gi" || r.Limits.Memory().String() != "2Gi" || got.Spec.StorageConfiguration.Size != "5Gi" {
		t.Errorf("resources %+v, size %s", r, got.Spec.StorageConfiguration.Size)
	}

	// Removing a value.
	p, err = PlanConfig(ctx, c, ConfigRequest{Namespace: "db", Cluster: "pg", Limits: ResourceEdit{Memory: strp("")}})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Diff[0].Removed || p.Diff[0].Effect != change.Rolling {
		t.Errorf("diff %+v", p.Diff)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Spec.Resources.Limits[corev1.ResourceMemory]; ok {
		t.Errorf("limit still set: %+v", got.Spec.Resources)
	}
}

func TestPlanConfigSupervised(t *testing.T) {
	cl := configured()
	cl.Spec.PrimaryUpdateStrategy = cnpgv1.PrimaryUpdateStrategySupervised
	p, err := PlanConfig(context.Background(), opsClient(t, cl), ConfigRequest{Namespace: "db", Cluster: "pg", Set: map[string]string{"max_connections": "100"}})
	if err != nil {
		t.Fatal(err)
	}
	w := strings.Join(p.Warnings, " ")
	if !strings.Contains(w, "supervised") || !strings.Contains(w, "restarts the primary first") {
		t.Errorf("warnings: %v", p.Warnings)
	}
}

func TestGetConfig(t *testing.T) {
	cfg, err := GetConfig(context.Background(), opsClient(t, configured()), "db", "pg")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MajorVersion != 17 || cfg.Parameters["work_mem"] != "4MB" || cfg.Requests.Memory != "1Gi" || cfg.PrimaryUpdateStrategy != "unsupervised" || cfg.StorageClass != "fast" {
		t.Errorf("config %+v", cfg)
	}
	found := false
	for _, p := range cfg.Catalog {
		if p.Name == "archive_command" && p.Managed != "" {
			found = true
		}
		if p.Name == "io_method" {
			t.Error("catalog for 17 lists io_method")
		}
	}
	if !found {
		t.Error("catalog does not mark archive_command as managed")
	}
}

func TestParseEdits(t *testing.T) {
	req, err := ParseEdits(`work_mem=16MB  postgresql.parameters.log_line_prefix='%m [%p] ' -max_wal_size resources.limits.cpu=none resources.requests.memory=8Gi storage.size=50Gi walStorage.size=20Gi`)
	if err != nil {
		t.Fatal(err)
	}
	if req.Set["work_mem"] != "16MB" || req.Set["log_line_prefix"] != "%m [%p] " || req.Unset[0] != "max_wal_size" ||
		req.Limits.CPU == nil || *req.Limits.CPU != "" || *req.Requests.Memory != "8Gi" || req.StorageSize != "50Gi" || req.WALStorageSize != "20Gi" {
		t.Errorf("req %+v", req)
	}
	for _, bad := range []string{"", "work_mem", "a=1 a=2", "x='open"} {
		if _, err := ParseEdits(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	if got := EditText("log_line_prefix", "%m [%p] "); got != "log_line_prefix='%m [%p] '" {
		t.Errorf("EditText = %s", got)
	}
}
