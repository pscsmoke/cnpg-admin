// Package monitoring writes the configuration that gets CloudNativePG
// metrics into a metrics backend: a Prometheus Operator PodMonitor, an Azure
// Monitor managed Prometheus PodMonitor, an OpenTelemetry Collector that
// remote-writes to Prometheus or Amazon Managed Prometheus, or a plain
// Prometheus scrape config. It also checks that a backend has the metrics
// cnpg-admin reads.
package monitoring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/pscsmoke/cnpg-admin/internal/core/metrics/prom"
)

// Target is where the metrics go.
type Target string

const (
	// PodMonitor is a monitoring.coreos.com/v1 PodMonitor per cluster, for
	// the Prometheus Operator (kube-prometheus-stack and friends).
	PodMonitor Target = "podmonitor"
	// Azure is an azmonitoring.coreos.com/v1 PodMonitor per cluster, for the
	// AKS Azure Monitor metrics add-on.
	Azure Target = "azure"
	// OTel is an OpenTelemetry Collector Deployment that scrapes the
	// clusters and remote-writes to Prometheus or Amazon Managed Prometheus.
	OTel Target = "otel"
	// ScrapeConfig is a Prometheus scrape_configs block, for a Prometheus
	// without the operator or an AMP managed scraper.
	ScrapeConfig Target = "scrape-config"
)

// Targets lists every target in the order the interfaces offer them.
var Targets = []Target{PodMonitor, Azure, OTel, ScrapeConfig}

// ManagedBy labels every object this package writes, so a later run may
// update it and nothing else.
const (
	ManagedByLabel = "app.kubernetes.io/managed-by"
	ManagedBy      = "cnpg-admin"
)

// DefaultCollectorNamespace and DefaultCollectorImage are used for OTel
// unless the request names others.
const (
	DefaultCollectorNamespace = "cnpg-monitoring"
	DefaultCollectorImage     = "otel/opentelemetry-collector-contrib:0.167.0"
	collectorName             = "cnpg-admin-otel-collector"
	// DefaultInterval matches CNPG's metrics cache (metricsQueriesTTL).
	DefaultInterval = 30 * time.Second
)

// Request says which clusters to monitor and how.
type Request struct {
	// Namespace limits the clusters; empty means every namespace.
	Namespace string `json:"namespace"`
	// Clusters names clusters in Namespace; empty means all of them.
	Clusters []string `json:"clusters,omitempty"`
	Target   Target   `json:"target"`
	// Interval is the scrape interval. Zero means the largest
	// metricsQueriesTTL of the clusters, at least 30s.
	Interval time.Duration `json:"-"`
	// Labels go on every object written; PodMonitor adds the labels the
	// Prometheus Operator selects PodMonitors by, when it can read them.
	Labels map[string]string `json:"labels,omitempty"`

	// OTel only.
	RemoteWrite string `json:"remoteWrite,omitempty"`
	// Region is the AWS region; default from the remote-write URL.
	Region string `json:"region,omitempty"`
	// RoleARN annotates the Collector's ServiceAccount for EKS IRSA.
	RoleARN string `json:"roleArn,omitempty"`
	// TokenSecret names a Secret (key "token") in the Collector's namespace
	// with a bearer token for a Prometheus remote-write endpoint.
	TokenSecret        string `json:"tokenSecret,omitempty"`
	CollectorNamespace string `json:"collectorNamespace,omitempty"`
	Image              string `json:"image,omitempty"`
	// VolumeStats also scrapes kubelet volume stats through the API
	// server, which needs get on nodes/proxy.
	VolumeStats bool `json:"volumeStats,omitempty"`
}

// Cluster is one monitored cluster and how its exporter is reached.
type Cluster struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// TLS is .spec.monitoring.tls.enabled: the exporter serves HTTPS with
	// the PostgreSQL server certificate.
	TLS bool `json:"tls"`
	// CASecret holds ca.crt for TLS; ServerName is a name in the server
	// certificate.
	CASecret   string `json:"caSecret,omitempty"`
	ServerName string `json:"serverName,omitempty"`
	// OperatorPodMonitor is the deprecated .spec.monitoring.enablePodMonitor.
	OperatorPodMonitor bool `json:"operatorPodMonitor,omitempty"`
	// Instances are the instance pods, from the cluster's status.
	Instances []string      `json:"instances,omitempty"`
	TTL       time.Duration `json:"-"`
}

// File is generated text: Kubernetes manifests or a config block.
type File struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// Setup is the generated configuration.
type Setup struct {
	Target   Target    `json:"target"`
	Clusters []Cluster `json:"clusters"`
	Interval string    `json:"interval"`
	// Objects can be applied to the Kubernetes cluster; empty for
	// ScrapeConfig.
	Objects []*unstructured.Unstructured `json:"-"`
	Files   []File                       `json:"files"`
	// Notes are steps the person still has to take, or things to know.
	Notes []string `json:"notes"`
	// QueryURL is the backend's query URL when it follows from the
	// request, for cnpg-admin --metrics-url.
	QueryURL string `json:"queryUrl,omitempty"`
}

// ReadClusters reads the clusters a request names.
func ReadClusters(ctx context.Context, c client.Reader, namespace string, names []string) ([]Cluster, error) {
	var items []cnpgv1.Cluster
	if len(names) > 0 {
		if namespace == "" {
			return nil, errors.New("naming clusters needs a namespace")
		}
		for _, n := range names {
			var cl cnpgv1.Cluster
			if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: n}, &cl); err != nil {
				return nil, fmt.Errorf("reading cluster %s/%s: %w", namespace, n, err)
			}
			items = append(items, cl)
		}
	} else {
		var list cnpgv1.ClusterList
		var opts []client.ListOption
		if namespace != "" {
			opts = append(opts, client.InNamespace(namespace))
		}
		if err := c.List(ctx, &list, opts...); err != nil {
			return nil, fmt.Errorf("listing clusters: %w", err)
		}
		items = list.Items
	}
	if len(items) == 0 {
		where := "any namespace"
		if namespace != "" {
			where = "namespace " + namespace
		}
		return nil, fmt.Errorf("no PostgreSQL clusters in %s", where)
	}
	out := make([]Cluster, 0, len(items))
	for i := range items {
		out = append(out, clusterOf(&items[i]))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Namespace+"/"+out[i].Name < out[j].Namespace+"/"+out[j].Name
	})
	return out, nil
}

func clusterOf(cl *cnpgv1.Cluster) Cluster {
	c := Cluster{Namespace: cl.Namespace, Name: cl.Name, TTL: DefaultInterval, Instances: slices.Sorted(slices.Values(cl.Status.InstanceNames))}
	if m := cl.Spec.Monitoring; m != nil {
		c.TLS = m.TLSConfig != nil && m.TLSConfig.Enabled
		c.OperatorPodMonitor = m.EnablePodMonitor
		if m.MetricsQueriesTTL != nil && m.MetricsQueriesTTL.Duration > 0 {
			c.TTL = m.MetricsQueriesTTL.Duration
		}
	}
	if c.TLS {
		c.CASecret = cl.Name + "-ca"
		if cs := cl.Spec.Certificates; cs != nil && cs.ServerCASecret != "" {
			c.CASecret = cs.ServerCASecret
		}
		c.ServerName = cl.Name + "-rw"
	}
	return c
}

var labelKey = regexp.MustCompile(`^([a-z0-9]([-a-z0-9.]*[a-z0-9])?/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$`)

// Generate builds the configuration for clusters already read. Extra
// object labels found by Discover go in req.Labels.
func Generate(req Request, clusters []Cluster) (*Setup, error) {
	if len(clusters) == 0 {
		return nil, errors.New("no clusters to monitor")
	}
	for k := range req.Labels {
		if !labelKey.MatchString(k) || len(k) > 316 {
			return nil, fmt.Errorf("label %q is not a valid label key", k)
		}
	}
	interval := req.Interval
	if interval <= 0 {
		interval = DefaultInterval
		for _, c := range clusters {
			interval = max(interval, c.TTL)
		}
	}
	s := &Setup{Target: req.Target, Clusters: clusters, Interval: promDuration(interval), Notes: []string{}}
	for _, c := range clusters {
		if c.OperatorPodMonitor && req.Target != PodMonitor {
			s.note("Cluster %s/%s also has the operator's own PodMonitor (.spec.monitoring.enablePodMonitor). If that is scraped too, metrics arrive twice.", c.Namespace, c.Name)
		}
	}
	var err error
	switch req.Target {
	case PodMonitor, Azure:
		err = s.podMonitors(req)
	case OTel:
		err = s.collector(req)
	case ScrapeConfig:
		err = s.scrapeConfig(req)
	default:
		return nil, fmt.Errorf("unknown target %q: use one of %s", req.Target, targetList())
	}
	if err != nil {
		return nil, err
	}
	if len(s.Objects) > 0 {
		docs := make([]string, 0, len(s.Objects))
		for _, o := range s.Objects {
			b, err := yaml.Marshal(o.Object)
			if err != nil {
				return nil, err
			}
			docs = append(docs, string(b))
		}
		s.Files = append([]File{{Name: "manifests.yaml", Content: strings.Join(docs, "---\n")}}, s.Files...)
	}
	return s, nil
}

func targetList() string {
	names := make([]string, len(Targets))
	for i, t := range Targets {
		names[i] = string(t)
	}
	return strings.Join(names, ", ")
}

func (s *Setup) note(format string, a ...any) { s.Notes = append(s.Notes, fmt.Sprintf(format, a...)) }

// promDuration writes a duration the way Prometheus accepts it ("30s",
// "1m30s" is not accepted by every version, so whole seconds).
func promDuration(d time.Duration) string {
	return fmt.Sprintf("%ds", int(d.Round(time.Second)/time.Second))
}

func labels(req Request, extra map[string]string) map[string]any {
	l := map[string]any{ManagedByLabel: ManagedBy}
	for k, v := range req.Labels {
		l[k] = v
	}
	for k, v := range extra {
		l[k] = v
	}
	return l
}

func object(apiVersion, kind, namespace, name string, meta map[string]any, body map[string]any) *unstructured.Unstructured {
	md := map[string]any{"name": name}
	if namespace != "" {
		md["namespace"] = namespace
	}
	maps.Copy(md, meta)
	o := map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": md}
	maps.Copy(o, body)
	// Round-trip through JSON so every value is a JSON type (int64 or
	// float64, not int), as unstructured objects must be.
	b, err := json.Marshal(o)
	if err != nil {
		panic(err) // only maps, slices, strings, bools and numbers here
	}
	u := &unstructured.Unstructured{}
	if err := u.UnmarshalJSON(b); err != nil {
		panic(err)
	}
	return u
}

// podMonitors writes one PodMonitor per cluster, in the cluster's
// namespace, selecting its instance pods.
func (s *Setup) podMonitors(req Request) error {
	group, name := "monitoring.coreos.com/v1", "Prometheus Operator"
	if req.Target == Azure {
		group, name = "azmonitoring.coreos.com/v1", "Azure Monitor metrics add-on"
	}
	var tlsClusters []string
	for _, c := range s.Clusters {
		ep := map[string]any{"port": "metrics", "interval": s.Interval}
		relabel := []any{
			map[string]any{"sourceLabels": []any{"__meta_kubernetes_pod_label_cnpg_io_cluster"}, "targetLabel": "cnpg_cluster"},
		}
		if req.Target == Azure {
			// The add-on does not add these itself; cnpg-admin selects
			// instances by them.
			relabel = append(relabel,
				map[string]any{"sourceLabels": []any{"__meta_kubernetes_namespace"}, "targetLabel": "namespace"},
				map[string]any{"sourceLabels": []any{"__meta_kubernetes_pod_name"}, "targetLabel": "pod"},
			)
		}
		ep["relabelings"] = relabel
		if c.TLS {
			ep["scheme"] = "https"
			ca := map[string]any{"name": c.CASecret, "key": "ca.crt"}
			if req.Target == Azure {
				ca = map[string]any{"name": "ama-metrics-mtls-secret", "key": azureCAKey(c)}
				tlsClusters = append(tlsClusters, c.Namespace+"/"+c.Name)
			}
			ep["tlsConfig"] = map[string]any{"ca": map[string]any{"secret": ca}, "serverName": c.ServerName}
		}
		s.Objects = append(s.Objects, object(group, "PodMonitor", c.Namespace, c.Name+"-metrics",
			map[string]any{"labels": labels(req, map[string]string{"cnpg.io/cluster": c.Name})},
			map[string]any{"spec": map[string]any{
				"selector": map[string]any{"matchLabels": map[string]any{
					"cnpg.io/cluster": c.Name,
					"cnpg.io/podRole": "instance",
				}},
				"podMetricsEndpoints": []any{ep},
			}}))
	}
	s.note("Needs the %s and its PodMonitor CRD (%s).", name, group)
	if req.Target == Azure {
		if len(tlsClusters) > 0 {
			s.note("Exporter TLS is on for %s. The add-on reads CA certificates only from the Secret ama-metrics-mtls-secret in kube-system: add each cluster's ca.crt under the key shown in its PodMonitor, before applying, for example: %s",
				strings.Join(tlsClusters, ", "), azureCACommand(s.Clusters))
		}
		s.note("Query from cnpg-admin with the Azure Monitor workspace's query endpoint, for example --metrics-url https://<workspace>.<region>.prometheus.monitor.azure.com. The identity needs the Monitoring Data Reader role.")
	} else {
		s.note("The Prometheus Operator adds the namespace and pod labels that cnpg-admin selects instances by. Point cnpg-admin at Prometheus with --metrics-url or the settings file.")
	}
	return nil
}

func azureCAKey(c Cluster) string { return c.Namespace + "-" + c.Name + "-ca.crt" }

func azureCACommand(cs []Cluster) string {
	var parts []string
	for _, c := range cs {
		if c.TLS {
			parts = append(parts, fmt.Sprintf("--from-literal=%s=\"$(kubectl get secret -n %s %s -o jsonpath='{.data.ca\\.crt}' | base64 -d)\"", azureCAKey(c), c.Namespace, c.CASecret))
		}
	}
	return "kubectl create secret generic ama-metrics-mtls-secret -n kube-system " + strings.Join(parts, " ")
}

// scrapeJobs is the Prometheus scrape configuration for the clusters. caDir
// is where each TLS cluster's CA file is found, one subdirectory per
// cluster named by caDirName.
func scrapeJobs(clusters []Cluster, all bool, interval, caDir string) []any {
	var plain, secure []Cluster
	for _, c := range clusters {
		if c.TLS {
			secure = append(secure, c)
		} else {
			plain = append(plain, c)
		}
	}
	sd := func(nss []string) []any {
		cfg := map[string]any{"role": "pod"}
		if len(nss) > 0 {
			cfg["namespaces"] = map[string]any{"names": toAny(nss)}
		}
		return []any{cfg}
	}
	common := []any{
		map[string]any{"source_labels": []any{"__meta_kubernetes_pod_label_cnpg_io_podRole"}, "regex": "instance", "action": "keep"},
		map[string]any{"source_labels": []any{"__meta_kubernetes_pod_container_port_name"}, "regex": "metrics", "action": "keep"},
		map[string]any{"source_labels": []any{"__meta_kubernetes_namespace"}, "target_label": "namespace"},
		map[string]any{"source_labels": []any{"__meta_kubernetes_pod_name"}, "target_label": "pod"},
		map[string]any{"source_labels": []any{"__meta_kubernetes_pod_label_cnpg_io_cluster"}, "target_label": "cnpg_cluster"},
	}
	byCluster := func(cs []Cluster, action string) map[string]any {
		names := make([]string, len(cs))
		for i, c := range cs {
			names[i] = regexp.QuoteMeta(c.Namespace + "/" + c.Name)
		}
		return map[string]any{
			"source_labels": []any{"__meta_kubernetes_namespace", "__meta_kubernetes_pod_label_cnpg_io_cluster"},
			"separator":     "/",
			"regex":         strings.Join(names, "|"),
			"action":        action,
		}
	}
	var jobs []any
	if len(plain) > 0 {
		var rules []any
		var nss []string
		if all {
			// Every cluster, including ones created later; TLS ones have
			// their own jobs.
			rules = append(rules, map[string]any{"source_labels": []any{"__meta_kubernetes_pod_label_cnpg_io_cluster"}, "regex": ".+", "action": "keep"})
			if len(secure) > 0 {
				rules = append(rules, byCluster(secure, "drop"))
			}
		} else {
			rules = append(rules, byCluster(plain, "keep"))
			nss = namespacesOf(plain)
		}
		jobs = append(jobs, map[string]any{
			"job_name":              "cloudnative-pg",
			"scrape_interval":       interval,
			"kubernetes_sd_configs": sd(nss),
			"relabel_configs":       append(rules, common...),
		})
	}
	for _, c := range secure {
		jobs = append(jobs, map[string]any{
			"job_name":              "cloudnative-pg-" + c.Namespace + "-" + c.Name,
			"scrape_interval":       interval,
			"scheme":                "https",
			"tls_config":            map[string]any{"ca_file": caDir + "/" + caDirName(c) + "/ca.crt", "server_name": c.ServerName},
			"kubernetes_sd_configs": sd([]string{c.Namespace}),
			"relabel_configs":       append([]any{byCluster([]Cluster{c}, "keep")}, common...),
		})
	}
	return jobs
}

func caDirName(c Cluster) string { return c.Namespace + "-" + c.Name }

func namespacesOf(cs []Cluster) []string {
	seen := map[string]bool{}
	for _, c := range cs {
		seen[c.Namespace] = true
	}
	out := slices.Collect(maps.Keys(seen))
	sort.Strings(out)
	return out
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

func (s *Setup) scrapeConfig(req Request) error {
	jobs := scrapeJobs(s.Clusters, req.Namespace == "" && len(req.Clusters) == 0, s.Interval, "/etc/prometheus/cnpg-ca")
	b, err := yaml.Marshal(map[string]any{"scrape_configs": jobs})
	if err != nil {
		return err
	}
	s.Files = append(s.Files, File{Name: "prometheus-scrape-config.yaml", Content: string(b)})
	s.note("Add these jobs to prometheus.yml (or an AMP managed scraper's configuration). Prometheus needs get, list and watch on pods in the clusters' namespaces.")
	for _, c := range s.Clusters {
		if c.TLS {
			s.note("Exporter TLS is on for %s/%s: put its CA (key ca.crt of Secret %s) at /etc/prometheus/cnpg-ca/%s/ca.crt.", c.Namespace, c.Name, c.CASecret, caDirName(c))
		}
	}
	return nil
}

// RemoteWriteKind tells an OTel remote-write URL's backend apart.
func RemoteWriteKind(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fmt.Errorf("remote-write URL %q must be an http or https URL", raw)
	}
	return prom.Detect(u), nil
}

// queryURL derives the query endpoint from a remote-write endpoint.
func queryURL(raw string) string {
	raw = strings.TrimRight(raw, "/")
	for _, suffix := range []string{"/api/v1/remote_write", "/api/v1/write"} {
		if base, ok := strings.CutSuffix(raw, suffix); ok {
			return base
		}
	}
	if base, ok := strings.CutSuffix(raw, "/api/v1/push"); ok {
		return base + "/prometheus" // Grafana Mimir's default query prefix
	}
	return ""
}

var awsRegion = regexp.MustCompile(`^aps-workspaces\.([a-z0-9-]+)\.amazonaws\.com`)
