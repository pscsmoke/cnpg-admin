package support

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// OperatorVersionAnnotation is set by the operator on every instance pod it
// creates, with its own version.
const OperatorVersionAnnotation = "cnpg.io/operatorVersion"

// OperatorLabel is the app.kubernetes.io/name label of the operator
// Deployment, in both the manifest and the Helm chart installs.
const OperatorLabel = "cloudnative-pg"

// Operator is the CloudNativePG operator found in a Kubernetes cluster.
type Operator struct {
	Version   string `json:"version,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name,omitempty"`
	Image     string `json:"image,omitempty"`
	// Source says how the version was found: "deployment" or "pod annotation".
	Source string `json:"source,omitempty"`
	Status Status `json:"status"`
	// Error is set when the operator could not be found, such as when the
	// person may not list Deployments cluster-wide.
	Error string `json:"error,omitempty"`
}

// FindOperator looks for the operator Deployment in every namespace, by its
// app.kubernetes.io/name label. When that list is not allowed it falls back
// to the cnpg.io/operatorVersion annotation of instance pods in namespace
// ("" for all namespaces).
func FindOperator(ctx context.Context, c client.Reader, namespace string, now time.Time) Operator {
	var deps appsv1.DeploymentList
	err := c.List(ctx, &deps, client.MatchingLabels{"app.kubernetes.io/name": OperatorLabel})
	if err == nil && len(deps.Items) > 0 {
		sort.Slice(deps.Items, func(i, j int) bool {
			return deps.Items[i].Namespace+deps.Items[i].Name < deps.Items[j].Namespace+deps.Items[j].Name
		})
		d := deps.Items[0]
		op := Operator{Namespace: d.Namespace, Name: d.Name, Source: "deployment"}
		for _, ctr := range d.Spec.Template.Spec.Containers {
			if ctr.Name == "manager" || op.Image == "" {
				op.Image = ctr.Image
			}
		}
		op.Version = strings.TrimPrefix(ImageTag(op.Image), "v")
		if !semverish.MatchString(op.Version) {
			op.Version = strings.TrimPrefix(d.Labels["app.kubernetes.io/version"], "v")
		}
		op.Status = OperatorStatus(op.Version, now)
		return op
	}
	var pods corev1.PodList
	opts := []client.ListOption{client.HasLabels{"cnpg.io/cluster"}}
	if namespace != "" {
		opts = append(opts, client.InNamespace(namespace))
	}
	if perr := c.List(ctx, &pods, opts...); perr == nil {
		for _, p := range pods.Items {
			if v := p.Annotations[OperatorVersionAnnotation]; v != "" {
				op := Operator{Version: strings.TrimPrefix(v, "v"), Source: "pod annotation"}
				op.Status = OperatorStatus(op.Version, now)
				return op
			}
		}
	} else if err == nil {
		err = perr
	}
	op := Operator{Status: Status{Level: Unknown, Text: "CloudNativePG operator not found"}}
	if err != nil {
		op.Error = fmt.Sprintf("listing the operator Deployment: %v", err)
	} else {
		op.Error = "no Deployment labelled app.kubernetes.io/name=" + OperatorLabel + " and no instance pod with " + OperatorVersionAnnotation
	}
	return op
}

var semverish = regexp.MustCompile(`^\d+\.\d+(\.\d+)?`)

// ImageTag returns the tag of an image reference, without a digest:
// "ghcr.io/cloudnative-pg/postgresql:17.2-bookworm@sha256:…" gives
// "17.2-bookworm". A registry port is not a tag.
func ImageTag(image string) string {
	ref, _, _ := strings.Cut(image, "@")
	slash := strings.LastIndex(ref, "/")
	colon := strings.LastIndex(ref, ":")
	if colon <= slash {
		return ""
	}
	return ref[colon+1:]
}

var pgTag = regexp.MustCompile(`^(\d+)(?:\.(\d+))?`)

// PostgresVersion reads the PostgreSQL version a cluster runs: the image tag
// (CNPG images are tagged MAJOR.MINOR-…) and, when the tag has none, the
// major version the operator recorded for the data directory.
func PostgresVersion(cl *cnpgv1.Cluster) (version string, major int) {
	image := cl.Status.Image
	if image == "" {
		image = cl.Spec.ImageName
	}
	if m := pgTag.FindStringSubmatch(ImageTag(image)); m != nil {
		fmt.Sscan(m[1], &major)
		version = m[1]
		if m[2] != "" {
			version += "." + m[2]
		}
	}
	if info := cl.Status.PGDataImageInfo; info != nil && info.MajorVersion > 0 {
		if major != 0 && major != info.MajorVersion {
			// The tag lies (a custom image) or an upgrade is under way;
			// the data directory decides.
			version = ""
		}
		major = info.MajorVersion
		if version == "" {
			version = fmt.Sprint(major)
		}
	}
	return version, major
}

// Plugin is a CNPG-I plugin a cluster loads, as the operator reports it.
type Plugin struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Plugins lists the plugins a cluster loads.
func Plugins(cl *cnpgv1.Cluster) []Plugin {
	out := []Plugin{}
	for _, p := range cl.Status.PluginStatus {
		out = append(out, Plugin{Name: p.Name, Version: p.Version})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
