# Metrics backends: Prometheus, AKS and EKS

`cnpg-admin metrics`, the TUI's `M` screen and the web Metrics tab read
metrics from one of two places per kube context:

- **Live exporter (default).** Each instance's exporter on port 9187,
  through the Kubernetes API server's pod proxy. Nothing to install; needs
  `get` on `pods/proxy`. History lasts while cnpg-admin runs (one hour).
- **A Prometheus-compatible query API.** Prometheus (or Thanos, Mimir,
  VictoriaMetrics), Azure Monitor managed Prometheus (AKS) or Amazon Managed
  Service for Prometheus (EKS). History comes from the backend's retention
  (windows up to 31 days), and volume usage comes from kubelet volume stats.

It does not matter how the metrics got there: Prometheus scraping a
PodMonitor, the Azure Monitor metrics add-on, the AMP managed collector, or
an OpenTelemetry Collector remote-writing them. cnpg-admin only queries.

## Point cnpg-admin at a backend

For one run, for every context:

```sh
cnpg-admin metrics pg-main -n db --metrics-url http://prometheus.monitoring:9090
cnpg-admin serve --metrics-url https://prod-ws-ab12.westeurope.prometheus.monitor.azure.com
cnpg-admin tui --metrics-url https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1234abcd
```

Per context, in `~/.config/cnpg-admin/config.yaml` (or `--config`):

```yaml
metrics:
  backends:
    aks-prod:                       # kubeconfig context name
      url: https://prod-ws-ab12.westeurope.prometheus.monitor.azure.com
    arn:aws:eks:eu-west-1:123456789012:cluster/prod:
      url: https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1234abcd
    "*":                            # every other context
      url: https://prometheus.example.com
      bearerTokenFile: ~/.config/cnpg-admin/prom-token
      selector: cluster="staging"   # when one backend holds several clusters
```

The type is detected from the URL (`*.prometheus.monitor.azure.com` is
Azure, `aps-workspaces.<region>.amazonaws.com` is AWS, anything else is
Prometheus); set `type:` or `--metrics-type` to override. Secrets never go
in this file: use `bearerTokenFile` or `passwordFile` for Prometheus.

| Field | Meaning |
| --- | --- |
| `url` | Query endpoint, without `/api/v1`. |
| `type` | `prometheus`, `azure` or `aws`. Default: from the URL. |
| `bearerTokenFile`, `username`, `passwordFile` | Prometheus sign-in. |
| `region` | AWS region. Default: from the URL. |
| `namespaceLabel`, `podLabel` | Labels that hold the pod's namespace and name. Default `namespace` and `pod`. |
| `selector` | Extra matchers added to every query, such as `cluster="prod"`. |
| `timeout` | Per query, such as `30s`. Default 15s. |

### Sign-in

- **Azure Monitor managed Prometheus.** The default Azure credential chain:
  environment variables, workload identity, managed identity, `az login`.
  The identity needs the **Monitoring Data Reader** role on the Azure
  Monitor workspace. Use the workspace's *Query endpoint*.
- **Amazon Managed Service for Prometheus.** SigV4 for service `aps`, with
  the default AWS credential chain: environment, profiles and SSO
  (`AWS_PROFILE`), IRSA, EKS Pod Identity. The identity needs
  `aps:QueryMetrics` (for example the `AmazonPrometheusQueryAccess` policy).
- **Prometheus.** None, a bearer token, or basic auth.

## Labels cnpg-admin needs

Every query selects an instance by two labels: the pod's namespace and the
pod's name (`namespace` and `pod` unless you set `namespaceLabel` and
`podLabel`). Counters may carry an OpenTelemetry `_total` suffix; cnpg-admin
tries both names. Check what your pipeline stores with:

```promql
cnpg_collector_up
```

and look at the labels of the result.

## Getting CNPG metrics into each backend

`cnpg-admin monitoring setup` writes everything in this section for you,
for one cluster, a namespace or every namespace (`-A`), and
`cnpg-admin monitoring check` reports which instances the backend has:

| `--target` | Writes | Notes |
| --- | --- | --- |
| `podmonitor` | One `monitoring.coreos.com/v1` PodMonitor per cluster, named `<cluster>-metrics` | Adds the labels the only Prometheus selects PodMonitors by. |
| `azure` | One `azmonitoring.coreos.com/v1` PodMonitor per cluster, with the namespace and pod relabelings | TLS CAs must be in `ama-metrics-mtls-secret` in `kube-system`; the command prints how. |
| `otel` | Namespace, ServiceAccount, Role(s) or ClusterRole, ConfigMap and a one-replica Collector Deployment (`otel/opentelemetry-collector-contrib:0.167.0`) | `--remote-write` (Prometheus or AMP, SigV4 for AMP), `--role-arn` for IRSA, `--token-secret` for a Prometheus bearer token, `--volume-stats` for kubelet volume stats. |
| `scrape-config` | A `scrape_configs` block | For Prometheus without the operator, or an AMP managed scraper. |

Without `--target` it picks `azure` when the AKS add-on's CRD is installed,
else `podmonitor` when the Prometheus Operator's is, else `scrape-config`.
The scrape interval follows the clusters' `metricsQueriesTTL` (30s by
default). With `--apply` the objects are dry-run by the API server, then
created; a second run updates what the first wrote, and an object of the
same name that cnpg-admin did not write stops the run. Every object carries
`app.kubernetes.io/managed-by: cnpg-admin`.

For exporter TLS, the OTel Collector needs each cluster's CA certificate (only
`ca.crt`, never the CA key) copied to a Secret `cnpg-ca-<namespace>-<cluster>`
in its namespace; the command prints the `kubectl` line to do it.

The examples below show what the generated configuration looks like.

### Prometheus Operator (any cluster)

The Prometheus Operator adds `namespace` and `pod` itself:

```yaml
apiVersion: monitoring.coreos.com/v1
kind: PodMonitor
metadata:
  name: pg-main
  namespace: db
spec:
  selector:
    matchLabels:
      cnpg.io/cluster: pg-main
  podMetricsEndpoints:
    - port: metrics
```

### AKS: Azure Monitor managed Prometheus

With the metrics add-on enabled, use the same PodMonitor under the
`azmonitoring.coreos.com/v1` API group, and add the two labels explicitly:

```yaml
apiVersion: azmonitoring.coreos.com/v1
kind: PodMonitor
metadata:
  name: pg-main
  namespace: db
spec:
  selector:
    matchLabels:
      cnpg.io/cluster: pg-main
  podMetricsEndpoints:
    - port: metrics
      relabelings:
        - sourceLabels: [__meta_kubernetes_namespace]
          targetLabel: namespace
        - sourceLabels: [__meta_kubernetes_pod_name]
          targetLabel: pod
```

### EKS (or anywhere): OpenTelemetry Collector

The Collector's `prometheus` receiver scrapes every CNPG pod and the
`prometheusremotewrite` exporter sends the metrics on. For Amazon Managed
Prometheus add the `sigv4auth` extension; for Prometheus drop it and point
the endpoint at `/api/v1/write`.

```yaml
extensions:
  sigv4auth:
    region: eu-west-1

receivers:
  prometheus:
    config:
      scrape_configs:
        - job_name: cloudnative-pg
          scrape_interval: 30s
          kubernetes_sd_configs:
            - role: pod
          relabel_configs:
            - source_labels: [__meta_kubernetes_pod_label_cnpg_io_cluster]
              regex: .+
              action: keep
            - source_labels: [__meta_kubernetes_pod_container_port_name]
              regex: metrics
              action: keep
            - source_labels: [__meta_kubernetes_namespace]
              target_label: namespace
            - source_labels: [__meta_kubernetes_pod_name]
              target_label: pod

exporters:
  prometheusremotewrite:
    endpoint: https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1234abcd/api/v1/remote_write
    auth:
      authenticator: sigv4auth

service:
  extensions: [sigv4auth]
  pipelines:
    metrics:
      receivers: [prometheus]
      exporters: [prometheusremotewrite]
```

The Collector needs RBAC to list and watch pods, and an IAM role (IRSA or
Pod Identity) with `aps:RemoteWrite`. With exporter TLS on
(`.spec.monitoring.tls.enabled`), scrape with `scheme: https` and the
cluster's CA.

A scrape interval of 30s matches CNPG's metrics cache
(`.spec.monitoring.metricsQueriesTTL`, 30s by default); scraping faster
returns the same values.

For volume usage, the backend also needs kubelet volume stats
(`kubelet_volume_stats_used_bytes` and `_capacity_bytes`, with the
`persistentvolumeclaim` label). kube-prometheus-stack collects them; for
other pipelines, check with the query `kubelet_volume_stats_used_bytes`.
Without them the Volume used signal is simply left out.

## References

- [CloudNativePG monitoring](https://cloudnative-pg.io/docs/1.30/monitoring)
- [Azure Monitor: query Prometheus metrics with PromQL](https://learn.microsoft.com/en-us/azure/azure-monitor/metrics/prometheus-api-promql)
- [Azure Monitor: PodMonitor and ServiceMonitor CRDs](https://learn.microsoft.com/en-us/azure/azure-monitor/containers/prometheus-metrics-scrape-crd)
- [Amazon Managed Prometheus: query APIs](https://docs.aws.amazon.com/prometheus/latest/userguide/AMP-compatible-APIs.html)
- [AWS Distro for OpenTelemetry: SigV4 authentication](https://aws-otel.github.io/docs/sigv4)
