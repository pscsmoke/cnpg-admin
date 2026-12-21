# Backups and restore

- [Back up now](#back-up-now)
- [Scheduled backups](#scheduled-backups)
- [Backup health](#backup-health)
- [List backups](#list-backups)
- [Restore and point-in-time recovery](#restore-and-point-in-time-recovery)

cnpg-admin works with the backups CNPG already knows about: the Barman Cloud
plugin (CNPG-I) archiving to an object store, volume snapshots, and the
older in-core Barman Cloud (`spec.backup.barmanObjectStore`, deprecated and
removed in CNPG 1.32). It never copies data itself; it creates `Backup`,
`ScheduledBackup` and `Cluster` resources and the operator does the work.

![Backups tab](../images/web/cluster-backups.png)

## Back up now

```sh
cnpg-admin backup create orders -n db                      # method from the cluster's setup
cnpg-admin backup create orders --method volumeSnapshot --offline
cnpg-admin backup create orders --target prefer-standby --name orders-before-migration
```

Creates a `Backup` resource, like `kubectl cnpg backup`. The method defaults
to what the cluster is set up for (its WAL archiver plugin, in-core Barman
Cloud, or volume snapshots).

- **TUI:** `O` then `b`, or `B` then `b`. **Web:** **Back up now…**.

## Scheduled backups

```sh
cnpg-admin backup schedule list -A
cnpg-admin backup schedule create orders --schedule "0 0 2 * * *" -n db         # 02:00 every day
cnpg-admin backup schedule create orders --schedule @daily --immediate --owner self
cnpg-admin backup schedule create orders --name orders-snap --schedule "@every 6h" --method volumeSnapshot --online
cnpg-admin backup schedule edit orders-backup --schedule "0 30 1 * * *"
cnpg-admin backup schedule suspend orders-backup
cnpg-admin backup schedule resume orders-backup
cnpg-admin backup schedule delete orders-backup
```

CNPG's cron has **six fields, seconds first** (`0 0 2 * * *`), or a
shortcut such as `@daily` or `@every 6h`. A five-field cron is refused with
the six-field equivalent suggested, because CNPG would read it differently.
`--owner self` makes the schedule own its Backups (they are deleted with it);
`cluster` makes the cluster own them; `none` leaves them alone.

- **TUI:** `B`: `n` new, `e` edit, `s` suspend or resume, `x` delete.
- **Web:** the Backups tab's Schedules card.

## Backup health

```sh
cnpg-admin backup health -A                              # one line per cluster
cnpg-admin backup health orders -n db                    # full report
cnpg-admin backup health -A --context prod-eu,prod-us --fail-on critical   # exit 3, for monitoring
```

| Grade | Means |
| ----- | ----- |
| **critical** | WAL archiving is failing, no successful backup exists, or the newest is more than twice as old as expected. |
| **warning** | The newest backup is older than expected, the latest backup failed, no schedule is active, no WAL archiving, or no backup method. |
| **ok** | A recent backup, WAL archiving works, a schedule runs. |

"Expected" is 1.5 times the shortest active schedule's interval (at least
1h), or 26h without a schedule; `--max-age` overrides it. The newest
successful backup comes from Backup resources, the cluster status and, with
the Barman Cloud plugin, the ObjectStore's recovery window.

The fleet views show the grade in a **Backups** column; the web fleet page
also charts hours since the last backup.

## List backups

```sh
cnpg-admin backup list --cluster orders -n db            # newest first
cnpg-admin backup list -A -o json
```

## Restore and point-in-time recovery

Restore always creates a **new** cluster from a backup. It never changes the
source and refuses a name that already exists. The plan is dry-run by the
API server (so CNPG's webhook sees it) and printed before anything is
created, and you type the new cluster's name to confirm.

```sh
# Latest point, from the source's WAL archive
cnpg-admin cluster restore orders-restore --from orders -n db

# Point in time; check only, and save the manifest
cnpg-admin cluster restore orders-pitr --from orders \
  --target-time "2026-12-20 14:30:00+01" --dry-run -o yaml > orders-pitr.yaml

# One Backup, stop at a named restore point
cnpg-admin cluster restore orders-pre-mig --backup orders-20261220 --target-name before-migration

# The source cluster is gone: read the object store directly
cnpg-admin cluster restore orders --object-store s3-store --server-name orders \
  --storage-size 50Gi --image ghcr.io/cloudnative-pg/postgresql:18.1
```

### Where the data comes from

| Source | How it restores |
| ------ | --------------- |
| `--from` a cluster with a CNPG-I archiver plugin (Barman Cloud plugin) | `externalClusters[].plugin` with the cluster's plugin parameters and server name |
| `--from` a cluster with in-core `barmanObjectStore` | `externalClusters[].barmanObjectStore` |
| `--backup` taken by a plugin | the plugin archive, pinned to the Backup's backup ID |
| `--backup` of volume snapshots | `volumeSnapshots`, plus the WAL archive when there is one (needed for PITR) |
| `--backup` taken in-core | `recovery.backup` |
| `--object-store` + `--server-name` | a plugin object store (`--plugin`, default Barman Cloud) |

### Targets

`--target-time`, `--target-lsn`, `--target-xid`, `--target-name`,
`--target-immediate` (end of the backup), with `--exclusive`,
`--target-timeline` and `--backup-id`. One target at a time. A time without
a zone is read as UTC, and a time before the chosen Backup ended is
refused. The earliest point you can reach is shown on the cluster page as
**Restorable from**.

### What the new cluster gets

It copies the source's spec (override with `--instances`, `--storage-size`,
`--storage-class`, `--image`) and keeps its application database and owner.
It does **not** archive WAL until you pass `--archive-to <object store>`,
and then under its own server name, so it never writes into the backups it
was restored from.

- **TUI:** select the cluster, `R`: pick a name, a Backup or the WAL
  archive, and a target; review the checked plan; `y` to create.
- **Web:** the cluster's **Restore** tab.

![Restore tab](../images/web/cluster-restore.png)
