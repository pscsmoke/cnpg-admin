// Package replica plans new replica clusters: CloudNativePG clusters in
// continuous recovery from another cluster, for disaster recovery in another
// region (the distributed topology) or for read-only work (a standalone
// replica cluster).
//
// A replica cluster starts from the source's spec, so its PostgreSQL major
// version and parameters match (a hot standby refuses to start with lower
// settings than its primary). It bootstraps from the source's object store or
// with pg_basebackup, then follows the source through the WAL archive,
// streaming replication or both.
//
// Promotion and demotion live in the cluster package; this package only
// creates. In the distributed topology it can also add the new cluster to the
// source's spec.externalClusters, which the source needs before it can be
// demoted to follow the new cluster.
package replica

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

const (
	// BarmanCloudPlugin is the Barman Cloud CNPG-I plugin.
	BarmanCloudPlugin = "barman-cloud.cloudnative-pg.io"

	// Topologies.
	Distributed = "distributed"
	Standalone  = "standalone"

	// Bootstrap methods.
	BootstrapArchive   = "archive"
	BootstrapStreaming = "streaming"

	// Replication methods.
	ReplicationArchive   = "archive"
	ReplicationStreaming = "streaming"
	ReplicationBoth      = "both"

	// AnnotationSource records which cluster a replica cluster follows.
	AnnotationSource = "cnpg-admin.io/replica-of"
	// LabelCreated marks clusters cnpg-admin created.
	LabelCreated = "cnpg-admin.io/created"

	// StreamingUser is the user CNPG creates for streaming replication.
	StreamingUser = "streaming_replica"
)

// Source is the cluster a replica cluster follows.
type Source struct {
	// Context is the kubeconfig context the source lives in; empty means
	// the same Kubernetes cluster as the new replica cluster.
	Context   string `json:"context,omitempty"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Cluster is the source as read. PlanCreate reads it when it is nil and
	// the source is in the same Kubernetes cluster.
	Cluster *cnpgv1.Cluster `json:"-"`
}

// CreateRequest is the replica cluster a person asked for. Empty fields are
// worked out from the source.
type CreateRequest struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Source    Source `json:"source"`

	// Topology is distributed (default: can later take over as the primary
	// with a demotion token) or standalone (read-only copy, promoted once
	// and for good).
	Topology string `json:"topology,omitempty"`
	// Bootstrap is archive (recover from the source's object store) or
	// streaming (pg_basebackup from the source).
	Bootstrap string `json:"bootstrap,omitempty"`
	// Replication is archive, streaming or both.
	Replication string `json:"replication,omitempty"`

	// ObjectStore is a Barman Cloud ObjectStore in the new cluster's
	// namespace that points at the source's backups. Empty means the
	// source's own, when both are in the same namespace.
	ObjectStore string `json:"objectStore,omitempty"`
	// ServerName is the folder the source archives under; empty means the
	// source's serverName (or its name).
	ServerName string `json:"serverName,omitempty"`
	// Plugin reads ObjectStore; empty means the source's archive plugin or
	// the Barman Cloud plugin.
	Plugin string `json:"plugin,omitempty"`

	// Host is the source's read-write service as the new cluster reaches
	// it. Empty means SOURCE-rw in the same Kubernetes cluster.
	Host string `json:"host,omitempty"`
	// ReplicationSecret and CASecret are Secrets in the new cluster's
	// namespace with the source's streaming_replica client certificate
	// (tls.crt, tls.key) and CA (ca.crt). Empty means SOURCE-replication
	// and SOURCE-ca, when both clusters are in the same namespace.
	ReplicationSecret string `json:"replicationSecret,omitempty"`
	CASecret          string `json:"caSecret,omitempty"`

	// Overrides. Zero values keep the source's.
	Instances    int    `json:"instances,omitempty"`
	StorageSize  string `json:"storageSize,omitempty"`
	StorageClass string `json:"storageClass,omitempty"`
	ImageName    string `json:"imageName,omitempty"`

	// ArchiveTo is a Barman Cloud ObjectStore in the new cluster's
	// namespace that the new cluster archives its own WAL and backups to,
	// so the source can follow it after a switch.
	ArchiveTo string `json:"archiveTo,omitempty"`

	// KeepSource leaves the source's spec alone. By default, in the
	// distributed topology and the same Kubernetes cluster, the plan also
	// adds the new cluster to the source's spec.externalClusters.
	KeepSource bool `json:"keepSource,omitempty"`
}

// ReadSource reads the source cluster through a client of the Kubernetes
// cluster it lives in.
func ReadSource(ctx context.Context, c client.Reader, namespace, name string) (*cnpgv1.Cluster, error) {
	if name == "" {
		return nil, errors.New("name the source cluster")
	}
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &cl); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("source cluster %s/%s not found", namespace, name)
		}
		return nil, fmt.Errorf("reading source cluster %s/%s: %w", namespace, name, err)
	}
	return &cl, nil
}

// archive is a cluster's WAL archive as a plugin reads it.
type archive struct {
	plugin, store, server string
}

// archiveOf returns the cluster's plugin WAL archive, or nil.
func archiveOf(cl *cnpgv1.Cluster) *archive {
	var pc *cnpgv1.PluginConfiguration
	for i := range cl.Spec.Plugins {
		p := &cl.Spec.Plugins[i]
		if p.Enabled != nil && !*p.Enabled {
			continue
		}
		if ptr.Deref(p.IsWALArchiver, false) {
			pc = p
			break
		}
		if pc == nil && p.Name == BarmanCloudPlugin && p.Parameters["barmanObjectName"] != "" {
			pc = p
		}
	}
	if pc == nil {
		return nil
	}
	a := &archive{plugin: pc.Name, store: pc.Parameters["barmanObjectName"], server: pc.Parameters["serverName"]}
	if a.server == "" {
		a.server = cl.Name
	}
	return a
}

// PlanCreate checks the request and plans the replica cluster. It reads
// the target namespace and, in the same Kubernetes cluster, the source; it
// writes nothing. The plan asks the person to type the new cluster's name.
func PlanCreate(ctx context.Context, c client.Reader, req CreateRequest) (*change.Plan, error) {
	if req.Namespace == "" {
		return nil, errors.New("namespace is required")
	}
	if msgs := validation.IsDNS1123Label(req.Name); len(msgs) > 0 {
		return nil, fmt.Errorf("cluster name %q: %s", req.Name, msgs[0])
	}
	if len(req.Name) > 50 {
		return nil, fmt.Errorf("cluster name %q is longer than 50 characters", req.Name)
	}
	src := req.Source
	if src.Namespace == "" {
		src.Namespace = req.Namespace
	}
	if src.Name == "" {
		return nil, errors.New("name the source cluster to replicate from")
	}
	sameCtx := src.Context == ""
	sameNS := sameCtx && src.Namespace == req.Namespace
	if src.Name == req.Name {
		// CNPG tells the clusters of a topology apart by name.
		return nil, fmt.Errorf("the replica cluster needs a name other than its source's (%s), because the clusters of a replica topology are told apart by name", src.Name)
	}
	switch req.Topology {
	case "":
		req.Topology = Distributed
	case Distributed, Standalone:
	default:
		return nil, fmt.Errorf("topology %q: pick %s or %s", req.Topology, Distributed, Standalone)
	}

	var existing cnpgv1.Cluster
	switch err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Name}, &existing); {
	case err == nil:
		return nil, fmt.Errorf("cluster %s/%s already exists; this only creates new clusters, so pick another name", req.Namespace, req.Name)
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("checking for cluster %s/%s: %w", req.Namespace, req.Name, err)
	}

	sc := src.Cluster
	if sc == nil {
		if !sameCtx {
			return nil, fmt.Errorf("read source cluster %s/%s in context %s first", src.Namespace, src.Name, src.Context)
		}
		var err error
		if sc, err = ReadSource(ctx, c, src.Namespace, src.Name); err != nil {
			return nil, err
		}
	}

	b := &builder{req: req, src: src, sc: sc, sameCtx: sameCtx, sameNS: sameNS, plan: &change.Plan{}}
	ext, err := b.external()
	if err != nil {
		return nil, err
	}
	cl, err := b.cluster(ext)
	if err != nil {
		return nil, err
	}

	p := b.plan
	p.Action = "replica.create"
	p.Target = change.Target{Namespace: req.Namespace, Cluster: req.Name}
	p.Title = fmt.Sprintf("Create replica cluster %s of %s", req.Name, src.Name)
	p.Confirm = req.Name
	p.Steps = []change.Step{{Verb: change.Create, Kind: "Cluster", Object: cl, Why: "the operator bootstraps the copy, then keeps it in continuous recovery from " + src.Name}}
	p.Manifests = []any{manifest(cl)}
	if err := b.linkSource(ctx, c, cl); err != nil {
		return nil, err
	}
	return p, nil
}

type builder struct {
	req     CreateRequest
	src     Source
	sc      *cnpgv1.Cluster
	sameCtx bool
	sameNS  bool
	plan    *change.Plan

	archive   *archive // how the new cluster reads the source's WAL archive
	streaming bool
	host      string
}

func (b *builder) warn(format string, a ...any) {
	b.plan.Warnings = append(b.plan.Warnings, fmt.Sprintf(format, a...))
}

func (b *builder) where() string {
	s := b.src.Namespace + "/" + b.src.Name
	if !b.sameCtx {
		s += " in context " + b.src.Context
	}
	return s
}

// external works out how the new cluster reads from the source: the
// external cluster entry, the bootstrap and the replication method.
func (b *builder) external() (cnpgv1.ExternalCluster, error) {
	req, sc := b.req, b.sc
	ext := cnpgv1.ExternalCluster{Name: sc.Name}

	// The WAL archive.
	srcArch := archiveOf(sc)
	switch {
	case req.ObjectStore != "":
		a := &archive{plugin: req.Plugin, store: req.ObjectStore, server: req.ServerName}
		if a.plugin == "" {
			a.plugin = BarmanCloudPlugin
			if srcArch != nil {
				a.plugin = srcArch.plugin
			}
		}
		if a.server == "" {
			a.server = sc.Name
			if srcArch != nil {
				a.server = srcArch.server
			}
		}
		if msgs := validation.IsDNS1123Subdomain(a.store); len(msgs) > 0 {
			return ext, fmt.Errorf("object store %q: %s", a.store, msgs[0])
		}
		b.archive = a
	case srcArch != nil && srcArch.store != "" && b.sameNS:
		b.archive = srcArch
		if req.ServerName != "" {
			b.archive.server = req.ServerName
		}
	}
	archiveWhy := ""
	if b.archive == nil {
		switch {
		case srcArch == nil && sc.Spec.Backup != nil && sc.Spec.Backup.BarmanObjectStore != nil:
			archiveWhy = sc.Name + " archives WAL with the in-core barmanObjectStore, which replica clusters cannot read from CNPG 1.32 on; move it to the Barman Cloud plugin"
		case srcArch == nil:
			archiveWhy = sc.Name + " has no WAL archive (no Barman Cloud plugin)"
		default:
			archiveWhy = fmt.Sprintf("%s's ObjectStore %s is in namespace %s; create an ObjectStore in %s that points at the same bucket and pass it as the object store", sc.Name, srcArch.store, b.src.Namespace, req.Namespace)
		}
	}

	// Streaming replication.
	b.host = req.Host
	if b.host == "" && b.sameCtx {
		b.host = sc.Name + "-rw"
		if !b.sameNS {
			b.host += "." + b.src.Namespace + ".svc"
		}
	}
	repl, ca := req.ReplicationSecret, req.CASecret
	if b.sameNS {
		repl = orElse(repl, sc.Name+"-replication")
		ca = orElse(ca, sc.Name+"-ca")
	}
	streamWhy := ""
	switch {
	case b.host == "":
		streamWhy = "the source is in another Kubernetes cluster, so pass the host the new cluster reaches its -rw service at"
	case repl == "" || ca == "":
		streamWhy = fmt.Sprintf("copy Secrets %s-replication and %s-ca into %s and pass them as the replication and CA secrets", sc.Name, sc.Name, req.Namespace)
	default:
		b.streaming = true
	}
	if req.Host != "" {
		if msgs := validation.IsDNS1123Subdomain(req.Host); len(msgs) > 0 {
			return ext, fmt.Errorf("host %q: %s", req.Host, msgs[0])
		}
	}

	// Replication method.
	switch req.Replication {
	case "":
		switch {
		case b.archive != nil && b.streaming:
			req.Replication = ReplicationBoth
		case b.archive != nil:
			req.Replication = ReplicationArchive
		case b.streaming:
			req.Replication = ReplicationStreaming
		default:
			return ext, fmt.Errorf("the new cluster has no way to follow %s: no WAL archive (%s) and no streaming (%s)", sc.Name, archiveWhy, streamWhy)
		}
	case ReplicationArchive, ReplicationStreaming, ReplicationBoth:
	default:
		return ext, fmt.Errorf("replication %q: pick %s, %s or %s", req.Replication, ReplicationArchive, ReplicationStreaming, ReplicationBoth)
	}
	useArchive := req.Replication != ReplicationStreaming
	useStreaming := req.Replication != ReplicationArchive
	if useArchive && b.archive == nil {
		return ext, fmt.Errorf("replication through the WAL archive is not possible: %s", archiveWhy)
	}
	if useStreaming && !b.streaming {
		return ext, fmt.Errorf("streaming replication is not possible: %s", streamWhy)
	}
	if !useArchive {
		b.archive = nil
	}
	b.streaming = useStreaming

	// Bootstrap.
	switch req.Bootstrap {
	case "":
		if b.archive != nil {
			req.Bootstrap = BootstrapArchive
		} else {
			req.Bootstrap = BootstrapStreaming
		}
	case BootstrapArchive:
		if b.archive == nil {
			return ext, errors.New("bootstrapping from the object store needs the WAL archive as a replication method too")
		}
	case BootstrapStreaming:
		if !b.streaming {
			return ext, errors.New("bootstrapping with pg_basebackup needs streaming as a replication method too")
		}
	default:
		return ext, fmt.Errorf("bootstrap %q: pick %s or %s", req.Bootstrap, BootstrapArchive, BootstrapStreaming)
	}
	b.req = req

	if b.archive != nil {
		ext.PluginConfiguration = &cnpgv1.PluginConfiguration{
			Name:       b.archive.plugin,
			Parameters: map[string]string{"barmanObjectName": b.archive.store, "serverName": b.archive.server},
		}
	}
	if b.streaming {
		ext.ConnectionParameters = map[string]string{
			"host": b.host, "user": StreamingUser, "dbname": "postgres", "sslmode": "verify-full",
		}
		ext.SSLKey = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: repl}, Key: "tls.key"}
		ext.SSLCert = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: repl}, Key: "tls.crt"}
		ext.SSLRootCert = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: ca}, Key: "ca.crt"}
	}
	return ext, nil
}

// cluster builds the replica cluster from the source's spec.
func (b *builder) cluster(ext cnpgv1.ExternalCluster) (*cnpgv1.Cluster, error) {
	req, sc, p := b.req, b.sc, b.plan
	spec := sc.Spec.DeepCopy()
	cl := &cnpgv1.Cluster{
		TypeMeta: metav1.TypeMeta{APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "Cluster"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   req.Namespace,
			Name:        req.Name,
			Labels:      map[string]string{LabelCreated: "true"},
			Annotations: map[string]string{AnnotationSource: b.where()},
		},
		Spec: *spec,
	}
	s := &cl.Spec

	// What belongs to the source alone.
	s.Backup = nil
	s.ExternalClusters = []cnpgv1.ExternalCluster{ext}
	var plugins []cnpgv1.PluginConfiguration
	for _, pc := range spec.Plugins {
		if ptr.Deref(pc.IsWALArchiver, false) || pc.Name == BarmanCloudPlugin {
			continue
		}
		plugins = append(plugins, pc)
	}
	s.Plugins = plugins

	// Keep the application database and owner of the source.
	var db, owner string
	if bs := spec.Bootstrap; bs != nil {
		switch {
		case bs.InitDB != nil:
			db, owner = bs.InitDB.Database, bs.InitDB.Owner
		case bs.Recovery != nil:
			db, owner = bs.Recovery.Database, bs.Recovery.Owner
		case bs.PgBaseBackup != nil:
			db, owner = bs.PgBaseBackup.Database, bs.PgBaseBackup.Owner
		}
	}
	if req.Bootstrap == BootstrapArchive {
		s.Bootstrap = &cnpgv1.BootstrapConfiguration{Recovery: &cnpgv1.BootstrapRecovery{Source: sc.Name, Database: db, Owner: owner}}
	} else {
		s.Bootstrap = &cnpgv1.BootstrapConfiguration{PgBaseBackup: &cnpgv1.BootstrapPgBaseBackup{Source: sc.Name, Database: db, Owner: owner}}
	}

	// The topology.
	if req.Topology == Distributed {
		primary := sc.Name
		if r := sc.Spec.ReplicaCluster; r != nil && r.Enabled == nil && r.Primary != "" {
			primary = r.Primary // cascading from a replica of the same topology
		} else if r != nil && ptr.Deref(r.Enabled, false) {
			b.warn("%s is itself a standalone replica cluster; this one replicates from it in cascade", sc.Name)
		}
		s.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Primary: primary, Source: sc.Name}
	} else {
		s.ReplicaCluster = &cnpgv1.ReplicaClusterConfiguration{Enabled: ptr.To(true), Source: sc.Name}
	}

	// The image must have the source's PostgreSQL major version. The other
	// operator's default image may not, so pin the one the source runs.
	switch {
	case req.ImageName != "":
		s.ImageName = req.ImageName
		s.ImageCatalogRef = nil
		b.warn("The image %s must have the same PostgreSQL major version as %s, or the replica cannot start.", req.ImageName, sc.Name)
	case s.ImageCatalogRef != nil:
		if s.ImageCatalogRef.Kind == "ImageCatalog" && !b.sameNS {
			b.warn("%s takes its image from ImageCatalog %s, which must also exist in namespace %s (or pass an image).", sc.Name, s.ImageCatalogRef.Name, req.Namespace)
		}
	case s.ImageName == "" && sc.Status.Image != "":
		s.ImageName = sc.Status.Image
	case s.ImageName == "":
		b.warn("The source's image is unknown, so the replica uses its operator's default image; it must have the same PostgreSQL major version as %s.", sc.Name)
	}

	if req.Instances < 0 || req.Instances > 20 {
		return nil, errors.New("instances must be between 1 and 20")
	}
	if req.Instances > 0 {
		s.Instances = req.Instances
	}
	if req.StorageSize != "" {
		q, err := resource.ParseQuantity(req.StorageSize)
		if err != nil || q.Sign() <= 0 {
			return nil, fmt.Errorf("storage size %q is not a size such as 10Gi", req.StorageSize)
		}
		if cur, err := resource.ParseQuantity(spec.StorageConfiguration.Size); err == nil && q.Cmp(cur) < 0 {
			b.warn("The data volume (%s) is smaller than the source's (%s); it fills up once the source holds more than fits.", req.StorageSize, spec.StorageConfiguration.Size)
		}
		s.StorageConfiguration.Size = req.StorageSize
	}
	if req.StorageClass != "" {
		if msgs := validation.IsDNS1123Subdomain(req.StorageClass); len(msgs) > 0 {
			return nil, fmt.Errorf("storage class %q: %s", req.StorageClass, msgs[0])
		}
		s.StorageConfiguration.StorageClass = ptr.To(req.StorageClass)
		if s.WalStorage != nil {
			s.WalStorage.StorageClass = ptr.To(req.StorageClass)
		}
	} else if !b.sameCtx && (s.StorageConfiguration.StorageClass != nil || (s.WalStorage != nil && s.WalStorage.StorageClass != nil)) {
		b.warn("The source's storage class is kept; it must exist in the other Kubernetes cluster too (or pass a storage class).")
	}

	// Its own WAL archive, for the way back.
	if req.ArchiveTo != "" {
		if msgs := validation.IsDNS1123Subdomain(req.ArchiveTo); len(msgs) > 0 {
			return nil, fmt.Errorf("object store %q: %s", req.ArchiveTo, msgs[0])
		}
		plugin := BarmanCloudPlugin
		if a := archiveOf(sc); a != nil {
			plugin = a.plugin
		}
		if b.archive != nil && b.archive.store == req.ArchiveTo && b.archive.server == req.Name {
			return nil, fmt.Errorf("archiving to %s under %s would write into the archive being read", req.ArchiveTo, req.Name)
		}
		s.Plugins = append(s.Plugins, cnpgv1.PluginConfiguration{
			Name:          plugin,
			IsWALArchiver: ptr.To(true),
			Parameters:    map[string]string{"barmanObjectName": req.ArchiveTo, "serverName": req.Name},
		})
	}

	// Words.
	p.Add("Cluster", req.Namespace+"/"+req.Name)
	p.Add("Source", b.where())
	if req.Topology == Distributed {
		p.Add("Topology", fmt.Sprintf("distributed: %s is the primary cluster; this one can take over later with a demotion token", s.ReplicaCluster.Primary))
	} else {
		p.Add("Topology", "standalone replica cluster: a read-only copy; promoting it detaches it for good")
	}
	if req.Bootstrap == BootstrapArchive {
		p.Add("Bootstrap", fmt.Sprintf("recover the latest base backup from object store %s (server %s)", b.archive.store, b.archive.server))
	} else {
		p.Add("Bootstrap", "pg_basebackup from "+b.host)
	}
	switch req.Replication {
	case ReplicationArchive:
		p.Add("Replication", "WAL archive only: the copy is behind by up to one WAL segment or archive_timeout")
	case ReplicationStreaming:
		p.Add("Replication", "streaming from "+b.host)
	default:
		p.Add("Replication", "streaming from "+b.host+", falling back to the WAL archive")
	}
	image := s.ImageName
	if image == "" && s.ImageCatalogRef != nil {
		image = fmt.Sprintf("%s %s, major %d", s.ImageCatalogRef.Kind, s.ImageCatalogRef.Name, s.ImageCatalogRef.Major)
	}
	p.Add("Image", orElse(image, "the operator's default"))
	p.Add("Instances", fmt.Sprint(s.Instances))
	p.Add("Data volume", s.StorageConfiguration.Size+" per instance")
	if req.ArchiveTo != "" {
		p.Add("Own WAL archive", fmt.Sprintf("object store %s (server %s)", req.ArchiveTo, req.Name))
	} else {
		p.Add("Own WAL archive", "none")
	}

	if req.Bootstrap == BootstrapArchive {
		b.warn("The object store must hold at least one completed base backup of %s, or the bootstrap waits.", sc.Name)
	}
	if req.Replication == ReplicationArchive {
		b.warn("With the WAL archive only, a switch to this cluster loses nothing only with a demotion token; an unplanned failover can lose the WAL not yet archived.")
	}
	if req.Topology == Distributed && req.ArchiveTo == "" && !(b.streaming && b.sameNS) {
		b.warn("This cluster archives no WAL, so %s cannot follow it after a switch. Add an object store for it before you rely on switching back.", sc.Name)
	}
	if !b.sameNS {
		if refs := secretRefs(spec); len(refs) > 0 {
			b.warn("The spec refers to Secrets and ConfigMaps that must also exist in %s: %s.", req.Namespace, strings.Join(refs, ", "))
		}
		if req.Topology == Distributed {
			b.warn("To keep the same passwords after a switch, give both clusters the same app and superuser Secrets: copy %s-app (and %s-superuser) into %s before promoting.", sc.Name, sc.Name, req.Namespace)
		}
	}
	return cl, nil
}

// linkSource, in the distributed topology, adds the new cluster to the
// source's externalClusters (and spec.replica when the source has none),
// so the source can be demoted to follow it. In another Kubernetes cluster,
// or when the source must be left alone, it says what to add instead.
func (b *builder) linkSource(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) error {
	req, sc, p := b.req, b.sc, b.plan
	if req.Topology != Distributed {
		return nil
	}
	if r := sc.Spec.ReplicaCluster; r != nil && r.Enabled != nil {
		return nil // a standalone replica cluster cannot join a topology
	}
	for _, e := range sc.Spec.ExternalClusters {
		if e.Name == req.Name {
			p.Add("Source update", sc.Name+" already lists "+req.Name+" in spec.externalClusters")
			return nil
		}
	}

	// How the source would read from the new cluster.
	back := cnpgv1.ExternalCluster{Name: req.Name}
	if req.ArchiveTo != "" {
		back.PluginConfiguration = &cnpgv1.PluginConfiguration{
			Name:       BarmanCloudPlugin,
			Parameters: map[string]string{"barmanObjectName": req.ArchiveTo, "serverName": req.Name},
		}
		if a := archiveOf(sc); a != nil {
			back.PluginConfiguration.Name = a.plugin
		}
	}
	if b.sameNS {
		back.ConnectionParameters = map[string]string{"host": req.Name + "-rw", "user": StreamingUser, "dbname": "postgres", "sslmode": "verify-full"}
		back.SSLKey = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: req.Name + "-replication"}, Key: "tls.key"}
		back.SSLCert = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: req.Name + "-replication"}, Key: "tls.crt"}
		back.SSLRootCert = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: req.Name + "-ca"}, Key: "ca.crt"}
	}
	addReplica := sc.Spec.ReplicaCluster == nil
	snippet := func() string {
		v := map[string]any{"externalClusters": []any{back}}
		if addReplica {
			v["replica"] = map[string]string{"primary": sc.Name, "source": req.Name}
		}
		out, _ := yaml.Marshal(map[string]any{"spec": v})
		return strings.TrimSpace(string(out))
	}
	usable := back.PluginConfiguration != nil || back.ConnectionParameters != nil
	if back.PluginConfiguration != nil && !b.sameNS {
		if b.sameCtx {
			b.warn("%s reads %s's archive through an ObjectStore in its own namespace (%s); create one there for %s's bucket and use its name in %s's externalClusters entry.", sc.Name, req.Name, b.src.Namespace, req.ArchiveTo, sc.Name)
		}
	}

	switch {
	case !usable:
		p.Add("Source update", "none: "+sc.Name+" has no way to read from "+req.Name+" yet (no object store for it)")
		return nil
	case !b.sameCtx || req.KeepSource || (back.PluginConfiguration != nil && !b.sameNS):
		p.Add("Source update", "none here; add this to "+sc.Name+" so it can be demoted to follow "+req.Name)
		b.warn("Add to %s's spec (merge into what it has):\n%s", b.where(), snippet())
		return nil
	}

	// Patch the source, guarded by its resourceVersion.
	type op struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value any    `json:"value"`
	}
	ops := []op{{Op: "test", Path: "/metadata/resourceVersion", Value: sc.ResourceVersion}}
	if len(sc.Spec.ExternalClusters) == 0 {
		ops = append(ops, op{Op: "add", Path: "/spec/externalClusters", Value: []any{back}})
	} else {
		ops = append(ops, op{Op: "add", Path: "/spec/externalClusters/-", Value: back})
	}
	after := sc.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	after.Spec.ExternalClusters = append(after.Spec.ExternalClusters, back)
	why := "add " + req.Name + " to spec.externalClusters, so " + sc.Name + " can be demoted to follow it"
	if addReplica {
		rc := &cnpgv1.ReplicaClusterConfiguration{Primary: sc.Name, Source: req.Name}
		ops = append(ops, op{Op: "add", Path: "/spec/replica", Value: rc})
		after.Spec.ReplicaCluster = rc
		why += ", and spec.replica naming " + sc.Name + " the primary (it stays the primary)"
	}
	raw, err := json.Marshal(ops)
	if err != nil {
		return err
	}
	p.Steps = append(p.Steps, change.Step{Verb: change.Patch, Kind: "Cluster", Object: after, Patch: client.RawPatch(types.JSONPatchType, raw), Why: why})
	p.Add("Source update", "add "+req.Name+" to "+sc.Name+"'s spec.externalClusters"+map[bool]string{true: " and set its spec.replica (primary: " + sc.Name + ")", false: ""}[addReplica])
	if addReplica {
		b.warn("%s gets spec.replica with itself as the primary. It keeps taking writes; nothing restarts.", sc.Name)
	}
	return nil
}

// secretRefs lists the Secrets and ConfigMaps a cluster spec names.
func secretRefs(s *cnpgv1.ClusterSpec) []string {
	set := map[string]bool{}
	add := func(kind, name string) {
		if name != "" {
			set[kind+" "+name] = true
		}
	}
	if s.SuperuserSecret != nil {
		add("Secret", s.SuperuserSecret.Name)
	}
	if bs := s.Bootstrap; bs != nil && bs.InitDB != nil && bs.InitDB.Secret != nil {
		add("Secret", bs.InitDB.Secret.Name)
	}
	if m := s.Managed; m != nil {
		for _, r := range m.Roles {
			if r.PasswordSecret != nil {
				add("Secret", r.PasswordSecret.Name)
			}
		}
	}
	if cc := s.Certificates; cc != nil {
		add("Secret", cc.ServerCASecret)
		add("Secret", cc.ServerTLSSecret)
		add("Secret", cc.ClientCASecret)
		add("Secret", cc.ReplicationTLSSecret)
	}
	for _, e := range s.EnvFrom {
		if e.SecretRef != nil {
			add("Secret", e.SecretRef.Name)
		}
		if e.ConfigMapRef != nil {
			add("ConfigMap", e.ConfigMapRef.Name)
		}
	}
	for _, e := range s.Env {
		if vf := e.ValueFrom; vf != nil {
			if vf.SecretKeyRef != nil {
				add("Secret", vf.SecretKeyRef.Name)
			}
			if vf.ConfigMapKeyRef != nil {
				add("ConfigMap", vf.ConfigMapKeyRef.Name)
			}
		}
	}
	if pv := s.ProjectedVolumeTemplate; pv != nil {
		for _, src := range pv.Sources {
			if src.Secret != nil {
				add("Secret", src.Secret.Name)
			}
			if src.ConfigMap != nil {
				add("ConfigMap", src.ConfigMap.Name)
			}
		}
	}
	out := slices.Collect(maps.Keys(set))
	sort.Strings(out)
	return out
}

func orElse(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// Manifest is the new Cluster as an applyable object, without status.
type Manifest struct {
	APIVersion string             `json:"apiVersion"`
	Kind       string             `json:"kind"`
	Metadata   ManifestMeta       `json:"metadata"`
	Spec       cnpgv1.ClusterSpec `json:"spec"`
}

// ManifestMeta is the part of ObjectMeta a new object carries.
type ManifestMeta struct {
	Name        string            `json:"name"`
	Namespace   string            `json:"namespace"`
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

func manifest(cl *cnpgv1.Cluster) Manifest {
	return Manifest{
		APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "Cluster",
		Metadata: ManifestMeta{Name: cl.Name, Namespace: cl.Namespace, Labels: cl.Labels, Annotations: cl.Annotations},
		Spec:     cl.Spec,
	}
}
