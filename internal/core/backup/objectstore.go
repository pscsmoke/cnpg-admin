package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	barmanapi "github.com/cloudnative-pg/barman-cloud/pkg/api"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

// Object store providers.
const (
	ProviderS3    = "s3"
	ProviderAzure = "azure"
	ProviderGCS   = "gcs"
)

// Providers lists the providers in the order the interfaces offer them.
var Providers = []string{ProviderS3, ProviderAzure, ProviderGCS}

// How the plugin authenticates to the object store.
const (
	// AuthKeys: S3 access keys or a Google service account key, in a Secret.
	AuthKeys = "keys"
	// AuthIAM: S3 credentials from the pod's IAM role (EKS IRSA or Pod
	// Identity), inheritFromIAMRole.
	AuthIAM = "iam"
	// AuthConnectionString, AuthStorageKey, AuthSASToken: Azure credentials
	// in a Secret.
	AuthConnectionString = "connection-string"
	AuthStorageKey       = "storage-key"
	AuthSASToken         = "sas-token"
	// AuthAzureAD: AKS workload identity, inheritFromAzureAD.
	AuthAzureAD = "azure-ad"
	// AuthAzureDefault: the Azure SDK's DefaultAzureCredential chain,
	// useDefaultAzureCredentials.
	AuthAzureDefault = "azure-default"
	// AuthGKE: GKE Workload Identity, gkeEnvironment.
	AuthGKE = "gke"
)

// AuthMethods lists each provider's authentication methods, default first.
var AuthMethods = map[string][]string{
	ProviderS3:    {AuthKeys, AuthIAM},
	ProviderAzure: {AuthStorageKey, AuthConnectionString, AuthSASToken, AuthAzureAD, AuthAzureDefault},
	ProviderGCS:   {AuthKeys, AuthGKE},
}

// Keys in the credentials Secret, as in the CNPG and plugin docs.
const (
	KeyAccessKeyID      = "ACCESS_KEY_ID"
	KeySecretAccessKey  = "ACCESS_SECRET_KEY"
	KeySessionToken     = "ACCESS_SESSION_TOKEN"
	KeyRegion           = "ACCESS_REGION"
	KeyConnectionString = "AZURE_CONNECTION_STRING"
	KeyStorageAccount   = "AZURE_STORAGE_ACCOUNT"
	KeyStorageKey       = "AZURE_STORAGE_KEY"
	KeySASToken         = "AZURE_STORAGE_SAS_TOKEN"
	KeyGCSCredentials   = "gcsCredentials"
	// KeyCA is the default key of the endpoint CA bundle Secret.
	KeyCA = "ca.crt"
)

// requiredKeys and optionalKeys are the Secret keys each authentication
// method reads. Methods with no keys need no Secret.
var (
	requiredKeys = map[string][]string{
		AuthKeys + "/" + ProviderS3:  {KeyAccessKeyID, KeySecretAccessKey},
		AuthKeys + "/" + ProviderGCS: {KeyGCSCredentials},
		AuthConnectionString:         {KeyConnectionString},
		AuthStorageKey:               {KeyStorageAccount, KeyStorageKey},
		AuthSASToken:                 {KeyStorageAccount, KeySASToken},
	}
	optionalKeys = map[string][]string{
		AuthKeys + "/" + ProviderS3: {KeySessionToken, KeyRegion},
	}
)

// Compressions and Encryptions are the values the plugin accepts.
var (
	Compressions = []string{"gzip", "bzip2", "lz4", "snappy", "xz", "zstd"}
	Encryptions  = []string{"AES256", "aws:kms"}
)

var retentionRE = regexp.MustCompile(`^[1-9][0-9]*[dwm]$`)

// StoreInfo describes one Barman Cloud plugin ObjectStore.
type StoreInfo struct {
	Namespace       string            `json:"namespace"`
	Name            string            `json:"name"`
	Provider        string            `json:"provider"`
	DestinationPath string            `json:"destinationPath"`
	EndpointURL     string            `json:"endpointURL,omitempty"`
	EndpointCA      string            `json:"endpointCA,omitempty"`
	Auth            string            `json:"auth"`
	Secret          string            `json:"secret,omitempty"`
	Retention       string            `json:"retention,omitempty"`
	WALCompression  string            `json:"walCompression,omitempty"`
	DataCompression string            `json:"dataCompression,omitempty"`
	Encryption      string            `json:"encryption,omitempty"`
	MaxParallel     int               `json:"maxParallel,omitempty"`
	Tags            map[string]string `json:"tags,omitempty"`
	// Clusters archive WAL to this store (server names in brackets when
	// they differ from the cluster name).
	Clusters []string `json:"clusters"`
	// Servers are the recovery windows the plugin reports, by server name.
	Servers []StoreServer `json:"servers"`
	Created time.Time     `json:"created"`
	// Error is set when the spec could not be read.
	Error string `json:"error,omitempty"`
}

// StoreServer is one server's recovery window in an ObjectStore's status.
type StoreServer struct {
	Name                string     `json:"name"`
	FirstRecoverability *time.Time `json:"firstRecoverability,omitempty"`
	LastSuccessful      *time.Time `json:"lastSuccessful,omitempty"`
	LastFailed          *time.Time `json:"lastFailed,omitempty"`
}

// InCoreCluster is a cluster still on in-core Barman Cloud
// (spec.backup.barmanObjectStore), which CNPG 1.32 removes.
type InCoreCluster struct {
	Namespace       string `json:"namespace"`
	Name            string `json:"name"`
	DestinationPath string `json:"destinationPath"`
	Retention       string `json:"retention,omitempty"`
}

// Targets is every backup target in a namespace ("" = all).
type Targets struct {
	Stores []StoreInfo `json:"stores"`
	// InCore lists clusters to migrate to the plugin.
	InCore []InCoreCluster `json:"inCore"`
	// PluginMissing is true when the ObjectStore resource type is not
	// installed (no Barman Cloud plugin).
	PluginMissing bool `json:"pluginMissing"`
}

// ListTargets reads the ObjectStores in a namespace ("" = all) and the
// clusters that use them, or still use in-core Barman Cloud.
func ListTargets(ctx context.Context, c client.Reader, namespace string) (*Targets, error) {
	t := &Targets{Stores: []StoreInfo{}, InCore: []InCoreCluster{}}
	var clusters cnpgv1.ClusterList
	var lo []client.ListOption
	if namespace != "" {
		lo = append(lo, client.InNamespace(namespace))
	}
	if err := c.List(ctx, &clusters, lo...); err != nil {
		return nil, err
	}
	users := map[string][]string{}
	for i := range clusters.Items {
		cl := &clusters.Items[i]
		if store, server := StoreFor(cl); store != "" {
			n := cl.Name
			if server != cl.Name {
				n += " (server " + server + ")"
			}
			users[cl.Namespace+"/"+store] = append(users[cl.Namespace+"/"+store], n)
		}
		if b := cl.Spec.Backup; b != nil && b.BarmanObjectStore != nil {
			t.InCore = append(t.InCore, InCoreCluster{Namespace: cl.Namespace, Name: cl.Name, DestinationPath: b.BarmanObjectStore.DestinationPath, Retention: b.RetentionPolicy})
		}
	}
	stores, err := ListObjectStores(ctx, c, namespace)
	switch {
	case meta.IsNoMatchError(err):
		t.PluginMissing = true
		return t, nil
	case err != nil:
		return t, err
	}
	for _, u := range stores {
		info := DescribeStore(u)
		info.Clusters = users[u.GetNamespace()+"/"+u.GetName()]
		if info.Clusters == nil {
			info.Clusters = []string{}
		}
		sort.Strings(info.Clusters)
		t.Stores = append(t.Stores, info)
	}
	sort.Slice(t.Stores, func(i, j int) bool {
		a, b := t.Stores[i], t.Stores[j]
		return a.Namespace+"/"+a.Name < b.Namespace+"/"+b.Name
	})
	return t, nil
}

// GetStore reads one ObjectStore.
func GetStore(ctx context.Context, c client.Reader, namespace, name string) (*StoreInfo, error) {
	t, err := ListTargets(ctx, c, namespace)
	if err != nil {
		return nil, err
	}
	if t.PluginMissing {
		return nil, errPluginMissing
	}
	for _, s := range t.Stores {
		if s.Name == name {
			return &s, nil
		}
	}
	return nil, fmt.Errorf("ObjectStore %s/%s does not exist", namespace, name)
}

var errPluginMissing = errors.New("the Barman Cloud plugin is not installed here (no ObjectStore resource type); install plugin-barman-cloud first")

// storeConfig reads an ObjectStore's spec.configuration.
func storeConfig(u *unstructured.Unstructured) (*cnpgv1.BarmanObjectStoreConfiguration, error) {
	m, _, err := unstructured.NestedMap(u.Object, "spec", "configuration")
	if err != nil {
		return nil, err
	}
	var cfg cnpgv1.BarmanObjectStoreConfiguration
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(m, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// DescribeStore summarizes an ObjectStore; secrets are named, never read.
func DescribeStore(u *unstructured.Unstructured) StoreInfo {
	info := StoreInfo{Namespace: u.GetNamespace(), Name: u.GetName(), Created: u.GetCreationTimestamp().Time, Clusters: []string{}, Servers: []StoreServer{}}
	info.Retention, _, _ = unstructured.NestedString(u.Object, "spec", "retentionPolicy")
	windows, _, _ := unstructured.NestedMap(u.Object, "status", "serverRecoveryWindow")
	for _, name := range slices.Sorted(maps.Keys(windows)) {
		st := objectStoreStatus(u, name)
		info.Servers = append(info.Servers, StoreServer{Name: name, FirstRecoverability: st.FirstRecoverability, LastSuccessful: st.LastSuccessful, LastFailed: st.LastFailed})
	}
	cfg, err := storeConfig(u)
	if err != nil {
		info.Error = err.Error()
		return info
	}
	info.DestinationPath, info.EndpointURL = cfg.DestinationPath, cfg.EndpointURL
	if cfg.EndpointCA != nil {
		info.EndpointCA = cfg.EndpointCA.Name + "/" + cfg.EndpointCA.Key
	}
	info.Provider, info.Auth, info.Secret = credentialsOf(cfg)
	if cfg.Wal != nil {
		info.WALCompression, info.MaxParallel = string(cfg.Wal.Compression), cfg.Wal.MaxParallel
		info.Encryption = string(cfg.Wal.Encryption)
	}
	if cfg.Data != nil {
		info.DataCompression = string(cfg.Data.Compression)
		if info.Encryption == "" {
			info.Encryption = string(cfg.Data.Encryption)
		}
	}
	info.Tags = cfg.Tags
	return info
}

// credentialsOf says which provider and authentication a configuration
// uses, and the Secret it reads.
func credentialsOf(cfg *cnpgv1.BarmanObjectStoreConfiguration) (provider, auth, secret string) {
	sec := func(s *cnpgv1.SecretKeySelector) string {
		if s == nil {
			return ""
		}
		return s.Name
	}
	switch {
	case cfg.AWS != nil:
		if cfg.AWS.InheritFromIAMRole {
			return ProviderS3, AuthIAM, ""
		}
		return ProviderS3, AuthKeys, sec(cfg.AWS.AccessKeyIDReference)
	case cfg.Azure != nil:
		a := cfg.Azure
		switch {
		case a.InheritFromAzureAD:
			return ProviderAzure, AuthAzureAD, ""
		case a.UseDefaultAzureCredentials:
			return ProviderAzure, AuthAzureDefault, ""
		case a.ConnectionString != nil:
			return ProviderAzure, AuthConnectionString, sec(a.ConnectionString)
		case a.StorageSasToken != nil:
			return ProviderAzure, AuthSASToken, sec(a.StorageAccount)
		}
		return ProviderAzure, AuthStorageKey, sec(a.StorageAccount)
	case cfg.Google != nil:
		if cfg.Google.GKEEnvironment {
			return ProviderGCS, AuthGKE, ""
		}
		return ProviderGCS, AuthKeys, sec(cfg.Google.ApplicationCredentials)
	}
	return providerOfPath(cfg.DestinationPath), "", ""
}

func providerOfPath(p string) string {
	switch {
	case strings.HasPrefix(p, "s3://"):
		return ProviderS3
	case strings.HasPrefix(p, "gs://"):
		return ProviderGCS
	case strings.HasPrefix(p, "https://") || strings.HasPrefix(p, "http://"):
		return ProviderAzure
	}
	return ""
}

// StoreRequest asks for a new ObjectStore.
type StoreRequest struct {
	Namespace string `json:"-"`
	Name      string `json:"name"`
	// Provider is s3, azure or gcs; empty means from DestinationPath.
	Provider string `json:"provider,omitempty"`
	// DestinationPath is s3://bucket/path, gs://bucket/path or
	// https://ACCOUNT.blob.core.windows.net/CONTAINER/path.
	DestinationPath string `json:"destinationPath"`
	// EndpointURL is for S3-compatible stores (MinIO, Ceph, R2) or Azurite.
	EndpointURL string `json:"endpointURL,omitempty"`
	// EndpointCA is SECRET or SECRET/KEY (key ca.crt by default): a CA
	// bundle for an endpoint with a private certificate.
	EndpointCA string `json:"endpointCA,omitempty"`
	// Auth is one of AuthMethods[Provider]; empty means the first.
	Auth string `json:"auth,omitempty"`
	// Secret names the credentials Secret; default NAME-creds.
	Secret string `json:"secret,omitempty"`
	// Credentials, if set, are written to Secret (created, or replaced if
	// it is cnpg-admin's). Values are never shown or logged.
	Credentials map[string]string `json:"credentials,omitempty"`
	// RetentionPolicy such as 30d, 4w or 3m; empty keeps everything.
	RetentionPolicy string `json:"retentionPolicy,omitempty"`
	WALCompression  string `json:"walCompression,omitempty"`
	DataCompression string `json:"dataCompression,omitempty"`
	// Encryption is server-side encryption for S3: AES256 or aws:kms.
	Encryption  string            `json:"encryption,omitempty"`
	MaxParallel int               `json:"maxParallel,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
}

// StoreEdit changes fields of an existing ObjectStore. Nil fields stay.
// The retention policy is edited with the backup retention command.
type StoreEdit struct {
	Namespace       string            `json:"-"`
	Name            string            `json:"-"`
	DestinationPath *string           `json:"destinationPath,omitempty"`
	EndpointURL     *string           `json:"endpointURL,omitempty"`
	EndpointCA      *string           `json:"endpointCA,omitempty"`
	Auth            *string           `json:"auth,omitempty"`
	Secret          *string           `json:"secret,omitempty"`
	Credentials     map[string]string `json:"credentials,omitempty"`
	WALCompression  *string           `json:"walCompression,omitempty"`
	DataCompression *string           `json:"dataCompression,omitempty"`
	Encryption      *string           `json:"encryption,omitempty"`
	MaxParallel     *int              `json:"maxParallel,omitempty"`
}

// storeSpec is what both create and edit build a configuration from.
type storeSpec struct {
	provider, path, endpoint, ca, auth, secret string
	walComp, dataComp, enc                     string
	maxParallel                                int
}

func (s *storeSpec) normalize() error {
	if s.path == "" {
		return errors.New("a destination path is required, such as s3://bucket/path, gs://bucket/path or https://ACCOUNT.blob.core.windows.net/CONTAINER/path")
	}
	if s.provider == "" {
		s.provider = providerOfPath(s.path)
		if s.provider == "" {
			return fmt.Errorf("cannot tell the provider from %q; pass the provider (s3, azure or gcs)", s.path)
		}
	}
	methods, ok := AuthMethods[s.provider]
	if !ok {
		return fmt.Errorf("provider must be s3, azure or gcs, not %q", s.provider)
	}
	switch s.provider {
	case ProviderS3:
		if !strings.HasPrefix(s.path, "s3://") {
			return fmt.Errorf("an S3 destination path starts with s3:// (s3://bucket/path), not %q; for MinIO or another S3-compatible store also set the endpoint URL", s.path)
		}
	case ProviderGCS:
		if !strings.HasPrefix(s.path, "gs://") {
			return fmt.Errorf("a Google Cloud Storage destination path starts with gs:// (gs://bucket/path), not %q", s.path)
		}
	case ProviderAzure:
		if !strings.HasPrefix(s.path, "https://") && !strings.HasPrefix(s.path, "http://") {
			return fmt.Errorf("an Azure destination path is a URL, https://ACCOUNT.blob.core.windows.net/CONTAINER/path, not %q", s.path)
		}
	}
	if s.endpoint != "" && !strings.HasPrefix(s.endpoint, "https://") && !strings.HasPrefix(s.endpoint, "http://") {
		return fmt.Errorf("the endpoint URL must start with https:// or http://, not %q", s.endpoint)
	}
	if s.auth == "" {
		s.auth = methods[0]
	}
	if !slices.Contains(methods, s.auth) {
		return fmt.Errorf("%s authentication must be one of %s, not %q", s.provider, strings.Join(methods, ", "), s.auth)
	}
	if len(s.keys()) == 0 {
		s.secret = ""
	}
	for _, c := range []struct{ what, v string }{{"WAL compression", s.walComp}, {"data compression", s.dataComp}} {
		if c.v != "" && !slices.Contains(Compressions, c.v) {
			return fmt.Errorf("%s must be one of %s, not %q", c.what, strings.Join(Compressions, ", "), c.v)
		}
	}
	if s.enc != "" {
		if s.provider != ProviderS3 {
			return errors.New("server-side encryption (AES256, aws:kms) only applies to S3")
		}
		if !slices.Contains(Encryptions, s.enc) {
			return fmt.Errorf("encryption must be AES256 or aws:kms, not %q", s.enc)
		}
	}
	if s.maxParallel < 0 {
		return errors.New("WAL max parallel must be zero (the default) or more")
	}
	return nil
}

// keys are the Secret keys the method reads: required, then optional.
func (s *storeSpec) keys() []string {
	k := requiredKeys[s.auth+"/"+s.provider]
	if k == nil {
		k = requiredKeys[s.auth]
	}
	return k
}

func (s *storeSpec) optional() []string { return optionalKeys[s.auth+"/"+s.provider] }

// configuration builds spec.configuration. present says which optional
// keys the Secret has, so only those are referenced.
func (s *storeSpec) configuration(present map[string]bool) cnpgv1.BarmanObjectStoreConfiguration {
	ref := func(key string) *cnpgv1.SecretKeySelector {
		return &cnpgv1.SecretKeySelector{LocalObjectReference: cnpgv1.LocalObjectReference{Name: s.secret}, Key: key}
	}
	cfg := cnpgv1.BarmanObjectStoreConfiguration{DestinationPath: s.path, EndpointURL: s.endpoint}
	if s.ca != "" {
		name, key, _ := strings.Cut(s.ca, "/")
		if key == "" {
			key = KeyCA
		}
		cfg.EndpointCA = &cnpgv1.SecretKeySelector{LocalObjectReference: cnpgv1.LocalObjectReference{Name: name}, Key: key}
	}
	switch s.provider {
	case ProviderS3:
		a := &cnpgv1.S3Credentials{}
		if s.auth == AuthIAM {
			a.InheritFromIAMRole = true
		} else {
			a.AccessKeyIDReference, a.SecretAccessKeyReference = ref(KeyAccessKeyID), ref(KeySecretAccessKey)
			if present[KeySessionToken] {
				a.SessionToken = ref(KeySessionToken)
			}
			if present[KeyRegion] {
				a.RegionReference = ref(KeyRegion)
			}
		}
		cfg.AWS = a
	case ProviderAzure:
		a := &cnpgv1.AzureCredentials{}
		switch s.auth {
		case AuthAzureAD:
			a.InheritFromAzureAD = true
		case AuthAzureDefault:
			a.UseDefaultAzureCredentials = true
		case AuthConnectionString:
			a.ConnectionString = ref(KeyConnectionString)
		case AuthSASToken:
			a.StorageAccount, a.StorageSasToken = ref(KeyStorageAccount), ref(KeySASToken)
		default:
			a.StorageAccount, a.StorageKey = ref(KeyStorageAccount), ref(KeyStorageKey)
		}
		cfg.Azure = a
	case ProviderGCS:
		g := &cnpgv1.GoogleCredentials{}
		if s.auth == AuthGKE {
			g.GKEEnvironment = true
		} else {
			g.ApplicationCredentials = ref(KeyGCSCredentials)
		}
		cfg.Google = g
	}
	if s.walComp != "" || s.enc != "" || s.maxParallel > 0 {
		cfg.Wal = &cnpgv1.WalBackupConfiguration{Compression: barmanapi.CompressionType(s.walComp), Encryption: barmanapi.EncryptionType(s.enc), MaxParallel: s.maxParallel}
	}
	if s.dataComp != "" || s.enc != "" {
		cfg.Data = &cnpgv1.DataBackupConfiguration{Compression: barmanapi.CompressionType(s.dataComp), Encryption: barmanapi.EncryptionType(s.enc)}
	}
	return cfg
}

// specOf is the inverse of configuration, for edits.
func specOf(cfg *cnpgv1.BarmanObjectStoreConfiguration) storeSpec {
	s := storeSpec{path: cfg.DestinationPath, endpoint: cfg.EndpointURL}
	s.provider, s.auth, s.secret = credentialsOf(cfg)
	if cfg.EndpointCA != nil {
		s.ca = cfg.EndpointCA.Name + "/" + cfg.EndpointCA.Key
	}
	if cfg.Wal != nil {
		s.walComp, s.enc, s.maxParallel = string(cfg.Wal.Compression), string(cfg.Wal.Encryption), cfg.Wal.MaxParallel
	}
	if cfg.Data != nil {
		s.dataComp = string(cfg.Data.Compression)
		if s.enc == "" {
			s.enc = string(cfg.Data.Encryption)
		}
	}
	return s
}

// secretPlan checks the credentials and, when values are given, plans the
// Secret that holds them. It returns the keys the Secret will have.
func secretPlan(ctx context.Context, c client.Reader, ns string, s *storeSpec, creds map[string]string, p *change.Plan, store string) (map[string]bool, error) {
	want := s.keys()
	if len(want) == 0 {
		if len(creds) > 0 {
			return nil, fmt.Errorf("%s authentication takes no keys; drop the credentials", s.auth)
		}
		switch s.auth {
		case AuthIAM:
			p.Warnings = append(p.Warnings, "IAM role: the instance pods' service account must be allowed to the bucket (EKS IRSA: set the role ARN in the cluster's spec.serviceAccountTemplate annotations eks.amazonaws.com/role-arn; or EKS Pod Identity).")
		case AuthAzureAD:
			p.Warnings = append(p.Warnings, "Azure AD workload identity: the cluster's service account needs the azure.workload.identity/client-id annotation and the pods the azure.workload.identity/use label, with Storage Blob Data Contributor on the container.")
		case AuthAzureDefault:
			p.Warnings = append(p.Warnings, "DefaultAzureCredential: the pods must find credentials in the environment (workload identity or managed identity).")
		case AuthGKE:
			p.Warnings = append(p.Warnings, "GKE Workload Identity: bind the cluster's Kubernetes service account to a Google service account with Storage Object Admin on the bucket.")
		}
		return map[string]bool{}, nil
	}
	if s.secret == "" {
		s.secret = store + "-creds"
	}
	if err := pgname.CheckResourceName(s.secret); err != nil {
		return nil, fmt.Errorf("secret name: %w", err)
	}
	allowed := append(slices.Clone(want), s.optional()...)
	present := map[string]bool{}
	var cur corev1.Secret
	err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: s.secret}, &cur)
	exists := err == nil
	readable := err == nil || apierrors.IsNotFound(err)
	if !readable {
		p.Warnings = append(p.Warnings, fmt.Sprintf("Could not read Secret %s to check its keys: %v", s.secret, err))
	}

	if len(creds) == 0 {
		switch {
		case exists:
			var missing []string
			for _, k := range want {
				if _, ok := cur.Data[k]; !ok {
					missing = append(missing, k)
				}
			}
			if len(missing) > 0 {
				return nil, fmt.Errorf("Secret %s/%s lacks %s, which %s authentication needs; add them or pass the credentials", ns, s.secret, strings.Join(missing, ", "), s.auth)
			}
			for _, k := range s.optional() {
				if _, ok := cur.Data[k]; ok {
					present[k] = true
				}
			}
		case readable:
			return nil, fmt.Errorf("Secret %s/%s does not exist; pass the credentials (%s) to create it", ns, s.secret, strings.Join(want, ", "))
		}
		p.Add("Credentials", fmt.Sprintf("Secret %s, keys %s (existing)", s.secret, strings.Join(want, ", ")))
		return present, nil
	}

	for k, v := range creds {
		if !slices.Contains(allowed, k) {
			return nil, fmt.Errorf("credential %q does not apply to %s %s authentication; use %s", k, s.provider, s.auth, strings.Join(allowed, ", "))
		}
		if strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("credential %s is empty", k)
		}
		present[k] = true
	}
	for _, k := range want {
		if !present[k] {
			return nil, fmt.Errorf("credential %s is required for %s %s authentication", k, s.provider, s.auth)
		}
	}
	sec := &corev1.Secret{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: s.secret, Labels: map[string]string{ManagedByLabel: ManagedBy}},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{},
	}
	for k, v := range creds {
		sec.Data[k] = []byte(v)
	}
	keys := slices.Sorted(maps.Keys(creds))
	if exists {
		if cur.Labels[ManagedByLabel] != ManagedBy {
			return nil, fmt.Errorf("Secret %s/%s already exists and cnpg-admin did not create it; name another Secret, or leave the credentials out to use its keys", ns, s.secret)
		}
		sec.ResourceVersion = cur.ResourceVersion
		p.Steps = append(p.Steps, change.Step{Verb: change.Update, Kind: "Secret", Object: sec, Why: "replace the object store credentials (" + strings.Join(keys, ", ") + "; values not shown)"})
		p.Warnings = append(p.Warnings, fmt.Sprintf("Secret %s is replaced; the plugin reads the new credentials at its next WAL upload or backup.", s.secret))
	} else {
		p.Steps = append(p.Steps, change.Step{Verb: change.Create, Kind: "Secret", Object: sec, Why: "store the object store credentials (" + strings.Join(keys, ", ") + "; values not shown)"})
	}
	p.Add("Credentials", fmt.Sprintf("Secret %s, keys %s (written by this change)", s.secret, strings.Join(keys, ", ")))
	masked := sec.DeepCopy()
	masked.Data = nil
	masked.StringData = map[string]string{}
	for _, k := range keys {
		masked.StringData[k] = "(hidden)"
	}
	p.Manifests = append(p.Manifests, masked)
	return present, nil
}

// ManagedByLabel marks the Secrets cnpg-admin writes, so a later edit may
// replace them and nothing else.
const (
	ManagedByLabel = "app.kubernetes.io/managed-by"
	ManagedBy      = "cnpg-admin"
)

func newStoreObject(ns, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(ObjectStoreGVK)
	u.SetNamespace(ns)
	u.SetName(name)
	return u
}

func setConfiguration(u *unstructured.Unstructured, cfg cnpgv1.BarmanObjectStoreConfiguration) error {
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&cfg)
	if err != nil {
		return err
	}
	return unstructured.SetNestedMap(u.Object, m, "spec", "configuration")
}

func storeDetails(p *change.Plan, s *storeSpec) {
	p.Add("Provider", map[string]string{ProviderS3: "Amazon S3 or S3-compatible", ProviderAzure: "Azure Blob Storage", ProviderGCS: "Google Cloud Storage"}[s.provider])
	p.Add("Destination", s.path)
	if s.endpoint != "" {
		p.Add("Endpoint", s.endpoint)
	}
	if s.ca != "" {
		p.Add("Endpoint CA", "Secret "+s.ca)
	}
	p.Add("Authentication", s.auth)
}

// PlanCreateStore plans a Barman Cloud plugin ObjectStore and, when
// credentials are given, the Secret that holds them.
func PlanCreateStore(ctx context.Context, c client.Reader, req StoreRequest) (*change.Plan, error) {
	if err := pgname.CheckResourceName(req.Name); err != nil {
		return nil, fmt.Errorf("object store name: %w", err)
	}
	s := storeSpec{provider: req.Provider, path: strings.TrimSpace(req.DestinationPath), endpoint: req.EndpointURL, ca: req.EndpointCA, auth: req.Auth, secret: req.Secret,
		walComp: req.WALCompression, dataComp: req.DataCompression, enc: req.Encryption, maxParallel: req.MaxParallel}
	if err := s.normalize(); err != nil {
		return nil, err
	}
	if req.RetentionPolicy != "" && !retentionRE.MatchString(req.RetentionPolicy) {
		return nil, fmt.Errorf("retention policy is a number and d, w or m (30d, 4w, 3m), not %q", req.RetentionPolicy)
	}
	existing := newStoreObject(req.Namespace, req.Name)
	err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Name}, existing)
	switch {
	case meta.IsNoMatchError(err):
		return nil, errPluginMissing
	case err == nil:
		return nil, fmt.Errorf("ObjectStore %s/%s already exists; edit it instead", req.Namespace, req.Name)
	case !apierrors.IsNotFound(err):
		return nil, err
	}
	p := &change.Plan{Action: "objectstore.create", Target: change.Target{Namespace: req.Namespace}, Title: "Create backup target (ObjectStore) " + req.Name}
	p.Add("Namespace", req.Namespace)
	storeDetails(p, &s)
	present, err := secretPlan(ctx, c, req.Namespace, &s, req.Credentials, p, req.Name)
	if err != nil {
		return nil, err
	}
	u := newStoreObject(req.Namespace, req.Name)
	if err := setConfiguration(u, s.configuration(present)); err != nil {
		return nil, err
	}
	if req.RetentionPolicy != "" {
		_ = unstructured.SetNestedField(u.Object, req.RetentionPolicy, "spec", "retentionPolicy")
		p.Add("Retention", req.RetentionPolicy+" (the plugin deletes older base backups and their WAL)")
	} else {
		p.Add("Retention", "none: backups are kept until you delete them")
	}
	if len(req.Tags) > 0 {
		_ = unstructured.SetNestedStringMap(u.Object, req.Tags, "spec", "configuration", "tags")
	}
	compression(p, &s)
	p.Steps = append(p.Steps, change.Step{Verb: change.Create, Kind: "ObjectStore", Object: u, Why: "the Barman Cloud plugin archives WAL and base backups here"})
	p.Manifests = append([]any{u.Object}, p.Manifests...)
	p.Warnings = append(p.Warnings, "Nothing is archived until a cluster uses it: attach it to a cluster (backup target attach) or pick it when creating one.")
	if s.endpoint != "" && strings.HasPrefix(s.endpoint, "http://") {
		p.Warnings = append(p.Warnings, "The endpoint is plain HTTP: WAL and backups travel unencrypted.")
	}
	return p, nil
}

func compression(p *change.Plan, s *storeSpec) {
	w := orElse(s.walComp, "none")
	d := orElse(s.dataComp, "none")
	p.Add("Compression", "WAL "+w+", base backups "+d)
	if s.enc != "" {
		p.Add("Encryption", s.enc+" (server-side)")
	}
	if s.maxParallel > 0 {
		p.Add("WAL max parallel", fmt.Sprint(s.maxParallel))
	}
}

func orElse(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func getStoreObject(ctx context.Context, c client.Reader, ns, name string) (*unstructured.Unstructured, error) {
	u := newStoreObject(ns, name)
	err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, u)
	switch {
	case meta.IsNoMatchError(err):
		return nil, errPluginMissing
	case apierrors.IsNotFound(err):
		return nil, fmt.Errorf("ObjectStore %s/%s does not exist", ns, name)
	case err != nil:
		return nil, err
	}
	return u, nil
}

// PlanEditStore plans a change to an ObjectStore's configuration and, when
// credentials are given, replaces its Secret.
func PlanEditStore(ctx context.Context, c client.Reader, req StoreEdit) (*change.Plan, error) {
	u, err := getStoreObject(ctx, c, req.Namespace, req.Name)
	if err != nil {
		return nil, err
	}
	cfg, err := storeConfig(u)
	if err != nil {
		return nil, fmt.Errorf("reading ObjectStore %s: %w", req.Name, err)
	}
	before := specOf(cfg)
	s := before
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	set(&s.path, req.DestinationPath)
	set(&s.endpoint, req.EndpointURL)
	set(&s.ca, req.EndpointCA)
	set(&s.walComp, req.WALCompression)
	set(&s.dataComp, req.DataCompression)
	set(&s.enc, req.Encryption)
	if req.MaxParallel != nil {
		s.maxParallel = *req.MaxParallel
	}
	if req.DestinationPath != nil && providerOfPath(s.path) != before.provider {
		s.provider, s.auth, s.secret = "", "", ""
	}
	set(&s.auth, req.Auth)
	set(&s.secret, req.Secret)
	if err := s.normalize(); err != nil {
		return nil, err
	}
	p := &change.Plan{Action: "objectstore.edit", Target: change.Target{Namespace: req.Namespace}, Title: "Edit backup target (ObjectStore) " + req.Name}
	p.Add("ObjectStore", req.Namespace+"/"+req.Name)
	var secretSteps []change.Step
	present := map[string]bool{}
	credsChange := len(req.Credentials) > 0 || s.auth != before.auth || s.secret != before.secret || s.provider != before.provider
	if credsChange {
		sp := &change.Plan{}
		if present, err = secretPlan(ctx, c, req.Namespace, &s, req.Credentials, sp, req.Name); err != nil {
			return nil, err
		}
		secretSteps = sp.Steps
		p.Details = append(p.Details, sp.Details...)
		p.Warnings = append(p.Warnings, sp.Warnings...)
		p.Manifests = append(p.Manifests, sp.Manifests...)
	} else {
		// Keep referencing the optional keys it already references.
		if cfg.AWS != nil {
			present[KeySessionToken] = cfg.AWS.SessionToken != nil
			present[KeyRegion] = cfg.AWS.RegionReference != nil
		}
	}
	next := s.configuration(present)
	// Keep what this tool does not edit.
	next.Tags, next.HistoryTags, next.S3AddressingStyle = cfg.Tags, cfg.HistoryTags, cfg.S3AddressingStyle
	if cfg.AWS != nil && next.AWS != nil {
		next.AWS.SSECustomerKey = cfg.AWS.SSECustomerKey
	}
	if cfg.Wal != nil {
		w := ptr.Deref(next.Wal, cnpgv1.WalBackupConfiguration{})
		w.ArchiveAdditionalCommandArgs, w.RestoreAdditionalCommandArgs = cfg.Wal.ArchiveAdditionalCommandArgs, cfg.Wal.RestoreAdditionalCommandArgs
		if !isZeroWal(w) {
			next.Wal = &w
		}
	}
	if cfg.Data != nil {
		d := ptr.Deref(next.Data, cnpgv1.DataBackupConfiguration{})
		d.Jobs, d.ImmediateCheckpoint, d.AdditionalCommandArgs, d.RestoreAdditionalCommandArgs = cfg.Data.Jobs, cfg.Data.ImmediateCheckpoint, cfg.Data.AdditionalCommandArgs, cfg.Data.RestoreAdditionalCommandArgs
		if !isZeroData(d) {
			next.Data = &d
		}
	}
	next.ServerName = cfg.ServerName
	diff, err := configDiff(*cfg, next)
	if err != nil {
		return nil, err
	}
	if len(diff) == 0 && len(secretSteps) == 0 {
		return nil, fmt.Errorf("nothing to change: ObjectStore %s already has these values", req.Name)
	}
	p.Diff = diff
	p.Steps = append(p.Steps, secretSteps...)
	if len(diff) > 0 {
		after := u.DeepCopy()
		after.SetManagedFields(nil)
		if err := setConfiguration(after, next); err != nil {
			return nil, err
		}
		base := u.DeepCopy()
		p.Steps = append(p.Steps, change.Step{Verb: change.Patch, Kind: "ObjectStore", Object: after,
			Patch: client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}),
			Why:   "change the store configuration; refused if it changed since it was read"})
		p.Manifests = append([]any{after.Object}, p.Manifests...)
	}
	users, err := storeUsers(ctx, c, req.Namespace, req.Name)
	if err != nil {
		p.Warnings = append(p.Warnings, "Could not list the clusters that use it: "+err.Error())
	}
	if len(users) > 0 {
		p.Add("Used by", strings.Join(users, ", "))
		p.Confirm = req.Name
	}
	if s.path != before.path && len(users) > 0 {
		p.Warnings = append(p.Warnings, "The destination changes while clusters archive to this store: new WAL and backups go to the new path, existing backups stay at the old one and are no longer in this store's recovery window. Take a base backup right after the change.")
	}
	if s.enc != before.enc || s.walComp != before.walComp || s.dataComp != before.dataComp {
		p.Warnings = append(p.Warnings, "Compression and encryption apply to new WAL and backups only; existing files keep theirs and still restore.")
	}
	p.Warnings = append(p.Warnings, "To change the retention policy use: cnpg-admin backup retention.")
	return p, nil
}

func isZeroWal(w cnpgv1.WalBackupConfiguration) bool {
	return w.Compression == "" && w.Encryption == "" && w.MaxParallel == 0 && len(w.ArchiveAdditionalCommandArgs) == 0 && len(w.RestoreAdditionalCommandArgs) == 0
}

func isZeroData(d cnpgv1.DataBackupConfiguration) bool {
	return d.Compression == "" && d.Encryption == "" && d.Jobs == nil && !d.ImmediateCheckpoint && len(d.AdditionalCommandArgs) == 0 && len(d.RestoreAdditionalCommandArgs) == 0
}

// configDiff lists every leaf field of the configuration that changes.
func configDiff(a, b cnpgv1.BarmanObjectStoreConfiguration) ([]change.FieldChange, error) {
	fa, err := flatten(a)
	if err != nil {
		return nil, err
	}
	fb, err := flatten(b)
	if err != nil {
		return nil, err
	}
	keys := map[string]bool{}
	for k := range fa {
		keys[k] = true
	}
	for k := range fb {
		keys[k] = true
	}
	var out []change.FieldChange
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		from, had := fa[k]
		to, has := fb[k]
		switch {
		case had && !has:
			out = append(out, change.FieldChange{Field: "configuration." + k, From: from, Removed: true})
		case from != to:
			out = append(out, change.FieldChange{Field: "configuration." + k, From: from, To: to})
		}
	}
	return out, nil
}

func flatten(cfg cnpgv1.BarmanObjectStoreConfiguration) (map[string]string, error) {
	b, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	out := map[string]string{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch t := v.(type) {
		case map[string]any:
			for k, x := range t {
				p := k
				if prefix != "" {
					p = prefix + "." + k
				}
				walk(p, x)
			}
		case nil:
		default:
			s, _ := json.Marshal(t)
			out[prefix] = strings.Trim(string(s), `"`)
		}
	}
	walk("", m)
	return out, nil
}

// storeUsers lists the clusters in a namespace that archive to a store, or
// restore from it (externalClusters).
func storeUsers(ctx context.Context, c client.Reader, ns, name string) ([]string, error) {
	var list cnpgv1.ClusterList
	if err := c.List(ctx, &list, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	var out []string
	for i := range list.Items {
		cl := &list.Items[i]
		if store, _ := StoreFor(cl); store == name {
			out = append(out, cl.Name)
			continue
		}
		for _, ec := range cl.Spec.ExternalClusters {
			if ec.PluginConfiguration != nil && ec.PluginConfiguration.Name == BarmanPlugin && ec.PluginConfiguration.Parameters["barmanObjectName"] == name {
				out = append(out, cl.Name+" (restore source)")
				break
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// PlanDeleteStore plans deleting an ObjectStore no cluster uses. The files
// in the bucket stay.
func PlanDeleteStore(ctx context.Context, c client.Reader, ns, name string) (*change.Plan, error) {
	u, err := getStoreObject(ctx, c, ns, name)
	if err != nil {
		return nil, err
	}
	users, err := storeUsers(ctx, c, ns, name)
	if err != nil {
		return nil, err
	}
	if len(users) > 0 {
		return nil, fmt.Errorf("ObjectStore %s is used by %s; detach it from those clusters first", name, strings.Join(users, ", "))
	}
	info := DescribeStore(u)
	del := newStoreObject(ns, name)
	del.SetUID(u.GetUID())
	p := &change.Plan{Action: "objectstore.delete", Target: change.Target{Namespace: ns}, Title: "Delete backup target (ObjectStore) " + name, Confirm: name,
		Steps: []change.Step{{Verb: change.Delete, Kind: "ObjectStore", Object: del, Why: "remove the store definition"}}}
	p.Add("ObjectStore", ns+"/"+name)
	p.Add("Destination", info.DestinationPath)
	p.Warnings = append(p.Warnings,
		"The backups and WAL in the bucket are not deleted; to restore from them later, create an ObjectStore with the same destination.",
		"Backup objects that point at this store can no longer be used to restore until it exists again.")
	if info.Secret != "" {
		p.Warnings = append(p.Warnings, "The credentials Secret "+info.Secret+" is kept.")
	}
	return p, nil
}

// AttachRequest asks a cluster to archive WAL and take base backups to an
// ObjectStore through the Barman Cloud plugin.
type AttachRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	Store     string `json:"store"`
	// ServerName is the folder in the store; empty means the cluster name
	// (or, when migrating, the in-core server name).
	ServerName string `json:"serverName,omitempty"`
	// Migrate replaces in-core Barman Cloud (spec.backup.barmanObjectStore)
	// and moves its ScheduledBackups to the plugin.
	Migrate bool `json:"migrate,omitempty"`
}

func getCluster(ctx context.Context, c client.Reader, ns, name string) (*cnpgv1.Cluster, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &cl); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("cluster %s/%s not found", ns, name)
		}
		return nil, err
	}
	return &cl, nil
}

// PlanAttach plans pointing a cluster's WAL archiver at an ObjectStore.
func PlanAttach(ctx context.Context, c client.Reader, req AttachRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	su, err := getStoreObject(ctx, c, req.Namespace, req.Store)
	if err != nil {
		return nil, err
	}
	p := &change.Plan{Action: "objectstore.attach", Target: change.Target{Namespace: cl.Namespace, Cluster: cl.Name}, Confirm: cl.Name}
	if err := attachSteps(ctx, c, cl, DescribeStore(su), req, p); err != nil {
		return nil, err
	}
	return p, nil
}

func attachSteps(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster, store StoreInfo, req AttachRequest, p *change.Plan) error {
	inCore := cl.Spec.Backup != nil && cl.Spec.Backup.BarmanObjectStore != nil
	if inCore && !req.Migrate {
		return fmt.Errorf("cluster %s uses in-core Barman Cloud (spec.backup.barmanObjectStore); use backup target migrate to move it to the plugin", cl.Name)
	}
	if req.Migrate && !inCore {
		return fmt.Errorf("cluster %s does not use in-core Barman Cloud; attach the store instead", cl.Name)
	}
	server := req.ServerName
	if server == "" && inCore {
		server = cl.Spec.Backup.BarmanObjectStore.ServerName
	}
	if server == "" {
		server = cl.Name
	}
	if err := pgname.CheckResourceName(server); err != nil {
		return fmt.Errorf("server name: %w", err)
	}
	cur, curServer := StoreFor(cl)
	if cur == store.Name && curServer == server {
		return fmt.Errorf("cluster %s already archives to ObjectStore %s", cl.Name, store.Name)
	}
	after := cl.DeepCopy()
	after.ManagedFields = nil
	params := map[string]string{"barmanObjectName": store.Name}
	if server != cl.Name {
		params["serverName"] = server
	}
	var replaced []string
	plugins := []cnpgv1.PluginConfiguration{}
	for _, pl := range cl.Spec.Plugins {
		if ptr.Deref(pl.IsWALArchiver, false) || pl.Name == BarmanPlugin {
			replaced = append(replaced, pl.Name+describeParams(pl.Parameters))
			continue
		}
		plugins = append(plugins, pl)
	}
	plugins = append(plugins, cnpgv1.PluginConfiguration{Name: BarmanPlugin, IsWALArchiver: ptr.To(true), Parameters: params})
	after.Spec.Plugins = plugins
	if inCore {
		old := cl.Spec.Backup.BarmanObjectStore
		after.Spec.Backup.BarmanObjectStore = nil
		after.Spec.Backup.RetentionPolicy = ""
		if reflect.ValueOf(*after.Spec.Backup).IsZero() {
			after.Spec.Backup = nil
		}
		p.Add("Replaces", "in-core Barman Cloud to "+old.DestinationPath+" (spec.backup.barmanObjectStore)")
		if old.DestinationPath != store.DestinationPath {
			p.Warnings = append(p.Warnings, fmt.Sprintf("The store's destination (%s) differs from the in-core one (%s): the new archive starts empty, so take a base backup right after; older backups stay restorable only from the old location.", store.DestinationPath, old.DestinationPath))
		} else {
			p.Warnings = append(p.Warnings, "Same destination and server name as in-core Barman Cloud, so existing backups and WAL stay in the recovery window.")
		}
	}
	if p.Title == "" {
		p.Title = fmt.Sprintf("Archive cluster %s to backup target %s", cl.Name, store.Name)
		if inCore {
			p.Title = fmt.Sprintf("Move cluster %s from in-core Barman Cloud to backup target %s", cl.Name, store.Name)
		}
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("ObjectStore", store.Name+" ("+store.DestinationPath+")")
	p.Add("Server name", server)
	if len(replaced) > 0 {
		p.Add("Replaces", "WAL archiver "+strings.Join(replaced, ", "))
		if !inCore {
			p.Warnings = append(p.Warnings, "WAL archiving moves to the new store. Backups in the old one stay there; take a base backup right after so the new store can restore on its own.")
		}
	}
	p.Steps = append(p.Steps, change.Step{Verb: change.Patch, Kind: "Cluster", Object: after,
		Patch: client.MergeFromWithOptions(cl, client.MergeFromWithOptimisticLock{}),
		Why:   "set the Barman Cloud plugin as WAL archiver (spec.plugins); refused if the cluster changed since it was read"})
	p.Manifests = append(p.Manifests, after)

	// Scheduled backups that name the old method would fail.
	var scheds cnpgv1.ScheduledBackupList
	if err := c.List(ctx, &scheds, client.InNamespace(cl.Namespace)); err != nil {
		p.Warnings = append(p.Warnings, "Could not list ScheduledBackups to move them to the plugin: "+err.Error())
	} else {
		for i := range scheds.Items {
			sb := &scheds.Items[i]
			if sb.Spec.Cluster.Name != cl.Name {
				continue
			}
			move := sb.Spec.Method == cnpgv1.BackupMethodBarmanObjectStore && inCore
			if sb.Spec.Method == cnpgv1.BackupMethodPlugin && sb.Spec.PluginConfiguration != nil && sb.Spec.PluginConfiguration.Name != BarmanPlugin {
				move = true
			}
			if !move {
				continue
			}
			sa := sb.DeepCopy()
			sa.ManagedFields = nil
			sa.Spec.Method = cnpgv1.BackupMethodPlugin
			sa.Spec.PluginConfiguration = &cnpgv1.BackupPluginConfiguration{Name: BarmanPlugin}
			p.Steps = append(p.Steps, change.Step{Verb: change.Patch, Kind: "ScheduledBackup", Object: sa,
				Patch: client.MergeFromWithOptions(sb, client.MergeFromWithOptimisticLock{}),
				Why:   "take its backups through the Barman Cloud plugin"})
			p.Add("Schedule", sb.Name+" moves to the plugin")
		}
	}
	p.Warnings = append(p.Warnings, "The operator adds the plugin's sidecar to every instance: pods are recreated one by one, replicas first, then the primary (switchover or restart, as primaryUpdateMethod says).")
	// Two clusters writing to the same server folder corrupt each other's
	// archive.
	var others cnpgv1.ClusterList
	if err := c.List(ctx, &others, client.InNamespace(cl.Namespace)); err == nil {
		for i := range others.Items {
			o := &others.Items[i]
			if s, srv := StoreFor(o); o.Name != cl.Name && s == store.Name && srv == server {
				return fmt.Errorf("cluster %s already archives to %s with server name %s; pick another server name", o.Name, store.Name, server)
			}
		}
	}
	return nil
}

func describeParams(m map[string]string) string {
	if m["barmanObjectName"] == "" {
		return ""
	}
	return " (ObjectStore " + m["barmanObjectName"] + ")"
}

// DetachRequest stops a cluster archiving to its plugin ObjectStore.
type DetachRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
}

// PlanDetach plans removing the Barman Cloud plugin from a cluster: WAL
// archiving and plugin backups stop.
func PlanDetach(ctx context.Context, c client.Reader, req DetachRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	store, _ := StoreFor(cl)
	if store == "" {
		return nil, fmt.Errorf("cluster %s does not archive to a Barman Cloud ObjectStore", cl.Name)
	}
	after := cl.DeepCopy()
	after.ManagedFields = nil
	var keep []cnpgv1.PluginConfiguration
	for _, pl := range cl.Spec.Plugins {
		if pl.Name != BarmanPlugin {
			keep = append(keep, pl)
		}
	}
	after.Spec.Plugins = keep
	p := &change.Plan{Action: "objectstore.detach", Target: change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title: fmt.Sprintf("Stop archiving cluster %s to backup target %s", cl.Name, store), Confirm: cl.Name, Destructive: true,
		Steps: []change.Step{{Verb: change.Patch, Kind: "Cluster", Object: after,
			Patch: client.MergeFromWithOptions(cl, client.MergeFromWithOptimisticLock{}),
			Why:   "remove the Barman Cloud plugin from spec.plugins"}},
		Manifests: []any{after}}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("ObjectStore", store)
	p.Warnings = append(p.Warnings,
		"WAL archiving stops: from now on the cluster cannot be recovered to a point in time from this store.",
		"Scheduled backups that use the plugin fail until another backup target is attached.",
		"The operator removes the plugin's sidecar: pods are recreated one by one.")
	return p, nil
}

// MigrateRequest moves a cluster from in-core Barman Cloud to the plugin:
// an ObjectStore with the same configuration (unless Store already exists
// with the same destination), then the cluster and its schedules.
type MigrateRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Store names the ObjectStore; default CLUSTER-store.
	Store string `json:"store,omitempty"`
}

// PlanMigrate plans the move from in-core Barman Cloud, removed in CNPG
// 1.32, to the Barman Cloud plugin.
func PlanMigrate(ctx context.Context, c client.Reader, req MigrateRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	if cl.Spec.Backup == nil || cl.Spec.Backup.BarmanObjectStore == nil {
		return nil, fmt.Errorf("cluster %s does not use in-core Barman Cloud (spec.backup.barmanObjectStore); nothing to migrate", cl.Name)
	}
	name := req.Store
	if name == "" {
		name = cl.Name + "-store"
	}
	if err := pgname.CheckResourceName(name); err != nil {
		return nil, fmt.Errorf("object store name: %w", err)
	}
	old := cl.Spec.Backup.BarmanObjectStore.DeepCopy()
	p := &change.Plan{Action: "objectstore.migrate", Target: change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title: fmt.Sprintf("Move cluster %s from in-core Barman Cloud to the Barman Cloud plugin", cl.Name), Confirm: cl.Name}
	var store StoreInfo
	u, err := getStoreObject(ctx, c, cl.Namespace, name)
	switch {
	case err == nil:
		store = DescribeStore(u)
		if store.DestinationPath != old.DestinationPath {
			return nil, fmt.Errorf("ObjectStore %s already exists with another destination (%s, not %s); pick another store name", name, store.DestinationPath, old.DestinationPath)
		}
		p.Add("ObjectStore", name+" (existing, same destination)")
	case errors.Is(err, errPluginMissing):
		return nil, err
	default:
		cfg := *old
		cfg.ServerName = ""
		nu := newStoreObject(cl.Namespace, name)
		if err := setConfiguration(nu, cfg); err != nil {
			return nil, err
		}
		if r := cl.Spec.Backup.RetentionPolicy; r != "" {
			_ = unstructured.SetNestedField(nu.Object, r, "spec", "retentionPolicy")
		}
		p.Steps = append(p.Steps, change.Step{Verb: change.Create, Kind: "ObjectStore", Object: nu, Why: "same destination, credentials and settings as spec.backup.barmanObjectStore"})
		p.Manifests = append(p.Manifests, nu.Object)
		store = DescribeStore(nu)
		p.Add("New ObjectStore", name+" copied from spec.backup.barmanObjectStore (destination "+old.DestinationPath+", retention "+orElse(cl.Spec.Backup.RetentionPolicy, "none")+")")
	}
	if err := attachSteps(ctx, c, cl, store, AttachRequest{Namespace: cl.Namespace, Cluster: cl.Name, Store: name, Migrate: true}, p); err != nil {
		return nil, err
	}
	p.Warnings = append(p.Warnings, "Install plugin-barman-cloud (and cert-manager, which it needs) before applying; without it the operator cannot start the sidecar.")
	return p, nil
}
