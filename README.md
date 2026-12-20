# cnpg-admin

One tool to manage [CloudNativePG](https://cloudnative-pg.io/) clusters and
databases, from a CLI, a TUI and a web UI. All three sit on one shared Go
core, ship as one binary, and act as you: Kubernetes RBAC decides what you
can do.

Status: early. The CLI can list kubeconfig contexts, check what each cluster
serves, list CNPG clusters with their health, list backups, and restore a
cluster to a new one, to the latest point or a point in time. The TUI shows a
live fleet view of every CNPG cluster across your contexts and can start a
restore from it. The web UI comes next.

## Install

```sh
go install github.com/pscsmoke/cnpg-admin/cmd/cnpg-admin@latest
```

## Use

```sh
cnpg-admin context list                      # kubeconfig contexts
cnpg-admin capabilities                      # CNPG resources and Barman plugin per context
cnpg-admin cluster list                      # clusters in the context's namespace
cnpg-admin cluster list -A                   # every namespace
cnpg-admin cluster list -A --context prod,staging -o json
```

### Restore and point-in-time recovery

Restore creates a **new** cluster from a backup. It never changes the source
and refuses a name that already exists. The plan is checked by the API server
(a dry run, so CNPG's webhook sees it) and printed before anything is created,
and you type the new cluster's name to confirm (`--yes` skips that).

```sh
cnpg-admin backup list --cluster orders -n db                  # Backups, newest first

# Latest point, from the source's WAL archive
cnpg-admin cluster restore orders-restore --from orders -n db

# Point in time; check only, and save the manifest
cnpg-admin cluster restore orders-pitr --from orders \
  --target-time "2026-12-20 14:30:00+01" --dry-run -o yaml > orders-pitr.yaml

# One Backup, stop at a restore point
cnpg-admin cluster restore orders-pre-mig --backup orders-20261220 --target-name before-migration

# The source cluster is gone: read the object store directly
cnpg-admin cluster restore orders --object-store s3-store --server-name orders \
  --storage-size 50Gi --image ghcr.io/cloudnative-pg/postgresql:18.1
```

Where the data comes from is not wired to one backup target:

| Source | How it restores |
| ------ | --------------- |
| `--from` a cluster with a CNPG-I archiver plugin (Barman Cloud plugin) | `externalClusters[].plugin` with the cluster's plugin parameters and server name |
| `--from` a cluster with in-core `barmanObjectStore` | `externalClusters[].barmanObjectStore` (deprecated; removed in CNPG 1.32) |
| `--backup` taken by a plugin | the plugin archive, pinned to the Backup's backup ID |
| `--backup` of volume snapshots | `volumeSnapshots`, plus the WAL archive when there is one (needed for PITR) |
| `--backup` taken in-core | `recovery.backup` |
| `--object-store` + `--server-name` | a plugin object store (`--plugin`, default Barman Cloud) |

Targets: `--target-time`, `--target-lsn`, `--target-xid`, `--target-name`,
`--target-immediate`, with `--exclusive`, `--target-timeline` and
`--backup-id`. Only one target at a time; a time without a zone is read as
UTC, and a time before the chosen Backup ended is refused.

The new cluster copies the source's spec (override with `--instances`,
`--storage-size`, `--storage-class`, `--image`) and keeps its application
database and owner. It does not archive WAL until you pass `--archive-to
<object store>`, and then under its own name, so it never writes into the
backups it was restored from.

In the TUI, select a cluster and press `R`: pick a name, a Backup or the WAL
archive, and a target, review the checked plan, then press `y` to create.

### Fleet view (TUI)

```sh
cnpg-admin tui                               # every context, every namespace
cnpg-admin tui --context prod,staging -n db  # some contexts, one namespace
cnpg-admin tui --refresh 30s --timeout 5s    # refresh interval, per-context timeout
```

The dashboard lists every cluster with its context, health, ready instances,
primary, last backup and age, problems first. Contexts are read in parallel,
and one that can't be reached is listed under the table without hiding the
rest. Keys: `↑/↓` move, `enter` details, `R` restore, `/` filter, `p` only problems,
`s` sort (health, context, name, age), `r` refresh, `?` help, `q` quit.

`--kubeconfig`, `KUBECONFIG` and `~/.kube/config` are read the same way as
`kubectl`, so exec plugins (EKS, GKE, AKS, OIDC) work unchanged.

Health is rolled up from the Cluster status:

| Health   | Meaning |
| -------- | ------- |
| Healthy  | Operator reports a healthy cluster and every instance is ready. |
| Degraded | Some instances are not ready, or none are. |
| Working  | The operator is acting: a switchover, upgrade or new replica. |
| Unknown  | The operator has not reported status yet. |

## Develop

```sh
make test               # unit tests
make test-integration   # CLI against a real API server with the CNPG CRDs (envtest)
make lint
make build              # bin/cnpg-admin
```

Layout: `internal/core` holds all Kubernetes and CNPG logic; `internal/cli`,
`internal/tui` (and later `internal/web`) only parse input and render core
results. Interfaces never call the Kubernetes API directly.

Targets CloudNativePG 1.30 and later. CNPG types come from
[`github.com/cloudnative-pg/api`](https://pkg.go.dev/github.com/cloudnative-pg/api).

## License

Apache 2.0
