# Web dashboard

```sh
cnpg-admin serve                              # every context, on http://127.0.0.1:8484
cnpg-admin serve --context prod-eu,staging -n db
cnpg-admin serve --addr 127.0.0.1:9000
```

Open the link it prints (it carries a one-time token; see
[Security](#security-in-single-user-mode)). For a shared dashboard with
sign-in, your admin runs [team mode](../admin/team-mode.md) instead and you
just open its URL.

- [Layout](#layout)
- [Fleet overview](#fleet-overview)
- [Cluster page](#cluster-page)
- [Tabs](#tabs)
- [Making a change](#making-a-change)
- [New cluster](#new-cluster)
- [Audit log](#audit-log)
- [Themes, keyboard and small screens](#themes-keyboard-and-small-screens)
- [Security in single-user mode](#security-in-single-user-mode)

## Layout

A sidebar (Fleet overview, New cluster, Audit log, and who you are signed in
as), a breadcrumb, a search box that opens the command palette, and the
theme switch. Every page has its own URL, so you can bookmark or share a
cluster tab (`#/cluster/CONTEXT/NAMESPACE/NAME/TAB`).

## Fleet overview

![Fleet overview](../images/web/fleet.png)

- **Tiles**: clusters and instances, how many are healthy, which need
  attention, backup health and version check across the fleet. Click a
  tile to filter the table.
- **Unreachable contexts** are listed in a banner with the error; the rest
  of the fleet still shows.
- **Transactions per second** for the busiest primaries, sampled while the
  dashboard runs (or from your metrics backend), and **hours since last
  backup**, oldest first, with clusters that were never backed up called
  out.
- **The table**: context, cluster and namespace, health (with the
  operator's phase when it is working), ready instances, primary, last
  backup, backup grade, version check, failover readiness, and live
  metrics with a TPS sparkline. Sort by any column, filter by text, health or context, and
  choose columns. Problems sort first.

## Cluster page

![Cluster overview](../images/web/cluster-overview.png)

The header shows health and the operator's phase, and the actions:
**Back up now**, **Switch over**, **Scale**, **Restart**, **Fence**,
**Hibernate**, **Node maintenance**, **Diagnostics report** (downloads a
Markdown report) and **Delete**. Actions your RBAC does not allow are greyed out, with the
reason on hover.

The **Overview** tab has:

- Key facts: ready instances, primary, image, timeline, storage, last
  backup and backup health, earliest restorable point, PostgreSQL version,
  next certificate expiry.
- **Instances**, with role, status, timeline and IP, and per-instance
  **Promote** (switch over to it), **Restart**, **Fence** and **Destroy**.
- **Failover readiness**: synchronous replication, the failover quorum
  verdict and any diverged instances (see [Monitoring](monitoring.md#failover-readiness)).
- **Connect**: the read-write, read-only and any-instance services, the
  app credentials Secret (**Show** reveals the password, and the reveal is
  audited), and where backups go.
- **Versions and certificates**: PostgreSQL and operator support status and
  every certificate's expiry and who renews it.
- **Conditions** and **Recent events**.

A cluster with problems says so up front:

![A degraded cluster](../images/web/cluster-degraded.png)

## Tabs

### Metrics

![Metrics tab](../images/web/cluster-metrics.png)

Charts per instance for replication lag, connections, transactions per
second, WAL archiving, WAL on disk, slots, longest transaction, cache hit
ratio and more, with warning and critical thresholds drawn in, and a table
of every signal. Live metrics come from each instance's exporter (15
minutes or 1 hour of history); with a [metrics
backend](../admin/metrics-backends.md) you can look back up to 7 days.
**Send metrics to a backend** generates the PodMonitor, Azure Monitor,
OpenTelemetry Collector or scrape config to get them there, and checks
which instances the backend has.

### Backups

![Backups tab](../images/web/cluster-backups.png)

Backup health with any issues, the backup schedules (create, edit, suspend,
resume, delete), and every Backup with its method, start, duration and
result. See [Backups and restore](backups-and-restore.md).

### Databases and Roles

![Databases tab](../images/web/cluster-databases.png)

Declared databases (owner, extensions, schemas, whether the operator applied
them) and roles (login, membership, where they are declared). **New
database**, **New role**, **Drop** and **Stop managing**. See
[Databases and roles](databases-and-roles.md).

![Roles tab](../images/web/cluster-roles.png)

### Poolers

![Poolers tab](../images/web/cluster-poolers.png)

PgBouncer poolers for the cluster: type, instances, pool mode and
parameters. Create, edit, pause, resume and delete.

### Logical and FDW

![Logical tab](../images/web/cluster-logical.png)

**Logical**: publications, subscriptions and the sources (`externalClusters`)
a subscription can use, with **New publication…**, **New subscription…** and
**Drop…**. **FDW**: each Database resource's foreign data wrappers and
servers, with options and USAGE grants; **Add wrapper…**, **Add server…**,
**Edit…** and **Drop…**. See
[Logical replication and foreign data](logical-replication-and-fdw.md).

### Certificates

TLS client certificates signed by the cluster's CA, with expiry, who renews
them and the pg_hba check. **New certificate…**, **Renew…**, **Revoke…** and
**Files…** (downloads the key; audited). See
[Client certificates](databases-and-roles.md#client-certificates-passwordless-login).

### Config

![Config tab](../images/web/cluster-config.png)

PostgreSQL parameters with autocomplete and a marker on those that need a
restart, CPU and memory requests and limits, and data and WAL volume sizes.
Edit in place, then **Check** to see the diff and how each change takes
effect.

### Logs

![Logs tab](../images/web/cluster-logs.png)

An instance's PostgreSQL log, readable (errors highlighted, pgaudit records
marked), or **All instances** merged by time. Pick the number of lines,
refresh every 5 seconds, the previous run of the container, or raw JSON.

### Upgrade

![Upgrade tab](../images/web/cluster-upgrade.png)

The PostgreSQL version the cluster runs and where its image comes from, and
minor or major upgrades with their pre-checks. See [Configuration, poolers
and upgrades](configuration.md#upgrades).

### Audit

![Audit tab](../images/web/cluster-query-audit.png)

Query audit (pgaudit) settings for this cluster, turn it on or change the
classes, and the audited statements read from the instance logs, with
filters. Also the cnpg-admin changes made to this cluster. See
[Audit](audit.md).

### Restore

![Restore tab](../images/web/cluster-restore.png)

Restore into a **new** cluster: from the latest point, a time, an LSN, a
transaction ID, a named restore point or the end of a chosen backup. See
[Backups and restore](backups-and-restore.md#restore-and-point-in-time-recovery).

## Making a change

Every action opens a short form, then **Check plan**. The plan dialog
shows:

- **Dry run passed** (or the API server's exact error),
- the context, cluster and what will happen, in words,
- **API calls**: every call cnpg-admin will make,
- a **diff** for configuration changes, with how each field takes effect
  (reload, restart, rolling update, volume resize),
- **warnings**, such as downtime or lost connections,
- the **manifest** (YAML) for creates,
- for risky changes, the name to type.

| Config change | Drop a database |
| --- | --- |
| ![Config plan](../images/web/plan-config.png) | ![Drop plan](../images/web/plan-drop-database.png) |

A checked plan is valid for 10 minutes and is applied exactly as shown,
once. In team mode, only the person who made a plan can see and apply it.

## New cluster

![New cluster](../images/web/create-cluster.png)

**New cluster** in the sidebar or on the fleet page: pick the context and
namespace, a preset (`dev`, `ha`, `ha-sync`), PostgreSQL version, size,
storage and optional backups with a schedule. The options offered come from
what the context has (storage classes, object stores, snapshot classes) and
what you are allowed to do. See [Create, scale and operate
clusters](clusters.md#create-a-cluster).

## Audit log

![Audit log](../images/web/audit-log.png)

Every change and password reveal made with cnpg-admin on this machine
(from the CLI, TUI and web), with filters and **Verify chain** to check that
no record was edited or removed. Below, the Kubernetes Events cnpg-admin
wrote from every admin's machine, per context. In team mode each person
sees only their own records here; Events are shared. See [Audit](audit.md).

## Themes, keyboard and small screens

- Light, dark, or follow the system: the sun, moon and screen buttons in
  the header.
- **⌘K / Ctrl+K** opens the command palette: jump to any cluster, page or
  cluster tab by typing.

| Dark theme | Command palette | Phone |
| --- | --- | --- |
| ![Dark](../images/web/fleet-dark.png) | ![Palette](../images/web/command-palette.png) | ![Phone](../images/web/fleet-mobile.png) |

## Security in single-user mode

- It listens on `127.0.0.1` unless you pass `--addr`. If you bind another
  address, anyone who gets the link acts with your credentials.
- The link's token becomes an `HttpOnly`, `SameSite=Strict` cookie in the
  browser that opened it; no other browser can use the dashboard.
- Changes need a custom header and a same-origin `Origin`, and the `Host`
  header must be loopback (add names with `--allowed-host`, for example
  behind an SSH tunnel with a hostname).
- Each applied change and password reveal is written to the audit log and
  a line on stderr.
