// Package operator writes the manifest that installs or upgrades the
// CloudNativePG operator, the way "kubectl cnpg install generate" does, and
// says what an upgrade does to the clusters already running.
//
// The manifest is the release's own (cnpg-X.Y.Z.yaml from the GitHub
// release), with the namespace, replicas, control-plane placement,
// operator configuration (watched namespaces, in-place instance manager
// updates) and OpenTelemetry log export changed as asked. For an upgrade,
// the settings of the installed operator are read and kept. Nothing is
// applied: the person reviews the manifest and applies it with kubectl.
package operator

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/pscsmoke/cnpg-admin/internal/core/otel"
	"github.com/pscsmoke/cnpg-admin/internal/core/support"
)

const (
	// DefaultNamespace is where the release manifest installs the operator.
	DefaultNamespace = "cnpg-system"
	// DeploymentName is the operator Deployment in the release manifest.
	DeploymentName = "cnpg-controller-manager"
	// ConfigName is the ConfigMap the operator reads its settings from.
	ConfigName = "cnpg-controller-manager-config"

	// Operator settings (ConfigMap keys).
	KeyWatchNamespace  = "WATCH_NAMESPACE"
	KeyInPlaceUpdates  = "ENABLE_INSTANCE_MANAGER_INPLACE_UPDATES"
	releasesAPI        = "https://api.github.com/repos/cloudnative-pg/cloudnative-pg/releases?per_page=100"
	manifestURLPattern = "https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v%s/cnpg-%s.yaml"
)

// ManifestURL is where a release's manifest is published.
func ManifestURL(version string) string { return fmt.Sprintf(manifestURLPattern, version, version) }

// ReleaseNotesURL is a minor line's release notes.
func ReleaseNotesURL(minor string) string {
	return "https://github.com/cloudnative-pg/cloudnative-pg/blob/main/docs/src/release_notes/v" + minor + ".md"
}

var (
	fullVersion  = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	minorVersion = regexp.MustCompile(`^\d+\.\d+$`)
)

// Options change the release manifest.
type Options struct {
	// Namespace to install into; empty keeps the manifest's (cnpg-system).
	Namespace string `json:"namespace,omitempty"`
	// Replicas of the operator Deployment; 0 keeps the manifest's (1).
	Replicas int32 `json:"replicas,omitempty"`
	// ControlPlane schedules the operator on control-plane nodes.
	ControlPlane bool `json:"controlPlane,omitempty"`
	// Config is the operator's ConfigMap data, such as WATCH_NAMESPACE and
	// ENABLE_INSTANCE_MANAGER_INPLACE_UPDATES. Empty adds no ConfigMap.
	Config map[string]string `json:"config,omitempty"`
	// OTel sends the operator's own logs to a collector.
	OTel *otel.Settings `json:"otel,omitempty"`
}

// HTTPDoer fetches URLs; *http.Client is one.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

func get(ctx context.Context, h HTTPDoer, url string, limit int64) ([]byte, error) {
	if h == nil {
		h = &http.Client{Timeout: 60 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := h.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

// ResolveVersion turns "", "1.31" or "1.31.0" into a full release version:
// the newest patch of the line, or the newest release. It asks GitHub for
// the published releases and falls back to the support table (dated
// support.TableDate) when GitHub cannot be reached.
func ResolveVersion(ctx context.Context, h HTTPDoer, want string) (version, note string, err error) {
	want = strings.TrimPrefix(strings.TrimSpace(want), "v")
	if fullVersion.MatchString(want) {
		return want, "", nil
	}
	if want != "" && !minorVersion.MatchString(want) {
		return "", "", fmt.Errorf("version %q: pass a release such as 1.31.0 or a minor line such as 1.31", want)
	}
	var all []string
	body, ferr := get(ctx, h, releasesAPI, 8<<20)
	if ferr == nil {
		var rel []struct {
			Tag        string `json:"tag_name"`
			Draft      bool   `json:"draft"`
			Prerelease bool   `json:"prerelease"`
		}
		if err := json.Unmarshal(body, &rel); err == nil {
			for _, r := range rel {
				v := strings.TrimPrefix(r.Tag, "v")
				if !r.Draft && !r.Prerelease && fullVersion.MatchString(v) {
					all = append(all, v)
				}
			}
		}
	}
	if len(all) == 0 {
		for _, r := range support.OperatorReleases {
			all = append(all, r.Latest)
		}
		note = "GitHub's release list could not be read, so the newest patch comes from the support table of " + support.TableDate
		if ferr != nil {
			note += " (" + ferr.Error() + ")"
		}
	}
	sort.Slice(all, func(i, j int) bool { return Compare(all[i], all[j]) > 0 })
	for _, v := range all {
		if want == "" || Minor(v) == want {
			return v, note, nil
		}
	}
	return "", note, fmt.Errorf("no CloudNativePG release %s.x found", want)
}

// Fetch downloads a release manifest.
func Fetch(ctx context.Context, h HTTPDoer, version string) ([]byte, error) {
	b, err := get(ctx, h, ManifestURL(version), 64<<20)
	if err != nil {
		return nil, fmt.Errorf("downloading the CloudNativePG %s manifest: %w", version, err)
	}
	return b, nil
}

// Minor returns "1.31" for "1.31.0".
func Minor(v string) string {
	parts := strings.SplitN(strings.TrimPrefix(v, "v"), ".", 3)
	if len(parts) < 2 {
		return v
	}
	return parts[0] + "." + parts[1]
}

// Compare compares two dotted versions numerically.
func Compare(a, b string) int {
	pa := strings.Split(strings.TrimPrefix(a, "v"), ".")
	pb := strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// clusterScoped kinds in the release manifest.
var clusterScoped = map[string]bool{
	"Namespace": true, "ClusterRole": true, "ClusterRoleBinding": true, "CustomResourceDefinition": true,
	"MutatingWebhookConfiguration": true, "ValidatingWebhookConfiguration": true,
}

// Result is a customised manifest.
type Result struct {
	YAML []byte `json:"-"`
	// Kinds counts the objects by kind.
	Kinds map[string]int `json:"kinds"`
	// Image is the operator image.
	Image string `json:"image"`
}

// Generate customises a release manifest.
func Generate(manifest []byte, o Options) (*Result, error) {
	if o.Namespace != "" {
		if !regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`).MatchString(o.Namespace) || len(o.Namespace) > 63 {
			return nil, fmt.Errorf("namespace %q is not a valid namespace name", o.Namespace)
		}
	}
	if o.Replicas < 0 {
		return nil, errors.New("replicas must be 1 or more")
	}
	if o.OTel != nil {
		if _, err := o.OTel.Check(); err != nil {
			return nil, err
		}
	}
	res := &Result{Kinds: map[string]int{}}
	ns := o.Namespace
	var docs []map[string]any
	r := k8syaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(manifest)))
	for {
		doc, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("reading the manifest: %w", err)
		}
		var obj map[string]any
		if err := yaml.Unmarshal(doc, &obj); err != nil {
			return nil, fmt.Errorf("reading the manifest: %w", err)
		}
		if len(obj) == 0 {
			continue
		}
		docs = append(docs, obj)
	}
	foundDeployment := false
	for _, obj := range docs {
		kind, _ := obj["kind"].(string)
		meta, _ := obj["metadata"].(map[string]any)
		if meta == nil {
			return nil, fmt.Errorf("a %s in the manifest has no metadata", kind)
		}
		res.Kinds[kind]++
		if ns != "" {
			switch {
			case kind == "Namespace":
				meta["name"] = ns
			case !clusterScoped[kind]:
				meta["namespace"] = ns
			}
			switch kind {
			case "ClusterRoleBinding", "RoleBinding":
				for _, s := range list(obj["subjects"]) {
					if s["kind"] == "ServiceAccount" {
						s["namespace"] = ns
					}
				}
			case "MutatingWebhookConfiguration", "ValidatingWebhookConfiguration":
				for _, w := range list(obj["webhooks"]) {
					if cc, ok := w["clientConfig"].(map[string]any); ok {
						if svc, ok := cc["service"].(map[string]any); ok {
							svc["namespace"] = ns
						}
					}
				}
			case "CustomResourceDefinition":
				// A conversion webhook names the operator's service.
				if spec, ok := obj["spec"].(map[string]any); ok {
					if conv, ok := spec["conversion"].(map[string]any); ok {
						if wh, ok := conv["webhook"].(map[string]any); ok {
							if cc, ok := wh["clientConfig"].(map[string]any); ok {
								if svc, ok := cc["service"].(map[string]any); ok {
									svc["namespace"] = ns
								}
							}
						}
					}
				}
			}
		}
		if kind == "Deployment" && meta["name"] == DeploymentName {
			foundDeployment = true
			if err := deployment(obj, o, res); err != nil {
				return nil, err
			}
		}
	}
	if !foundDeployment {
		return nil, fmt.Errorf("the manifest has no %s Deployment; is it a CloudNativePG release manifest?", DeploymentName)
	}
	if len(o.Config) > 0 {
		cmNS := ns
		if cmNS == "" {
			cmNS = DefaultNamespace
		}
		docs = append(docs, map[string]any{
			"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"name": ConfigName, "namespace": cmNS},
			"data":     o.Config,
		})
		res.Kinds["ConfigMap"]++
	}
	var out bytes.Buffer
	for i, obj := range docs {
		b, err := yaml.Marshal(obj)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out.WriteString("---\n")
		}
		out.Write(b)
	}
	res.YAML = out.Bytes()
	return res, nil
}

func list(v any) []map[string]any {
	var out []map[string]any
	l, _ := v.([]any)
	for _, it := range l {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func deployment(obj map[string]any, o Options, res *Result) error {
	spec, _ := obj["spec"].(map[string]any)
	tmpl, _ := spec["template"].(map[string]any)
	pod, _ := tmpl["spec"].(map[string]any)
	if pod == nil {
		return errors.New("the operator Deployment has no pod template")
	}
	if o.Replicas > 0 {
		spec["replicas"] = o.Replicas
	}
	var mgr map[string]any
	for _, c := range list(pod["containers"]) {
		if c["name"] == "manager" {
			mgr = c
		}
	}
	if mgr == nil {
		return errors.New("the operator Deployment has no manager container")
	}
	res.Image, _ = mgr["image"].(string)
	if o.ControlPlane {
		const key = "node-role.kubernetes.io/control-plane"
		tol, _ := pod["tolerations"].([]any)
		pod["tolerations"] = append(tol, map[string]any{"key": key, "operator": "Exists", "effect": "NoSchedule"})
		aff, _ := pod["affinity"].(map[string]any)
		if aff == nil {
			aff = map[string]any{}
			pod["affinity"] = aff
		}
		aff["nodeAffinity"] = map[string]any{"requiredDuringSchedulingIgnoredDuringExecution": map[string]any{
			"nodeSelectorTerms": []any{map[string]any{"matchExpressions": []any{map[string]any{"key": key, "operator": "Exists"}}}},
		}}
	}
	if s := o.OTel; s != nil {
		env, _ := mgr["env"].([]any)
		var kept []any
		for _, e := range env {
			if m, ok := e.(map[string]any); ok {
				if n, _ := m["name"].(string); strings.HasPrefix(n, "OTEL_") {
					continue
				}
			}
			kept = append(kept, e)
		}
		add := func(n, v string) { kept = append(kept, map[string]any{"name": n, "value": v}) }
		add(otel.EnvEndpoint, s.Endpoint)
		add(otel.EnvProtocol, s.Protocol)
		svc := s.ServiceName
		if svc == "" {
			svc = "cnpg-operator"
		}
		add(otel.EnvService, svc)
		if s.Insecure {
			add(otel.EnvInsecure, "true")
		}
		if s.CASecret != "" {
			add(otel.EnvCertificate, otel.CAPath)
			vols, _ := pod["volumes"].([]any)
			pod["volumes"] = append(vols, map[string]any{"name": otel.CAVolume, "secret": map[string]any{
				"secretName": s.CASecret, "items": []any{map[string]any{"key": "ca.crt", "path": "ca.crt"}},
			}})
			mounts, _ := mgr["volumeMounts"].([]any)
			mgr["volumeMounts"] = append(mounts, map[string]any{"name": otel.CAVolume, "mountPath": "/projected/otel", "readOnly": true})
		}
		mgr["env"] = kept
		if s.HeadersSecret != "" {
			from, _ := mgr["envFrom"].([]any)
			mgr["envFrom"] = append(from, map[string]any{"secretRef": map[string]any{"name": s.HeadersSecret}})
		}
	}
	return nil
}
