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
