package inspect

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

// fakeRunner answers by query and records what was run.
type fakeRunner struct {
	server   any
	activity map[string]any // by pod
	objects  map[string]any // by database
	detail   any
	fail     map[string]error // by pod
	calls    []string
	// insights
	sessions   map[string]any // by pod
	stmtCheck  map[string]any // by database
	statements any
}

func (f *fakeRunner) Run(_ context.Context, ns, pod, db, q string) ([]byte, error) {
	f.calls = append(f.calls, pod+"/"+db)
	if err := f.fail[pod]; err != nil {
		return nil, err
	}
	var v any
	switch q {
	case serverQuery:
		v = f.server
	case activityQuery:
		v = f.activity[pod]
	case objectsQuery:
		v = f.objects[db]
	case detailQuery:
		v = f.detail
	case sessionsQuery:
		v = f.sessions[pod]
	case statementsCheckQuery:
		v = f.stmtCheck[db]
	default:
		if strings.HasPrefix(q, "SELECT json_build_object('statements'") {
			v = f.statements
			break
		}
		return nil, errors.New("unknown query")
	}
	if v == nil {
		return nil, errors.New("no answer for " + pod + "/" + db)
	}
	return json.Marshal(v)
}

func ptr[T any](v T) *T { return &v }

func pod(name string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, Labels: map[string]string{"cnpg.io/cluster": "pg", "cnpg.io/podRole": "instance"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "postgres"}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func fixture(t *testing.T, extra ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	inherit := false
	objs := []client.Object{
		&cnpgv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
			Spec: cnpgv1.ClusterSpec{
				Bootstrap: &cnpgv1.BootstrapConfiguration{InitDB: &cnpgv1.BootstrapInitDB{Database: "app", Owner: "app"}},
				Managed: &cnpgv1.ManagedConfiguration{Roles: []cnpgv1.RoleConfiguration{
					{Name: "reporting", Login: true, ConnectionLimit: -1, InRoles: []string{"pg_read_all_data"}},
					{Name: "batch", Login: true, Inherit: &inherit, ConnectionLimit: 5},
					{Name: "gone", Ensure: cnpgv1.EnsureAbsent},
				}},
			},
			Status: cnpgv1.ClusterStatus{CurrentPrimary: "pg-1"},
		},
		pod("pg-1"), pod("pg-2"),
		&cnpgv1.Database{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-orders", Generation: 1},
			Spec: cnpgv1.DatabaseSpec{ClusterRef: corev1.LocalObjectReference{Name: "pg"}, Name: "orders", Owner: "orders_app", ConnectionLimit: ptr(50),
				Extensions: []cnpgv1.ExtensionSpec{{DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: "pg_trgm", Ensure: cnpgv1.EnsurePresent}}, {DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: "postgis", Ensure: cnpgv1.EnsurePresent}}},
				Schemas:    []cnpgv1.SchemaSpec{{DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: "staging", Ensure: cnpgv1.EnsurePresent}, Owner: "orders_app"}}},
			Status: cnpgv1.DatabaseStatus{ObservedGeneration: 1, Applied: ptr(true)}},
		&cnpgv1.Database{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-missing", Generation: 2},
			Spec:   cnpgv1.DatabaseSpec{ClusterRef: corev1.LocalObjectReference{Name: "pg"}, Name: "billing", Owner: "billing"},
			Status: cnpgv1.DatabaseStatus{ObservedGeneration: 2, Applied: ptr(false), Message: "role billing does not exist"}},
		&cnpgv1.Database{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-old"},
			Spec: cnpgv1.DatabaseSpec{ClusterRef: corev1.LocalObjectReference{Name: "pg"}, Name: "legacy", Owner: "app", Ensure: cnpgv1.EnsureAbsent}},
		&cnpgv1.Database{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "other-cluster"},
			Spec: cnpgv1.DatabaseSpec{ClusterRef: corev1.LocalObjectReference{Name: "pg2"}, Name: "scratch", Owner: "app"}},
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(append(objs, extra...)...).Build()
}

func db(name, owner string, size int64) map[string]any {
	return map[string]any{"name": name, "owner": owner, "sizeBytes": size, "encoding": "UTF8", "collate": "C", "ctype": "C",
		"localeProvider": "c", "connectionLimit": -1, "allowConnections": name != "template0", "isTemplate": strings.HasPrefix(name, "template"),
		"tablespace": "pg_default", "xidAge": 100}
}

func role(name string, login bool, inRoles ...string) map[string]any {
	if inRoles == nil {
		inRoles = []string{}
	}
	return map[string]any{"name": name, "login": login, "inherit": true, "connectionLimit": -1, "inRoles": inRoles}
}

func runner() *fakeRunner {
	orders := db("orders", "app", 1<<30)
	orders["connectionLimit"] = 20
	batch := role("batch", true)
	batch["connectionLimit"] = 5
	return &fakeRunner{
		server: map[string]any{
			"version": "17.2", "inRecovery": false, "maxConnections": 100,
			"databases": []any{db("app", "app", 8<<20), orders, db("postgres", "postgres", 7<<20), db("scratch", "bob", 1<<20), db("template0", "postgres", 7<<20), db("template1", "postgres", 7<<20), db("legacy", "app", 1), db("zz_scratch2", "bob", 1)},
			"roles":     []any{role("app", true), batch, role("bob", true), role("orders_app", true), role("postgres", true), role("reporting", true), role("streaming_replica", true)},
		},
		activity: map[string]any{
			"pg-1": map[string]any{"sessions": []any{
				map[string]any{"database": "orders", "user": "orders_app", "application": "api", "state": "active", "count": 3, "waitingOnLock": 1, "oldestXactSeconds": 12.5},
				map[string]any{"database": "orders", "user": "orders_app", "application": "api", "state": "idle in transaction", "count": 1, "oldestXactSeconds": 600},
				map[string]any{"database": "app", "user": "app", "state": "idle", "count": 2},
			}},
			"pg-2": map[string]any{"sessions": []any{
				map[string]any{"database": "orders", "user": "reporting", "application": "bi", "state": "idle", "count": 4},
			}},
		},
		objects: map[string]any{
			"orders": map[string]any{"extensions": []any{map[string]any{"name": "plpgsql", "version": "1.0", "schema": "pg_catalog"}, map[string]any{"name": "pg_trgm", "version": "1.6", "schema": "public"}},
				"schemas": []any{map[string]any{"name": "public", "owner": "pg_database_owner"}, map[string]any{"name": "staging", "owner": "app"}}},
		},
	}
}

func TestInventory(t *testing.T) {
	c := fixture(t)
	r := runner()
	rep, err := Inventory(context.Background(), c, r, Options{Namespace: "db", Cluster: "pg"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Instance != "pg-1" || !rep.Primary || rep.Version != "17.2" || len(rep.Instances) != 2 {
		t.Fatalf("report header = %+v", rep)
	}
	if rep.Instances[0].Connections != 6 || rep.Instances[1].Connections != 4 || !rep.Instances[0].Primary {
		t.Fatalf("instances = %+v", rep.Instances)
	}

	got := map[string]Database{}
	for _, d := range rep.Databases {
		got[d.Name] = d
	}
	want := map[string]string{"app": ManagedBootstrap, "orders": ManagedDatabase, "postgres": ManagedSystem, "scratch": ManagedNone, "template1": ManagedSystem, "billing": ManagedDatabase, "legacy": ManagedDatabase}
	for name, by := range want {
		if got[name].ManagedBy != by {
			t.Errorf("%s managed by %q, want %q", name, got[name].ManagedBy, by)
		}
	}
	if got["billing"].Exists || got["billing"].ResourceStatus != "failed" {
		t.Errorf("billing = %+v", got["billing"])
	}
	o := got["orders"].Connections
	if o.Total != 8 || o.Active != 3 || o.Idle != 4 || o.IdleInTransaction != 1 || o.WaitingOnLock != 1 || o.OldestXactSeconds != 600 || o.ByInstance["pg-2"] != 4 {
		t.Errorf("orders connections = %+v", o)
	}
	// Eight databases fill the slice, so appending the missing one moves it.
	if u := rep.Unmanaged(); len(u) != 2 || u[0].Name != "scratch" {
		t.Errorf("unmanaged = %+v", u)
	}

	var drift []string
	for _, d := range rep.Drift {
		drift = append(drift, d.String())
	}
	wantDrift := []string{
		"database orders: owner is app, declared orders_app",
		"database orders: connectionLimit is 20, declared 50",
		"database billing is declared but does not exist",
		"database legacy is declared absent but exists",
		"extension postgis in database orders is declared but does not exist",
		"schema staging in database orders: owner is app, declared orders_app",
		"role reporting: inRoles is -, declared pg_read_all_data",
		"role batch: inherit is true, declared false",
	}
	if strings.Join(sorted(drift), "\n") != strings.Join(sorted(wantDrift), "\n") {
		t.Errorf("drift:\n%s\nwant:\n%s", strings.Join(sorted(drift), "\n"), strings.Join(sorted(wantDrift), "\n"))
	}
	if got["orders"].Drift != 4 {
		t.Errorf("orders drift count = %d", got["orders"].Drift)
	}
	for _, call := range r.calls {
		if call == "pg-1/scratch" || call == "pg-1/billing" {
			t.Errorf("read inside %s, which no resource declares objects for", call)
		}
	}
	var roles = map[string]Role{}
	for _, x := range rep.Roles {
		roles[x.Name] = x
	}
	if roles["bob"].ManagedBy != ManagedNone || roles["streaming_replica"].ManagedBy != ManagedSystem || roles["app"].ManagedBy != ManagedBootstrap || roles["batch"].ManagedBy != ManagedClusterSpec {
		t.Errorf("roles = %+v", roles)
	}
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func TestInventoryReplicaDown(t *testing.T) {
	c := fixture(t)
	r := runner()
	r.fail = map[string]error{"pg-2": errors.New("container not ready")}
	rep, err := Inventory(context.Background(), c, r, Options{Namespace: "db", Cluster: "pg", SkipObjects: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Instances[1].Error == "" || len(rep.Warnings) != 1 {
		t.Fatalf("instances %+v warnings %q", rep.Instances, rep.Warnings)
	}
	for _, call := range r.calls {
		if call == "pg-1/orders" {
			t.Error("SkipObjects still read inside orders")
		}
	}
}

func TestInventoryInstance(t *testing.T) {
	c := fixture(t)
	if _, err := Inventory(context.Background(), c, runner(), Options{Namespace: "db", Cluster: "pg", Instance: "pg-9"}); err == nil || !strings.Contains(err.Error(), "pg-1, pg-2") {
		t.Fatalf("err = %v", err)
	}
	if _, err := Inventory(context.Background(), c, nil, Options{Namespace: "db", Cluster: "pg"}); err == nil {
		t.Fatal("nil runner accepted")
	}
	r := runner()
	if _, err := Inventory(context.Background(), c, r, Options{Namespace: "db", Cluster: "pg", Instance: "pg-2", SkipObjects: true}); err != nil {
		t.Fatal(err)
	}
	if r.calls[0] != "pg-2/postgres" {
		t.Fatalf("server query ran on %s", r.calls[0])
	}
}

func TestDatabaseDetail(t *testing.T) {
	c := fixture(t)
	r := runner()
	r.detail = map[string]any{
		"extensions": []any{map[string]any{"name": "pg_trgm", "version": "1.6", "schema": "public"}},
		"schemas":    []any{map[string]any{"name": "public", "owner": "pg_database_owner"}},
		"tables":     []any{map[string]any{"schema": "public", "name": "orders", "totalBytes": 1 << 29, "tableBytes": 1 << 28, "estimatedRows": 1000000}},
		"stats":      map[string]any{"commits": 100, "rollbacks": 1, "blocksHit": 99, "blocksRead": 1},
	}
	d, err := DatabaseDetail(context.Background(), c, r, Options{Namespace: "db", Cluster: "pg"}, "orders")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Sessions) != 3 || d.Sessions[0].Count != 4 || len(d.Tables) != 1 || d.Stats.CacheHitRatio() != 0.99 || len(d.Drift) != 4 {
		t.Fatalf("detail = %+v", d)
	}
	m, err := DatabaseDetail(context.Background(), c, r, Options{Namespace: "db", Cluster: "pg"}, "billing")
	if err != nil || m.Database.Exists || len(m.Drift) != 1 || m.Stats != nil {
		t.Fatalf("missing detail = %+v, %v", m, err)
	}
	if _, err := DatabaseDetail(context.Background(), c, r, Options{Namespace: "db", Cluster: "pg"}, "nope"); err == nil {
		t.Fatal("unknown database accepted")
	}
}

func TestDatabaseDriftLocale(t *testing.T) {
	d := &cnpgv1.Database{ObjectMeta: metav1.ObjectMeta{Name: "r"}, Spec: cnpgv1.DatabaseSpec{Name: "x", Encoding: "utf-8", Locale: "en_US.UTF-8", IsTemplate: ptr(true)}}
	got := databaseDrift(d, &Database{Name: "x", Encoding: "UTF8", Collate: "en_US.utf8", Ctype: "C", LocaleProvider: "libc"})
	if len(got) != 2 || got[0].Field != "isTemplate" || got[1].Field != "locale (ctype)" || got[1].Note == "" {
		t.Fatalf("drift = %+v", got)
	}
}

func TestSameInstant(t *testing.T) {
	want := metav1.Date(2027, 1, 1, 0, 0, 0, 0, time_UTC())
	if !sameInstant(want.Time, "2027-01-01 00:00:00+00") || !sameInstant(want.Time, "2027-01-01 01:00:00+01") || sameInstant(want.Time, "infinity") {
		t.Fatal("sameInstant")
	}
}

func TestConnInfo(t *testing.T) {
	got := ConnInfo(`we'ird\db`)
	if !strings.HasPrefix(got, `dbname='we\'ird\\db' `) || !strings.Contains(got, "default_transaction_read_only=on") {
		t.Fatalf("ConnInfo = %s", got)
	}
	cmd := Command("orders", "SELECT 1")
	if cmd[0] != "psql" || cmd[len(cmd)-1] != "SELECT 1" {
		t.Fatalf("Command = %q", cmd)
	}
}

func time_UTC() *time.Location { return time.UTC }
