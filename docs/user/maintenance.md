# Database maintenance

`cnpg-admin maintenance` runs VACUUM, ANALYZE and REINDEX against a cluster as
a Kubernetes Job, or as a CronJob on a schedule. The Job uses the cluster's
own PostgreSQL image and its `vacuumdb` or `reindexdb` against the `-rw`
Service. cnpg-admin itself sends no SQL; everything else it changes goes
through CNPG resources. The output is in the Job's log.

| Task | Runs | When to use it |
| ---- | ---- | -------------- |
| `vacuum` | `vacuumdb --analyze --skip-locked` | After a bulk delete or update, before a busy period. `--no-analyze` skips the ANALYZE. |
| `analyze` | `vacuumdb --analyze-only --skip-locked` | After a bulk load or a major upgrade, so the planner has statistics. |
| `reindex` | `reindexdb --concurrently` | Bloated indexes. `--blocking` drops CONCURRENTLY and blocks writes to each table meanwhile. |
| `freeze` | `vacuumdb --freeze --skip-locked` | Transaction ID age is getting high. |
| `vacuum-full` | `vacuumdb --full --analyze` | Reclaim disk from a heavily bloated table. Locks each table against reads and writes; asks you to type the cluster name. |

```sh
cnpg-admin maintenance vacuum pg-main -n db                     # every database, now
cnpg-admin maintenance analyze pg-main -d shop -t public.orders # one table
cnpg-admin maintenance reindex pg-main -d shop --jobs 4
cnpg-admin maintenance vacuum pg-main --schedule "0 3 * * 0" --time-zone Europe/Berlin
cnpg-admin maintenance list pg-main                             # schedules and recent runs
cnpg-admin maintenance delete pg-main pg-main-vacuum            # remove a schedule, or stop a run
```

**Who it runs as.** The superuser (`CLUSTER-superuser`) over every database
when `spec.enableSuperuserAccess` is on. Otherwise, or with `--as-app`, the
application user on the application database, which skips tables it does not
own.

**What it costs.** The replicas get the result through WAL, so a large run
adds replication lag and WAL archive volume. `--jobs N` works on N tables at a
time with N connections. REINDEX CONCURRENTLY needs free disk for a second
copy of each index, and a run stopped part way can leave an invalid index
named `*_ccnew` to drop. VACUUM FULL needs free disk for a copy of the largest
table.

**Schedules** are CronJobs with five cron fields (no seconds) and
`concurrencyPolicy: Forbid`, so a run is skipped while the last one is still
going. They keep three finished and three failed Jobs, and each Job is
removed a day after it finishes (`--ttl`).

Replica clusters and hibernated clusters are refused.

- **Web:** the **Maintenance** card on a cluster's Databases tab: run now or on
  a schedule, see recent runs, delete.
- **TUI:** not yet.

For the node maintenance window (draining Kubernetes nodes), see
`cluster maintenance` in [Create, scale and operate clusters](clusters.md).
