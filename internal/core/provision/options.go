package provision

import (
	"context"
	"slices"

	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/access"
	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
)

// Choice is one pickable value in a form.
type Choice struct {
	Name    string `json:"name"`
	Default bool   `json:"default,omitempty"`
	// Detail is shown beside the name, such as a provisioner.
	Detail string `json:"detail,omitempty"`
}

// Options is what a create form can offer for one namespace. Each list is
// best effort: a list the person may not read is empty, with a note.
type Options struct {
	Namespace       string                   `json:"namespace"`
	Presets         []Preset                 `json:"presets"`
	StorageClasses  []Choice                 `json:"storageClasses"`
	SnapshotClasses []Choice                 `json:"snapshotClasses"`
	ObjectStores    []Choice                 `json:"objectStores"`
	Majors          []int                    `json:"postgresMajors"`
	Access          map[string]access.Result `json:"access"`
	Notes           []string                 `json:"notes,omitempty"`
}

// SnapshotClassGVK is the CSI VolumeSnapshotClass.
var SnapshotClassGVK = schema.GroupVersionKind{Group: "snapshot.storage.k8s.io", Version: "v1", Kind: "VolumeSnapshotClass"}

// Checks are the RBAC questions behind creating a cluster: the Cluster
// itself and, for a backup schedule, the ScheduledBackup.
func Checks(namespace string) []access.Check {
	const g = "postgresql.cnpg.io"
	return []access.Check{
		{Key: "createCluster", Verb: "create", Group: g, Resource: "clusters", Namespace: namespace},
		{Key: "createSchedule", Verb: "create", Group: g, Resource: "scheduledbackups", Namespace: namespace},
	}
}

// ReadOptions lists storage classes, snapshot classes and object stores,
// and asks the API server whether the person may create clusters here.
func ReadOptions(ctx context.Context, c client.Client, namespace string) Options {
	o := Options{
		Namespace:       namespace,
		Presets:         Presets,
		StorageClasses:  []Choice{},
		SnapshotClasses: []Choice{},
		ObjectStores:    []Choice{},
	}
	for v := maxMajor; v >= minMajor; v-- {
		o.Majors = append(o.Majors, v)
	}

	var scs storagev1.StorageClassList
	if err := c.List(ctx, &scs); err != nil {
		o.Notes = append(o.Notes, "Could not list storage classes: "+err.Error())
	} else {
		for _, sc := range scs.Items {
			o.StorageClasses = append(o.StorageClasses, Choice{
				Name:    sc.Name,
				Default: sc.Annotations["storageclass.kubernetes.io/is-default-class"] == "true",
				Detail:  sc.Provisioner,
			})
		}
	}

	vsc := &unstructured.UnstructuredList{}
	vsc.SetGroupVersionKind(SnapshotClassGVK.GroupVersion().WithKind("VolumeSnapshotClassList"))
	if err := c.List(ctx, vsc); err != nil {
		o.Notes = append(o.Notes, "No volume snapshot classes found (the snapshot CRDs may not be installed).")
	} else {
		for _, it := range vsc.Items {
			driver, _, _ := unstructured.NestedString(it.Object, "driver")
			o.SnapshotClasses = append(o.SnapshotClasses, Choice{
				Name:    it.GetName(),
				Default: it.GetAnnotations()["snapshot.storage.kubernetes.io/is-default-class"] == "true",
				Detail:  driver,
			})
		}
	}

	stores, err := backup.ListObjectStores(ctx, c, namespace)
	if err != nil {
		o.Notes = append(o.Notes, "No Barman Cloud ObjectStores found (the plugin may not be installed).")
	} else {
		for _, u := range stores {
			dest, _, _ := unstructured.NestedString(u.Object, "spec", "configuration", "destinationPath")
			o.ObjectStores = append(o.ObjectStores, Choice{Name: u.GetName(), Detail: dest})
		}
	}
	for _, l := range [][]Choice{o.StorageClasses, o.SnapshotClasses, o.ObjectStores} {
		slices.SortFunc(l, func(a, b Choice) int {
			if a.Default != b.Default {
				if a.Default {
					return -1
				}
				return 1
			}
			if a.Name < b.Name {
				return -1
			}
			if a.Name > b.Name {
				return 1
			}
			return 0
		})
	}
	o.Access = access.Review(ctx, c, Checks(namespace))
	return o
}
