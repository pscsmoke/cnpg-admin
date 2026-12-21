package backup

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func storeFixture(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	store := newStoreObject("db", "store")
	_ = unstructured.SetNestedMap(store.Object, map[string]any{
		"destinationPath": "s3://bucket/pg",
		"s3Credentials": map[string]any{
			"accessKeyId":     map[string]any{"name": "aws", "key": KeyAccessKeyID},
			"secretAccessKey": map[string]any{"name": "aws", "key": KeySecretAccessKey},
		},
		"wal": map[string]any{"compression": "gzip"},
	}, "spec", "configuration")
	_ = unstructured.SetNestedField(store.Object, "30d", "spec", "retentionPolicy")
	aws := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "aws"}, Data: map[string][]byte{KeyAccessKeyID: []byte("a"), KeySecretAccessKey: []byte("b")}}
	inCore := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "old"},
		Spec: cnpgv1.ClusterSpec{Instances: 2, Backup: &cnpgv1.BackupConfiguration{
			RetentionPolicy: "14d",
			BarmanObjectStore: &cnpgv1.BarmanObjectStoreConfiguration{
				DestinationPath: "s3://bucket/old",
				BarmanCredentials: cnpgv1.BarmanCredentials{AWS: &cnpgv1.S3Credentials{
					AccessKeyIDReference:     &cnpgv1.SecretKeySelector{LocalObjectReference: cnpgv1.LocalObjectReference{Name: "aws"}, Key: KeyAccessKeyID},
					SecretAccessKeyReference: &cnpgv1.SecretKeySelector{LocalObjectReference: cnpgv1.LocalObjectReference{Name: "aws"}, Key: KeySecretAccessKey},
				}},
			},
		}},
	}
	nightly := &cnpgv1.ScheduledBackup{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "old-nightly"},
		Spec:       cnpgv1.ScheduledBackupSpec{Schedule: "@daily", Cluster: cnpgv1.LocalObjectReference{Name: "old"}, Method: cnpgv1.BackupMethodBarmanObjectStore},
	}
	plain := &cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "plain"}, Spec: cnpgv1.ClusterSpec{Instances: 1}}
	all := append([]client.Object{store, aws, inCore, nightly, plain}, objs...)
	return fake.NewClientBuilder().WithScheme(s).WithObjects(all...).Build()
}

func TestPlanCreateStoreWithCredentials(t *testing.T) {
	ctx := context.Background()
	c := storeFixture(t)
	p, err := PlanCreateStore(ctx, c, StoreRequest{Namespace: "db", Name: "minio", DestinationPath: "s3://backups/pg", EndpointURL: "https://minio.local:9000", EndpointCA: "minio-ca",
		Credentials: map[string]string{KeyAccessKeyID: "AKIA", KeySecretAccessKey: "s3cr3t", KeyRegion: "us-east-1"}, RetentionPolicy: "30d", WALCompression: "zstd"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 2 || p.Steps[0].Kind != "Secret" || p.Steps[1].Kind != "ObjectStore" {
		t.Fatalf("steps = %+v", p.Steps)
	}
	b, _ := json.Marshal(p)
	if strings.Contains(string(b), "s3cr3t") || strings.Contains(string(b), "AKIA") {
		t.Fatalf("plan leaks a credential: %s", b)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	info, err := GetStore(ctx, c, "db", "minio")
	if err != nil {
		t.Fatal(err)
	}
	if info.Provider != ProviderS3 || info.Auth != AuthKeys || info.Secret != "minio-creds" || info.EndpointCA != "minio-ca/ca.crt" || info.Retention != "30d" || info.WALCompression != "zstd" {
		t.Fatalf("info = %+v", info)
	}
	u, _ := getStoreObject(ctx, c, "db", "minio")
	if r, _, _ := unstructured.NestedString(u.Object, "spec", "configuration", "s3Credentials", "region", "key"); r != KeyRegion {
		t.Fatalf("region not referenced: %v", u.Object)
	}
	var sec corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "minio-creds"}, &sec); err != nil || string(sec.Data[KeySecretAccessKey]) != "s3cr3t" || sec.Labels[ManagedByLabel] != ManagedBy {
		t.Fatalf("secret = %+v, %v", sec, err)
	}
}

func TestPlanCreateStoreChecks(t *testing.T) {
	ctx := context.Background()
	c := storeFixture(t)
	for name, tc := range map[string]struct {
		req  StoreRequest
		want string
	}{
		"exists":        {StoreRequest{Name: "store", DestinationPath: "s3://b/p", Secret: "aws"}, "already exists"},
		"bad path":      {StoreRequest{Name: "x", Provider: ProviderS3, DestinationPath: "gs://b/p", Secret: "aws"}, "starts with s3://"},
		"no secret":     {StoreRequest{Name: "x", DestinationPath: "s3://b/p", Secret: "nope"}, "does not exist; pass the credentials"},
		"missing key":   {StoreRequest{Name: "x", DestinationPath: "s3://b/p", Credentials: map[string]string{KeyAccessKeyID: "a"}}, "ACCESS_SECRET_KEY is required"},
		"wrong key":     {StoreRequest{Name: "x", DestinationPath: "gs://b/p", Credentials: map[string]string{KeyAccessKeyID: "a"}}, "does not apply"},
		"azure auth":    {StoreRequest{Name: "x", DestinationPath: "https://acct.blob.core.windows.net/c/p", Auth: AuthIAM}, "must be one of"},
		"retention":     {StoreRequest{Name: "x", DestinationPath: "s3://b/p", Auth: AuthIAM, RetentionPolicy: "30"}, "retention policy"},
		"gcs encrypt":   {StoreRequest{Name: "x", DestinationPath: "gs://b/p", Auth: AuthGKE, Encryption: "AES256"}, "only applies to S3"},
		"foreign":       {StoreRequest{Name: "x", DestinationPath: "s3://b/p", Secret: "aws", Credentials: map[string]string{KeyAccessKeyID: "a", KeySecretAccessKey: "b"}}, "did not create it"},
		"compression":   {StoreRequest{Name: "x", DestinationPath: "s3://b/p", Auth: AuthIAM, WALCompression: "rar"}, "WAL compression"},
		"no provider":   {StoreRequest{Name: "x", DestinationPath: "/backups"}, "cannot tell the provider"},
		"keyless creds": {StoreRequest{Name: "x", DestinationPath: "gs://b/p", Auth: AuthGKE, Credentials: map[string]string{KeyGCSCredentials: "{}"}}, "takes no keys"},
	} {
		tc.req.Namespace = "db"
		if _, err := PlanCreateStore(ctx, c, tc.req); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
	// Workload identity needs no Secret, and says what to set up.
	p, err := PlanCreateStore(ctx, c, StoreRequest{Namespace: "db", Name: "az", DestinationPath: "https://acct.blob.core.windows.net/c/p", Auth: AuthAzureAD})
	if err != nil || len(p.Steps) != 1 || !strings.Contains(strings.Join(p.Warnings, " "), "workload identity") {
		t.Fatalf("plan = %+v, %v", p, err)
	}
}

func TestPlanEditStore(t *testing.T) {
	ctx := context.Background()
	c := storeFixture(t, pluginCluster(fixedNow))
	dc := "lz4"
	path := "s3://bucket/pg2"
	p, err := PlanEditStore(ctx, c, StoreEdit{Namespace: "db", Name: "store", DataCompression: &dc, DestinationPath: &path})
	if err != nil {
		t.Fatal(err)
	}
	if p.Confirm != "store" || len(p.Diff) != 2 || !strings.Contains(strings.Join(p.Warnings, " "), "existing backups stay at the old one") {
		t.Fatalf("plan = %+v", p)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	info, _ := GetStore(ctx, c, "db", "store")
	if info.DataCompression != "lz4" || info.WALCompression != "gzip" || info.Secret != "aws" || info.DestinationPath != path || info.Retention != "30d" {
		t.Fatalf("info = %+v", info)
	}
	if _, err := PlanEditStore(ctx, c, StoreEdit{Namespace: "db", Name: "store", DataCompression: &dc}); err == nil || !strings.Contains(err.Error(), "nothing to change") {
		t.Fatalf("err = %v", err)
	}
	// Switch to IAM: credentials references go away.
	iam := AuthIAM
	p, err = PlanEditStore(ctx, c, StoreEdit{Namespace: "db", Name: "store", Auth: &iam})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if info, _ := GetStore(ctx, c, "db", "store"); info.Auth != AuthIAM || info.Secret != "" {
		t.Fatalf("info = %+v", info)
	}
}

var fixedNow = metav1.Now().Time

func TestPlanAttachDetachAndDelete(t *testing.T) {
	ctx := context.Background()
	c := storeFixture(t)
	if _, err := PlanAttach(ctx, c, AttachRequest{Namespace: "db", Cluster: "old", Store: "store"}); err == nil || !strings.Contains(err.Error(), "migrate") {
		t.Fatalf("in-core attach err = %v", err)
	}
	p, err := PlanAttach(ctx, c, AttachRequest{Namespace: "db", Cluster: "plain", Store: "store"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var cl cnpgv1.Cluster
	_ = c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "plain"}, &cl)
	if s, srv := StoreFor(&cl); s != "store" || srv != "plain" {
		t.Fatalf("store = %q %q", s, srv)
	}
	if _, err := PlanAttach(ctx, c, AttachRequest{Namespace: "db", Cluster: "plain", Store: "store"}); err == nil {
		t.Fatal("attaching twice should fail")
	}
	if _, err := PlanDeleteStore(ctx, c, "db", "store"); err == nil || !strings.Contains(err.Error(), "plain") {
		t.Fatalf("delete in use err = %v", err)
	}
	t2, err := ListTargets(ctx, c, "db")
	if err != nil || len(t2.Stores) != 1 || len(t2.Stores[0].Clusters) != 1 || len(t2.InCore) != 1 || t2.InCore[0].Name != "old" {
		t.Fatalf("targets = %+v, %v", t2, err)
	}

	p, err = PlanDetach(ctx, c, DetachRequest{Namespace: "db", Cluster: "plain"})
	if err != nil || !p.Destructive {
		t.Fatalf("detach = %+v, %v", p, err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	p, err = PlanDeleteStore(ctx, c, "db", "store")
	if err != nil || p.Confirm != "store" {
		t.Fatalf("delete = %+v, %v", p, err)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
}

func TestPlanMigrate(t *testing.T) {
	ctx := context.Background()
	c := storeFixture(t)
	p, err := PlanMigrate(ctx, c, MigrateRequest{Namespace: "db", Cluster: "old"})
	if err != nil {
		t.Fatal(err)
	}
	kinds := []string{}
	for _, s := range p.Steps {
		kinds = append(kinds, string(s.Verb)+" "+s.Kind)
	}
	if strings.Join(kinds, ",") != "create ObjectStore,patch Cluster,patch ScheduledBackup" {
		t.Fatalf("steps = %v", kinds)
	}
	if err := p.Apply(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	var cl cnpgv1.Cluster
	_ = c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "old"}, &cl)
	if cl.Spec.Backup != nil {
		t.Fatalf("in-core backup left: %+v", cl.Spec.Backup)
	}
	if s, _ := StoreFor(&cl); s != "old-store" {
		t.Fatalf("store = %q", s)
	}
	info, err := GetStore(ctx, c, "db", "old-store")
	if err != nil || info.DestinationPath != "s3://bucket/old" || info.Retention != "14d" || info.Secret != "aws" {
		t.Fatalf("info = %+v, %v", info, err)
	}
	var sb cnpgv1.ScheduledBackup
	_ = c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "old-nightly"}, &sb)
	if sb.Spec.Method != cnpgv1.BackupMethodPlugin || sb.Spec.PluginConfiguration == nil || sb.Spec.PluginConfiguration.Name != BarmanPlugin {
		t.Fatalf("schedule = %+v", sb.Spec)
	}
	if _, err := PlanMigrate(ctx, c, MigrateRequest{Namespace: "db", Cluster: "old"}); err == nil {
		t.Fatal("second migrate should fail")
	}
}
