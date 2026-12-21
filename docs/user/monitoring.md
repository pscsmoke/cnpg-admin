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
