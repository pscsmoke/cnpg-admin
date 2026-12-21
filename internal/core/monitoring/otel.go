package monitoring

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"sigs.k8s.io/yaml"
)

const (
	saDir    = "/var/run/secrets/kubernetes.io/serviceaccount"
	caDir    = "/etc/cnpg-ca"
	tokenDir = "/var/run/secrets/remote-write"
)

// collector writes an OpenTelemetry Collector that scrapes the clusters
// with the prometheus receiver and remote-writes the metrics.
func (s *Setup) collector(req Request) error {
	if req.RemoteWrite == "" {
		return errors.New("the otel target needs a remote-write URL, such as https://aps-workspaces.<region>.amazonaws.com/workspaces/<id>/api/v1/remote_write or http://prometheus.monitoring:9090/api/v1/write")
	}
	kind, err := RemoteWriteKind(req.RemoteWrite)
	if err != nil {
		return err
	}
	ns := req.CollectorNamespace
	if ns == "" {
		ns = DefaultCollectorNamespace
	}
	image := req.Image
	if image == "" {
		image = DefaultCollectorImage
	}
	all := req.Namespace == "" && len(req.Clusters) == 0

	extensions := map[string]any{"health_check": map[string]any{"endpoint": "0.0.0.0:13133"}}
	exporter := map[string]any{"endpoint": req.RemoteWrite}
	var volumes, mounts []any
	switch kind {
	case "azure":
		return errors.New("Azure Monitor accepts remote write only through its own authenticating sidecar; use the azure target with the AKS metrics add-on instead")
	case "aws":
		region := req.Region
		if region == "" {
			if m := awsRegion.FindStringSubmatch(hostOf(req.RemoteWrite)); m != nil {
				region = m[1]
			}
		}
		if region == "" {
			return errors.New("set the AWS region for the remote-write URL")
		}
		extensions["sigv4auth"] = map[string]any{"region": region, "service": "aps"}
		exporter["auth"] = map[string]any{"authenticator": "sigv4auth"}
		if req.TokenSecret != "" {
			return errors.New("a token Secret is for Prometheus remote write; Amazon Managed Prometheus signs requests with the AWS identity")
		}
		if req.RoleARN == "" {
			s.note("The Collector signs with its AWS identity: give the ServiceAccount %s/%s an IAM role with aps:RemoteWrite, through IRSA (--role-arn) or an EKS Pod Identity association.", ns, collectorName)
		}
	default:
		if req.TokenSecret != "" {
			extensions["bearertokenauth"] = map[string]any{"filename": tokenDir + "/token"}
			exporter["auth"] = map[string]any{"authenticator": "bearertokenauth"}
			volumes = append(volumes, map[string]any{"name": "remote-write-token", "secret": map[string]any{"secretName": req.TokenSecret}})
			mounts = append(mounts, map[string]any{"name": "remote-write-token", "mountPath": tokenDir, "readOnly": true})
			s.note("Create the Secret %s/%s with the bearer token under the key token before the Collector starts.", ns, req.TokenSecret)
		}
		if !strings.HasSuffix(strings.TrimRight(req.RemoteWrite, "/"), "/write") && !strings.HasSuffix(strings.TrimRight(req.RemoteWrite, "/"), "/push") {
			s.note("Prometheus receives remote write on /api/v1/write, and only with --web.enable-remote-write-receiver.")
		}
	}

	jobs := scrapeJobs(s.Clusters, all, s.Interval, caDir)
	for i, c := range s.Clusters {
		if !c.TLS {
			continue
		}
		secret := "cnpg-ca-" + caDirName(c)
		vol := fmt.Sprintf("cnpg-ca-%d", i)
		volumes = append(volumes, map[string]any{"name": vol, "secret": map[string]any{"secretName": secret, "optional": true}})
		mounts = append(mounts, map[string]any{"name": vol, "mountPath": caDir + "/" + caDirName(c), "readOnly": true})
		s.note("Exporter TLS is on for %s/%s. Copy only its CA certificate to the Collector's namespace: kubectl create secret generic %s -n %s --from-literal=ca.crt=\"$(kubectl get secret -n %s %s -o jsonpath='{.data.ca\\.crt}' | base64 -d)\"",
			c.Namespace, c.Name, secret, ns, c.Namespace, c.CASecret)
	}
	if req.VolumeStats {
		jobs = append(jobs, kubeletJob(s.Clusters, all, s.Interval))
	} else {
		s.note("Volume usage needs kubelet volume stats in the backend. If nothing else collects them, add --volume-stats (needs get on nodes/proxy).")
	}

	extNames := []any{"health_check"}
	for _, n := range []string{"sigv4auth", "bearertokenauth"} {
		if _, ok := extensions[n]; ok {
			extNames = append(extNames, n)
		}
	}
	cfg := map[string]any{
		"extensions": extensions,
		"receivers":  map[string]any{"prometheus": map[string]any{"config": map[string]any{"scrape_configs": jobs}}},
		"processors": map[string]any{
			"memory_limiter": map[string]any{"check_interval": "1s", "limit_percentage": 80, "spike_limit_percentage": 25},
			"batch":          map[string]any{},
		},
		"exporters": map[string]any{"prometheusremotewrite": exporter},
		"service": map[string]any{
			"extensions": extNames,
			"pipelines": map[string]any{"metrics": map[string]any{
				"receivers":  []any{"prometheus"},
				"processors": []any{"memory_limiter", "batch"},
				"exporters":  []any{"prometheusremotewrite"},
			}},
		},
	}
	b, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	// The Collector expands ${...} and $VAR in its config: escape the
	// relabel replacements' $1.
	conf := strings.ReplaceAll(string(b), "$1", "$$1")
	sum := sha256.Sum256([]byte(conf))

	lbl := func() map[string]any { return labels(req, map[string]string{"app.kubernetes.io/name": collectorName}) }
	meta := func() map[string]any { return map[string]any{"labels": lbl()} }

	s.Objects = append(s.Objects, object("v1", "Namespace", "", ns, meta(), nil))
	saMeta := meta()
	if req.RoleARN != "" {
		saMeta["annotations"] = map[string]any{"eks.amazonaws.com/role-arn": req.RoleARN}
	}
	s.Objects = append(s.Objects, object("v1", "ServiceAccount", ns, collectorName, saMeta, nil))

	podRules := []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}, "verbs": []any{"get", "list", "watch"}}}
	subject := []any{map[string]any{"kind": "ServiceAccount", "name": collectorName, "namespace": ns}}
	roleRef := func(kind, name string) map[string]any {
		return map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": kind, "name": name}
	}
	if all {
		s.Objects = append(s.Objects,
			object("rbac.authorization.k8s.io/v1", "ClusterRole", "", collectorName, meta(), map[string]any{"rules": podRules}),
			object("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", collectorName, meta(), map[string]any{"roleRef": roleRef("ClusterRole", collectorName), "subjects": subject}))
	} else {
		for _, n := range namespacesOf(s.Clusters) {
			s.Objects = append(s.Objects,
				object("rbac.authorization.k8s.io/v1", "Role", n, collectorName, meta(), map[string]any{"rules": podRules}),
				object("rbac.authorization.k8s.io/v1", "RoleBinding", n, collectorName, meta(), map[string]any{"roleRef": roleRef("Role", collectorName), "subjects": subject}))
		}
	}
	if req.VolumeStats {
		name := collectorName + "-kubelet"
		rules := []any{
			map[string]any{"apiGroups": []any{""}, "resources": []any{"nodes"}, "verbs": []any{"get", "list", "watch"}},
			map[string]any{"apiGroups": []any{""}, "resources": []any{"nodes/proxy"}, "verbs": []any{"get"}},
		}
		s.Objects = append(s.Objects,
			object("rbac.authorization.k8s.io/v1", "ClusterRole", "", name, meta(), map[string]any{"rules": rules}),
			object("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", name, meta(), map[string]any{"roleRef": roleRef("ClusterRole", name), "subjects": subject}))
		s.note("--volume-stats grants the Collector get on nodes/proxy, which reaches every kubelet's API. Leave it off if kube-prometheus-stack or the cloud's agent already collects kubelet metrics.")
	}
	s.Objects = append(s.Objects, object("v1", "ConfigMap", ns, collectorName, meta(), map[string]any{"data": map[string]any{"config.yaml": conf}}))

	volumes = append([]any{map[string]any{"name": "config", "configMap": map[string]any{"name": collectorName}}}, volumes...)
	mounts = append([]any{map[string]any{"name": "config", "mountPath": "/conf", "readOnly": true}}, mounts...)
	probe := func(delay int) map[string]any {
		return map[string]any{"httpGet": map[string]any{"path": "/", "port": 13133}, "initialDelaySeconds": delay, "periodSeconds": 10}
	}
	selector := map[string]any{"app.kubernetes.io/name": collectorName}
	podLabels := lbl()
	s.Objects = append(s.Objects, object("apps/v1", "Deployment", ns, collectorName, meta(), map[string]any{"spec": map[string]any{
		// One replica: a second would scrape every target again.
		"replicas": 1,
		"selector": map[string]any{"matchLabels": selector},
		"template": map[string]any{
			"metadata": map[string]any{
				"labels":      podLabels,
				"annotations": map[string]any{"cnpg-admin/config-sha256": hex.EncodeToString(sum[:])[:16]},
			},
			"spec": map[string]any{
				"serviceAccountName": collectorName,
				"securityContext": map[string]any{
					"runAsNonRoot":   true,
					"runAsUser":      10001,
					"seccompProfile": map[string]any{"type": "RuntimeDefault"},
				},
				"containers": []any{map[string]any{
					"name":  "otel-collector",
					"image": image,
					"args":  []any{"--config=/conf/config.yaml"},
					"ports": []any{map[string]any{"name": "health", "containerPort": 13133}},
					"resources": map[string]any{
						"requests": map[string]any{"cpu": "100m", "memory": "256Mi"},
						"limits":   map[string]any{"memory": "512Mi"},
					},
					"livenessProbe":  probe(10),
					"readinessProbe": probe(5),
					"securityContext": map[string]any{
						"allowPrivilegeEscalation": false,
						"readOnlyRootFilesystem":   true,
						"capabilities":             map[string]any{"drop": []any{"ALL"}},
					},
					"volumeMounts": mounts,
				}},
				"volumes": volumes,
			},
		},
	}}))

	s.Files = append(s.Files, File{Name: "otel-collector-config.yaml", Content: conf})
	if q := queryURL(req.RemoteWrite); q != "" {
		s.QueryURL = q
	}
	return nil
}

// kubeletJob scrapes kubelet volume stats through the API server's node
// proxy, keeping only the two series cnpg-admin reads.
func kubeletJob(clusters []Cluster, all bool, interval string) map[string]any {
	keep := []any{map[string]any{"source_labels": []any{"__name__"}, "regex": "kubelet_volume_stats_(used|capacity)_bytes", "action": "keep"}}
	if !all {
		nss := namespacesOf(clusters)
		for i, n := range nss {
			nss[i] = regexp.QuoteMeta(n)
		}
		keep = append(keep, map[string]any{"source_labels": []any{"namespace"}, "regex": strings.Join(nss, "|"), "action": "keep"})
	}
	return map[string]any{
		"job_name":              "kubelet-volume-stats",
		"scrape_interval":       interval,
		"scheme":                "https",
		"tls_config":            map[string]any{"ca_file": saDir + "/ca.crt"},
		"authorization":         map[string]any{"credentials_file": saDir + "/token"},
		"kubernetes_sd_configs": []any{map[string]any{"role": "node"}},
		"relabel_configs": []any{
			map[string]any{"target_label": "__address__", "replacement": "kubernetes.default.svc:443"},
			map[string]any{"source_labels": []any{"__meta_kubernetes_node_name"}, "regex": "(.+)", "target_label": "__metrics_path__", "replacement": "/api/v1/nodes/$1/proxy/metrics"},
		},
		"metric_relabel_configs": keep,
	}
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
