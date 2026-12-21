# Installation

cnpg-admin is one static Go binary. It needs nothing installed in your
Kubernetes clusters: no operator, no CRDs of its own, no agent.

- [Requirements](#requirements)
- [Install the binary](#install-the-binary)
- [Build from source](#build-from-source)
- [Container image](#container-image)
- [Ways to run it](#ways-to-run-it)
- [Upgrading cnpg-admin](#upgrading-cnpg-admin)
- [Uninstalling](#uninstalling)

## Requirements

| What | Version |
| ---- | ------- |
| CloudNativePG operator | 1.30 or later (1.31 for operator-generated role passwords). Older operators are listed, but changes they cannot take are refused with the version needed. |
| PostgreSQL | 13 to 19 (the configuration tables cover these). |
| Kubernetes | Any version CloudNativePG 1.30+ supports. CI tests against kube-apiserver 1.37 (envtest). |
| Optional: Barman Cloud plugin | For plugin-based backups and restores from an `ObjectStore`. |
| Optional: volume snapshots | A CSI driver with a `VolumeSnapshotClass`, for snapshot backups. |
| Optional: metrics backend | Prometheus, Azure Monitor managed Prometheus or Amazon Managed Prometheus, for history beyond an hour. See [Metrics backends](metrics-backends.md). |
| Building from source | Go (the version in `go.mod`). Node.js 22+ only to change the web frontend. |

Operating systems: Linux, macOS and Windows (anything Go targets); the TUI
needs a terminal with 256 colours or true colour.

## Install the binary

```sh
go install github.com/pscsmoke/cnpg-admin/cmd/cnpg-admin@latest
cnpg-admin version
```

Or download a binary from a [release](https://github.com/pscsmoke/cnpg-admin/releases)
(Linux, macOS and Windows, amd64 and arm64) and check it. With the GitHub
CLI:

```sh
gh release download v0.1.0 -R pscsmoke/cnpg-admin -p '*-linux-amd64' -p SHA256SUMS
sha256sum --check --ignore-missing SHA256SUMS
install -m 755 cnpg-admin-v0.1.0-linux-amd64 ~/.local/bin/cnpg-admin
```

The web frontend is embedded in the binary, so this one file gives you the
CLI, the TUI and the web dashboard.

## Build from source

```sh
git clone https://github.com/pscsmoke/cnpg-admin
cd cnpg-admin
make build            # bin/cnpg-admin, with the version from git describe
```

The committed `internal/web/dist` is the built frontend, so Node.js is not
needed. See [Development](../development.md) to work on it.

## Container image

The repository's `Dockerfile` builds a small, non-root, distroless image,
used for [team mode](team-mode.md):

```sh
docker build -t registry.example.com/cnpg-admin:v0.1.0 --build-arg VERSION=v0.1.0 .
docker push registry.example.com/cnpg-admin:v0.1.0
```

The image's entrypoint is `cnpg-admin`; pass the subcommand as arguments
(`serve --auth oidc ...`). It runs as UID 65532 and works with a read-only
root filesystem as long as `--audit-log` points at a writable volume.

## Ways to run it

| Mode | Who | Credentials | Guide |
| ---- | --- | ----------- | ----- |
| CLI and TUI on a workstation | Each admin | Their own kubeconfig | [User guide](../user/README.md) |
| Web dashboard, single user | Each admin, on their machine | Their own kubeconfig; listens on `127.0.0.1` | [Web dashboard](../user/web.md) |
| Web dashboard, team mode | A team, one shared URL | People sign in with OIDC; the server impersonates them | [Team mode](team-mode.md) |
| In CI or cron | Automation | A service account kubeconfig with the RBAC it needs | [CLI](../user/cli.md#scripting-and-ci-recipes) |

In every mode, Kubernetes RBAC decides what can be done: see
[Permissions](permissions.md).

## Upgrading cnpg-admin

Replace the binary (or the image tag). There is no state to migrate: the
audit log format is append-only JSON lines and stays readable by newer
versions, and the settings file is optional.

The end-of-life table for PostgreSQL and the operator is built into each
release (`internal/core/support/eol.go`, dated). Upgrade cnpg-admin
periodically so the version checks know about new releases; a version newer
than the table is shown as "unknown", not as a problem.

## Uninstalling

Delete the binary. Optionally remove `~/.config/cnpg-admin/` (settings) and
`~/.local/state/cnpg-admin/` (the audit log; keep it if you need the
record). For team mode, delete the `cnpg-admin` namespace and the
`cnpg-admin-impersonator` ClusterRole and ClusterRoleBinding.

Everything cnpg-admin created in your clusters is ordinary CNPG and
Kubernetes resources (Clusters, Databases, Backups, ...) and stays; the
Events it wrote expire on their own.
