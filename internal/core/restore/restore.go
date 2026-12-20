// Package restore plans and creates a new CloudNativePG cluster from a
// backup, optionally stopping WAL replay at a point in time (PITR).
//
// Restore never touches the source: it only creates a cluster that does not
// exist yet. The new cluster does not archive WAL unless asked to, and then
// never under the source's server name, so it cannot write into the source's
// backups.
//
// Three kinds of source are supported, so no one backup target is wired in:
//   - a Backup resource: volume snapshot, in-core Barman Cloud, or plugin;
//   - a source cluster's WAL archive: a CNPG-I plugin such as the Barman
//     Cloud plugin (the path from CNPG 1.26 on, and the only one from 1.32),
//     or the deprecated in-core barmanObjectStore;
//   - a plugin object store named directly, for when the source cluster is gone.
package restore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// BarmanCloudPlugin is the Barman Cloud CNPG-I plugin.
	BarmanCloudPlugin = "barman-cloud.cloudnative-pg.io"

	// SourceName names the external cluster the new cluster recovers from.
	SourceName = "recovery-source"

	// Annotations record where a restored cluster came from.
	AnnotationSource = "cnpg-admin.io/restored-from"
	AnnotationTarget = "cnpg-admin.io/recovery-target"
	LabelRestored    = "cnpg-admin.io/restored"
)

// Request describes the restore a person asked for.
type Request struct {
	Namespace string `json:"namespace"`
	// Name of the new cluster. It must not exist yet.
	Name string `json:"name"`

	// SourceCluster is the cluster whose backups to use. It supplies the WAL
	// archive and the spec the new cluster starts from. It may be gone if
	// Backup or ObjectStore says where the data is.
	SourceCluster string `json:"sourceCluster,omitempty"`
	// Backup is a Backup resource in Namespace to restore.
	Backup string `json:"backup,omitempty"`
	// ObjectStore names a plugin object store (for the Barman Cloud plugin,
	// an ObjectStore resource) holding the base backups and WAL.
	ObjectStore string `json:"objectStore,omitempty"`
	// ServerName is the folder in the object store, which is the source
	// cluster's name unless it was set otherwise.
	ServerName string `json:"serverName,omitempty"`
	// Plugin is the CNPG-I plugin that reads ObjectStore. Empty means the
	// Barman Cloud plugin.
	Plugin string `json:"plugin,omitempty"`

	Target Target `json:"target"`

	// Overrides for the new cluster. Zero values keep the source's.
	Instances    int    `json:"instances,omitempty"`
	StorageSize  string `json:"storageSize,omitempty"`
	StorageClass string `json:"storageClass,omitempty"`
	ImageName    string `json:"imageName,omitempty"`

	// ArchiveTo turns on WAL archiving for the new cluster into this object
	// store, under the new cluster's name. Empty leaves archiving off.
	ArchiveTo string `json:"archiveTo,omitempty"`
}

// Plan is a checked restore, ready to show and to create.
type Plan struct {
	Request  Request         `json:"request"`
	Cluster  *cnpgv1.Cluster `json:"-"`
	From     string          `json:"from"`
	Base     string          `json:"baseBackup"`
	WAL      string          `json:"wal"`
	Target   string          `json:"target"`
	Warnings []string        `json:"warnings,omitempty"`
}

// Build reads the source and checks the request. It writes nothing.
func Build(ctx context.Context, c client.Reader, req Request, now time.Time) (*Plan, error) {
	if req.Namespace == "" {
		return nil, errors.New("namespace is required")
	}
	if msgs := validation.IsDNS1123Label(req.Name); len(msgs) > 0 {
		return nil, fmt.Errorf("new cluster name %q: %s", req.Name, msgs[0])
	}
	if req.Plugin == "" {
		req.Plugin = BarmanCloudPlugin
	}
	if req.Backup != "" && req.Target.BackupID != "" {
		return nil, errors.New("pass a Backup or a backup ID, not both")
	}
	if req.ObjectStore == "" && req.ServerName != "" {
		return nil, errors.New("server name only applies with an object store")
	}

	// The new cluster must not exist: restore only ever creates.
	var existing cnpgv1.Cluster
	switch err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Name}, &existing); {
	case err == nil:
		return nil, fmt.Errorf("cluster %s/%s already exists; restore only creates new clusters, so pick another name", req.Namespace, req.Name)
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("checking for cluster %s/%s: %w", req.Namespace, req.Name, err)
	}

	p := &Plan{Request: req}
	b := &builder{ctx: ctx, c: c, req: req, plan: p}

	var bk *cnpgv1.Backup
	if req.Backup != "" {
		bk = &cnpgv1.Backup{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Backup}, bk); err != nil {
			return nil, fmt.Errorf("backup %s/%s: %w", req.Namespace, req.Backup, err)
		}
		if bk.Status.Phase != cnpgv1.BackupPhaseCompleted {
			return nil, fmt.Errorf("backup %s is %q, not completed", bk.Name, orUnknown(string(bk.Status.Phase)))
		}
		if req.SourceCluster == "" {
			req.SourceCluster = bk.Spec.Cluster.Name
			b.req.SourceCluster = req.SourceCluster
		} else if req.SourceCluster != bk.Spec.Cluster.Name {
			return nil, fmt.Errorf("backup %s belongs to cluster %s, not %s", bk.Name, bk.Spec.Cluster.Name, req.SourceCluster)
		}
	}
	if req.SourceCluster == "" && req.ObjectStore == "" {
		return nil, errors.New("say what to restore: a source cluster, a Backup, or an object store and server name")
	}
	if req.SourceCluster == req.Name {
		return nil, errors.New("the new cluster needs a name other than its source's")
	}

	if req.SourceCluster != "" {
		src := &cnpgv1.Cluster{}
		err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.SourceCluster}, src)
		switch {
		case err == nil:
			b.src = src
		case apierrors.IsNotFound(err):
			p.Warnings = append(p.Warnings, fmt.Sprintf("source cluster %s no longer exists, so the new cluster starts from defaults", req.SourceCluster))
		default:
			return nil, fmt.Errorf("source cluster %s/%s: %w", req.Namespace, req.SourceCluster, err)
		}
	}

	rt, at, warnings, err := req.Target.validate(now)
	if err != nil {
		return nil, err
	}
	p.Warnings = append(p.Warnings, warnings...)

	rec, err := b.recovery(bk, rt)
	if err != nil {
		return nil, err
	}
	if bk != nil && at != nil && bk.Status.StoppedAt != nil && at.Before(bk.Status.StoppedAt.Time) {
		return nil, fmt.Errorf("target time %s is before backup %s finished (%s); pick a later time or an older backup",
			at.UTC().Format(time.RFC3339), bk.Name, bk.Status.StoppedAt.UTC().Format(time.RFC3339))
	}

	cl, err := b.cluster(rec)
	if err != nil {
		return nil, err
	}
	p.Cluster = cl
	p.Target = req.Target.Describe()
	if req.ArchiveTo == "" {
		p.Warnings = append(p.Warnings, "the new cluster does not archive WAL or take backups until you configure them")
	}
	return p, nil
}

type builder struct {
	ctx  context.Context
	c    client.Reader
	req  Request
	src  *cnpgv1.Cluster
	ext  []cnpgv1.ExternalCluster
	plan *Plan
}

// archive is where a cluster's WAL goes, as an external cluster to read from.
type archive struct {
	ext        cnpgv1.ExternalCluster
	desc       string
	plugin     string // empty for in-core
	store      string // plugin object store, if any
	serverName string
}

// sourceArchive finds the WAL archive the request points at.
func (b *builder) sourceArchive() (*archive, error) {
	if b.req.ObjectStore != "" {
		server := b.req.ServerName
		if server == "" {
			server = b.req.SourceCluster
		}
		if server == "" {
			return nil, errors.New("pass the server name the backups were written under (usually the source cluster's name)")
		}
		return pluginArchive(b.req.Plugin, map[string]string{"barmanObjectName": b.req.ObjectStore}, server), nil
	}
	if b.src == nil {
		return nil, nil
	}
	return clusterArchive(b.src), nil
}

// clusterArchive returns the WAL archive of a cluster, or nil if it has none.
func clusterArchive(cl *cnpgv1.Cluster) *archive {
	var pc *cnpgv1.PluginConfiguration
	for i := range cl.Spec.Plugins {
		p := &cl.Spec.Plugins[i]
		if p.Enabled != nil && !*p.Enabled {
			continue
		}
		if p.IsWALArchiver != nil && *p.IsWALArchiver {
			pc = p
			break
		}
		if pc == nil && p.Name == BarmanCloudPlugin {
			pc = p
		}
	}
	if pc != nil {
		server := pc.Parameters["serverName"]
		if server == "" {
			server = cl.Name
		}
		return pluginArchive(pc.Name, pc.Parameters, server)
	}
	if cl.Spec.Backup != nil && cl.Spec.Backup.BarmanObjectStore != nil {
		store := cl.Spec.Backup.BarmanObjectStore.DeepCopy()
		if store.ServerName == "" {
			store.ServerName = cl.Name
		}
		return &archive{
			ext:        cnpgv1.ExternalCluster{Name: SourceName, BarmanObjectStore: store},
			desc:       fmt.Sprintf("in-core Barman object store %s (server %s)", store.DestinationPath, store.ServerName),
			serverName: store.ServerName,
		}
	}
	return nil
}

func pluginArchive(plugin string, params map[string]string, server string) *archive {
	p := maps.Clone(params)
	if p == nil {
		p = map[string]string{}
	}
	if plugin == BarmanCloudPlugin {
		p["serverName"] = server
	}
	desc := "plugin " + plugin
	if s := p["barmanObjectName"]; s != "" {
		desc = fmt.Sprintf("object store %s via %s (server %s)", s, plugin, server)
	}
	return &archive{
		ext:        cnpgv1.ExternalCluster{Name: SourceName, PluginConfiguration: &cnpgv1.PluginConfiguration{Name: plugin, Parameters: p}},
		desc:       desc,
		plugin:     plugin,
		store:      p["barmanObjectName"],
		serverName: server,
	}
}

// recovery builds bootstrap.recovery for the chosen source.
func (b *builder) recovery(bk *cnpgv1.Backup, rt *cnpgv1.RecoveryTarget) (*cnpgv1.BootstrapRecovery, error) {
	p := b.plan
	rec := &cnpgv1.BootstrapRecovery{RecoveryTarget: rt}
	arch, err := b.sourceArchive()
	if err != nil {
		return nil, err
	}
	useArchive := func() {
		rec.Source = SourceName
		b.ext = append(b.ext, arch.ext)
		p.WAL = arch.desc
	}
	pitr := b.req.Target.PointInTime()

	if bk == nil {
		if arch == nil {
			return nil, fmt.Errorf("cluster %s has no WAL archive (no Barman Cloud plugin or barmanObjectStore); restore one of its Backups instead", b.req.SourceCluster)
		}
		if b.req.Target.needsBackupID() && b.req.Target.BackupID == "" {
			return nil, errors.New("a target XID, restore point or immediate target needs a backup ID or a Backup, because CNPG cannot pick the base backup for it")
		}
		useArchive()
		p.From = arch.desc
		p.Base = "chosen by the operator"
		if b.req.Target.BackupID != "" {
			p.Base = "backup ID " + b.req.Target.BackupID
		} else if pitr {
			p.Base = "the closest backup before the target, chosen by the operator"
		} else {
			p.Base = "the latest backup, chosen by the operator"
		}
		return rec, nil
	}

	p.From = fmt.Sprintf("Backup %s of cluster %s", bk.Name, bk.Spec.Cluster.Name)
	method := bk.Status.Method
	if method == "" {
		method = bk.Spec.Method
	}
	switch method {
	case cnpgv1.BackupMethodVolumeSnapshot:
		vs, err := snapshotSource(bk)
		if err != nil {
			return nil, err
		}
		rec.VolumeSnapshots = vs
		p.Base = "volume snapshots of " + bk.Name
		if arch != nil {
			useArchive()
		} else if pitr {
			return nil, fmt.Errorf("point-in-time recovery from snapshot backup %s needs a WAL archive, and cluster %s has none; pass an object store", bk.Name, bk.Spec.Cluster.Name)
		} else {
			p.WAL = "none: the cluster starts at the snapshot"
		}
	case cnpgv1.BackupMethodBarmanObjectStore:
		// The Backup records its own object store, so CNPG reads base and WAL from it.
		rec.Backup = &cnpgv1.BackupSource{LocalObjectReference: cnpgv1.LocalObjectReference{Name: bk.Name}}
		p.Base = "Backup " + bk.Name
		p.WAL = "the backup's in-core Barman object store"
		p.Warnings = append(p.Warnings, "in-core Barman Cloud is deprecated and removed in CNPG 1.32; move backups to the Barman Cloud plugin")
	case cnpgv1.BackupMethodPlugin:
		if arch == nil || arch.plugin == "" {
			return nil, fmt.Errorf("backup %s was taken by a plugin, but cluster %s is gone or has no plugin archive; pass the object store and server name", bk.Name, bk.Spec.Cluster.Name)
		}
		if bk.Spec.PluginConfiguration != nil && bk.Spec.PluginConfiguration.Name != arch.plugin {
			return nil, fmt.Errorf("backup %s was taken by plugin %s, but the archive is read by %s", bk.Name, bk.Spec.PluginConfiguration.Name, arch.plugin)
		}
		if bk.Status.BackupID == "" {
			return nil, fmt.Errorf("backup %s has no backup ID in its status", bk.Name)
		}
		useArchive()
		if rec.RecoveryTarget == nil {
			rec.RecoveryTarget = &cnpgv1.RecoveryTarget{}
		}
		rec.RecoveryTarget.BackupID = bk.Status.BackupID
		p.Base = fmt.Sprintf("Backup %s (backup ID %s)", bk.Name, bk.Status.BackupID)
	default:
		return nil, fmt.Errorf("backup %s uses method %q, which restore does not know", bk.Name, method)
	}
	return rec, nil
}

type corev1Ref = corev1.TypedLocalObjectReference

func snapshotSource(bk *cnpgv1.Backup) (*cnpgv1.DataSource, error) {
	ds := &cnpgv1.DataSource{}
	ref := func(name string) corev1Ref {
		return corev1Ref{APIGroup: ptr("snapshot.storage.k8s.io"), Kind: "VolumeSnapshot", Name: name}
	}
	for _, e := range bk.Status.BackupSnapshotStatus.Elements {
		switch e.Type {
		case "PG_DATA":
			ds.Storage = ref(e.Name)
		case "PG_WAL":
			r := ref(e.Name)
			ds.WalStorage = &r
		case "PG_TABLESPACE":
			if ds.TablespaceStorage == nil {
				ds.TablespaceStorage = map[string]corev1Ref{}
			}
			ds.TablespaceStorage[e.TablespaceName] = ref(e.Name)
		}
	}
	if ds.Storage.Name == "" {
		return nil, fmt.Errorf("snapshot backup %s lists no PGDATA snapshot", bk.Name)
	}
	return ds, nil
}

// cluster builds the new Cluster, starting from the source's spec.
func (b *builder) cluster(rec *cnpgv1.BootstrapRecovery) (*cnpgv1.Cluster, error) {
	req := b.req
	cl := &cnpgv1.Cluster{
		TypeMeta: metav1.TypeMeta{APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "Cluster"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   req.Namespace,
			Name:        req.Name,
			Labels:      map[string]string{LabelRestored: "true"},
			Annotations: map[string]string{AnnotationSource: b.plan.From, AnnotationTarget: req.Target.Describe()},
		},
	}
	if b.src != nil {
		spec := b.src.Spec.DeepCopy()
		cl.Spec = *spec
		// The new cluster is a fresh primary: no replica, no inherited
		// bootstrap, and nothing that writes into the source's archive.
		cl.Spec.ReplicaCluster = nil
		cl.Spec.ExternalClusters = nil
		cl.Spec.Backup = nil
		var plugins []cnpgv1.PluginConfiguration
		for _, p := range spec.Plugins {
			if (p.IsWALArchiver != nil && *p.IsWALArchiver) || p.Name == BarmanCloudPlugin {
				continue
			}
			plugins = append(plugins, p)
		}
		cl.Spec.Plugins = plugins
		if bs := spec.Bootstrap; bs != nil {
			// Keep the application database and owner, so the new app secret
			// matches what clients expect.
			switch {
			case bs.InitDB != nil:
				rec.Database, rec.Owner = bs.InitDB.Database, bs.InitDB.Owner
			case bs.Recovery != nil:
				rec.Database, rec.Owner = bs.Recovery.Database, bs.Recovery.Owner
			case bs.PgBaseBackup != nil:
				rec.Database, rec.Owner = bs.PgBaseBackup.Database, bs.PgBaseBackup.Owner
			}
		}
		b.plan.Warnings = append(b.plan.Warnings, fmt.Sprintf("the new cluster copies the spec of %s (instances, storage, image, parameters); pass overrides to change them", b.src.Name))
	} else {
		cl.Spec.Instances = 1
		if req.StorageSize == "" {
			return nil, errors.New("the source cluster is gone, so pass a storage size for the new cluster")
		}
		if req.ImageName == "" {
			b.plan.Warnings = append(b.plan.Warnings, "no image given: the operator's default image must match the backup's PostgreSQL major version")
		}
	}
	cl.Spec.Bootstrap = &cnpgv1.BootstrapConfiguration{Recovery: rec}
	cl.Spec.ExternalClusters = b.ext

	if req.Instances < 0 {
		return nil, errors.New("instances must be 1 or more")
	}
	if req.Instances > 0 {
		cl.Spec.Instances = req.Instances
	}
	if req.StorageSize != "" {
		if _, err := resource.ParseQuantity(req.StorageSize); err != nil {
			return nil, fmt.Errorf("storage size %q: %w", req.StorageSize, err)
		}
		cl.Spec.StorageConfiguration.Size = req.StorageSize
	}
	if req.StorageClass != "" {
		cl.Spec.StorageConfiguration.StorageClass = &req.StorageClass
	}
	if req.ImageName != "" {
		cl.Spec.ImageName = req.ImageName
		cl.Spec.ImageCatalogRef = nil
	}
	if req.ArchiveTo != "" {
		plugin := req.Plugin
		if a := b.firstPluginArchive(); a != nil {
			plugin = a.plugin
			if a.store == req.ArchiveTo && a.serverName == req.Name {
				return nil, fmt.Errorf("archiving to %s under %s would write into the backups being restored", req.ArchiveTo, req.Name)
			}
		}
		cl.Spec.Plugins = append(cl.Spec.Plugins, cnpgv1.PluginConfiguration{
			Name:          plugin,
			IsWALArchiver: ptr(true),
			Parameters:    map[string]string{"barmanObjectName": req.ArchiveTo},
		})
	}
	return cl, nil
}

func (b *builder) firstPluginArchive() *archive {
	for _, e := range b.ext {
		if e.PluginConfiguration != nil {
			return &archive{
				plugin:     e.PluginConfiguration.Name,
				store:      e.PluginConfiguration.Parameters["barmanObjectName"],
				serverName: e.PluginConfiguration.Parameters["serverName"],
			}
		}
	}
	return nil
}

// Create creates the planned cluster. With dryRun the API server validates
// it (CNPG's admission webhook included) and stores nothing. It never
// updates or replaces an existing cluster.
func Create(ctx context.Context, c client.Client, p *Plan, dryRun bool) error {
	cl := p.Cluster.DeepCopy()
	var opts []client.CreateOption
	if dryRun {
		opts = append(opts, client.DryRunAll)
	}
	if err := c.Create(ctx, cl, opts...); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("cluster %s/%s already exists; nothing was changed", cl.Namespace, cl.Name)
		}
		return fmt.Errorf("creating cluster %s/%s: %w", cl.Namespace, cl.Name, err)
	}
	return nil
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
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

// Manifest returns the planned Cluster for printing or saving.
func (p *Plan) Manifest() Manifest {
	cl := p.Cluster
	return Manifest{
		APIVersion: cnpgv1.SchemeGroupVersion.String(),
		Kind:       "Cluster",
		Metadata:   ManifestMeta{Name: cl.Name, Namespace: cl.Namespace, Labels: cl.Labels, Annotations: cl.Annotations},
		Spec:       cl.Spec,
	}
}
