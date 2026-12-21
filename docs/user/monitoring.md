# Health, metrics, logs and reports

- [Versions and certificates](#versions-and-certificates)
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
cnpg-admin backup health  -A --context prod-eu,prod-us --fail-on critical
cnpg-admin metrics        -A --context prod-eu,prod-us --fail-on critical
cnpg-admin monitoring check -A                 # every instance has metrics in the backend
```
