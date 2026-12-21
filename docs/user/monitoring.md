# Health, metrics, logs and reports

- [Versions and certificates](#versions-and-certificates)
- [Failover readiness](#failover-readiness)
- [Live metrics](#live-metrics)
- [Logs](#logs)
- [Diagnostics report](#diagnostics-report)
- [Using cnpg-admin from monitoring](#using-cnpg-admin-from-monitoring)

## Versions and certificates

```sh
cnpg-admin cluster check -A                                # one line per cluster
cnpg-admin cluster check orders -n db                      # full report for one cluster
cnpg-admin cluster check -A --context prod --fail-on critical   # exit 3, for monitoring
```

`check` grades:

- **PostgreSQL**: past end of life is critical; end of life within 90 days
  or a patch release behind is a warning.
- **The CloudNativePG operator**, found by its Deployment (or the version
  it stamps on instance pods when you cannot list Deployments), and the
  CNPG-I plugins a cluster loads, the same way.
- **TLS certificates**, from `status.certificates.expirations`. The
  operator renews the ones it made 7 days ahead, so one inside that window
  is a warning (renewal is overdue: check the operator log). Certificates
  you provide warn at 30 days and are critical at 7.

Release dates are a table built into cnpg-admin, dated in
`internal/core/support/eol.go`; a version newer than the table shows as
unknown. The fleet views (CLI `check`, the TUI's CHECK column, the web
Check column and Version check tile) use the same grades, and the cluster
page has a **Versions and certificates** card.

## Failover readiness

```sh
cnpg-admin cluster replication -A                          # every cluster: sync mode, quorum verdict, diverged instances
cnpg-admin cluster replication orders -n db                # one cluster: R, W, N, each standby and why it does or doesn't count
cnpg-admin cluster replication -A --fail-on critical       # exit 3 when automatic failover is blocked
```

Two things decide whether a standby can take over:

- A **diverged instance** (CloudNativePG 1.31+, `status.divergedInstances`)
  replayed WAL past the point where the primary's timeline forked from its
  own. The operator fences it and never promotes it; rebuild it with
  [`cluster destroy`](clusters.md#destroy-an-instance).
- The **failover quorum** (`spec.postgresql.synchronous.failoverQuorum:
  true`) lets the operator promote only when R + W > N: N potentially
  synchronous standbys, W that each commit waits for, R of the N that could
  be promoted now. cnpg-admin reads N and W from the cluster's
  `FailoverQuorum` object and works out R from the instance states the
  operator reports (healthy, not diverged, not fenced, a member).

A blocked failover (or no instance that can be promoted) is critical, a
diverged instance a warning, and either makes a healthy cluster
**Degraded**. The TUI shows it in the details pane, the web dashboard in a
**Failover** column on the fleet page and a **Failover readiness** card on
the cluster overview, and the diagnostics report has a Replication section.

## Live metrics

```sh
cnpg-admin metrics pg-main -n db             # every signal, per instance
cnpg-admin metrics pg-main -n db --watch     # redraw every 15s, with rates
cnpg-admin metrics -A --fail-on critical     # one line per cluster; exit 3 on critical
```

![Metrics tab](../images/web/cluster-metrics.png)

By default cnpg-admin reads each instance's built-in exporter (port 9187)
through the Kubernetes API server's pod proxy, so nothing needs installing;
it needs `get` on `pods/proxy`. It grades:

| Signal | Warning / critical |
| ------ | ------------------ |
| Postgres up | critical when down |
| Replication lag (seconds, on replicas) | 30s / 5m |
| Replay lag (bytes, from the primary) | 1 GiB / 4 GiB |
| Connections used (of `max_connections`) | 80% / 95% |
| WAL archiving failing | critical |
| WAL waiting to archive | 10 / 100 segments |
| WAL held by inactive slots | 1 GiB / 10 GiB |
| Longest transaction | 5m / 1h |
| Transaction ID age | 1.0B / 1.5B |
| Cache hit ratio | below 95% |
| Deadlocks | any |
| Requested checkpoints | over 50% |
| Volume used (with a backend) | 80% / 90% |

Also shown, as trends: connections, transactions per second, WAL on disk,
database size, temp file writes. Rates need two readings at least the
exporter's cache TTL apart (30s by default). History is kept in memory for
an hour while cnpg-admin runs.

For longer history and volume usage, point cnpg-admin at Prometheus, Azure
Monitor managed Prometheus (AKS) or Amazon Managed Prometheus (EKS); see
[Metrics backends](../admin/metrics-backends.md). `cnpg-admin monitoring
setup` writes what gets the metrics there.

- **TUI:** `M`. **Web:** the **Metrics** tab, and a Live metrics column
  with a TPS sparkline on the fleet page.

## Capacity forecast

`cluster forecast` draws a straight line through each instance's volume use
over a window (default 7 days) and says when each volume reaches 100%. It
also shows the database size and WAL on disk with their growth per day and
where they will be in 30 and 90 days.

```sh
cnpg-admin cluster forecast pg-main -n db --metrics-source prometheus --prometheus-url http://prometheus:9090
cnpg-admin cluster forecast pg-main --window 30d --fail-on warning   # exit 3 when under 30 days
```

Under 14 days is critical, under 30 a warning. A line that fits the history
poorly (R² under 0.5) is flagged as rough. Growing WAL usually means archiving
is failing or an inactive replication slot is holding WAL back. The forecast
needs history from a metrics backend (Prometheus, Azure Monitor or Amazon
Managed Prometheus, see [Metrics backends](../admin/metrics-backends.md)),
with at least 6 hours of it. The live exporter keeps none. Volume use comes
from the kubelet's `kubelet_volume_stats_*` metrics.

Web: the **Capacity forecast** card on the Metrics tab.

## Alerts

cnpg-admin writes Prometheus alert rules for your clusters and shows the
alerts that fire next to each cluster.

| Alert | Severity | Fires when |
|-------|----------|------------|
| `CNPGInstanceDown` | critical | the exporter reports PostgreSQL down for 2 minutes |
| `CNPGNoStandbyStreaming` | critical | a cluster with standbys has none streaming for 5 minutes |
| `CNPGReplicationLagHigh` | warning | replay lag over 5 minutes, for 5 minutes |
| `CNPGWALArchivingStuck` | critical | more than 10 WAL segments wait to be archived, for 10 minutes |
| `CNPGWALArchivingFailing` | warning | the last archive attempt failed and none succeeded since |
| `CNPGBackupTooOld` | warning | the last backup is over 26 hours old |
| `CNPGVolumeAlmostFull` / `CNPGVolumeFull` | warning / critical | a data, WAL or tablespace volume is over 85% / 95% full |
| `CNPGConnectionsNearMax` | warning | over 90% of `max_connections` in use |
| `CNPGLongTransaction` | warning | a transaction has run for over an hour |
| `CNPGInactiveSlotHoldsWAL` | warning | an inactive replication slot holds over 1 GiB of WAL |
| `CNPGXIDWraparoundRisk` | warning | transaction ID age over 1 billion |

Each rule matches only the clusters it was written for (namespace and
instance pod names), and every alert has the labels `namespace`,
`cnpg_cluster`, `severity` and `source=cnpg-admin`, plus a
`cnpg_admin_check` annotation with the command that looks into it.

```sh
# Print PrometheusRule objects (one per namespace) for the Prometheus Operator
cnpg-admin alerts rules -n db

# Create or update them; the objects get the labels your Prometheus selects rules by
cnpg-admin alerts rules -A --apply --alert-label team=dba

# A plain rules file, for Prometheus without the operator or Amazon Managed Prometheus
cnpg-admin alerts rules -A --format rules > cnpg-rules.yaml
aws amp create-rule-groups-namespace --workspace-id ws-... --name cnpg \
  --data fileb://cnpg-rules.yaml

# Only some alerts
cnpg-admin alerts rules -n db --only CNPGVolumeFull,CNPGInstanceDown
```

The rules expect the `namespace` and `pod` labels that a PodMonitor or
`cnpg-admin monitoring setup` adds. Write them again after creating clusters
or changing instance counts: they name the clusters. Azure Monitor managed
Prometheus takes rule groups as Azure resources: convert the rules file with
Azure's `az-prom-rules-converter`.

The backup age rule uses `cnpg_collector_last_available_backup_timestamp`.
With the Barman Cloud plugin, check that metric is filled; `cnpg-admin backup
health` reads the cluster status and works either way.

### Firing alerts

```sh
cnpg-admin alerts list -A --metrics-url http://prometheus.monitoring:9090
cnpg-admin alerts list -n db --fail-on critical    # exit 3 if a critical alert fires
```

`alerts list` reads the `ALERTS` series of cnpg-admin's rules and of
CloudNativePG's own sample rules (`CNPG…`) from the metrics backend, with
how long each has fired and the command to look into it. It needs a backend
whose rule evaluator writes `ALERTS` (Prometheus, or Amazon Managed
Prometheus with its ruler); the live exporters do not evaluate rules.

In the web dashboard the fleet table has an **Alerts** column (firing count,
critical in red, the alerts in its tooltip) and each cluster's Overview tab
has an **Alerts** card. In team mode a person sees the alerts of namespaces
where they may read metrics (`get pods/proxy`).

### Notifications

Alertmanager sends the notifications. Route on the labels the rules set,
for example with an `AlertmanagerConfig` next to the clusters:

```yaml
apiVersion: monitoring.coreos.com/v1alpha1
kind: AlertmanagerConfig
metadata:
  name: cnpg
  namespace: db
spec:
  route:
    matchers:
      - name: source
        value: cnpg-admin
    groupBy: [namespace, cnpg_cluster, alertname]
    receiver: dba-slack
    routes:
      - matchers: [{ name: severity, value: critical }]
        receiver: dba-pager
  receivers:
    - name: dba-slack
      slackConfigs:
        - apiURL: { name: slack-webhook, key: url }
          channel: "#databases"
          title: '{{ .CommonAnnotations.summary }}'
          text: '{{ range .Alerts }}{{ .Annotations.description }} Look into it: {{ .Annotations.cnpg_admin_check }}{{ "\n" }}{{ end }}'
    - name: dba-pager
      pagerdutyConfigs:
        - routingKey: { name: pagerduty, key: routing-key }
```

`--alert-label team=dba` on `alerts rules` adds your own routing label to
every alert.

## Logs

```sh
cnpg-admin cluster logs orders -n db                       # the primary's log, readable
cnpg-admin cluster logs orders --instance orders-2 -f      # one instance, follow
cnpg-admin cluster logs orders -a --since 10m              # every instance, merged by time
cnpg-admin cluster logs orders --raw                       # CNPG's JSON lines as they are
```

CNPG writes JSON log lines; cnpg-admin shows the PostgreSQL record
readably (time, severity, user@database, message, query), marks pgaudit
records, and strips terminal control characters so a crafted log line
cannot repaint your terminal. Needs `get` on `pods/log`.

- **TUI:** `O` then `l` (`tab` next instance, `a` all instances, `f`
  follow). **Web:** the **Logs** tab.

![Logs tab](../images/web/cluster-logs.png)

## Log export (OpenTelemetry)

From CloudNativePG 1.31 the instance manager and PgBouncer can send their
logs to an OpenTelemetry collector over OTLP, configured with the standard
`OTEL_*` environment variables. cnpg-admin sets them for you:

```sh
cnpg-admin cluster otel show orders -n db
cnpg-admin cluster otel set orders --endpoint https://otel.obs.svc:4317 --protocol grpc \
    --headers-secret otel-auth --ca-secret otel-ca -n db
cnpg-admin cluster otel off orders -n db
cnpg-admin pooler otel set orders-pooler-rw --endpoint http://otel.obs.svc:4318 -n db
```

- On a Cluster it writes `spec.env`; headers come from a Secret (`envFrom`)
  and the CA from a Secret projected to `/projected/otel/ca.crt`. On a
  Pooler it writes the PgBouncer container in the pod template.
- Changing `spec.env` is a rolling update of the instances; the plan says so.
- The export carries the same records as standard output, including
  pgaudit statements, so send them only to a collector you trust.
- The plan warns when the operator is older than 1.31 or a named Secret is
  missing.

- **Web:** the **Log export** card on the **Logs** tab.

## Diagnostics report

```sh
cnpg-admin cluster report orders -n db > orders.md          # Markdown
cnpg-admin cluster report orders -n db -o json              # everything, as JSON
cnpg-admin cluster report orders -n db --no-logs --file orders.md
```

The report gathers status, conditions, versions, certificates, backup
health, pods (restarts, last termination), volumes, events, the spec and the
recent log of every instance: what you would attach to a support ticket. It
never reads a Secret. Logs can hold SQL with data, so `--no-logs` leaves
them out.

- **TUI:** `O` then `D` writes it to the current directory.
- **Web:** **Diagnostics report** on the cluster page downloads it.

## Using cnpg-admin from monitoring

The checks exit with status 3 when they find a problem at or above
`--fail-on`, so they drop into cron, CI or a Nagios-style check:

```sh
cnpg-admin cluster check  -A --context prod-eu,prod-us --fail-on critical
cnpg-admin cluster replication -A --context prod-eu,prod-us --fail-on critical
cnpg-admin backup health  -A --context prod-eu,prod-us --fail-on critical
cnpg-admin metrics        -A --context prod-eu,prod-us --fail-on critical
cnpg-admin monitoring check -A                 # every instance has metrics in the backend
```
