# cnpg-admin documentation

cnpg-admin manages [CloudNativePG](https://cloudnative-pg.io/) clusters and
databases across all your Kubernetes contexts, from a CLI, a terminal UI
(TUI) and a web dashboard. All three are one binary on one shared core, and
they act as you: Kubernetes RBAC decides what you can do.

![Fleet overview in the web dashboard](images/web/fleet.png)

## For users

People who look after PostgreSQL clusters day to day.

- [Getting started](user/README.md): install, first run, how health and plans work
- [Web dashboard](user/web.md): a tour with screenshots
- [Terminal UI](user/tui.md): screens and every key
- [CLI](user/cli.md): conventions, output formats, exit codes, scripting
- Task guides
  - [Create, scale and operate clusters](user/clusters.md): create, switchover, scale, restart, hibernate, fence, create and promote replica clusters, delete
  - [Backups and restore](user/backups-and-restore.md): on-demand and scheduled backups, backup health, restore and point-in-time recovery
  - [Databases and roles](user/databases-and-roles.md): databases, roles, read-only inspection, sessions and locks, top statements
  - [Logical replication and foreign data](user/logical-replication-and-fdw.md): publications, subscriptions, FDWs, foreign servers
  - [Configuration, poolers and upgrades](user/configuration.md): PostgreSQL parameters, resources, volumes, extensions from images, PgBouncer and pooler stats, minor and major upgrades
  - [Health, metrics, logs and reports](user/monitoring.md): version and certificate checks, live metrics, alert rules and firing alerts, logs, log export, diagnostics reports
  - [Database maintenance](user/maintenance.md): VACUUM, ANALYZE and REINDEX as Jobs, now or on a schedule
  - [Benchmarks](user/benchmarks.md): pgbench and fio as Jobs
  - [Audit](user/audit.md): what cnpg-admin changed, and statements inside PostgreSQL
- [CLI reference](reference/cli.md): every command and flag (generated)

## For admins

People who install cnpg-admin, run it for a team, and decide who can do what.

- [Installation](admin/installation.md): binary, container image, requirements
- [CloudNativePG operator](admin/operator.md): install and upgrade manifests, operator status
- [Permissions (RBAC)](admin/permissions.md): what each feature needs, example roles
- [Team mode](admin/team-mode.md): one shared dashboard with SSO (OIDC) and impersonation
- [Configuration](admin/configuration.md): settings file, flags and environment variables
- [HTTP API](admin/api.md): the versioned `/api/v1` for automation, authentication, the plan and apply flow, OpenAPI document
- [Headlamp plugin](admin/headlamp.md): CloudNativePG clusters, backups and poolers inside Headlamp, with links into cnpg-admin
- [Metrics backends](admin/metrics-backends.md): Prometheus, Azure Monitor (AKS), Amazon Managed Prometheus (EKS), OpenTelemetry
- [Audit logging](admin/audit.md): the admin audit trail, Events, pgaudit, retention
- [Security](admin/security.md): the security model, hardening checklist, known limitations
- [Troubleshooting](admin/troubleshooting.md)

## For contributors

- [Architecture](architecture.md): how it fits together, with diagrams
- [Development](development.md): build, test, the demo environment, screenshots and docs
