package operator

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/otel"
	"github.com/pscsmoke/cnpg-admin/internal/core/support"
)

// Installed is the operator running in a Kubernetes cluster and the
// clusters an upgrade would touch.
type Installed struct {
	support.Operator
	Found    bool  `json:"found"`
	Replicas int32 `json:"replicas,omitempty"`
	// ControlPlane is true when it tolerates control-plane nodes.
	ControlPlane bool `json:"controlPlane,omitempty"`
	// ManagedBy is "Helm" or "OLM" when a package manager installed it.
	ManagedBy string `json:"managedBy,omitempty"`
	// Config is the operator ConfigMap's data.
	Config map[string]string `json:"config,omitempty"`
	// ConfigSecret is true when the operator also reads a Secret.
	ConfigSecret bool `json:"configSecret,omitempty"`
	// OTel is the operator's own log export, read from its Deployment.
	OTel *otel.Settings `json:"otel,omitempty"`
	// Clusters are the PostgreSQL clusters it manages, as far as they can
	// be listed.
	Clusters Impact   `json:"clusters"`
	Notes    []string `json:"notes,omitempty"`
}

// Impact is what an operator upgrade does to the clusters.
type Impact struct {
	Total int `json:"total"`
	// Supervised clusters wait for a manual switchover.
	Supervised []string `json:"supervised,omitempty"`
	// SingleInstance clusters restart their only instance (downtime).
	SingleInstance []string `json:"singleInstance,omitempty"`
	// InCoreBarman clusters use spec.backup.barmanObjectStore, removed in 1.32.
	InCoreBarman []string `json:"inCoreBarman,omitempty"`
	// Error is set when the clusters could not be listed.
	Error string `json:"error,omitempty"`
}

// Inspect reads the installed operator: version, namespace, replicas,
// settings, and the clusters an upgrade would roll.
func Inspect(ctx context.Context, c client.Reader, now time.Time) *Installed {
	in := &Installed{Operator: support.FindOperator(ctx, c, "", now)}
	if in.Operator.Name != "" {
		in.Found = true
		var d appsv1.Deployment
		if err := c.Get(ctx, types.NamespacedName{Namespace: in.Operator.Namespace, Name: in.Operator.Name}, &d); err == nil {
			readDeployment(in, &d)
		}
		var cm corev1.ConfigMap
		switch err := c.Get(ctx, types.NamespacedName{Namespace: in.Operator.Namespace, Name: ConfigName}, &cm); {
		case err == nil:
			in.Config = cm.Data
		case !apierrors.IsNotFound(err):
			in.Notes = append(in.Notes, fmt.Sprintf("Could not read the operator ConfigMap %s: %v", ConfigName, err))
		}
		var sec corev1.Secret
		if err := c.Get(ctx, types.NamespacedName{Namespace: in.Operator.Namespace, Name: ConfigName}, &sec); err == nil {
			in.ConfigSecret = true
		}
	} else if in.Operator.Version != "" {
		in.Found = true
		in.Notes = append(in.Notes, "The operator Deployment could not be read (only its version, from the instance pods), so its namespace and settings are unknown.")
	}

	var cls cnpgv1.ClusterList
	if err := c.List(ctx, &cls); err != nil {
		in.Clusters.Error = err.Error()
	} else {
		in.Clusters = impact(cls.Items, in.Config)
	}
	return in
}

func readDeployment(in *Installed, d *appsv1.Deployment) {
	if d.Spec.Replicas != nil {
		in.Replicas = *d.Spec.Replicas
	}
	l := d.Labels
	switch {
	case l["app.kubernetes.io/managed-by"] == "Helm" || l["helm.sh/chart"] != "":
		in.ManagedBy = "Helm"
	case l["olm.owner"] != "" || l["olm.managed"] != "" || d.Annotations["olm.operatorGroup"] != "":
		in.ManagedBy = "OLM"
	}
	ps := d.Spec.Template.Spec
	for _, t := range ps.Tolerations {
		if t.Key == "node-role.kubernetes.io/control-plane" {
			in.ControlPlane = true
		}
	}
	for _, ctr := range ps.Containers {
		if ctr.Name != "manager" {
			continue
		}
		var secrets []string
		for _, f := range ctr.EnvFrom {
			if f.SecretRef != nil {
				secrets = append(secrets, f.SecretRef.Name)
			}
		}
		headers := ""
		if len(secrets) == 1 {
			headers = secrets[0]
		}
		st := otel.Read(ctr.Env, ctr.EnvFrom, headers)
		if st.Enabled {
			s := st.Settings
			for _, v := range ps.Volumes {
				if v.Name == otel.CAVolume && v.Secret != nil {
					s.CASecret = v.Secret.SecretName
				}
			}
			in.OTel = &s
		}
	}
}

func impact(items []cnpgv1.Cluster, config map[string]string) Impact {
	im := Impact{Total: len(items)}
	for _, cl := range items {
		name := cl.Namespace + "/" + cl.Name
		if cl.Spec.Instances <= 1 {
			im.SingleInstance = append(im.SingleInstance, name)
		} else if cl.Spec.PrimaryUpdateStrategy == cnpgv1.PrimaryUpdateStrategySupervised {
			im.Supervised = append(im.Supervised, name)
		}
		if cl.Spec.Backup != nil && cl.Spec.Backup.BarmanObjectStore != nil {
			im.InCoreBarman = append(im.InCoreBarman, name)
		}
	}
	for _, l := range [][]string{im.Supervised, im.SingleInstance, im.InCoreBarman} {
		sort.Strings(l)
	}
	return im
}

// Upgrade says what applying a manifest of version To does.
type Upgrade struct {
	// Kind is install, upgrade, reapply or downgrade.
	Kind     string         `json:"kind"`
	From     string         `json:"from,omitempty"`
	To       string         `json:"to"`
	Status   support.Status `json:"status"`
	Notes    []string       `json:"notes,omitempty"`
	Warnings []string       `json:"warnings,omitempty"`
	// ReleaseNotes link every minor line crossed.
	ReleaseNotes []string `json:"releaseNotes,omitempty"`
	// Apply is the command to run.
	Apply []string `json:"apply"`
}

// PlanUpgrade explains an install or upgrade to version to.
func PlanUpgrade(in *Installed, to string, o Options, now time.Time) Upgrade {
	u := Upgrade{Kind: "install", To: to, Status: support.OperatorStatus(to, now)}
	ns := o.Namespace
	if ns == "" {
		ns = DefaultNamespace
	}
	u.Apply = []string{
		"kubectl apply --server-side --force-conflicts -f cnpg-" + to + ".yaml",
		"kubectl rollout status deployment -n " + ns + " " + DeploymentName,
	}
	if in != nil && in.Found && in.Version != "" {
		u.From = in.Version
		switch c := Compare(to, in.Version); {
		case c > 0:
			u.Kind = "upgrade"
		case c == 0:
			u.Kind = "reapply"
		default:
			u.Kind = "downgrade"
			u.Warnings = append(u.Warnings, fmt.Sprintf("%s is older than the installed %s. CloudNativePG does not support downgrades: the CRDs and stored objects may already use fields the older operator does not know.", to, in.Version))
		}
		if in.ManagedBy != "" {
			u.Warnings = append(u.Warnings, fmt.Sprintf("The operator was installed with %s. Upgrade it with %s too; applying this manifest over it leaves %s's records out of date.", in.ManagedBy, in.ManagedBy, in.ManagedBy))
		}
		if in.Namespace != "" && in.Namespace != ns {
			u.Warnings = append(u.Warnings, fmt.Sprintf("The operator runs in %s, but the manifest installs into %s: you would run two operators. Pass the namespace %s.", in.Namespace, ns, in.Namespace))
		}
		// Every minor line crossed has release notes worth reading.
		for _, r := range support.OperatorReleases {
			if Compare(r.Version, Minor(in.Version)) > 0 && Compare(r.Version, Minor(to)) <= 0 {
				u.ReleaseNotes = append(u.ReleaseNotes, ReleaseNotesURL(r.Version))
			}
		}
		if Compare(Minor(to), Minor(in.Version)) > 0 && len(u.ReleaseNotes) == 0 {
			u.ReleaseNotes = append(u.ReleaseNotes, ReleaseNotesURL(Minor(to)))
		}
		if u.Kind == "upgrade" {
			inPlace := strings.EqualFold(o.Config[KeyInPlaceUpdates], "true")
			im := in.Clusters
			switch {
			case im.Error != "":
				u.Notes = append(u.Notes, "The clusters could not be listed ("+im.Error+"), so what the upgrade does to them is unknown.")
			case inPlace:
				u.Notes = append(u.Notes, fmt.Sprintf("In-place instance manager updates are on: the %d clusters get the new instance manager without restarting PostgreSQL.", im.Total))
			default:
				u.Notes = append(u.Notes, fmt.Sprintf("After the operator restarts, all %d clusters roll: each instance restarts with the new instance manager, replicas first, then a switchover (or restart) of the primary. Clients reconnect.", im.Total))
				if len(im.Supervised) > 0 {
					u.Warnings = append(u.Warnings, "These clusters use primaryUpdateStrategy supervised and wait for you to switch over the primary: "+strings.Join(im.Supervised, ", ")+".")
				}
				if len(im.SingleInstance) > 0 {
					u.Warnings = append(u.Warnings, "These single-instance clusters are down while their only instance restarts: "+strings.Join(im.SingleInstance, ", ")+".")
				}
				u.Notes = append(u.Notes, "To avoid the rolling restarts, set "+KeyInPlaceUpdates+"=true in the operator configuration (--in-place-updates) before upgrading.")
			}
			if Compare(Minor(to), "1.32") >= 0 && len(im.InCoreBarman) > 0 {
				u.Warnings = append(u.Warnings, "CloudNativePG 1.32 removes the in-core Barman Cloud backups, and these clusters still use spec.backup.barmanObjectStore: "+strings.Join(im.InCoreBarman, ", ")+". Move them to the Barman Cloud plugin first.")
			}
		}
		if in.ConfigSecret {
			u.Notes = append(u.Notes, "The operator also reads Secret "+ConfigName+"; the manifest leaves it as it is.")
		}
	}
	if o.Config != nil && in != nil && len(in.Config) > 0 {
		u.Notes = append(u.Notes, "The manifest carries the operator ConfigMap "+ConfigName+" with the installed settings kept; review its data.")
	}
	if u.Status.Level == support.Warning || u.Status.Level == support.Critical {
		u.Warnings = append(u.Warnings, "CloudNativePG "+to+": "+u.Status.Text)
	}
	return u
}
