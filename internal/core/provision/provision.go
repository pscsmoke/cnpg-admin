// Package provision plans new CloudNativePG clusters from presets: a
// single-instance development cluster, a three-instance HA cluster, or HA
// with quorum synchronous replication. Any preset value can be overridden,
// and the plan can turn on backups (the Barman Cloud plugin or volume
// snapshots) with a ScheduledBackup.
//
// Like restore, provisioning only ever creates: it refuses a name that is
// taken, and every plan is checked by the API server (dry run) before it is
// shown, so the CNPG webhook validates the Cluster up front.
package provision

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

const (
	// BarmanCloudPlugin is the Barman Cloud CNPG-I plugin.
	BarmanCloudPlugin = "barman-cloud.cloudnative-pg.io"
	// ImageRepository is where the community PostgreSQL images live.
	ImageRepository = "ghcr.io/cloudnative-pg/postgresql"

	// AnnotationPreset records the preset a cluster was created from.
	AnnotationPreset = "cnpg-admin.io/preset"
	// LabelCreated marks clusters created by cnpg-admin.
	LabelCreated = "cnpg-admin.io/created"

	// MethodPlugin and MethodSnapshot are the backup methods a new cluster
	// can be set up with.
	MethodPlugin   = "plugin"
	MethodSnapshot = "volumeSnapshot"

	// DefaultSchedule is 00:00 every day, in CNPG's six-field cron.
	DefaultSchedule = "0 0 0 * * *"

	minMajor, maxMajor = 13, 18
)

// Preset is a starting point for a new cluster.
type Preset struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Instances   int    `json:"instances"`
	StorageSize string `json:"storageSize"`
	// WALSize, when set, puts WAL on its own volume.
	WALSize string `json:"walSize,omitempty"`
	// AntiAffinity is podAntiAffinityType: preferred or required.
	AntiAffinity string `json:"antiAffinity"`
	// SyncReplicas is the quorum of synchronous standbys; 0 means async.
	SyncReplicas int `json:"syncReplicas,omitempty"`
	// SwitchoverOnUpdate makes the operator switch over before updating
	// the primary, instead of restarting it in place.
	SwitchoverOnUpdate bool `json:"switchoverOnUpdate"`
}

// Presets are the starting points, simplest first.
var Presets = []Preset{
	{
		Name: "dev", Title: "Development",
		Description:  "One instance, 1Gi of storage. No failover: fine for development and tests, not for production.",
		Instances:    1,
		StorageSize:  "1Gi",
		AntiAffinity: "preferred",
	},
	{
		Name: "ha", Title: "High availability",
		Description:        "Three instances (a primary and two streaming replicas) on different nodes, WAL on its own volume, and a switchover instead of a primary restart during updates.",
		Instances:          3,
		StorageSize:        "20Gi",
		WALSize:            "5Gi",
		AntiAffinity:       "required",
		SwitchoverOnUpdate: true,
	},
	{
		Name: "ha-sync", Title: "HA with synchronous replication",
		Description:        "Like HA, but every commit waits for at least one standby (quorum synchronous replication), so a failover loses no committed transaction.",
		Instances:          3,
		StorageSize:        "20Gi",
		WALSize:            "5Gi",
		AntiAffinity:       "required",
		SyncReplicas:       1,
		SwitchoverOnUpdate: true,
	},
}

// PresetNames lists the presets' names, for help text.
func PresetNames() []string {
	out := make([]string, len(Presets))
	for i, p := range Presets {
		out[i] = p.Name
	}
	return out
}

// FindPreset returns the named preset; empty means dev.
func FindPreset(name string) (Preset, error) {
	if name == "" {
		name = "dev"
	}
	for _, p := range Presets {
		if p.Name == name {
			return p, nil
		}
	}
	return Preset{}, fmt.Errorf("unknown preset %q; pick one of %s", name, strings.Join(PresetNames(), ", "))
}

// Request is the cluster a person asked for. Zero values take the preset's.
type Request struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Preset    string `json:"preset"`

	Instances    int    `json:"instances,omitempty"`
	StorageSize  string `json:"storageSize,omitempty"`
	StorageClass string `json:"storageClass,omitempty"`
	// WALSize puts WAL on its own volume; "none" turns off the preset's.
	WALSize string `json:"walSize,omitempty"`

	// PostgresMajor picks the community image for that major version.
	// ImageName names an image directly. Neither means the operator's
	// default image.
	PostgresMajor int    `json:"postgresMajor,omitempty"`
	ImageName     string `json:"imageName,omitempty"`

	// Database and Owner are the application database and its owner;
	// empty means CNPG's default, app.
	Database string `json:"database,omitempty"`
	Owner    string `json:"owner,omitempty"`

	// CPU and Memory set equal requests and limits for each instance.
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`

	Backup BackupRequest `json:"backup"`

	// Import, when set, bootstraps the cluster from a PostgreSQL server
	// outside it with pg_dump and pg_restore.
	Import *ImportRequest `json:"import,omitempty"`
}

// BackupRequest sets up backups for the new cluster.
type BackupRequest struct {
	// Method is "" (no backups), plugin or volumeSnapshot.
	Method string `json:"method,omitempty"`
	// ObjectStore is the Barman Cloud ObjectStore (in the cluster's
	// namespace) the plugin archives WAL and base backups to.
	ObjectStore string `json:"objectStore,omitempty"`
	// Plugin is the CNPG-I plugin; empty means the Barman Cloud plugin.
	Plugin string `json:"plugin,omitempty"`
	// SnapshotClass is the VolumeSnapshotClass; empty means the default.
	SnapshotClass string `json:"snapshotClass,omitempty"`

	// Schedule, when set, adds a ScheduledBackup with this cron (six
	// fields, seconds first).
	Schedule string `json:"schedule,omitempty"`
	// ScheduleName names the ScheduledBackup; empty means NAME-backup.
	ScheduleName string `json:"scheduleName,omitempty"`
	// Immediate also takes a first backup as soon as the schedule exists.
	Immediate bool `json:"immediate,omitempty"`
}

// Build checks the request and plans the new cluster. It reads the
// namespace (the name must be free; a named ObjectStore must exist) and
// writes nothing. The plan asks the person to type the cluster's name.
func Build(ctx context.Context, c client.Reader, req Request, now time.Time) (*change.Plan, error) {
	if req.Namespace == "" {
		return nil, errors.New("namespace is required")
	}
	if msgs := validation.IsDNS1123Label(req.Name); len(msgs) > 0 {
		return nil, fmt.Errorf("cluster name %q: %s", req.Name, msgs[0])
	}
	// CNPG names Services and Pods after the cluster plus a suffix, so its
	// webhook keeps cluster names short.
	if len(req.Name) > 50 {
		return nil, fmt.Errorf("cluster name %q is longer than 50 characters", req.Name)
	}
	preset, err := FindPreset(req.Preset)
	if err != nil {
		return nil, err
	}

	var existing cnpgv1.Cluster
	switch err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Name}, &existing); {
	case err == nil:
		return nil, fmt.Errorf("cluster %s/%s already exists; this only creates new clusters, so pick another name", req.Namespace, req.Name)
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("checking for cluster %s/%s: %w", req.Namespace, req.Name, err)
	}

	b := &builder{req: req, preset: preset, plan: &change.Plan{}}
	cl, err := b.cluster()
	if err != nil {
		return nil, err
	}
	if err := b.backups(ctx, c, cl); err != nil {
		return nil, err
	}
	sb, err := b.schedule(cl, now)
	if err != nil {
		return nil, err
	}
	var secret *corev1.Secret
	if req.Import != nil {
		if secret, err = b.importSource(ctx, c, cl); err != nil {
			return nil, err
		}
	}

	p := b.plan
	p.Title = fmt.Sprintf("Create cluster %s in %s (%s)", req.Name, req.Namespace, preset.Title)
	p.Confirm = req.Name
	if secret != nil {
		p.Steps = append(p.Steps, change.Step{Verb: change.Create, Kind: "Secret", Object: secret, Why: "store the source's password for the import (value not shown)"})
		p.Manifests = append(p.Manifests, maskedSecret(secret))
	}
	why := "the operator creates the instances and bootstraps the database"
	if req.Import != nil {
		why = "the operator creates the instances and imports the source with pg_dump and pg_restore"
		p.Title = fmt.Sprintf("Create cluster %s in %s (%s) by importing %s", req.Name, req.Namespace, preset.Title, strings.TrimSpace(req.Import.Host))
	}
	p.Steps = append(p.Steps, change.Step{Verb: change.Create, Kind: "Cluster", Object: cl, Why: why})
	p.Manifests = append(p.Manifests, clusterManifest(cl))
	if sb != nil {
		p.Steps = append(p.Steps, change.Step{Verb: change.Create, Kind: "ScheduledBackup", Object: sb, Why: "the operator creates a Backup at each scheduled time"})
		p.Manifests = append(p.Manifests, scheduleManifest(sb))
	}
	p.Explain = explain
	return p, nil
}

type builder struct {
	req    Request
	preset Preset
	plan   *change.Plan
}

func (b *builder) warn(format string, a ...any) {
	b.plan.Warnings = append(b.plan.Warnings, fmt.Sprintf(format, a...))
}

func (b *builder) cluster() (*cnpgv1.Cluster, error) {
	req, pr, p := b.req, b.preset, b.plan
	cl := &cnpgv1.Cluster{
		TypeMeta: metav1.TypeMeta{APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "Cluster"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   req.Namespace,
			Name:        req.Name,
			Labels:      map[string]string{LabelCreated: "true"},
			Annotations: map[string]string{AnnotationPreset: pr.Name},
		},
	}
	p.Add("Cluster", req.Namespace+"/"+req.Name)
	p.Add("Preset", pr.Title+" ("+pr.Name+")")

	instances := pr.Instances
	if req.Instances < 0 || req.Instances > 20 {
		return nil, errors.New("instances must be between 1 and 20")
	}
	if req.Instances > 0 {
		instances = req.Instances
	}
	cl.Spec.Instances = instances
	p.Add("Instances", instanceWords(instances))
	if instances == 1 {
		b.warn("One instance means no failover: if its node or volume fails the database is down until it is restored. Use the ha preset for production.")
	}

	// Image.
	switch {
	case req.ImageName != "" && req.PostgresMajor != 0:
		return nil, errors.New("pass an image or a PostgreSQL major version, not both")
	case req.ImageName != "":
		cl.Spec.ImageName = req.ImageName
		p.Add("Image", req.ImageName)
	case req.PostgresMajor != 0:
		if req.PostgresMajor < minMajor || req.PostgresMajor > maxMajor {
			return nil, fmt.Errorf("PostgreSQL major version %d is not one CNPG ships images for (%d to %d)", req.PostgresMajor, minMajor, maxMajor)
		}
		cl.Spec.ImageName = ImageRepository + ":" + strconv.Itoa(req.PostgresMajor)
		p.Add("Image", cl.Spec.ImageName)
		b.warn("The image tag follows the newest %d.x release, so instances started later can run a newer minor version. Pin a full tag (such as %s:%d.1) or use an image catalog to control upgrades.", req.PostgresMajor, ImageRepository, req.PostgresMajor)
	default:
		p.Add("Image", "the operator's default PostgreSQL image")
	}

	// Storage.
	size := orElse(req.StorageSize, pr.StorageSize)
	if err := checkQuantity("storage size", size); err != nil {
		return nil, err
	}
	cl.Spec.StorageConfiguration.Size = size
	storage := size
	if req.StorageClass != "" {
		if msgs := validation.IsDNS1123Subdomain(req.StorageClass); len(msgs) > 0 {
			return nil, fmt.Errorf("storage class %q: %s", req.StorageClass, msgs[0])
		}
		cl.Spec.StorageConfiguration.StorageClass = ptr.To(req.StorageClass)
		storage += ", class " + req.StorageClass
	} else {
		storage += ", default storage class"
	}
	p.Add("Data volume", storage+" per instance")
	wal := pr.WALSize
	if req.WALSize != "" {
		wal = req.WALSize
	}
	if wal != "" && wal != "none" {
		if err := checkQuantity("WAL size", wal); err != nil {
			return nil, err
		}
		cl.Spec.WalStorage = &cnpgv1.StorageConfiguration{Size: wal, StorageClass: cl.Spec.StorageConfiguration.StorageClass}
		p.Add("WAL volume", wal+" per instance")
	} else {
		p.Add("WAL volume", "none: WAL shares the data volume")
	}

	// Application database.
	db, owner := orElse(req.Database, "app"), orElse(req.Owner, req.Database)
	if owner == "" {
		owner = "app"
	}
	if req.Database != "" || req.Owner != "" {
		if err := pgname.Check("database", db); err != nil {
			return nil, err
		}
		if err := pgname.Check("owner", owner); err != nil {
			return nil, err
		}
		if strings.HasPrefix(db, "postgres") || db == "template0" || db == "template1" {
			return nil, fmt.Errorf("database name %q is reserved; pick another", db)
		}
		if owner == "postgres" || strings.HasPrefix(owner, "pg_") || strings.HasPrefix(owner, "streaming_replica") {
			return nil, fmt.Errorf("owner %q is reserved; pick another", owner)
		}
		cl.Spec.Bootstrap = &cnpgv1.BootstrapConfiguration{InitDB: &cnpgv1.BootstrapInitDB{Database: db, Owner: owner}}
	}
	p.Add("Database", fmt.Sprintf("%s, owned by %s; the password is generated into Secret %s-app", db, owner, req.Name))

	// Resources.
	if req.CPU != "" || req.Memory != "" {
		rl := corev1.ResourceList{}
		var words []string
		if req.CPU != "" {
			q, err := resource.ParseQuantity(req.CPU)
			if err != nil || q.Sign() <= 0 {
				return nil, fmt.Errorf("CPU %q is not a CPU quantity such as 500m or 2", req.CPU)
			}
			rl[corev1.ResourceCPU] = q
			words = append(words, req.CPU+" CPU")
		}
		if req.Memory != "" {
			q, err := resource.ParseQuantity(req.Memory)
			if err != nil || q.Sign() <= 0 {
				return nil, fmt.Errorf("memory %q is not a size such as 512Mi or 4Gi", req.Memory)
			}
			rl[corev1.ResourceMemory] = q
			words = append(words, req.Memory+" memory")
		}
		cl.Spec.Resources = corev1.ResourceRequirements{Requests: rl, Limits: rl.DeepCopy()}
		p.Add("Resources", strings.Join(words, ", ")+" per instance (requests = limits)")
	} else {
		p.Add("Resources", "none set: PostgreSQL gets whatever the node has spare")
		if instances > 1 {
			b.warn("No CPU or memory is set, so the instances run as best-effort pods and are the first to be evicted under node pressure. Set --cpu and --memory for production.")
		}
	}

	// Placement and replication.
	cl.Spec.Affinity = cnpgv1.AffinityConfiguration{PodAntiAffinityType: pr.AntiAffinity}
	if instances > 1 {
		if pr.AntiAffinity == "required" {
			p.Add("Placement", "each instance on a different node (required)")
			b.warn("Instances must run on different nodes, so the cluster needs at least %d schedulable nodes; with fewer, some instances stay pending.", instances)
		} else {
			p.Add("Placement", "instances spread over nodes when possible (preferred)")
		}
	}
	if pr.SwitchoverOnUpdate && instances > 1 {
		cl.Spec.PrimaryUpdateMethod = cnpgv1.PrimaryUpdateMethodSwitchover
	}
	if pr.SyncReplicas > 0 {
		if instances <= pr.SyncReplicas {
			return nil, fmt.Errorf("synchronous replication needs more than %d instances; pass --instances 3 or use the ha preset", pr.SyncReplicas)
		}
		cl.Spec.PostgresConfiguration.Synchronous = &cnpgv1.SynchronousReplicaConfiguration{
			Method:         cnpgv1.SynchronousReplicaConfigurationMethodAny,
			Number:         pr.SyncReplicas,
			DataDurability: cnpgv1.DataDurabilityLevelRequired,
		}
		p.Add("Replication", fmt.Sprintf("synchronous: each commit waits for %d of %d standbys", pr.SyncReplicas, instances-1))
		if instances-1 == pr.SyncReplicas {
			b.warn("With %d standby and synchronous replication required, writes stop whenever that standby is down. Use 3 or more instances.", pr.SyncReplicas)
		}
	} else if instances > 1 {
		p.Add("Replication", "asynchronous streaming; a failover can lose the last few transactions")
	}
	return cl, nil
}

// backups wires the backup method into the cluster.
func (b *builder) backups(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) error {
	br, p := b.req.Backup, b.plan
	switch br.Method {
	case "":
		if br.ObjectStore != "" || br.SnapshotClass != "" || br.Schedule != "" {
			return errors.New("pick a backup method (plugin or volumeSnapshot) to use an object store, snapshot class or schedule")
		}
		p.Add("Backups", "none")
		b.warn("No backups: the cluster has no WAL archive or base backups, so it cannot be restored or recovered to a point in time. Add them later with the Barman Cloud plugin or volume snapshots.")
		return nil
	case MethodPlugin:
		if br.SnapshotClass != "" {
			return errors.New("a snapshot class only applies to volume snapshot backups")
		}
		plugin := orElse(br.Plugin, BarmanCloudPlugin)
		if br.ObjectStore == "" {
			return errors.New("plugin backups need the ObjectStore to archive to (--object-store)")
		}
		if msgs := validation.IsDNS1123Subdomain(br.ObjectStore); len(msgs) > 0 {
			return fmt.Errorf("object store %q: %s", br.ObjectStore, msgs[0])
		}
		if plugin == BarmanCloudPlugin {
			if err := checkObjectStore(ctx, c, cl.Namespace, br.ObjectStore); err != nil {
				return err
			}
		}
		cl.Spec.Plugins = append(cl.Spec.Plugins, cnpgv1.PluginConfiguration{
			Name:          plugin,
			IsWALArchiver: ptr.To(true),
			Parameters:    map[string]string{"barmanObjectName": br.ObjectStore},
		})
		p.Add("Backups", fmt.Sprintf("WAL archiving and base backups to ObjectStore %s via %s (server name %s)", br.ObjectStore, plugin, cl.Name))
		b.warn("Retention of base backups and WAL is set on ObjectStore %s (spec.retentionPolicy), not on the cluster.", br.ObjectStore)
		return nil
	case MethodSnapshot:
		if br.ObjectStore != "" || br.Plugin != "" {
			return errors.New("an object store or plugin only applies to plugin backups")
		}
		vs := &cnpgv1.VolumeSnapshotConfiguration{ClassName: br.SnapshotClass}
		if br.SnapshotClass != "" {
			if msgs := validation.IsDNS1123Subdomain(br.SnapshotClass); len(msgs) > 0 {
				return fmt.Errorf("snapshot class %q: %s", br.SnapshotClass, msgs[0])
			}
			if cl.Spec.WalStorage != nil {
				vs.WalClassName = br.SnapshotClass
			}
		}
		cl.Spec.Backup = &cnpgv1.BackupConfiguration{VolumeSnapshot: vs}
		p.Add("Backups", "volume snapshots, class "+orElse(br.SnapshotClass, "the CSI driver's default"))
		b.warn("Volume snapshots alone have no WAL archive: you can restore to a snapshot, not to a point in time between them. Add the Barman Cloud plugin later for point-in-time recovery.")
		b.warn("CNPG does not prune volume snapshots: old VolumeSnapshots stay until you delete them.")
		return nil
	}
	return fmt.Errorf("backup method must be %s or %s, not %q", MethodPlugin, MethodSnapshot, br.Method)
}

func checkObjectStore(ctx context.Context, c client.Reader, namespace, name string) error {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(backup.ObjectStoreGVK)
	err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, u)
	switch {
	case err == nil:
		return nil
	case meta.IsNoMatchError(err):
		return errors.New("the Barman Cloud plugin is not installed here (no ObjectStore resource type); install it or use volume snapshots")
	case apierrors.IsNotFound(err):
		stores, lerr := backup.ListObjectStores(ctx, c, namespace)
		if lerr == nil && len(stores) > 0 {
			names := make([]string, 0, len(stores))
			for _, u := range stores {
				names = append(names, u.GetName())
			}
			slices.Sort(names)
			return fmt.Errorf("ObjectStore %s/%s does not exist; this namespace has %s", namespace, name, strings.Join(names, ", "))
		}
		return fmt.Errorf("ObjectStore %s/%s does not exist; create it first (it holds the bucket and its credentials)", namespace, name)
	}
	return fmt.Errorf("reading ObjectStore %s/%s: %w", namespace, name, err)
}

// schedule builds the ScheduledBackup, if one was asked for.
func (b *builder) schedule(cl *cnpgv1.Cluster, now time.Time) (*cnpgv1.ScheduledBackup, error) {
	br, p := b.req.Backup, b.plan
	if br.Schedule == "" {
		if br.ScheduleName != "" || br.Immediate {
			return nil, errors.New("a schedule name or immediate backup needs a schedule")
		}
		if br.Method != "" {
			p.Add("Schedule", "none: take backups by hand, or add a schedule later")
		}
		return nil, nil
	}
	sched, err := backup.ParseSchedule(br.Schedule)
	if err != nil {
		return nil, err
	}
	name := orElse(br.ScheduleName, cl.Name+"-backup")
	if err := pgname.CheckResourceName(name); err != nil {
		return nil, fmt.Errorf("schedule name: %w", err)
	}
	sb := &cnpgv1.ScheduledBackup{
		TypeMeta: metav1.TypeMeta{APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "ScheduledBackup"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: cl.Namespace, Name: name,
			Labels: map[string]string{"cnpg.io/cluster": cl.Name, LabelCreated: "true"},
		},
		Spec: cnpgv1.ScheduledBackupSpec{
			Schedule: strings.TrimSpace(br.Schedule),
			Cluster:  cnpgv1.LocalObjectReference{Name: cl.Name},
		},
	}
	if br.Method == MethodPlugin {
		sb.Spec.Method = cnpgv1.BackupMethodPlugin
		sb.Spec.PluginConfiguration = &cnpgv1.BackupPluginConfiguration{Name: cl.Spec.Plugins[len(cl.Spec.Plugins)-1].Name}
	} else {
		sb.Spec.Method = cnpgv1.BackupMethodVolumeSnapshot
	}
	if br.Immediate {
		sb.Spec.Immediate = ptr.To(true)
	}
	runs, _ := backup.NextRuns(sb.Spec.Schedule, now, 3)
	var when []string
	for _, r := range runs {
		when = append(when, r.Format("2006-01-02 15:04")+" UTC")
	}
	desc := fmt.Sprintf("%s (%s); next %s", name, sb.Spec.Schedule, strings.Join(when, ", "))
	if br.Immediate {
		desc += "; a first backup starts once the cluster is ready"
	}
	p.Add("Schedule", desc)
	a := sched.Next(now)
	if gap := sched.Next(a).Sub(a); gap > 0 && gap < time.Hour {
		b.warn("Backups run every %s. Base backups that often load the cluster and the object store; WAL archiving already covers the time between them.", gap)
	}
	return sb, nil
}

// explain turns errors from older operators into advice.
func explain(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "unknown field") && strings.Contains(msg, "synchronous"):
		return fmt.Errorf("%w (the installed CNPG predates spec.postgresql.synchronous; use the ha preset or upgrade CNPG to 1.24 or later)", err)
	case strings.Contains(msg, "unknown field") && strings.Contains(msg, "plugins"):
		return fmt.Errorf("%w (the installed CNPG predates CNPG-I plugins; upgrade to 1.26 or later, or use volume snapshots)", err)
	}
	return err
}

func instanceWords(n int) string {
	switch n {
	case 1:
		return "1 (primary only)"
	case 2:
		return "2 (a primary and 1 replica)"
	}
	return fmt.Sprintf("%d (a primary and %d replicas)", n, n-1)
}

func checkQuantity(what, s string) error {
	q, err := resource.ParseQuantity(s)
	if err != nil || q.Sign() <= 0 {
		return fmt.Errorf("%s %q is not a size such as 10Gi", what, s)
	}
	return nil
}

func orElse(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// Manifest is a new object as an applyable document, without status.
type Manifest struct {
	APIVersion string       `json:"apiVersion"`
	Kind       string       `json:"kind"`
	Metadata   ManifestMeta `json:"metadata"`
	Spec       any          `json:"spec"`
}

// ManifestMeta is the part of ObjectMeta a new object carries.
type ManifestMeta struct {
	Name        string            `json:"name"`
	Namespace   string            `json:"namespace"`
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

func clusterManifest(cl *cnpgv1.Cluster) Manifest {
	return Manifest{
		APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "Cluster",
		Metadata: ManifestMeta{Name: cl.Name, Namespace: cl.Namespace, Labels: cl.Labels, Annotations: cl.Annotations},
		Spec:     cl.Spec,
	}
}

func scheduleManifest(sb *cnpgv1.ScheduledBackup) Manifest {
	return Manifest{
		APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "ScheduledBackup",
		Metadata: ManifestMeta{Name: sb.Name, Namespace: sb.Namespace, Labels: sb.Labels},
		Spec:     sb.Spec,
	}
}
