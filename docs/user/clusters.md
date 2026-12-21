# Create, scale and operate clusters

Each section shows the CLI, then where the same thing is in the TUI and the
web dashboard. Every change is a checked plan you confirm; see [Getting
started](README.md#every-change-is-a-plan).

- [Create a cluster](#create-a-cluster)
- [Switch over to a replica](#switch-over-to-a-replica)
- [Scale](#scale)
- [Restart](#restart)
- [Hibernate and wake](#hibernate-and-wake)
- [Fence and unfence](#fence-and-unfence)
- [Replica clusters: promote and demote](#replica-clusters-promote-and-demote)
- [Destroy an instance](#destroy-an-instance)
- [Node maintenance window](#node-maintenance-window)
- [Connection details](#connection-details)
- [Delete a cluster](#delete-a-cluster)

## Create a cluster

`cluster create` starts from a preset and lets you override any value:

| Preset | What you get |
| ------ | ------------ |
| `dev` | One instance, 1Gi. |
| `ha` | Three instances on different nodes, a separate WAL volume, switchover on updates. |
| `ha-sync` | `ha` plus quorum synchronous replication. |

Backups are optional: the Barman Cloud plugin to an existing `ObjectStore`,
or volume snapshots, with a `ScheduledBackup`. Like restore, the plan is
dry-run by the API server, it only ever creates (an existing name is
refused), and you type the cluster's name to confirm.

```sh
cnpg-admin cluster create scratch -n dev                       # dev preset
cnpg-admin cluster create orders -n db --preset ha --pg-version 18 --cpu 2 --memory 8Gi \
  --backup plugin --object-store s3-store --schedule @daily --immediate
cnpg-admin cluster create ledger --preset ha-sync --dry-run -o yaml > ledger.yaml   # review or GitOps
```

- **TUI:** `N` on the fleet.
- **Web:** **New cluster** in the sidebar or on the fleet page. The form
  offers the storage classes, object stores and snapshot classes the
  context has.

![New cluster form](../images/web/create-cluster.png)

## Import from an existing PostgreSQL server

`cluster import` creates a new cluster (with every `cluster create` flag) and
fills it from a PostgreSQL server outside it, such as a VM, Amazon RDS, Cloud
SQL or Azure, with `pg_dump` and `pg_restore` (CNPG's
`bootstrap.initdb.import`). The source is only read.

- **microservice** (one database): loaded into the new cluster's application
  database and owned by its owner. Roles are not copied. This works with any
  user that can read the database, so it suits managed services.
- **monolith** (several databases, or `*` for all, plus roles): kept as they
  are. Role import runs `pg_dumpall --roles-only`, which needs a superuser;
  managed services may not allow that.

```sh
kubectl create secret generic rds-ca -n db --from-file=ca.crt=global-bundle.pem
PGPASS=... cnpg-admin cluster import orders -n db --preset ha --pg-version 18 \
  --host orders.abc123.eu-west-1.rds.amazonaws.com --user admin --password-env PGPASS \
  --ca-secret rds-ca --import-database orders --database orders --source-version 16
cnpg-admin cluster import legacy --host 10.0.0.5 --user postgres --password-secret vm-pw \
  --import-database '*' --schema-only --dry-run -o yaml
```

The password comes from an existing Secret (`--password-secret`) or from an
environment variable (`--password-env`), which creates the Secret
`NAME-import-source`; it is never on the command line or in the plan. With
`--ca-secret` the connection uses `sslmode=verify-full`, otherwise `require`.
`--source-version` checks the new cluster is not on an older major, which
`pg_restore` cannot load into; a newer major upgrades as part of the import.
Extra options go through `--pg-dump-option=...` and `--pg-restore-option=...`.

The import is a snapshot taken when the new cluster starts. Stop writes on the
source first, or keep it writable and catch up afterwards with a logical
replication subscription (see [Logical replication](logical-replication-and-fdw.md)).
The instances must reach the source's host and port.

- **Web:** **New cluster**, then **Import data**.
- **TUI:** not yet.

## Switch over to a replica

A planned switchover, like `kubectl cnpg promote`: the operator shuts the
primary down cleanly, promotes the replica you pick and moves the
read-write service. Writes pause for a few seconds and clients must
reconnect.

```sh
cnpg-admin cluster switchover orders --to orders-2 -n db   # alias: promote
```

It needs a healthy replica, asks you to type its name, and is refused if a
failover happened since it was planned.

- **TUI:** `O`, move to the instance, `w`.
- **Web:** **Switch over…** in the cluster header, or **Promote…** on an
  instance.

![Switchover plan](../images/web/plan-switchover.png)

## Scale

```sh
cnpg-admin cluster scale orders --instances 3 -n db
```

New replicas clone the primary (or restore from a backup) before they serve
reads, which loads the primary. Scaling down removes the highest-numbered
replicas **and their volumes**, and asks for the cluster name.

- **TUI:** `O`, then `i`. **Web:** **Scale…**.

## Restart

```sh
cnpg-admin cluster restart orders -n db                    # rolling restart of every instance
cnpg-admin cluster restart orders orders-2 -n db           # one instance
```

A rolling restart sets `kubectl.kubernetes.io/restartedAt`, so the operator
restarts replicas first, then the primary as its update strategy says. One
instance: the primary is restarted in place; a replica's pod is deleted
(only that pod, not one recreated since you planned it).

- **TUI:** `O`, then `x` (instance) or `X` (cluster). **Web:** **Restart…**
  in the header or on an instance.

## Hibernate and wake

Hibernation stops every pod and keeps the volumes, to save resources on a
cluster you do not need for a while.

```sh
cnpg-admin cluster hibernate orders -n db
cnpg-admin cluster wake orders -n db
```

Hibernating asks for the cluster name; waking does not.

- **TUI:** `O`, then `h`. **Web:** **Hibernate…** (or **Wake**).

## Fence and unfence

Fencing stops PostgreSQL in an instance but keeps its pod, so you can
investigate it (for example look at its volume) without it serving.

```sh
cnpg-admin cluster fence orders orders-3 -n db             # one instance
cnpg-admin cluster fence orders --all -n db                # every instance
cnpg-admin cluster unfence orders orders-3 -n db
```

Fencing the primary stops writes. This sets the `cnpg.io/fencedInstances`
annotation, like `kubectl cnpg fencing`.

- **TUI:** `O`, then `f` (instance) or `F` (all). **Web:** **Fence…**.

## Create a replica cluster

A replica cluster is a whole cluster kept in sync with another one, for
disaster recovery or a second region. `cluster replica create` builds it
from the source cluster's spec:

```sh
cnpg-admin cluster replica create orders-dr --source orders -n db
cnpg-admin cluster replica create orders-west --source orders --source-context prod-east \
    --context prod-west -n db --archive-to west-store
cnpg-admin cluster replica create orders-ro --source orders --topology standalone \
    --bootstrap pg_basebackup -n db
```

- **Bootstrap** comes from the source's WAL archive (the Barman Cloud
  plugin `ObjectStore` or in-core `barmanObjectStore`) by default, or
  `--bootstrap pg_basebackup` streams it from the source's primary.
- **Topology:** `distributed` (default) sets `spec.replica.primary` and
  `source`, so the pair can later switch roles with demote and promote.
  `standalone` sets `spec.replica.enabled`, which can only be promoted once.
- The new cluster pins the source's image, drops the source's backup
  settings and gets its own WAL archive only with `--archive-to OBJECTSTORE`.
- When both clusters are in the same namespace and context, the plan also
  patches the source with the matching `externalClusters` entry and
  `spec.replica`, so promote and demote work right away. Otherwise the
  plan shows the snippet to add to the source.
- Streaming (`--replication streaming`, or `pg_basebackup`) uses the
  source's `SOURCE-replication` and `SOURCE-ca` Secrets; copy them to the
  new namespace or context first, or pass `--replication-secret` and
  `--ca-secret`.

The plan runs a server dry-run before anything is created.

- **Web:** **New replica cluster…** on the cluster page.

## Replica clusters: promote and demote

For disaster recovery or moving the primary between regions, CNPG can run a
whole cluster as a replica of another. Moving the primary is two steps:
demote the current primary cluster, then promote the replica cluster with
the demotion token the first one writes to its status.

```sh
cnpg-admin cluster replica demote orders-east --to orders-west -n db
cnpg-admin cluster replica promote orders-west -n db       # reads orders-east's demotion token
cnpg-admin cluster replica promote orders-dr --without-token -n db   # disaster recovery: a failover
```

The promotion reads the former primary cluster's `status.demotionToken`
itself when it is in the same namespace; otherwise pass `--token` or
`--token-file`. Without a token it is a failover, and the plan says so. A
standalone replica cluster (`spec.replica.enabled`) is promoted by turning
`enabled` off, which detaches it for good.

- **TUI:** `O`, then `p`. **Web:** **Promote/Demote cluster…**.

## Destroy an instance

To replace a broken replica (for example a diverged one, see [failover
readiness](monitoring.md#failover-readiness)), destroy it and let the
operator build a new one:

```sh
cnpg-admin cluster destroy orders orders-3 -n db            # pod, jobs and volumes
cnpg-admin cluster destroy orders 3 --keep-pvc -n db        # keep the volumes, detached from the cluster
```

Like `kubectl cnpg destroy`: it deletes the instance's pod and jobs, then
its PersistentVolumeClaims, or with `--keep-pvc` removes their Cluster owner
reference and marks them `cnpg.io/pvcStatus=detached` (a later destroy
without `--keep-pvc` deletes those). `spec.instances` does not change, so
the operator creates a new instance with a new name. Destroying the primary
makes the operator fail over, and the plan says so.

- **TUI:** `O`, then `z` (keep volumes) or `Z` (delete them).
- **Web:** **Destroy…** on an instance.

## Node maintenance window

Before draining nodes for Kubernetes maintenance, open the cluster's node
maintenance window:

```sh
cnpg-admin cluster maintenance set orders -n db             # reusePVC kept (CNPG's default: on)
cnpg-admin cluster maintenance set orders --reuse-pvc=false -n db
cnpg-admin cluster maintenance unset orders -n db
```

This patches `spec.nodeMaintenanceWindow` like `kubectl cnpg maintenance
set|unset`, one cluster at a time. With reusePVC on, the operator removes
the PodDisruptionBudgets and an instance on a drained node waits for the
node to come back; off, it is rebuilt elsewhere on a new volume. Unlike the
plugin, `unset` leaves reusePVC as it is.

- **TUI:** `O`, then `m` (open or close the window) or `M` (open it with
  reusePVC off, or flip reusePVC).
- **Web:** **Node maintenance…** on the cluster page; a banner shows while
  the window is open.

## Connection details

```sh
cnpg-admin cluster credentials orders -n db                # app user, password masked
cnpg-admin cluster credentials orders --reveal             # show it (audited)
cnpg-admin cluster credentials orders --superuser --reveal # needs superuser access enabled
```

Shows the services (`-rw`, `-ro`, `-r`), the user, the database and a
connection URI. Passwords stay masked unless you ask; every reveal is
written to the audit log. Needs `get` on the Secret.

- **TUI:** `O`, then `c` (`v` shows the password, `s` switches to the
  superuser). **Web:** **Show…** next to App credentials on the overview.

## Delete a cluster

```sh
cnpg-admin cluster delete orders-old -n db --dry-run       # what goes and what stays
cnpg-admin cluster delete orders-old -n db                 # type db/orders-old to confirm
```

Deleting removes the `Cluster`; Kubernetes deletes the pods, volumes,
services and operator-made Secrets it owns. **Backups in the object store
and volume snapshots are kept.** The plan lists the volumes that go,
clusters that replicate from this one, and the Databases, DatabaseRoles,
Poolers, ScheduledBackups and Backups that stay behind. You type
`NAMESPACE/NAME` to confirm.

- **TUI:** `O`, then `d`. **Web:** **Delete…**.
