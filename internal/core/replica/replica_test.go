package replica

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func fakeClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&cnpgv1.Cluster{}).Build()
}

func source() *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-east"},
		Spec: cnpgv1.ClusterSpec{
			Instances:            3,
			StorageConfiguration: cnpgv1.StorageConfiguration{Size: "20Gi"},
			PostgresConfiguration: cnpgv1.PostgresConfiguration{
				Parameters: map[string]string{"max_connections": "400"},
			},
			Bootstrap: &cnpgv1.BootstrapConfiguration{InitDB: &cnpgv1.BootstrapInitDB{Database: "orders", Owner: "orders"}},
			Plugins: []cnpgv1.PluginConfiguration{{
				Name: BarmanCloudPlugin, IsWALArchiver: ptr.To(true),
				Parameters: map[string]string{"barmanObjectName": "east-store"},
			}},
		},
		Status: cnpgv1.ClusterStatus{Image: "ghcr.io/cloudnative-pg/postgresql:17.6"},
	}
}

func wantErr(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func created(t *testing.T, p *change.Plan) *cnpgv1.Cluster {
	t.Helper()
	if len(p.Steps) == 0 || p.Steps[0].Verb != change.Create {
		t.Fatalf("first step is not a create: %+v", p.Steps)
	}
	return p.Steps[0].Object.(*cnpgv1.Cluster)
}

func TestPlanCreateSameNamespace(t *testing.T) {
	ctx := context.Background()
	c := fakeClient(t, source())
	p, err := PlanCreate(ctx, c, CreateRequest{Namespace: "db", Name: "pg-west", Source: Source{Name: "pg-east"}, ArchiveTo: "west-store"})
	if err != nil {
		t.Fatal(err)
	}
	cl := created(t, p)
	s := cl.Spec
	if s.ReplicaCluster == nil || s.ReplicaCluster.Primary != "pg-east" || s.ReplicaCluster.Source != "pg-east" || s.ReplicaCluster.Enabled != nil {
		t.Fatalf("replica = %+v", s.ReplicaCluster)
	}
	if s.Bootstrap.Recovery == nil || s.Bootstrap.Recovery.Source != "pg-east" || s.Bootstrap.Recovery.Database != "orders" {
		t.Fatalf("bootstrap = %+v", s.Bootstrap)
	}
	if len(s.ExternalClusters) != 1 {
		t.Fatalf("external = %+v", s.ExternalClusters)
	}
	e := s.ExternalClusters[0]
	if e.Name != "pg-east" || e.PluginConfiguration == nil || e.PluginConfiguration.Parameters["barmanObjectName"] != "east-store" || e.PluginConfiguration.Parameters["serverName"] != "pg-east" {
		t.Fatalf("plugin source = %+v", e.PluginConfiguration)
	}
	if e.ConnectionParameters["host"] != "pg-east-rw" || e.SSLCert.Name != "pg-east-replication" || e.SSLRootCert.Name != "pg-east-ca" {
		t.Fatalf("streaming source = %+v", e)
	}
	if s.ImageName != "ghcr.io/cloudnative-pg/postgresql:17.6" || s.PostgresConfiguration.Parameters["max_connections"] != "400" {
		t.Fatalf("image %q params %v not copied", s.ImageName, s.PostgresConfiguration.Parameters)
	}
	if len(s.Plugins) != 1 || s.Plugins[0].Parameters["barmanObjectName"] != "west-store" || s.Plugins[0].Parameters["serverName"] != "pg-west" {
		t.Fatalf("own archive = %+v", s.Plugins)
	}

	// The source gets the new cluster as an external cluster.
	if len(p.Steps) != 2 || p.Steps[1].Verb != change.Patch {
		t.Fatalf("steps = %+v", p.Steps)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var src cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg-east"}, &src); err != nil {
		t.Fatal(err)
	}
	if src.Spec.ReplicaCluster == nil || src.Spec.ReplicaCluster.Primary != "pg-east" || src.Spec.ReplicaCluster.Source != "pg-west" {
		t.Fatalf("source replica = %+v", src.Spec.ReplicaCluster)
	}
	if len(src.Spec.ExternalClusters) != 1 || src.Spec.ExternalClusters[0].Name != "pg-west" ||
		src.Spec.ExternalClusters[0].PluginConfiguration.Parameters["barmanObjectName"] != "west-store" ||
		src.Spec.ExternalClusters[0].ConnectionParameters["host"] != "pg-west-rw" {
		t.Fatalf("source external = %+v", src.Spec.ExternalClusters)
	}

	// Both now exist: planning again is refused.
	_, err = PlanCreate(ctx, c, CreateRequest{Namespace: "db", Name: "pg-west", Source: Source{Name: "pg-east"}})
	wantErr(t, err, "already exists")
}

func TestPlanCreateOtherContext(t *testing.T) {
	ctx := context.Background()
	c := fakeClient(t) // the replica's Kubernetes cluster
	src := source()
	src.ResourceVersion = "7"
	req := CreateRequest{Namespace: "dr", Name: "pg-west", Source: Source{Context: "east", Namespace: "db", Name: "pg-east", Cluster: src}}

	_, err := PlanCreate(ctx, c, req)
	wantErr(t, err, "no way to follow")

	req.ObjectStore = "east-store-ro"
	p, err := PlanCreate(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	cl := created(t, p)
	e := cl.Spec.ExternalClusters[0]
	if e.ConnectionParameters != nil || e.PluginConfiguration.Parameters["barmanObjectName"] != "east-store-ro" || e.PluginConfiguration.Parameters["serverName"] != "pg-east" {
		t.Fatalf("external = %+v", e)
	}
	if len(p.Steps) != 1 {
		t.Fatalf("a source in another context must not be patched: %+v", p.Steps)
	}
	if !strings.Contains(strings.Join(p.Warnings, "\n"), "cannot follow it after a switch") {
		t.Fatalf("warnings = %v", p.Warnings)
	}

	// With its own archive, the plan says what to add to the source.
	req.ArchiveTo = "west-store"
	p, err = PlanCreate(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Warnings, "\n"), "barmanObjectName: west-store") {
		t.Fatalf("no snippet for the source: %v", p.Warnings)
	}

	// Streaming needs a host and secrets.
	req.Replication = ReplicationBoth
	_, err = PlanCreate(ctx, c, req)
	wantErr(t, err, "pass the host")
	req.Host = "pg-east-rw.db.east.example.com"
	_, err = PlanCreate(ctx, c, req)
	wantErr(t, err, "copy Secrets")
	req.ReplicationSecret, req.CASecret = "east-replication", "east-ca"
	req.Bootstrap = BootstrapStreaming
	p, err = PlanCreate(ctx, c, req)
	if err != nil {
		t.Fatal(err)
	}
	cl = created(t, p)
	if cl.Spec.Bootstrap.PgBaseBackup == nil || cl.Spec.ExternalClusters[0].ConnectionParameters["host"] != req.Host || cl.Spec.ExternalClusters[0].SSLKey.Name != "east-replication" {
		t.Fatalf("cluster = %+v", cl.Spec)
	}
}

func TestPlanCreateStandaloneAndChecks(t *testing.T) {
	ctx := context.Background()
	src := source()
	src.Spec.Plugins = nil // no archive: streaming only
	c := fakeClient(t, src)

	p, err := PlanCreate(ctx, c, CreateRequest{Namespace: "db", Name: "pg-report", Source: Source{Name: "pg-east"}, Topology: Standalone, Instances: 1})
	if err != nil {
		t.Fatal(err)
	}
	cl := created(t, p)
	if !ptr.Deref(cl.Spec.ReplicaCluster.Enabled, false) || cl.Spec.ReplicaCluster.Primary != "" || cl.Spec.Bootstrap.PgBaseBackup == nil || cl.Spec.Instances != 1 {
		t.Fatalf("spec = %+v", cl.Spec)
	}
	if len(p.Steps) != 1 {
		t.Fatal("a standalone replica must not touch the source")
	}

	for _, tc := range []struct {
		req  CreateRequest
		want string
	}{
		{CreateRequest{Namespace: "db", Name: "pg-east", Source: Source{Name: "pg-east"}}, "other than its source"},
		{CreateRequest{Namespace: "db", Name: "x", Source: Source{Name: "nope"}}, "not found"},
		{CreateRequest{Namespace: "db", Name: "x", Source: Source{Name: "pg-east"}, Replication: ReplicationArchive}, "no WAL archive"},
		{CreateRequest{Namespace: "db", Name: "x", Source: Source{Name: "pg-east"}, Bootstrap: BootstrapArchive}, "needs the WAL archive"},
		{CreateRequest{Namespace: "db", Name: "x", Source: Source{Name: "pg-east"}, Topology: "ring"}, "topology"},
		{CreateRequest{Namespace: "db", Name: "Bad_Name", Source: Source{Name: "pg-east"}}, "cluster name"},
	} {
		_, err := PlanCreate(ctx, c, tc.req)
		wantErr(t, err, tc.want)
	}
}

func TestSecretRefs(t *testing.T) {
	s := source().Spec
	s.SuperuserSecret = &cnpgv1.LocalObjectReference{Name: "su"}
	s.Managed = &cnpgv1.ManagedConfiguration{Roles: []cnpgv1.RoleConfiguration{{Name: "r", PasswordSecret: &cnpgv1.LocalObjectReference{Name: "r-pw"}}}}
	got := strings.Join(secretRefs(&s), ",")
	if got != "Secret r-pw,Secret su" {
		t.Fatalf("refs = %s", got)
	}
}
