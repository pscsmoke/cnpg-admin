// Package catalog manages CloudNativePG image catalogs: ImageCatalog (in a
// namespace) and ClusterImageCatalog (cluster-wide). A catalog maps each
// PostgreSQL major version to an image, plus named component images such as
// PgBouncer's. Clusters and poolers that reference a catalog follow it: when
// an entry changes, the operator rolls them to the new image. That makes a
// catalog the one place to move a fleet to a new minor release.
package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

const (
	// KindNamespaced is an ImageCatalog, usable by clusters in its namespace.
	KindNamespaced = "ImageCatalog"
	// KindCluster is a ClusterImageCatalog, usable by clusters anywhere.
	KindCluster = "ClusterImageCatalog"
	group       = "postgresql.cnpg.io"
)

// Catalog is one image catalog and who uses it.
type Catalog struct {
	Kind       string      `json:"kind"`
	Namespace  string      `json:"namespace,omitempty"`
	Name       string      `json:"name"`
	Images     []Image     `json:"images"`
	Components []Component `json:"components,omitempty"`
	Users      []User      `json:"users,omitempty"`
}

// Image is one major version's entry.
type Image struct {
	Major int    `json:"major"`
	Image string `json:"image"`
	// Version is the PostgreSQL version read from the tag, such as 18.1;
	// empty when the tag does not say.
	Version string `json:"version,omitempty"`
	// Pinned is true when the image has a digest, so it cannot change
	// under the same name.
	Pinned bool `json:"pinned"`
	// Extensions are the extension images mounted with this major.
	Extensions []string `json:"extensions,omitempty"`
}

// Component is a named image for something other than PostgreSQL, such
// as PgBouncer.
type Component struct {
	Key   string `json:"key"`
	Image string `json:"image"`
}

// User is a cluster or pooler that takes its image from the catalog.
type User struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Major is the entry a cluster uses; Key the entry a pooler uses.
	Major int    `json:"major,omitempty"`
	Key   string `json:"key,omitempty"`
}

// Ref names a catalog.
type Ref struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

func (r Ref) String() string {
	if r.Kind == KindCluster {
		return KindCluster + " " + r.Name
	}
	return KindNamespaced + " " + r.Namespace + "/" + r.Name
}

// normalize reads "cluster", "clusterimagecatalog" and the like as the
// cluster-wide kind and anything else as the namespaced one.
func normalize(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "cluster", "clusterwide", "clusterimagecatalog", "cluster-wide", "global":
		return KindCluster
	}
	return KindNamespaced
}

// List returns the ImageCatalogs in namespace (every namespace when it is
// empty) and every ClusterImageCatalog, with the clusters and poolers that
// use each. Kinds it cannot list (no RBAC, CRD missing) are skipped and
// named in the returned notes.
func List(ctx context.Context, c client.Reader, namespace string) ([]Catalog, []string, error) {
	var out []Catalog
	var notes []string
	var ns cnpgv1.ImageCatalogList
	opts := []client.ListOption{}
	if namespace != "" {
		opts = append(opts, client.InNamespace(namespace))
	}
	if err := c.List(ctx, &ns, opts...); err != nil {
		notes = append(notes, "ImageCatalogs: "+err.Error())
	}
	for _, cat := range ns.Items {
		out = append(out, describe(KindNamespaced, cat.Namespace, cat.Name, cat.Spec))
	}
	var cw cnpgv1.ClusterImageCatalogList
	if err := c.List(ctx, &cw); err != nil {
		notes = append(notes, "ClusterImageCatalogs: "+err.Error())
	}
	for _, cat := range cw.Items {
		out = append(out, describe(KindCluster, "", cat.Name, cat.Spec))
	}
	users, err := listUsers(ctx, c, namespace)
	if err != nil {
		notes = append(notes, "users: "+err.Error())
	}
	for i := range out {
		out[i].Users = usersOf(users, Ref{Kind: out[i].Kind, Namespace: out[i].Namespace, Name: out[i].Name})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind == KindNamespaced
		}
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, notes, nil
}

// Get reads one catalog and every user of it.
func Get(ctx context.Context, c client.Reader, ref Ref) (*Catalog, error) {
	ref.Kind = normalize(ref.Kind)
	spec, _, err := read(ctx, c, ref)
	if err != nil {
		return nil, err
	}
	cat := describe(ref.Kind, ref.Namespace, ref.Name, *spec)
	usersNS := ref.Namespace
	if ref.Kind == KindCluster {
		usersNS = ""
	}
	users, _ := listUsers(ctx, c, usersNS)
	cat.Users = usersOf(users, ref)
	return &cat, nil
}

func read(ctx context.Context, c client.Reader, ref Ref) (*cnpgv1.ImageCatalogSpec, client.Object, error) {
	if ref.Name == "" {
		return nil, nil, fmt.Errorf("a catalog name is required")
	}
	if ref.Kind == KindCluster {
		var cat cnpgv1.ClusterImageCatalog
		if err := c.Get(ctx, types.NamespacedName{Name: ref.Name}, &cat); err != nil {
			return nil, nil, fmt.Errorf("reading %s: %w", ref, err)
		}
		return &cat.Spec, &cat, nil
	}
	var cat cnpgv1.ImageCatalog
	if err := c.Get(ctx, types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}, &cat); err != nil {
		return nil, nil, fmt.Errorf("reading %s: %w", ref, err)
	}
	return &cat.Spec, &cat, nil
}

func describe(kind, namespace, name string, spec cnpgv1.ImageCatalogSpec) Catalog {
	cat := Catalog{Kind: kind, Namespace: namespace, Name: name}
	for _, im := range spec.Images {
		cat.Images = append(cat.Images, describeImage(im))
	}
	sort.Slice(cat.Images, func(i, j int) bool { return cat.Images[i].Major > cat.Images[j].Major })
	for _, ci := range spec.ComponentImages {
		cat.Components = append(cat.Components, Component{Key: ci.Key, Image: ci.Image})
	}
	return cat
}

func describeImage(im cnpgv1.CatalogImage) Image {
	r := cluster.ParseImage(im.Image)
	out := Image{Major: im.Major, Image: im.Image, Pinned: r.Digest != ""}
	if r.Major > 0 && r.Minor >= 0 {
		out.Version = fmt.Sprintf("%d.%d", r.Major, r.Minor)
	}
	for _, e := range im.Extensions {
		out.Extensions = append(out.Extensions, e.Name)
	}
	return out
}

func listUsers(ctx context.Context, c client.Reader, namespace string) ([]userRef, error) {
	opts := []client.ListOption{}
	if namespace != "" {
		opts = append(opts, client.InNamespace(namespace))
	}
	var out []userRef
	var clusters cnpgv1.ClusterList
	if err := c.List(ctx, &clusters, opts...); err != nil {
		return nil, err
	}
	for _, cl := range clusters.Items {
		if r := cl.Spec.ImageCatalogRef; r != nil {
			out = append(out, userRef{User: User{Kind: "Cluster", Namespace: cl.Namespace, Name: cl.Name, Major: r.Major}, ref: refOf(r.Kind, r.Name, cl.Namespace)})
		}
	}
	var poolers cnpgv1.PoolerList
	if err := c.List(ctx, &poolers, opts...); err == nil {
		for _, p := range poolers.Items {
			if p.Spec.PgBouncer == nil || p.Spec.PgBouncer.ImageCatalogRef == nil {
				continue
			}
			r := p.Spec.PgBouncer.ImageCatalogRef
			out = append(out, userRef{User: User{Kind: "Pooler", Namespace: p.Namespace, Name: p.Name, Key: r.Key}, ref: refOf(r.Kind, r.Name, p.Namespace)})
		}
	}
	return out, nil
}

type userRef struct {
	User
	ref Ref
}

func refOf(kind, name, userNS string) Ref {
	k := normalize(kind)
	if k == KindCluster {
		return Ref{Kind: k, Name: name}
	}
	return Ref{Kind: k, Namespace: userNS, Name: name}
}

func usersOf(all []userRef, ref Ref) []User {
	var out []User
	for _, u := range all {
		if u.ref == ref {
			out = append(out, u.User)
		}
	}
	return out
}

// ---- Plans ----

// Request changes a catalog. Action is one of:
//
//	create            a new catalog with Images (major → image) and Components
//	set               add or replace the image of one Major
//	remove            remove one Major's entry
//	set-component     add or replace the component image Key
//	remove-component  remove the component image Key
//	delete            delete the catalog
type Request struct {
	Ref
	Action     string            `json:"action"`
	Major      int               `json:"major,omitempty"`
	Image      string            `json:"image,omitempty"`
	Key        string            `json:"key,omitempty"`
	Images     map[int]string    `json:"images,omitempty"`
	Components map[string]string `json:"components,omitempty"`
}

var componentKey = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// Plan builds the change a Request asks for.
func Plan(ctx context.Context, c client.Reader, req Request) (*change.Plan, error) {
	req.Kind = normalize(req.Kind)
	if req.Kind == KindCluster {
		req.Namespace = ""
	} else if req.Namespace == "" {
		return nil, fmt.Errorf("an ImageCatalog needs a namespace")
	}
	switch req.Action {
	case "create":
		return planCreate(ctx, c, req)
	case "set", "remove", "set-component", "remove-component":
		return planEntry(ctx, c, req)
	case "delete":
		return planDelete(ctx, c, req)
	}
	return nil, fmt.Errorf("action %q: use create, set, remove, set-component, remove-component or delete", req.Action)
}

// checkImage refuses what is not an image reference and returns warnings
// about what is risky.
func checkImage(major int, image string) ([]string, error) {
	image = strings.TrimSpace(image)
	if image == "" {
		return nil, fmt.Errorf("an image is required for major %d", major)
	}
	if strings.ContainsAny(image, " \t\n") {
		return nil, fmt.Errorf("image %q has spaces", image)
	}
	if major < 10 {
		return nil, fmt.Errorf("major %d: CloudNativePG supports PostgreSQL 10 and later", major)
	}
	r := cluster.ParseImage(image)
	var warn []string
	if r.Tag == "" && r.Digest == "" {
		return nil, fmt.Errorf("image %q has no tag or digest; give a version such as :%d.1", image, major)
	}
	if r.Major > 0 && r.Major != major {
		return nil, fmt.Errorf("image %s is PostgreSQL %d by its tag, not %d", image, r.Major, major)
	}
	if r.Digest == "" {
		warn = append(warn, fmt.Sprintf("%s is not pinned by digest, so it can change under the same tag; add @sha256:… to roll out exactly what you tested.", image))
	}
	return warn, nil
}

func planCreate(ctx context.Context, c client.Reader, req Request) (*change.Plan, error) {
	if errs := validation.IsDNS1123Subdomain(req.Name); len(errs) > 0 {
		return nil, fmt.Errorf("catalog name %q: %s", req.Name, strings.Join(errs, "; "))
	}
	if _, _, err := read(ctx, c, req.Ref); err == nil {
		return nil, fmt.Errorf("%s already exists; change its entries with set", req.Ref)
	} else if !apierrors.IsNotFound(unwrapStatus(err)) {
		return nil, err
	}
	if len(req.Images) == 0 {
		return nil, fmt.Errorf("give at least one major version and image, such as 18=ghcr.io/cloudnative-pg/postgresql:18.1-system-trixie")
	}
	if len(req.Images) > 8 {
		return nil, fmt.Errorf("a catalog holds at most 8 major versions")
	}
	spec := cnpgv1.ImageCatalogSpec{}
	var warn []string
	majors := make([]int, 0, len(req.Images))
	for m := range req.Images {
		majors = append(majors, m)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(majors)))
	for _, m := range majors {
		w, err := checkImage(m, req.Images[m])
		if err != nil {
			return nil, err
		}
		warn = append(warn, w...)
		spec.Images = append(spec.Images, cnpgv1.CatalogImage{Major: m, Image: strings.TrimSpace(req.Images[m])})
	}
	keys := make([]string, 0, len(req.Components))
	for k := range req.Components {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !componentKey.MatchString(k) || len(k) > 63 {
			return nil, fmt.Errorf("component key %q: lowercase letters, digits and dashes, such as pgbouncer", k)
		}
		spec.ComponentImages = append(spec.ComponentImages, cnpgv1.CatalogComponentImage{Key: k, Image: strings.TrimSpace(req.Components[k])})
	}
	obj := newObject(req.Ref, spec)
	p := &change.Plan{
		Action:    "catalog.create",
		Target:    change.Target{Namespace: req.Namespace},
		Title:     "Create " + req.Ref.String(),
		Steps:     []change.Step{{Verb: change.Create, Kind: req.Kind, Object: obj, Why: "declare the catalog; clusters pick it with spec.imageCatalogRef"}},
		Manifests: []any{obj},
		Explain:   explain,
	}
	p.Add(req.Kind, nameOf(req.Ref))
	for _, im := range spec.Images {
		p.Add(fmt.Sprintf("PostgreSQL %d", im.Major), im.Image)
	}
	for _, ci := range spec.ComponentImages {
		p.Add("Component "+ci.Key, ci.Image)
	}
	p.Warnings = warn
	return p, nil
}

func nameOf(r Ref) string {
	if r.Kind == KindCluster {
		return r.Name
	}
	return r.Namespace + "/" + r.Name
}

func newObject(ref Ref, spec cnpgv1.ImageCatalogSpec) client.Object {
	if ref.Kind == KindCluster {
		return &cnpgv1.ClusterImageCatalog{
			TypeMeta:   metav1.TypeMeta{APIVersion: group + "/v1", Kind: KindCluster},
			ObjectMeta: metav1.ObjectMeta{Name: ref.Name}, Spec: spec,
		}
	}
	return &cnpgv1.ImageCatalog{
		TypeMeta:   metav1.TypeMeta{APIVersion: group + "/v1", Kind: KindNamespaced},
		ObjectMeta: metav1.ObjectMeta{Namespace: ref.Namespace, Name: ref.Name}, Spec: spec,
	}
}

type patchOp struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value,omitempty"`
}

func jsonPatch(ops []patchOp) (client.Patch, error) {
	// "remove" must not carry a value key, and a test of a value must.
	raw := make([]map[string]any, 0, len(ops))
	for _, o := range ops {
		m := map[string]any{"op": o.Op, "path": o.Path}
		if o.Op != "remove" {
			m["value"] = o.Value
		}
		raw = append(raw, m)
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	return client.RawPatch(types.JSONPatchType, b), nil
}

func planEntry(ctx context.Context, c client.Reader, req Request) (*change.Plan, error) {
	spec, obj, err := read(ctx, c, req.Ref)
	if err != nil {
		return nil, err
	}
	usersNS := req.Namespace
	users, _ := listUsers(ctx, c, usersNS)
	using := usersOf(users, req.Ref)
	next := spec.DeepCopy()
	var ops []patchOp
	var diff []change.FieldChange
	var warn []string
	title := ""
	var affected []User
	destructive := false
	confirm := ""

	switch req.Action {
	case "set":
		w, err := checkImage(req.Major, req.Image)
		if err != nil {
			return nil, err
		}
		warn = append(warn, w...)
		img := strings.TrimSpace(req.Image)
		idx := slices.IndexFunc(spec.Images, func(im cnpgv1.CatalogImage) bool { return im.Major == req.Major })
		for _, u := range using {
			if u.Kind == "Cluster" && u.Major == req.Major {
				affected = append(affected, u)
			}
		}
		if idx >= 0 {
			cur := spec.Images[idx].Image
			if cur == img {
				return nil, fmt.Errorf("PostgreSQL %d is already %s", req.Major, img)
			}
			ops = append(ops,
				patchOp{Op: "test", Path: fmt.Sprintf("/spec/images/%d/image", idx), Value: cur},
				patchOp{Op: "replace", Path: fmt.Sprintf("/spec/images/%d/image", idx), Value: img})
			next.Images[idx].Image = img
			diff = append(diff, change.FieldChange{Field: fmt.Sprintf("images[major=%d]", req.Major), From: cur, To: img, Effect: change.Restart,
				Note: "clusters on this major roll to the new image"})
			title = fmt.Sprintf("Move PostgreSQL %d in %s to %s", req.Major, req.Ref, img)
			a, b := cluster.ParseImage(cur), cluster.ParseImage(img)
			if a.Minor >= 0 && b.Minor >= 0 && b.Minor < a.Minor {
				warn = append(warn, fmt.Sprintf("This goes back from %d.%d to %d.%d. A minor downgrade is usually safe for the data files but reverts bug and security fixes.", a.Major, a.Minor, b.Major, b.Minor))
			}
			if a.Repository != "" && b.Repository != "" && a.Repository != b.Repository {
				warn = append(warn, fmt.Sprintf("The image repository changes (%s to %s); check the new image has the same extensions and locale setup.", a.Repository, b.Repository))
			}
			if a.Distro != "" && b.Distro != "" && a.Distro != b.Distro {
				warn = append(warn, fmt.Sprintf("The operating system changes (%s to %s). A new glibc can change collation order: reindex text indexes after the rollout.", a.Distro, b.Distro))
			}
		} else {
			if len(spec.Images) >= 8 {
				return nil, fmt.Errorf("the catalog already holds 8 major versions, the most it can")
			}
			ops = append(ops, patchOp{Op: "add", Path: "/spec/images/-", Value: cnpgv1.CatalogImage{Major: req.Major, Image: img}})
			next.Images = append(next.Images, cnpgv1.CatalogImage{Major: req.Major, Image: img})
			diff = append(diff, change.FieldChange{Field: fmt.Sprintf("images[major=%d]", req.Major), To: img, Effect: change.None})
			title = fmt.Sprintf("Add PostgreSQL %d to %s", req.Major, req.Ref)
		}
	case "remove":
		idx := slices.IndexFunc(spec.Images, func(im cnpgv1.CatalogImage) bool { return im.Major == req.Major })
		if idx < 0 {
			return nil, fmt.Errorf("%s has no PostgreSQL %d entry", req.Ref, req.Major)
		}
		if len(spec.Images) == 1 {
			return nil, fmt.Errorf("PostgreSQL %d is the catalog's only entry; delete the catalog instead", req.Major)
		}
		for _, u := range using {
			if u.Kind == "Cluster" && u.Major == req.Major {
				return nil, fmt.Errorf("cluster %s/%s uses PostgreSQL %d from this catalog; move it first", u.Namespace, u.Name, req.Major)
			}
		}
		ops = append(ops,
			patchOp{Op: "test", Path: fmt.Sprintf("/spec/images/%d/major", idx), Value: req.Major},
			patchOp{Op: "remove", Path: fmt.Sprintf("/spec/images/%d", idx)})
		diff = append(diff, change.FieldChange{Field: fmt.Sprintf("images[major=%d]", req.Major), From: spec.Images[idx].Image, Removed: true})
		next.Images = slices.Delete(next.Images, idx, idx+1)
		title = fmt.Sprintf("Remove PostgreSQL %d from %s", req.Major, req.Ref)
		confirm = nameOf(req.Ref)
	case "set-component":
		if !componentKey.MatchString(req.Key) || len(req.Key) > 63 {
			return nil, fmt.Errorf("component key %q: lowercase letters, digits and dashes, such as pgbouncer", req.Key)
		}
		img := strings.TrimSpace(req.Image)
		if img == "" || strings.ContainsAny(img, " \t\n") {
			return nil, fmt.Errorf("give the component's image, such as ghcr.io/cloudnative-pg/pgbouncer:1.25.1")
		}
		for _, u := range using {
			if u.Kind == "Pooler" && u.Key == req.Key {
				affected = append(affected, u)
			}
		}
		idx := slices.IndexFunc(spec.ComponentImages, func(ci cnpgv1.CatalogComponentImage) bool { return ci.Key == req.Key })
		switch {
		case idx >= 0:
			cur := spec.ComponentImages[idx].Image
			if cur == img {
				return nil, fmt.Errorf("component %s is already %s", req.Key, img)
			}
			ops = append(ops,
				patchOp{Op: "test", Path: fmt.Sprintf("/spec/componentImages/%d/image", idx), Value: cur},
				patchOp{Op: "replace", Path: fmt.Sprintf("/spec/componentImages/%d/image", idx), Value: img})
			next.ComponentImages[idx].Image = img
			diff = append(diff, change.FieldChange{Field: "componentImages[" + req.Key + "]", From: cur, To: img, Effect: change.Restart,
				Note: "poolers using this key roll to the new image"})
		case spec.ComponentImages == nil:
			ops = append(ops, patchOp{Op: "add", Path: "/spec/componentImages", Value: []cnpgv1.CatalogComponentImage{{Key: req.Key, Image: img}}})
			next.ComponentImages = []cnpgv1.CatalogComponentImage{{Key: req.Key, Image: img}}
			diff = append(diff, change.FieldChange{Field: "componentImages[" + req.Key + "]", To: img})
		default:
			ops = append(ops, patchOp{Op: "add", Path: "/spec/componentImages/-", Value: cnpgv1.CatalogComponentImage{Key: req.Key, Image: img}})
			next.ComponentImages = append(next.ComponentImages, cnpgv1.CatalogComponentImage{Key: req.Key, Image: img})
			diff = append(diff, change.FieldChange{Field: "componentImages[" + req.Key + "]", To: img})
		}
		title = fmt.Sprintf("Set component %s in %s", req.Key, req.Ref)
	case "remove-component":
		idx := slices.IndexFunc(spec.ComponentImages, func(ci cnpgv1.CatalogComponentImage) bool { return ci.Key == req.Key })
		if idx < 0 {
			return nil, fmt.Errorf("%s has no component %q", req.Ref, req.Key)
		}
		for _, u := range using {
			if u.Kind == "Pooler" && u.Key == req.Key {
				return nil, fmt.Errorf("pooler %s/%s uses component %s; move it first", u.Namespace, u.Name, req.Key)
			}
		}
		ops = append(ops,
			patchOp{Op: "test", Path: fmt.Sprintf("/spec/componentImages/%d/key", idx), Value: req.Key},
			patchOp{Op: "remove", Path: fmt.Sprintf("/spec/componentImages/%d", idx)})
		diff = append(diff, change.FieldChange{Field: "componentImages[" + req.Key + "]", From: spec.ComponentImages[idx].Image, Removed: true})
		next.ComponentImages = slices.Delete(next.ComponentImages, idx, idx+1)
		title = fmt.Sprintf("Remove component %s from %s", req.Key, req.Ref)
		confirm = nameOf(req.Ref)
	}
	patch, err := jsonPatch(ops)
	if err != nil {
		return nil, err
	}
	after := newObject(req.Ref, *next)
	after.SetResourceVersion(obj.GetResourceVersion())
	p := &change.Plan{
		Action:      "catalog." + req.Action,
		Target:      change.Target{Namespace: req.Namespace},
		Title:       title,
		Diff:        diff,
		Destructive: destructive,
		Confirm:     confirm,
		Steps: []change.Step{{Verb: change.Patch, Kind: req.Kind, Object: after, Patch: patch,
			Why: "edit only this entry; refused if it changed since it was read"}},
		Manifests: []any{after},
		Explain:   explain,
	}
	p.Add(req.Kind, nameOf(req.Ref))
	if len(affected) > 0 {
		var names []string
		for _, u := range affected {
			names = append(names, u.Namespace+"/"+u.Name)
		}
		p.Add("Rolls out to", strings.Join(names, ", "))
		p.Confirm = nameOf(req.Ref)
		what := "Every cluster listed restarts its instances one at a time on the new image (replicas first, then a switchover or in-place restart of the primary, per its primaryUpdateMethod)."
		if req.Action == "set-component" {
			what = "Every pooler listed rolls its PgBouncer pods to the new image; clients reconnect."
		}
		warn = append(warn, what)
	} else if req.Action == "set" || req.Action == "set-component" {
		p.Add("Rolls out to", "nothing uses this entry yet")
	}
	p.Warnings = warn
	return p, nil
}

func planDelete(ctx context.Context, c client.Reader, req Request) (*change.Plan, error) {
	_, obj, err := read(ctx, c, req.Ref)
	if err != nil {
		return nil, err
	}
	users, _ := listUsers(ctx, c, req.Namespace)
	if using := usersOf(users, req.Ref); len(using) > 0 {
		var names []string
		for _, u := range using {
			names = append(names, strings.ToLower(u.Kind)+" "+u.Namespace+"/"+u.Name)
		}
		return nil, fmt.Errorf("%s is used by %s; move them to another catalog or image first", req.Ref, strings.Join(names, ", "))
	}
	p := &change.Plan{
		Action:  "catalog.delete",
		Target:  change.Target{Namespace: req.Namespace},
		Title:   "Delete " + req.Ref.String(),
		Confirm: nameOf(req.Ref),
		Steps:   []change.Step{{Verb: change.Delete, Kind: req.Kind, Object: obj, Why: "nothing uses it"}},
	}
	p.Add(req.Kind, nameOf(req.Ref))
	if req.Kind == KindCluster {
		p.Warnings = append(p.Warnings, "Only clusters and poolers you can list were checked; one in a namespace you cannot read may still use it.")
	}
	return p, nil
}

// UseRequest points a cluster at a catalog entry instead of spec.imageName.
type UseRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	Catalog   Ref    `json:"catalog"`
}

// PlanUse moves a cluster from spec.imageName (or another catalog) to a
// catalog, keeping its PostgreSQL major. Moving to another major is an
// upgrade: use cluster upgrade.
func PlanUse(ctx context.Context, c client.Reader, req UseRequest) (*change.Plan, error) {
	ref := req.Catalog
	ref.Kind = normalize(ref.Kind)
	if ref.Kind == KindCluster {
		ref.Namespace = ""
	} else {
		ref.Namespace = req.Namespace
	}
	info, cl, err := cluster.Versions(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	spec, _, err := read(ctx, c, ref)
	if err != nil {
		return nil, err
	}
	major := info.Image.Major
	if info.DataMajor != 0 {
		major = info.DataMajor
	}
	if major == 0 {
		return nil, fmt.Errorf("cannot tell which PostgreSQL major cluster %s runs", cl.Name)
	}
	idx := slices.IndexFunc(spec.Images, func(im cnpgv1.CatalogImage) bool { return im.Major == major })
	if idx < 0 {
		return nil, fmt.Errorf("%s has no PostgreSQL %d entry, the major cluster %s runs; add one with catalog set first", ref, major, cl.Name)
	}
	if r := cl.Spec.ImageCatalogRef; r != nil && normalize(r.Kind) == ref.Kind && r.Name == ref.Name {
		return nil, fmt.Errorf("cluster %s already uses %s", cl.Name, ref)
	}
	target := spec.Images[idx].Image
	newRef := &cnpgv1.ImageCatalogRef{
		TypedLocalObjectReference: corev1.TypedLocalObjectReference{APIGroup: ptr(group), Kind: ref.Kind, Name: ref.Name},
		Major:                     major,
	}
	ops := []patchOp{}
	from := ""
	switch {
	case cl.Spec.ImageCatalogRef != nil:
		old := cl.Spec.ImageCatalogRef
		from = old.Kind + " " + old.Name
		ops = append(ops,
			patchOp{Op: "test", Path: "/spec/imageCatalogRef/name", Value: old.Name},
			patchOp{Op: "replace", Path: "/spec/imageCatalogRef", Value: newRef})
	case cl.Spec.ImageName != "":
		from = cl.Spec.ImageName
		ops = append(ops,
			patchOp{Op: "test", Path: "/spec/imageName", Value: cl.Spec.ImageName},
			patchOp{Op: "remove", Path: "/spec/imageName"},
			patchOp{Op: "add", Path: "/spec/imageCatalogRef", Value: newRef})
	default:
		from = "operator default (" + cl.Status.Image + ")"
		ops = append(ops, patchOp{Op: "add", Path: "/spec/imageCatalogRef", Value: newRef})
	}
	patch, err := jsonPatch(ops)
	if err != nil {
		return nil, err
	}
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	after.Spec.ImageName = ""
	after.Spec.ImageCatalogRef = newRef
	p := &change.Plan{
		Action:  "cluster.catalog",
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:   fmt.Sprintf("Take cluster %s's image from %s", cl.Name, ref),
		Confirm: cl.Name,
		Diff: []change.FieldChange{
			{Field: "image source", From: from, To: fmt.Sprintf("%s %s, major %d", ref.Kind, ref.Name, major), Effect: change.None},
		},
		Steps: []change.Step{{Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch,
			Why: "replace spec.imageName with spec.imageCatalogRef; refused if the image source changed since it was read"}},
		Manifests: []any{after},
		Explain:   explain,
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Catalog image", target)
	if cl.Status.Image != "" && cl.Status.Image != target {
		p.Diff = append(p.Diff, change.FieldChange{Field: "running image", From: cl.Status.Image, To: target, Effect: change.Restart})
		p.Warnings = append(p.Warnings, "The catalog's image differs from the one running now, so every instance restarts on it, one at a time.")
		a, b := cluster.ParseImage(cl.Status.Image), cluster.ParseImage(target)
		if a.Minor >= 0 && b.Minor >= 0 && b.Minor < a.Minor {
			p.Warnings = append(p.Warnings, fmt.Sprintf("The catalog has an older minor (%d.%d) than the cluster runs (%d.%d).", b.Major, b.Minor, a.Major, a.Minor))
		}
	} else {
		p.Add("Effect", "same image as now: nothing restarts")
	}
	p.Warnings = append(p.Warnings, "From now on, changing the catalog's PostgreSQL "+fmt.Sprint(major)+" entry rolls this cluster to the new image.")
	return p, nil
}

func ptr[T any](v T) *T { return &v }

func unwrapStatus(err error) error {
	for e := err; e != nil; {
		if apierrors.IsNotFound(e) {
			return e
		}
		u, ok := e.(interface{ Unwrap() error })
		if !ok {
			break
		}
		e = u.Unwrap()
	}
	return err
}

func explain(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "componentImages") && strings.Contains(msg, "unknown field"):
		return fmt.Errorf("%w (the installed CNPG predates component images in catalogs; upgrade CNPG to 1.30 or later)", err)
	case strings.Contains(msg, "no matches for kind"):
		return fmt.Errorf("%w (the image catalog CRDs are missing; CNPG 1.23 or later installs them)", err)
	}
	return err
}
