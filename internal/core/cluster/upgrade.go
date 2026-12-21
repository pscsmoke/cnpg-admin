package cluster

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// ImageRef is a PostgreSQL operand image split into the parts an upgrade
// needs. CNPG reads the major (and minor) version from the start of the tag,
// such as 17.6, 17.6-standard-trixie or 18-minimal-bookworm.
type ImageRef struct {
	Image string `json:"image"`
	// Repository is everything before the tag, such as
	// ghcr.io/cloudnative-pg/postgresql.
	Repository string `json:"repository"`
	Tag        string `json:"tag,omitempty"`
	Digest     string `json:"digest,omitempty"`
	// Major and Minor come from the tag; 0 and -1 mean unknown.
	Major int `json:"major"`
	Minor int `json:"minor"`
	// Suffix is the tag after the version, such as -standard-trixie.
	Suffix string `json:"suffix,omitempty"`
	// Distro is the operating system in the suffix (bookworm, trixie...),
	// empty when the tag does not say.
	Distro string `json:"distro,omitempty"`
	// Flavor is minimal, standard or system when the tag says.
	Flavor string `json:"flavor,omitempty"`
}

var versionTag = regexp.MustCompile(`^(\d+)(?:\.(\d+))?(?:\.\d+)?(-.*)?$`)

var knownDistros = []string{"bullseye", "bookworm", "trixie", "forky", "ubi8", "ubi9", "ubi10", "alpine", "jammy", "noble"}

// ParseImage splits an image reference. Major is 0 when the tag does not
// start with a version (such as "latest" or a bare digest).
func ParseImage(image string) ImageRef {
	r := ImageRef{Image: image, Minor: -1}
	rest := image
	if i := strings.Index(rest, "@"); i >= 0 {
		r.Digest = rest[i+1:]
		rest = rest[:i]
	}
	// A colon after the last slash is the tag; one before it is a port.
	if i := strings.LastIndex(rest, ":"); i > strings.LastIndex(rest, "/") {
		r.Repository, r.Tag = rest[:i], rest[i+1:]
	} else {
		r.Repository = rest
	}
	m := versionTag.FindStringSubmatch(r.Tag)
	if m == nil {
		return r
	}
	r.Major, _ = strconv.Atoi(m[1])
	if m[2] != "" {
		r.Minor, _ = strconv.Atoi(m[2])
	}
	r.Suffix = m[3]
	for _, part := range strings.Split(strings.TrimPrefix(r.Suffix, "-"), "-") {
		switch {
		case slices.Contains(knownDistros, part):
			r.Distro = part
		case part == "minimal" || part == "standard" || part == "system":
			r.Flavor = part
		}
	}
	return r
}

// Version is the version part of the tag, such as 17.6 or 18.
func (r ImageRef) Version() string {
	switch {
	case r.Major == 0:
		return "unknown"
	case r.Minor < 0:
		return strconv.Itoa(r.Major)
	}
	return fmt.Sprintf("%d.%d", r.Major, r.Minor)
}

// WithVersion is the same image at another version: the repository and the
// tag suffix stay, the digest is dropped.
func (r ImageRef) WithVersion(v string) (string, error) {
	if !regexp.MustCompile(`^\d+(\.\d+)?$`).MatchString(v) {
		return "", fmt.Errorf("version %q should look like 18 or 17.6", v)
	}
	if r.Major == 0 {
		return "", fmt.Errorf("cannot tell the version from image %q; pass the whole new image instead", r.Image)
	}
	return r.Repository + ":" + v + r.Suffix, nil
}

// VersionInfo is what the cluster runs and what it is asked to run.
type VersionInfo struct {
	// Image is the image the spec asks for (spec.imageName, the catalog
	// entry, or the operator default the status reports).
	Image   ImageRef `json:"image"`
	Running string   `json:"running,omitempty"`
	// Catalog names the image catalog the cluster uses, if any.
	Catalog     string `json:"catalog,omitempty"`
	CatalogKind string `json:"catalogKind,omitempty"`
	// CatalogMajors lists the majors the catalog offers, when it was read.
	CatalogMajors []int `json:"catalogMajors,omitempty"`
	// DataMajor is the major of the data directory (status.pgDataImageInfo).
	DataMajor int `json:"dataMajor,omitempty"`
	// Upgrading is set while a major upgrade job runs or has failed.
	Upgrading   bool   `json:"upgrading"`
	TargetImage string `json:"targetImage,omitempty"`
	// Failed is set when the spec asks for a higher major than the data
	// directory has and no upgrade is running: the upgrade did not finish.
	Note string `json:"note,omitempty"`
}

// Versions reads the cluster's PostgreSQL version and image source. The
// catalog is read when the cluster uses one; a failed read is left out.
func Versions(ctx context.Context, c client.Reader, namespace, name string) (*VersionInfo, *cnpgv1.Cluster, error) {
	cl, err := getCluster(ctx, c, namespace, name)
	if err != nil {
		return nil, nil, err
	}
	v := versionInfo(cl)
	if ref := cl.Spec.ImageCatalogRef; ref != nil {
		if images, err := catalogImages(ctx, c, cl.Namespace, ref); err == nil {
			for _, im := range images {
				v.CatalogMajors = append(v.CatalogMajors, im.Major)
				if im.Major == ref.Major {
					v.Image = ParseImage(im.Image)
				}
			}
			slices.Sort(v.CatalogMajors)
		}
	}
	return v, cl, nil
}

func versionInfo(cl *cnpgv1.Cluster) *VersionInfo {
	v := &VersionInfo{Running: cl.Status.Image}
	switch {
	case cl.Spec.ImageCatalogRef != nil:
		ref := cl.Spec.ImageCatalogRef
		v.Catalog, v.CatalogKind = ref.Name, ref.Kind
		img := cl.Status.Image
		v.Image = ParseImage(img)
		if v.Image.Major != ref.Major {
			v.Image = ImageRef{Image: img, Major: ref.Major, Minor: -1}
		}
	case cl.Spec.ImageName != "":
		v.Image = ParseImage(cl.Spec.ImageName)
	default:
		v.Image = ParseImage(cl.Status.Image)
	}
	if info := cl.Status.PGDataImageInfo; info != nil {
		v.DataMajor = info.MajorVersion
	}
	if t := cl.Status.TargetPGDataImageInfo; t != nil {
		v.Upgrading, v.TargetImage = true, t.Image
	}
	if v.DataMajor != 0 && v.Image.Major > v.DataMajor && !v.Upgrading {
		v.Note = fmt.Sprintf("the spec asks for PostgreSQL %d but the data directory is still %d", v.Image.Major, v.DataMajor)
	}
	return v
}

func catalogImages(ctx context.Context, c client.Reader, namespace string, ref *cnpgv1.ImageCatalogRef) ([]cnpgv1.CatalogImage, error) {
	switch ref.Kind {
	case "ClusterImageCatalog":
		var cat cnpgv1.ClusterImageCatalog
		if err := c.Get(ctx, types.NamespacedName{Name: ref.Name}, &cat); err != nil {
			return nil, fmt.Errorf("reading ClusterImageCatalog %s: %w", ref.Name, err)
		}
		return cat.Spec.Images, nil
	default:
		var cat cnpgv1.ImageCatalog
		if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name}, &cat); err != nil {
			return nil, fmt.Errorf("reading ImageCatalog %s/%s: %w", namespace, ref.Name, err)
		}
		return cat.Spec.Images, nil
	}
}

// UpgradeRequest asks to move a cluster to another PostgreSQL image. Give
// one of Image, Version or Major.
type UpgradeRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Image is the whole new image reference.
	Image string `json:"image,omitempty"`
	// Version, such as 17.7 or 18, keeps the repository and tag suffix.
	Version string `json:"version,omitempty"`
	// Major picks another entry of the cluster's image catalog.
	Major int `json:"major,omitempty"`
	// ServerName, for a major upgrade, moves WAL archiving and backups to a
	// new server name in the object store, so the old major's archive stays
	// intact for recovery.
	ServerName string `json:"serverName,omitempty"`
}

// UpgradeKind says what kind of change an upgrade is.
type UpgradeKind string

const (
	MinorUpgrade UpgradeKind = "minor"
	MajorUpgrade UpgradeKind = "major"
	// Rollback goes back to the old major after an in-place upgrade failed.
	Rollback UpgradeKind = "rollback"
)

// PlanUpgrade plans a PostgreSQL version change. Within a major it is a
// rolling update; to a higher major it is CNPG's offline in-place upgrade
// with pg_upgrade (CNPG 1.26+). Pre-checks refuse what CNPG cannot do and
// warn about what needs care.
func PlanUpgrade(ctx context.Context, c client.Reader, req UpgradeRequest, now time.Time) (*change.Plan, error) {
	info, cl, err := Versions(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	given := 0
	for _, set := range []bool{req.Image != "", req.Version != "", req.Major != 0} {
		if set {
			given++
		}
	}
	if given != 1 {
		return nil, fmt.Errorf("pass exactly one of: a new image, a version, or (with an image catalog) a major version")
	}
	cur := info.Image
	from := cur
	if info.DataMajor != 0 && info.DataMajor != cur.Major {
		// After a failed upgrade, the spec is ahead of the data.
		from = ImageRef{Image: "(data directory)", Major: info.DataMajor, Minor: -1}
	}

	var (
		target ImageRef
		ops    []jsonPatchOp
		field  string
	)
	if ref := cl.Spec.ImageCatalogRef; ref != nil {
		if req.Major == 0 {
			return nil, fmt.Errorf("cluster %s takes its image from %s %s (major %d): pick another major with it, and do minor upgrades by changing the image in the catalog (which moves every cluster that uses it)", cl.Name, ref.Kind, ref.Name, ref.Major)
		}
		if req.Major == ref.Major && from.Major == ref.Major {
			return nil, fmt.Errorf("cluster %s already uses major %d of the catalog; for a minor upgrade change the image in %s %s", cl.Name, ref.Major, ref.Kind, ref.Name)
		}
		images, err := catalogImages(ctx, c, cl.Namespace, ref)
		if err != nil {
			return nil, err
		}
		for _, im := range images {
			if im.Major == req.Major {
				target = ParseImage(im.Image)
				target.Major = im.Major
			}
		}
		if target.Image == "" {
			var majors []string
			for _, im := range images {
				majors = append(majors, strconv.Itoa(im.Major))
			}
			return nil, fmt.Errorf("%s %s has no image for major %d; it has: %s", ref.Kind, ref.Name, req.Major, orNoneList(majors))
		}
		field = "spec.imageCatalogRef.major"
		ops = []jsonPatchOp{
			{Op: "test", Path: "/spec/imageCatalogRef/major", Value: ref.Major},
			{Op: "replace", Path: "/spec/imageCatalogRef/major", Value: req.Major},
		}
	} else {
		if req.Major != 0 {
			return nil, fmt.Errorf("cluster %s does not use an image catalog; pass a version (such as %d) or a whole image", cl.Name, req.Major)
		}
		img := req.Image
		if req.Version != "" {
			if img, err = cur.WithVersion(req.Version); err != nil {
				return nil, err
			}
		}
		target = ParseImage(img)
		if target.Major == 0 {
			return nil, fmt.Errorf("cannot tell the PostgreSQL version of image %q: CNPG needs a tag that starts with it, such as 17.6 or 18-standard-trixie", img)
		}
		if img == cl.Spec.ImageName {
			return nil, fmt.Errorf("cluster %s already asks for %s", cl.Name, img)
		}
		field = "spec.imageName"
		if cl.Spec.ImageName != "" {
			ops = []jsonPatchOp{
				{Op: "test", Path: "/spec/imageName", Value: cl.Spec.ImageName},
				{Op: "replace", Path: "/spec/imageName", Value: img},
			}
		} else {
			ops = []jsonPatchOp{{Op: "add", Path: "/spec/imageName", Value: img}}
		}
	}

	kind := MinorUpgrade
	switch {
	case from.Major == 0:
		return nil, fmt.Errorf("cannot tell which PostgreSQL major cluster %s runs (image %q); set spec.imageName to a versioned tag first", cl.Name, cur.Image)
	case target.Major > from.Major:
		kind = MajorUpgrade
	case target.Major < from.Major:
		return nil, fmt.Errorf("PostgreSQL %d to %d is a major downgrade, which pg_upgrade cannot do; restore a backup taken before the upgrade into a new cluster instead", from.Major, target.Major)
	case cur.Major > from.Major:
		// The spec asks for a higher major than the data has: going back.
		kind = Rollback
	}

	var p *change.Plan
	switch kind {
	case MinorUpgrade:
		p, err = planMinor(cl, info, target)
	case MajorUpgrade:
		p, err = planMajor(ctx, c, cl, info, from, target, req, now)
	case Rollback:
		p, err = planRollback(cl, info, target)
	}
	if err != nil {
		return nil, err
	}
	if kind == MajorUpgrade && req.ServerName != "" {
		more, why, err := serverNameOps(cl, req.ServerName)
		if err != nil {
			return nil, err
		}
		ops = append(ops, more...)
		field += " and " + why
	} else if req.ServerName != "" {
		return nil, fmt.Errorf("a new archive server name only applies to a major upgrade")
	}
	patch, err := jsonPatch(ops...)
	if err != nil {
		return nil, err
	}
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	p.Steps = []change.Step{{Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch, Why: "set " + field}}
	p.Explain = func(err error) error {
		if apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) {
			return fmt.Errorf("%w (CNPG's webhook checks image changes: in-place major upgrades need CNPG 1.26 or later, and the image tag must carry the version)", err)
		}
		return err
	}
	return p, nil
}

func versionLine(r ImageRef) string {
	if r.Image == "" || r.Image == "(data directory)" {
		return "PostgreSQL " + r.Version()
	}
	return fmt.Sprintf("PostgreSQL %s (%s)", r.Version(), r.Image)
}

func planMinor(cl *cnpgv1.Cluster, info *VersionInfo, target ImageRef) (*change.Plan, error) {
	if info.Upgrading {
		return nil, fmt.Errorf("a major upgrade of cluster %s is in progress (to %s); wait for it to finish, or roll it back by asking for the old major", cl.Name, info.TargetImage)
	}
	cur := info.Image
	title := fmt.Sprintf("Update cluster %s to PostgreSQL %s", cl.Name, target.Version())
	if target.Version() == cur.Version() {
		title = fmt.Sprintf("Change the image of cluster %s", cl.Name)
	}
	p := &change.Plan{Title: title, Confirm: cl.Name}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("From", versionLine(cur))
	p.Add("To", versionLine(target))
	p.Add("Kind", "minor update: same data format, rolling restart")
	method := cl.Spec.PrimaryUpdateMethod
	if method == "" {
		method = cnpgv1.PrimaryUpdateMethodRestart
	}
	strategy := cl.Spec.PrimaryUpdateStrategy
	if strategy == "" {
		strategy = cnpgv1.PrimaryUpdateStrategyUnsupervised
	}
	order := fmt.Sprintf("replicas one at a time, then the primary by %s", method)
	if strategy == cnpgv1.PrimaryUpdateStrategySupervised {
		order = "replicas one at a time; the primary waits for you (primaryUpdateStrategy: supervised): do a switchover or restart it"
	}
	p.Add("Order", order)
	if cur.Minor >= 0 && target.Minor >= 0 && target.Minor < cur.Minor {
		p.Warnings = append(p.Warnings, fmt.Sprintf("%s to %s is a minor downgrade. PostgreSQL allows it within a major, but read the release notes of the versions in between first.", cur.Version(), target.Version()))
	}
	if cl.Spec.Instances < 2 {
		p.Warnings = append(p.Warnings, "The cluster has one instance, so the database is down while that pod restarts on the new image.")
	} else if method == cnpgv1.PrimaryUpdateMethodRestart {
		p.Warnings = append(p.Warnings, "The primary restarts in place, so writes stop for a short time; set primaryUpdateMethod: switchover to move the primary to an updated replica instead.")
	} else {
		p.Warnings = append(p.Warnings, "Clients of the primary are disconnected during the switchover and reconnect to the new primary.")
	}
	p.Warnings = append(p.Warnings, imageWarnings(info.Image, target)...)
	if info.Image.Flavor != "" && target.Flavor != "" && info.Image.Flavor != target.Flavor {
		p.Warnings = append(p.Warnings, fmt.Sprintf("The image flavor changes from %s to %s; extensions the old one had may be missing.", info.Image.Flavor, target.Flavor))
	}
	return p, nil
}

func imageWarnings(cur, target ImageRef) []string {
	var w []string
	if cur.Distro != "" && target.Distro != "" && cur.Distro != target.Distro {
		w = append(w, fmt.Sprintf("The operating system changes from %s to %s. A new C library can change how text sorts, so indexes on text columns may need REINDEX.", cur.Distro, target.Distro))
	}
	if target.Digest == "" && target.Minor < 0 {
		w = append(w, fmt.Sprintf("Tag %s moves when new releases come out, so pods restarted later may run a newer image than the others; a pinned tag or digest avoids that.", target.Tag))
	}
	return w
}

// planMajor runs the pre-checks for CNPG's offline in-place major upgrade.
func planMajor(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster, info *VersionInfo, from, target ImageRef, req UpgradeRequest, now time.Time) (*change.Plan, error) {
	if info.Upgrading {
		return nil, fmt.Errorf("a major upgrade of cluster %s is already in progress (to %s)", cl.Name, info.TargetImage)
	}
	if Hibernating(cl) {
		return nil, fmt.Errorf("cluster %s is hibernated; wake it up and let it become healthy before a major upgrade", cl.Name)
	}
	if fenced, _ := Fenced(cl); len(fenced) > 0 {
		return nil, fmt.Errorf("cluster %s has fenced instances (%s); unfence them before a major upgrade", cl.Name, strings.Join(fenced, ", "))
	}
	if isReplicaCluster(cl) {
		return nil, fmt.Errorf("cluster %s is a replica cluster and follows its source at the physical level, so it cannot be upgraded on its own; upgrade the primary cluster and rebuild the replica cluster from it", cl.Name)
	}
	cur := info.Image
	if cur.Distro != "" && target.Distro != "" && cur.Distro != target.Distro {
		return nil, fmt.Errorf("CNPG's in-place major upgrade needs both images on the same operating system, but %s is on %s and %s on %s; pick a %s image of PostgreSQL %d, or use an import into a new cluster", cur.Image, cur.Distro, target.Image, target.Distro, cur.Distro, target.Major)
	}
	if from.Major == 17 && cur.Minor >= 0 && cur.Minor < 6 {
		if v, ok := cl.Spec.PostgresConfiguration.Parameters["max_slot_wal_keep_size"]; ok && v != "-1" {
			return nil, fmt.Errorf("PostgreSQL 17.0 to 17.5 cannot be upgraded while max_slot_wal_keep_size is set (%s): update to 17.6 or later first, or set it to -1 for the upgrade", v)
		}
	}
	p := &change.Plan{
		Title:       fmt.Sprintf("Upgrade cluster %s from PostgreSQL %d to %d (in place)", cl.Name, from.Major, target.Major),
		Confirm:     cl.Name,
		Destructive: true,
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("From", versionLine(cur))
	p.Add("To", versionLine(target))
	p.Add("Kind", "major upgrade: offline, in place with pg_upgrade --link")
	replicas := cl.Spec.Instances - 1
	p.Add("Steps", fmt.Sprintf("1. every pod stops; 2. a job (%s-major-upgrade) runs pg_upgrade on the primary's volumes; 3. the primary starts on %d; 4. %d replica(s) are deleted with their volumes and cloned again", orDefaultName(cl.Status.CurrentPrimary, cl.Name+"-1"), target.Major, replicas))
	if target.Major-from.Major > 1 {
		p.Add("Skips", fmt.Sprintf("%d major versions at once, which pg_upgrade supports", target.Major-from.Major-1))
	}

	// Backups: the most important pre-check.
	h, herr := backup.CheckCluster(ctx, c, cl.Namespace, cl.Name, now, backup.HealthOptions{})
	switch {
	case herr != nil:
		p.Warnings = append(p.Warnings, "Could not check backups ("+herr.Error()+"); take a full backup before upgrading.")
	case len(h.Methods) == 0:
		p.Warnings = append(p.Warnings, "The cluster has no backup method configured. CNPG strongly recommends a full backup before a major upgrade: if pg_upgrade fails badly, it is the only way back.")
	case h.LastSuccessful == nil:
		p.Warnings = append(p.Warnings, "The cluster has no successful backup. Take one first (cnpg-admin backup create "+cl.Name+").")
	case now.Sub(*h.LastSuccessful) > 24*time.Hour:
		p.Warnings = append(p.Warnings, fmt.Sprintf("The newest successful backup is %s old; take a fresh one first (cnpg-admin backup create %s).", roughAge(now.Sub(*h.LastSuccessful)), cl.Name))
	default:
		p.Add("Last backup", fmt.Sprintf("%s, %s ago", h.LastSuccessfulName, roughAge(now.Sub(*h.LastSuccessful))))
	}
	if herr == nil && len(h.Methods) > 0 {
		if req.ServerName != "" {
			p.Add("Archive", "WAL and backups move to server name "+req.ServerName+"; the old archive stays for recovery to the old major")
		} else if archived(cl) {
			p.Warnings = append(p.Warnings, "The upgraded cluster starts again at timeline 1 with a new system ID, and keeps archiving to the same server name, mixing both majors' WAL and possibly overwriting timeline 1 files. Set a new archive server name with the upgrade to keep the old archive clean.")
		}
	}

	if cl.Status.Phase != "" && cl.Status.Phase != cnpgv1.PhaseHealthy {
		p.Warnings = append(p.Warnings, fmt.Sprintf("The cluster is not healthy right now (%q). Upgrade a healthy cluster.", cl.Status.Phase))
	}
	p.Warnings = append(p.Warnings,
		"The whole cluster, replicas included, is down until pg_upgrade finishes and the primary is back. How long depends on the number of objects, not the data size (--link mode).")
	if replicas > 0 {
		size := cl.Spec.StorageConfiguration.Size
		if size == "" {
			size = "the data"
		}
		p.Warnings = append(p.Warnings, fmt.Sprintf("Replica volumes are deleted and %d replica(s) cloned again from the primary (%s each), so the cluster has no standby until they catch up.", replicas, size))
	}
	if ext := cl.Spec.PostgresConfiguration.Extensions; len(ext) > 0 {
		var names []string
		for _, e := range ext {
			names = append(names, e.Name)
		}
		p.Warnings = append(p.Warnings, fmt.Sprintf("Image-volume extensions (%s) must have images built for PostgreSQL %d before the upgrade; CNPG does not check extension compatibility.", strings.Join(names, ", "), target.Major))
	} else {
		p.Warnings = append(p.Warnings, fmt.Sprintf("CNPG does not check extensions: every extension in use must exist for PostgreSQL %d in the new image.", target.Major))
	}
	if cur.Flavor != "" && target.Flavor != "" && cur.Flavor != target.Flavor {
		p.Warnings = append(p.Warnings, fmt.Sprintf("The image flavor changes from %s to %s; extensions the old one had may be missing and stop the upgrade.", cur.Flavor, target.Flavor))
	}
	if from.Major == 17 && cur.Minor < 0 {
		if _, ok := cl.Spec.PostgresConfiguration.Parameters["max_slot_wal_keep_size"]; ok {
			p.Warnings = append(p.Warnings, "PostgreSQL 17.0 to 17.5 fail this upgrade when max_slot_wal_keep_size is not -1, and the tag does not say which 17 runs.")
		}
	}
	p.Warnings = append(p.Warnings,
		"If the upgrade fails, the old data is untouched: ask for the old image again and the operator deletes the failed job and starts the old version.",
		"Afterwards: run ANALYZE in every database (pg_upgrade does not carry statistics), apply update_extensions.sql if pg_upgrade wrote one, and take a new base backup at once: older backups cannot recover to a point after the upgrade.")
	return p, nil
}

func planRollback(cl *cnpgv1.Cluster, info *VersionInfo, target ImageRef) (*change.Plan, error) {
	p := &change.Plan{
		Title:   fmt.Sprintf("Roll cluster %s back to PostgreSQL %d", cl.Name, target.Major),
		Confirm: cl.Name,
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Now asks for", versionLine(info.Image))
	p.Add("Data directory", fmt.Sprintf("PostgreSQL %d", info.DataMajor))
	p.Add("Back to", versionLine(target))
	p.Warnings = append(p.Warnings,
		"The operator deletes the failed upgrade job and starts the cluster on the old version with the untouched data.",
		"Look at the upgrade job's logs first to see why it failed; they are gone once the job is deleted.")
	if info.Note == "" && !info.Upgrading {
		p.Warnings = append(p.Warnings, "No upgrade looks to be in progress or failed; check the cluster status first.")
	}
	return p, nil
}

// archived reports whether the cluster archives WAL to an object store.
func archived(cl *cnpgv1.Cluster) bool {
	if s, _ := backup.StoreFor(cl); s != "" {
		return true
	}
	return cl.Spec.Backup != nil && cl.Spec.Backup.BarmanObjectStore != nil
}

// serverNameOps changes the archive server name of the Barman Cloud plugin,
// or of in-core Barman Cloud.
func serverNameOps(cl *cnpgv1.Cluster, name string) ([]jsonPatchOp, string, error) {
	if err := checkServerName(name); err != nil {
		return nil, "", err
	}
	for i, pl := range cl.Spec.Plugins {
		if pl.Name != backup.BarmanPlugin || !ptr.Deref(pl.IsWALArchiver, false) {
			continue
		}
		if pl.Parameters["serverName"] == name || (pl.Parameters["serverName"] == "" && name == cl.Name) {
			return nil, "", fmt.Errorf("the archive already uses server name %s", name)
		}
		base := fmt.Sprintf("/spec/plugins/%d", i)
		ops := []jsonPatchOp{{Op: "test", Path: base + "/name", Value: pl.Name}}
		if pl.Parameters == nil {
			ops = append(ops, jsonPatchOp{Op: "add", Path: base + "/parameters", Value: map[string]string{"serverName": name}})
		} else {
			ops = append(ops, jsonPatchOp{Op: "add", Path: base + "/parameters/serverName", Value: name})
		}
		return ops, "the Barman Cloud plugin's serverName", nil
	}
	if b := cl.Spec.Backup; b != nil && b.BarmanObjectStore != nil {
		if b.BarmanObjectStore.ServerName == name {
			return nil, "", fmt.Errorf("the archive already uses server name %s", name)
		}
		return []jsonPatchOp{{Op: "add", Path: "/spec/backup/barmanObjectStore/serverName", Value: name}}, "spec.backup.barmanObjectStore.serverName", nil
	}
	return nil, "", fmt.Errorf("cluster %s does not archive to Barman Cloud, so there is no server name to change", cl.Name)
}

var serverNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

func checkServerName(name string) error {
	if !serverNamePattern.MatchString(name) || len(name) > 253 {
		return fmt.Errorf("server name %q may hold letters, digits, dots, dashes and underscores", name)
	}
	return nil
}

func orDefaultName(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func roughAge(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// ImportUpgradeRequest asks for a new cluster on a newer major that imports
// every database and role of the source with pg_dump (CNPG's monolith
// import). The source is not changed.
type ImportUpgradeRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// NewName of the cluster to create; empty means SOURCE-pgMAJOR.
	NewName string `json:"newName,omitempty"`
	// Image or Version of the new cluster, as for UpgradeRequest.
	Image   string `json:"image,omitempty"`
	Version string `json:"version,omitempty"`
	// Databases to import; empty means all.
	Databases []string `json:"databases,omitempty"`
}

// PlanImportUpgrade plans a blue/green major upgrade: a new cluster
// bootstrapped by importing the source over the network. The new cluster
// copies the source's size, storage, resources and PostgreSQL parameters;
// backups are not copied, so the old archive is never written to.
func PlanImportUpgrade(ctx context.Context, c client.Reader, req ImportUpgradeRequest) (*change.Plan, error) {
	info, src, err := Versions(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	if (req.Image == "") == (req.Version == "") {
		return nil, fmt.Errorf("pass either the new image or the new version")
	}
	img := req.Image
	if req.Version != "" {
		if img, err = info.Image.WithVersion(req.Version); err != nil {
			return nil, err
		}
	}
	target := ParseImage(img)
	from := info.Image.Major
	if info.DataMajor != 0 {
		from = info.DataMajor
	}
	switch {
	case target.Major == 0:
		return nil, fmt.Errorf("cannot tell the PostgreSQL version of image %q: CNPG needs a tag that starts with it", img)
	case from != 0 && target.Major < from:
		return nil, fmt.Errorf("pg_dump cannot load PostgreSQL %d data into the older %d", from, target.Major)
	}
	superSecret := ""
	if src.Spec.EnableSuperuserAccess != nil && *src.Spec.EnableSuperuserAccess {
		superSecret = src.Name + "-superuser"
		if src.Spec.SuperuserSecret != nil && src.Spec.SuperuserSecret.Name != "" {
			superSecret = src.Spec.SuperuserSecret.Name
		}
	} else {
		return nil, fmt.Errorf("importing every database and role needs a superuser connection, but superuser access is off for cluster %s; set spec.enableSuperuserAccess: true on it first", src.Name)
	}
	name := req.NewName
	if name == "" {
		name = fmt.Sprintf("%s-pg%d", src.Name, target.Major)
	}
	if err := checkClusterName(name); err != nil {
		return nil, err
	}
	var existing cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: src.Namespace, Name: name}, &existing); err == nil {
		return nil, fmt.Errorf("cluster %s/%s already exists; pick another name", src.Namespace, name)
	}
	dbs := req.Databases
	if len(dbs) == 0 {
		dbs = []string{"*"}
	}
	sourceName := "source-" + src.Name
	caSecret := src.Name + "-ca"
	if src.Spec.Certificates != nil && src.Spec.Certificates.ServerCASecret != "" {
		caSecret = src.Spec.Certificates.ServerCASecret
	}
	newCl := &cnpgv1.Cluster{
		TypeMeta: src.TypeMeta,
	}
	newCl.APIVersion, newCl.Kind = cnpgv1.SchemeGroupVersion.String(), "Cluster"
	newCl.Namespace, newCl.Name = src.Namespace, name
	newCl.Spec = cnpgv1.ClusterSpec{
		Instances:             src.Spec.Instances,
		ImageName:             img,
		PostgresConfiguration: *src.Spec.PostgresConfiguration.DeepCopy(),
		StorageConfiguration:  *src.Spec.StorageConfiguration.DeepCopy(),
		WalStorage:            src.Spec.WalStorage.DeepCopy(),
		Resources:             *src.Spec.Resources.DeepCopy(),
		Affinity:              *src.Spec.Affinity.DeepCopy(),
		EnableSuperuserAccess: ptr.To(true),
		Bootstrap: &cnpgv1.BootstrapConfiguration{
			InitDB: &cnpgv1.BootstrapInitDB{
				Import: &cnpgv1.Import{
					Type:      cnpgv1.MonolithSnapshotType,
					Databases: dbs,
					Roles:     []string{"*"},
					Source:    cnpgv1.ImportSource{ExternalCluster: sourceName},
				},
			},
		},
		ExternalClusters: []cnpgv1.ExternalCluster{{
			Name: sourceName,
			ConnectionParameters: map[string]string{
				"host":    fmt.Sprintf("%s-rw.%s.svc", src.Name, src.Namespace),
				"user":    "postgres",
				"dbname":  "postgres",
				"sslmode": "verify-full",
			},
			SSLRootCert: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: caSecret}, Key: "ca.crt"},
			Password:    &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: superSecret}, Key: "password"},
		}},
	}
	// Managed roles and extensions may not exist on the new major; leave the
	// imported roles as they are and let the person add these back.
	newCl.Spec.PostgresConfiguration.Extensions = nil
	p := &change.Plan{
		Title:     fmt.Sprintf("Create cluster %s on PostgreSQL %d by importing %s", name, target.Major, src.Name),
		Steps:     []change.Step{{Verb: change.Create, Kind: "Cluster", Object: newCl, Why: "bootstrap a new cluster with pg_dump/pg_restore from the source; the source is not changed"}},
		Manifests: []any{newCl},
	}
	p.Add("Source", fmt.Sprintf("%s/%s, PostgreSQL %d (not changed)", src.Namespace, src.Name, from))
	p.Add("New cluster", fmt.Sprintf("%s/%s, %d instance(s), %s storage", src.Namespace, name, newCl.Spec.Instances, orDefaultName(newCl.Spec.StorageConfiguration.Size, "default")))
	p.Add("Image", img)
	p.Add("Imports", map[bool]string{true: "every database and role (monolith import)", false: strings.Join(dbs, ", ") + " and every role (monolith import)"}[dbs[0] == "*"])
	p.Add("Connects as", fmt.Sprintf("postgres via %s-rw, password from Secret %s", src.Name, superSecret))
	p.Warnings = append(p.Warnings,
		"The import is a pg_dump snapshot taken when the new cluster starts: writes to the source after that are not copied. For a clean cutover stop writes first (for example pause the rw pooler), then point applications at the new cluster's services.",
		"Backups are not copied, so the new cluster never writes into the source's archive. Set up backups on it (with its own server name) before it takes traffic.",
		"Applications connect to new services ("+name+"-rw and so on) and the new app Secret, unless you move a pooler over to the new cluster.",
		"Delete the source only after the new cluster has run well and has its own backups.")
	if len(src.Spec.PostgresConfiguration.Extensions) > 0 {
		p.Warnings = append(p.Warnings, "Image-volume extensions were left out of the new cluster; add them back with images built for the new major.")
	}
	if src.Spec.Managed != nil && len(src.Spec.Managed.Roles) > 0 {
		p.Warnings = append(p.Warnings, "Managed roles (spec.managed.roles) are imported as plain roles; add them to the new cluster's spec if you want CNPG to keep managing them.")
	}
	if from == target.Major {
		p.Warnings = append(p.Warnings, "The new cluster runs the same major as the source; this copies it rather than upgrading.")
	}
	return p, nil
}

func checkClusterName(name string) error {
	if !regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`).MatchString(name) || len(name) > 50 {
		return fmt.Errorf("cluster name %q must be lowercase letters, digits and dashes, at most 50 characters", name)
	}
	return nil
}
