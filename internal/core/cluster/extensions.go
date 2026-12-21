package cluster

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// ExtensionsMinMajor is the first PostgreSQL major with
// extension_control_path, which image volume extensions need.
const ExtensionsMinMajor = 18

// ExtensionRequirements says what image volume extensions need besides
// PostgreSQL 18, in words.
const ExtensionRequirements = "Kubernetes 1.35+ (or 1.33/1.34 with the ImageVolume feature gate) and containerd 2.1+ or CRI-O 1.31+ on the nodes"

// Extensions describes the extension images mounted into a cluster's
// instances (spec.postgresql.extensions), the ones its image catalog
// offers, and which Database objects create extensions.
type Extensions struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	Major     int    `json:"major,omitempty"`
	// Supported is false when the cluster runs PostgreSQL older than 18.
	Supported    bool   `json:"supported"`
	Requirements string `json:"requirements"`
	// Catalog is the image catalog the cluster uses, if any.
	Catalog string          `json:"catalog,omitempty"`
	Items   []ExtensionInfo `json:"items"`
	// Offered are the catalog's extensions for this major that the cluster
	// does not use yet; add one by name, without an image.
	Offered []ExtensionInfo `json:"offered,omitempty"`
	// Preload is shared_preload_libraries as set in the spec.
	Preload []string `json:"preload,omitempty"`
	// Databases lists the Database objects of the cluster and the
	// extensions each one creates.
	Databases []DatabaseExtensions `json:"databases,omitempty"`
	Warnings  []string             `json:"warnings,omitempty"`
}

// ExtensionInfo is one extension image.
type ExtensionInfo struct {
	Name string `json:"name"`
	// Image is the image reference in the spec; empty when the catalog
	// supplies it.
	Image string `json:"image,omitempty"`
	// Resolved is the image the operator mounts, from the status, after
	// catalog defaults and overrides.
	Resolved      string   `json:"resolved,omitempty"`
	PullPolicy    string   `json:"pullPolicy,omitempty"`
	ControlPath   []string `json:"controlPath,omitempty"`
	LibraryPath   []string `json:"libraryPath,omitempty"`
	LdLibraryPath []string `json:"ldLibraryPath,omitempty"`
	BinPath       []string `json:"binPath,omitempty"`
	Env           []string `json:"env,omitempty"`
	// Source is "cluster", "catalog" or "cluster+catalog" (the cluster
	// overrides catalog defaults).
	Source string `json:"source"`
	// MountPath is where the image appears inside the instances.
	MountPath string `json:"mountPath"`
}

// DatabaseExtensions are the extensions a Database object creates.
type DatabaseExtensions struct {
	Object     string   `json:"object"`
	Database   string   `json:"database"`
	Extensions []string `json:"extensions,omitempty"`
}

var extensionName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9_]*[a-z0-9])?$`)

func extensionInfo(e cnpgv1.ExtensionConfiguration, source string) ExtensionInfo {
	x := ExtensionInfo{
		Name: e.Name, Image: e.ImageVolumeSource.Reference, PullPolicy: string(e.ImageVolumeSource.PullPolicy),
		ControlPath: e.ExtensionControlPath, LibraryPath: e.DynamicLibraryPath, LdLibraryPath: e.LdLibraryPath, BinPath: e.BinPath,
		Source: source, MountPath: "/extensions/" + e.Name,
	}
	for _, v := range e.Env {
		x.Env = append(x.Env, v.Name)
	}
	return x
}

func catalogExtensions(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) ([]cnpgv1.ExtensionConfiguration, error) {
	ref := cl.Spec.ImageCatalogRef
	if ref == nil {
		return nil, nil
	}
	images, err := catalogImages(ctx, c, cl.Namespace, ref)
	if err != nil {
		return nil, err
	}
	for _, im := range images {
		if im.Major == ref.Major {
			return im.Extensions, nil
		}
	}
	return nil, nil
}

func clusterDatabases(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) ([]cnpgv1.Database, error) {
	var list cnpgv1.DatabaseList
	if err := c.List(ctx, &list, client.InNamespace(cl.Namespace)); err != nil {
		return nil, fmt.Errorf("listing Database objects in %s: %w", cl.Namespace, err)
	}
	var out []cnpgv1.Database
	for _, d := range list.Items {
		if d.Spec.ClusterRef.Name == cl.Name {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// GetExtensions reads a cluster's extension images. A catalog or Database
// list that cannot be read becomes a warning, not an error.
func GetExtensions(ctx context.Context, c client.Reader, namespace, name string) (*Extensions, error) {
	cl, err := getCluster(ctx, c, namespace, name)
	if err != nil {
		return nil, err
	}
	x := &Extensions{Namespace: cl.Namespace, Cluster: cl.Name, Major: slotsMajor(cl), Requirements: ExtensionRequirements,
		Preload: cl.Spec.PostgresConfiguration.AdditionalLibraries, Items: []ExtensionInfo{}}
	x.Supported = x.Major == 0 || x.Major >= ExtensionsMinMajor
	if ref := cl.Spec.ImageCatalogRef; ref != nil {
		x.Catalog = ref.Kind + "/" + ref.Name
	}
	cat, err := catalogExtensions(ctx, c, cl)
	if err != nil {
		x.Warnings = append(x.Warnings, "Could not read the image catalog: "+err.Error())
	}
	resolved := map[string]string{}
	if info := cl.Status.PGDataImageInfo; info != nil {
		for _, e := range info.Extensions {
			resolved[e.Name] = e.ImageVolumeSource.Reference
		}
	}
	inCatalog := map[string]bool{}
	for _, e := range cat {
		inCatalog[e.Name] = true
	}
	used := map[string]bool{}
	for _, e := range cl.Spec.PostgresConfiguration.Extensions {
		src := "cluster"
		if inCatalog[e.Name] {
			src = "cluster+catalog"
		}
		i := extensionInfo(e, src)
		i.Resolved = resolved[e.Name]
		if i.Resolved == "" && src == "cluster+catalog" && i.Image == "" {
			for _, ce := range cat {
				if ce.Name == e.Name {
					i.Resolved = ce.ImageVolumeSource.Reference
				}
			}
		}
		x.Items = append(x.Items, i)
		used[e.Name] = true
	}
	for _, e := range cat {
		if !used[e.Name] {
			x.Offered = append(x.Offered, extensionInfo(e, "catalog"))
		}
	}
	dbs, err := clusterDatabases(ctx, c, cl)
	if err != nil {
		x.Warnings = append(x.Warnings, "Could not list Database objects: "+err.Error())
	}
	for _, d := range dbs {
		de := DatabaseExtensions{Object: d.Name, Database: d.Spec.Name}
		for _, e := range d.Spec.Extensions {
			if e.Ensure != cnpgv1.EnsureAbsent {
				de.Extensions = append(de.Extensions, e.Name)
			}
		}
		x.Databases = append(x.Databases, de)
	}
	if !x.Supported {
		x.Warnings = append(x.Warnings, fmt.Sprintf("Cluster %s runs PostgreSQL %d: image volume extensions need PostgreSQL %d or later. Upgrade the major version first, or use an image that ships the extension.", cl.Name, x.Major, ExtensionsMinMajor))
	}
	return x, nil
}

// ExtensionRequest adds an extension image to a cluster, or changes one
// already there (same name).
type ExtensionRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	Name      string `json:"name"`
	// Image is the image reference. Leave empty to take it from the
	// cluster's image catalog.
	Image         string   `json:"image,omitempty"`
	PullPolicy    string   `json:"pullPolicy,omitempty"`
	ControlPath   []string `json:"controlPath,omitempty"`
	LibraryPath   []string `json:"libraryPath,omitempty"`
	LdLibraryPath []string `json:"ldLibraryPath,omitempty"`
	BinPath       []string `json:"binPath,omitempty"`
	// Preload adds these libraries to shared_preload_libraries, for
	// modules that must be loaded at server start.
	Preload []string `json:"preload,omitempty"`
	// Database, with Create, also adds the extension to the Database
	// object of that database so the operator runs CREATE EXTENSION.
	Database string `json:"database,omitempty"`
	// Create is the SQL extension name for CREATE EXTENSION (it can
	// differ from the image name: pgvector ships "vector").
	Create string `json:"create,omitempty"`
}

func cleanList(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func volumeName(n string) string { return strings.ReplaceAll(n, "_", "-") }

func findDatabase(dbs []cnpgv1.Database, db string) *cnpgv1.Database {
	for i := range dbs {
		if dbs[i].Spec.Name == db {
			return &dbs[i]
		}
	}
	return nil
}

// PlanExtension plans adding an extension image to spec.postgresql.extensions,
// or changing the one with the same name. Adding or changing an image is a
// rolling update of the instances.
func PlanExtension(ctx context.Context, c client.Reader, req ExtensionRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Image = strings.TrimSpace(req.Image)
	if !extensionName.MatchString(req.Name) || len(req.Name) > 59 {
		return nil, fmt.Errorf("extension name %q is not valid: lowercase letters, digits, '-' and '_', starting and ending with a letter or digit, at most 59 characters", req.Name)
	}
	major := slotsMajor(cl)
	if major > 0 && major < ExtensionsMinMajor {
		return nil, fmt.Errorf("cluster %s runs PostgreSQL %d: image volume extensions need PostgreSQL %d or later", cl.Name, major, ExtensionsMinMajor)
	}
	switch corev1.PullPolicy(req.PullPolicy) {
	case "", corev1.PullAlways, corev1.PullIfNotPresent, corev1.PullNever:
	default:
		return nil, fmt.Errorf("pull policy %q: use Always, IfNotPresent or Never", req.PullPolicy)
	}
	cat, err := catalogExtensions(ctx, c, cl)
	if err != nil {
		return nil, err
	}
	var fromCatalog *cnpgv1.ExtensionConfiguration
	for i := range cat {
		if cat[i].Name == req.Name {
			fromCatalog = &cat[i]
		}
	}
	if req.Image == "" && fromCatalog == nil {
		msg := fmt.Sprintf("give the image of extension %s", req.Name)
		if cl.Spec.ImageCatalogRef != nil {
			msg += fmt.Sprintf(" (the image catalog %s has no extension of that name for PostgreSQL %d)", cl.Spec.ImageCatalogRef.Name, cl.Spec.ImageCatalogRef.Major)
		}
		return nil, fmt.Errorf("%s", msg)
	}

	cur := cl.Spec.PostgresConfiguration.Extensions
	idx := -1
	for i, e := range cur {
		if e.Name == req.Name {
			idx = i
		} else if volumeName(e.Name) == volumeName(req.Name) {
			return nil, fmt.Errorf("extension %s clashes with %s: both become volume %s", req.Name, e.Name, volumeName(req.Name))
		}
	}
	next := cnpgv1.ExtensionConfiguration{Name: req.Name}
	if idx >= 0 {
		next = *cur[idx].DeepCopy()
	}
	if req.Image != "" {
		next.ImageVolumeSource.Reference = req.Image
	}
	if req.PullPolicy != "" {
		next.ImageVolumeSource.PullPolicy = corev1.PullPolicy(req.PullPolicy)
	}
	if v := cleanList(req.ControlPath); v != nil {
		next.ExtensionControlPath = v
	}
	if v := cleanList(req.LibraryPath); v != nil {
		next.DynamicLibraryPath = v
	}
	restartOnly := false
	if v := cleanList(req.LdLibraryPath); v != nil && !slices.Equal(v, next.LdLibraryPath) {
		next.LdLibraryPath, restartOnly = v, true
	}
	if v := cleanList(req.BinPath); v != nil && !slices.Equal(v, next.BinPath) {
		next.BinPath, restartOnly = v, true
	}

	var ops []jsonPatchOp
	var diff []change.FieldChange
	field := "postgresql.extensions[" + req.Name + "]"
	imageWords := func(e cnpgv1.ExtensionConfiguration) string {
		if e.ImageVolumeSource.Reference == "" {
			return "from catalog"
		}
		return e.ImageVolumeSource.Reference
	}
	switch {
	case idx < 0 && cur == nil:
		ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/postgresql/extensions", Value: []cnpgv1.ExtensionConfiguration{next}})
		diff = append(diff, change.FieldChange{Field: field, To: imageWords(next), Effect: change.Rolling, Note: "mounted at /extensions/" + req.Name})
	case idx < 0:
		for i, e := range cur {
			ops = append(ops, jsonPatchOp{Op: "test", Path: fmt.Sprintf("/spec/postgresql/extensions/%d/name", i), Value: e.Name})
		}
		ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/postgresql/extensions/-", Value: next})
		diff = append(diff, change.FieldChange{Field: field, To: imageWords(next), Effect: change.Rolling, Note: "mounted at /extensions/" + req.Name})
	default:
		old := cur[idx]
		if equalExtension(old, next) && len(req.Preload) == 0 && req.Database == "" {
			return nil, fmt.Errorf("nothing to change: extension %s already has these settings", req.Name)
		}
		if !equalExtension(old, next) {
			ops = append(ops,
				jsonPatchOp{Op: "test", Path: fmt.Sprintf("/spec/postgresql/extensions/%d/name", idx), Value: old.Name},
				jsonPatchOp{Op: "replace", Path: fmt.Sprintf("/spec/postgresql/extensions/%d", idx), Value: next})
			eff := change.Rolling
			if restartOnly && old.ImageVolumeSource == next.ImageVolumeSource && slices.Equal(old.ExtensionControlPath, next.ExtensionControlPath) && slices.Equal(old.DynamicLibraryPath, next.DynamicLibraryPath) {
				eff = change.Restart
			}
			diff = append(diff, change.FieldChange{Field: field, From: imageWords(old), To: imageWords(next), Effect: eff})
		}
	}

	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	if idx >= 0 {
		after.Spec.PostgresConfiguration.Extensions[idx] = next
	} else {
		after.Spec.PostgresConfiguration.Extensions = append(after.Spec.PostgresConfiguration.Extensions, next)
	}

	preload := cl.Spec.PostgresConfiguration.AdditionalLibraries
	for _, lib := range cleanList(req.Preload) {
		if slices.Contains(preload, lib) || slices.Contains(after.Spec.PostgresConfiguration.AdditionalLibraries, lib) {
			continue
		}
		if after.Spec.PostgresConfiguration.AdditionalLibraries == nil {
			ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/postgresql/shared_preload_libraries", Value: []string{lib}})
		} else {
			ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/postgresql/shared_preload_libraries/-", Value: lib})
		}
		after.Spec.PostgresConfiguration.AdditionalLibraries = append(after.Spec.PostgresConfiguration.AdditionalLibraries, lib)
		diff = append(diff, change.FieldChange{Field: "postgresql.shared_preload_libraries", To: lib, Effect: change.Restart, Note: "loaded at server start"})
	}

	p := &change.Plan{
		Action:  "cluster.extension.set",
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:   "Add extension " + req.Name + " to cluster " + cl.Name,
		Explain: explainExtensions,
	}
	if idx >= 0 {
		p.Title = "Change extension " + req.Name + " of cluster " + cl.Name
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	if major > 0 {
		p.Add("PostgreSQL", strconv.Itoa(major))
	}
	if req.Image != "" {
		p.Add("Image", req.Image)
	} else if fromCatalog != nil {
		p.Add("Image", fromCatalog.ImageVolumeSource.Reference+" (from catalog "+cl.Spec.ImageCatalogRef.Name+")")
	}
	p.Add("Mounted at", "/extensions/"+req.Name)
	if len(ops) > 0 {
		patch, err := jsonPatch(ops...)
		if err != nil {
			return nil, err
		}
		p.Steps = append(p.Steps, change.Step{Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch,
			Why: "edit spec.postgresql.extensions; refused if the list changed since it was read"})
		p.Manifests = append(p.Manifests, after)
	}
	if major == 0 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("The PostgreSQL major version of %s is not known yet; extensions need %d or later.", cl.Name, ExtensionsMinMajor))
	}
	if len(cur) == 0 {
		p.Warnings = append(p.Warnings, "Image volumes need "+ExtensionRequirements+". Pods stay Pending or fail to start without them.")
	}
	if restartOnly {
		p.Warnings = append(p.Warnings, "The operator does not restart for ld_library_path or bin_path changes: run cnpg-admin cluster restart afterwards.")
	}
	if diffHas(diff, change.Rolling) {
		p.Add("Takes effect", "rolling update: each instance restarts with the image mounted, replicas first, then a switchover")
	} else if diffHas(diff, change.Restart) {
		p.Add("Takes effect", "restart: PostgreSQL must restart to load the library")
	}
	p.Warnings = append(p.Warnings, "The image must match PostgreSQL "+orUnknown(major)+", the OS distribution and the CPU architecture of the cluster image.")

	if db := strings.TrimSpace(req.Database); db != "" {
		create := strings.TrimSpace(req.Create)
		if create == "" {
			create = req.Name
		}
		dbs, err := clusterDatabases(ctx, c, cl)
		if err != nil {
			return nil, err
		}
		d := findDatabase(dbs, db)
		if d == nil {
			return nil, fmt.Errorf("no Database object manages database %q of cluster %s: create one with cnpg-admin database create, or leave out the database", db, cl.Name)
		}
		var dops []jsonPatchOp
		ext := cnpgv1.ExtensionSpec{DatabaseObjectSpec: cnpgv1.DatabaseObjectSpec{Name: create, Ensure: cnpgv1.EnsurePresent}}
		di := -1
		for i, e := range d.Spec.Extensions {
			if e.Name == create {
				di = i
			}
		}
		switch {
		case di >= 0 && d.Spec.Extensions[di].Ensure != cnpgv1.EnsureAbsent:
			p.Warnings = append(p.Warnings, fmt.Sprintf("Database object %s already creates extension %s.", d.Name, create))
		case di >= 0:
			dops = append(dops,
				jsonPatchOp{Op: "test", Path: fmt.Sprintf("/spec/extensions/%d/name", di), Value: create},
				jsonPatchOp{Op: "replace", Path: fmt.Sprintf("/spec/extensions/%d/ensure", di), Value: string(cnpgv1.EnsurePresent)})
		case d.Spec.Extensions == nil:
			dops = append(dops, jsonPatchOp{Op: "add", Path: "/spec/extensions", Value: []cnpgv1.ExtensionSpec{ext}})
		default:
			dops = append(dops, jsonPatchOp{Op: "add", Path: "/spec/extensions/-", Value: ext})
		}
		if len(dops) > 0 {
			dafter := d.DeepCopy()
			dafter.Status = cnpgv1.DatabaseStatus{}
			dafter.ManagedFields = nil
			if di >= 0 {
				dafter.Spec.Extensions[di].Ensure = cnpgv1.EnsurePresent
			} else {
				dafter.Spec.Extensions = append(dafter.Spec.Extensions, ext)
			}
			patch, err := jsonPatch(dops...)
			if err != nil {
				return nil, err
			}
			p.Steps = append(p.Steps, change.Step{Verb: change.Patch, Kind: "Database", Object: dafter, Patch: patch,
				Why: "the operator runs CREATE EXTENSION IF NOT EXISTS " + create + " in " + db})
			p.Manifests = append(p.Manifests, dafter)
			diff = append(diff, change.FieldChange{Field: "Database " + d.Name + " extensions", To: create, Effect: change.None, Note: "CREATE EXTENSION in " + db})
			p.Add("Creates", "extension "+create+" in database "+db)
		}
	}
	if len(p.Steps) == 0 {
		return nil, fmt.Errorf("nothing to change: extension %s is already set up that way", req.Name)
	}
	p.Diff = diff
	return p, nil
}

// RemoveExtensionRequest removes an extension image from a cluster.
type RemoveExtensionRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	Name      string `json:"name"`
	// KeepPreload leaves shared_preload_libraries alone. By default a
	// library named like the extension is removed from it too, since
	// PostgreSQL does not start with a preload library it cannot find.
	KeepPreload bool `json:"keepPreload,omitempty"`
}

// PlanRemoveExtension plans removing an extension image. Drop the
// extension from every database first (Database object, ensure: absent):
// objects that use its library fail with "library not found" once the
// image is gone.
func PlanRemoveExtension(ctx context.Context, c client.Reader, req RemoveExtensionRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	cur := cl.Spec.PostgresConfiguration.Extensions
	idx := -1
	for i, e := range cur {
		if e.Name == req.Name {
			idx = i
		}
	}
	if idx < 0 {
		return nil, fmt.Errorf("cluster %s mounts no extension image named %q", cl.Name, req.Name)
	}
	ops := []jsonPatchOp{
		{Op: "test", Path: fmt.Sprintf("/spec/postgresql/extensions/%d/name", idx), Value: req.Name},
		{Op: "remove", Path: fmt.Sprintf("/spec/postgresql/extensions/%d", idx)},
	}
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	after.Spec.PostgresConfiguration.Extensions = slices.Delete(slices.Clone(cur), idx, idx+1)
	diff := []change.FieldChange{{Field: "postgresql.extensions[" + req.Name + "]", From: cur[idx].ImageVolumeSource.Reference, Removed: true, Effect: change.Rolling}}
	p := &change.Plan{
		Action:  "cluster.extension.remove",
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:   "Remove extension " + req.Name + " from cluster " + cl.Name,
		Explain: explainExtensions,
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Unmounts", "/extensions/"+req.Name)

	preload := cl.Spec.PostgresConfiguration.AdditionalLibraries
	for i := len(preload) - 1; i >= 0; i-- {
		lib := preload[i]
		if lib != req.Name && lib != strings.ReplaceAll(req.Name, "-", "_") {
			continue
		}
		if req.KeepPreload {
			p.Warnings = append(p.Warnings, fmt.Sprintf("shared_preload_libraries still lists %s: PostgreSQL will not start if the library is gone.", lib))
			continue
		}
		ops = append(ops,
			jsonPatchOp{Op: "test", Path: fmt.Sprintf("/spec/postgresql/shared_preload_libraries/%d", i), Value: lib},
			jsonPatchOp{Op: "remove", Path: fmt.Sprintf("/spec/postgresql/shared_preload_libraries/%d", i)})
		after.Spec.PostgresConfiguration.AdditionalLibraries = slices.Delete(slices.Clone(after.Spec.PostgresConfiguration.AdditionalLibraries), i, i+1)
		diff = append(diff, change.FieldChange{Field: "postgresql.shared_preload_libraries", From: lib, Removed: true, Effect: change.Restart})
	}
	patch, err := jsonPatch(ops...)
	if err != nil {
		return nil, err
	}
	p.Steps = []change.Step{{Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch,
		Why: "edit spec.postgresql.extensions; refused if the list changed since it was read"}}
	p.Manifests = []any{after}
	p.Diff = diff
	p.Add("Takes effect", "rolling update: each instance restarts without the image")

	dbs, err := clusterDatabases(ctx, c, cl)
	if err != nil {
		p.Warnings = append(p.Warnings, "Could not list Database objects to check what still uses it: "+err.Error())
	}
	var users []string
	for _, d := range dbs {
		for _, e := range d.Spec.Extensions {
			if e.Ensure != cnpgv1.EnsureAbsent {
				users = append(users, d.Spec.Name+": "+e.Name)
			}
		}
	}
	if len(users) > 0 {
		p.Warnings = append(p.Warnings, "Database objects still create these extensions: "+strings.Join(users, ", ")+
			". If one comes from this image, drop it first (ensure: absent), or queries that use it fail with \"library not found\".")
	}
	return p, nil
}

func equalExtension(a, b cnpgv1.ExtensionConfiguration) bool {
	return a.Name == b.Name && a.ImageVolumeSource == b.ImageVolumeSource &&
		slices.Equal(a.ExtensionControlPath, b.ExtensionControlPath) && slices.Equal(a.DynamicLibraryPath, b.DynamicLibraryPath) &&
		slices.Equal(a.LdLibraryPath, b.LdLibraryPath) && slices.Equal(a.BinPath, b.BinPath)
}

func diffHas(d []change.FieldChange, e change.Effect) bool {
	for _, f := range d {
		if f.Effect == e {
			return true
		}
	}
	return false
}

func orUnknown(major int) string {
	if major == 0 {
		return "(major not known yet)"
	}
	return strconv.Itoa(major)
}

// explainExtensions turns API errors about extensions into advice.
func explainExtensions(err error) error {
	m := err.Error()
	switch {
	case strings.Contains(m, "unknown field") && strings.Contains(m, "extensions"):
		return fmt.Errorf("%w (the installed CloudNativePG predates image volume extensions; they need 1.27 or later)", err)
	case strings.Contains(m, "test operation") || strings.Contains(m, "testing value"):
		return fmt.Errorf("%w (the extension list changed since it was read; plan again)", err)
	}
	return err
}
