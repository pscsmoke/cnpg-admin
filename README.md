# cnpg-admin

One tool to manage [CloudNativePG](https://cloudnative-pg.io/) clusters and
databases across all your Kubernetes contexts, from a CLI, a terminal UI
and a web dashboard. All three sit on one shared Go core, ship as one
binary, and act as you: Kubernetes RBAC decides what you can do.

![Fleet overview](docs/images/web/fleet.png)

## What it does

- **Fleet view** of every CNPG cluster in every context: health, ready
  instances, primary, backups, version and certificate checks, live metrics.
  Unreachable contexts never hide the rest.
- **Day-to-day operations**: back up now, switchover, scale, rolling or
  single-instance restart, hibernate, fence, replica cluster promote and
  demote, logs, connection credentials, diagnostics reports.
- **Create clusters** from presets (`dev`, `ha`, `ha-sync`) with optional
  scheduled backups; **delete** them with a clear account of what stays.
- **Backups and restore**: schedules, backup health grading, restore to a
  new cluster to the latest point or any point in time.
- **Databases and roles** as CNPG `Database` and `DatabaseRole` resources;
  read-only **inspection** of every database (sizes, connections, unmanaged
  databases), **drift** detection and a read-only **SQL console**.
- **Configuration**: PostgreSQL parameters with restart awareness, CPU,
  memory and volume sizes; **PgBouncer poolers**; **minor and major
  upgrades**.
- **Metrics** from each instance's exporter with nothing installed, or from
  Prometheus, Azure Monitor (AKS) or Amazon Managed Prometheus (EKS), plus
  generators for PodMonitors and OpenTelemetry Collectors.
- **Audit**: a tamper-evident log of every change and password reveal, as
  Kubernetes Events too, and pgaudit query auditing.
- **Team mode**: one shared dashboard with OIDC sign-in, where every call
  impersonates the signed-in person.

Every change is a plan: built by the core, checked by the API server in a
dry run (with CNPG's webhooks), shown in full, confirmed, and applied
exactly as shown.

| Cluster page | Terminal UI |
| --- | --- |
| ![Cluster page](docs/images/web/cluster-overview.png) | ![TUI](docs/images/tui/tui-fleet.png) |

## Install

```sh
go install github.com/pscsmoke/cnpg-admin/cmd/cnpg-admin@latest
```

Requires CloudNativePG 1.30 or later in your clusters. Nothing is installed
in them.

## Quick start

```sh
cnpg-admin cluster list -A --context prod,staging   # the fleet, in a table
cnpg-admin tui                                      # terminal dashboard of every context
cnpg-admin serve                                    # web dashboard on http://127.0.0.1:8484
```

No cluster handy? `make build demo` starts a seeded fake fleet to try it
on; see [Development](docs/development.md#the-demo-environment).

## Documentation

- **Users**: [Getting started](docs/user/README.md) ·
  [Web dashboard](docs/user/web.md) · [TUI](docs/user/tui.md) ·
  [CLI](docs/user/cli.md) · [Clusters](docs/user/clusters.md) ·
  [Backups and restore](docs/user/backups-and-restore.md) ·
  [Databases and roles](docs/user/databases-and-roles.md) ·
  [Configuration and upgrades](docs/user/configuration.md) ·
  [Health and metrics](docs/user/monitoring.md) · [Audit](docs/user/audit.md) ·
  [CLI reference](docs/reference/cli.md)
- **Admins**: [Installation](docs/admin/installation.md) ·
  [Permissions](docs/admin/permissions.md) · [Team mode](docs/admin/team-mode.md) ·
  [Configuration](docs/admin/configuration.md) ·
  [Metrics backends](docs/admin/metrics-backends.md) ·
  [Audit logging](docs/admin/audit.md) · [Security](docs/admin/security.md) ·
  [Troubleshooting](docs/admin/troubleshooting.md)
- **Contributors**: [Architecture](docs/architecture.md) ·
  [Development](docs/development.md)

Start at [docs/README.md](docs/README.md) for the full index.

## Develop

```sh
make test               # unit tests
make test-integration   # CLI against a real API server with the CNPG CRDs (envtest)
make test-e2e           # CLI against kind + the real CNPG operator
make lint
make build              # bin/cnpg-admin
make web                # rebuild the web frontend (needs Node.js 22+)
make docs               # regenerate the CLI reference
```

See [Development](docs/development.md).

## License

Apache 2.0
