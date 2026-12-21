# Configuration, poolers and upgrades

- [PostgreSQL parameters, CPU and memory, volume sizes](#postgresql-parameters-cpu-and-memory-volume-sizes)
- [Connection poolers (PgBouncer)](#connection-poolers-pgbouncer) and [pooler stats](#pooler-stats)
- [Upgrades](#upgrades)

## PostgreSQL parameters, CPU and memory, volume sizes

```sh
cnpg-admin cluster config show orders -n db                 # parameters, resources, volumes
cnpg-admin cluster config set orders work_mem=16MB log_min_duration_statement=250ms -n db
cnpg-admin cluster config set orders shared_buffers=2GB --memory-request 8Gi --memory-limit 8Gi
cnpg-admin cluster config set orders --unset max_wal_size --dry-run
cnpg-admin cluster config set orders --storage-size 100Gi --wal-storage-size 20Gi
cnpg-admin cluster config set orders --cpu-limit none       # remove the CPU limit
```

One JSON patch changes `spec.postgresql.parameters`, `spec.resources`,
`spec.storage.size` and `spec.walStorage.size`. The plan shows a diff, each
line marked with what it takes to apply:

| Effect | Means |
| ------ | ----- |
| **reload** | Applied without a restart. |
| **restart** | A parameter PostgreSQL reads only at start: every instance restarts, replicas first. |
| **rolling update** | CPU and memory: pods are recreated one by one. |
| **volume resize** | The volumes grow (the storage class must allow expansion). |

Which parameters need a restart comes from the PostgreSQL 13 to 19 tables,
for the major version the cluster runs. Before anything is sent:

- Parameters the operator manages (`archive_command`, `port`, `ssl_*`, ...)
  are refused.
- Names PostgreSQL does not know are refused, because an unknown parameter
  stops PostgreSQL from starting (`--allow-unknown` overrides).
- Volumes only grow; the plan warns when the storage class does not allow
  expansion.

The plan says what happens to the primary (from `primaryUpdateStrategy` and
`primaryUpdateMethod`), is dry-run by the API server and CNPG's webhook,
asks you to type the cluster name, and the patch is refused if the fields
changed since they were read.

- **TUI:** `O` then `e`: the parameters are listed with restart markers;
  type edits on one line (`work_mem=16MB -max_wal_size
  resources.requests.memory=8Gi storage.size=100Gi`; `tab` copies the
  selected parameter).
- **Web:** the **Config** tab edits parameters in place (with autocomplete
  and restart markers), CPU, memory and volume sizes.

### In-place resize and reload

```sh
cnpg-admin cluster config set orders --resources-update-strategy inPlace --cpu-request 4   # resize running pods
cnpg-admin cluster reload orders -n db        # as kubectl cnpg reload: reread Secrets and ConfigMaps
```

With `resourcesUpdateStrategy: inPlace` (CNPG 1.31 or later, on Kubernetes
1.33 or later) CPU and memory changes are marked **in-place resize**: the
running pods are resized and only recreated when their node cannot fit the
new size. On older operators the plan is refused with that explanation.

`cluster reload` sets the `cnpg.io/reloadedAt` annotation, so the operator
reconciles the cluster and each instance rereads its configuration, Secrets
and ConfigMaps. Nothing restarts. TUI: `O` then `R`; web: **Reload…** on the
Config tab.

| Config tab | The checked plan |
| --- | --- |
| ![Config tab](../images/web/cluster-config.png) | ![Config plan](../images/web/plan-config.png) |

### Tuning advice

`cluster tune` suggests memory, planner, parallel query and WAL parameters
from the instance's memory and CPU (limits, or requests when no limit is
set), the volume WAL is on, and the workload you name: `oltp` (default),
`web`, `mixed` or `olap`. It follows common sizing rules in the style of
PGTune and does not read your queries.

```sh
cnpg-admin cluster tune orders -n db                      # suggestions, with why and reload/restart
cnpg-admin cluster tune orders --workload olap
cnpg-admin cluster tune orders --apply                    # plan them as a config change
cnpg-admin cluster tune orders --apply --only shared_buffers,work_mem
```

`shared_buffers` gets a quarter of memory, since the pod's memory limit
counts shared memory too; `effective_cache_size` three quarters; `work_mem`
what is left spread over `max_connections`; `max_wal_size` at most a quarter
of the WAL volume. Parameters already within a quarter of the suggestion are
listed as fine. `--apply` goes through the same plan as `cluster config set`,
so the diff says which values need a restart.

Web: the **Tuning advice** card on the Config tab, with a box per suggestion.

## Services and external access

The operator always creates `CLUSTER-rw` (the primary), `CLUSTER-r` (any
instance) and `CLUSTER-ro` (replicas). `cluster service` adds more, such as a
LoadBalancer for clients outside Kubernetes, and turns the default `r` or `ro`
Service off. It edits `spec.managed.services`; the operator creates, updates
and deletes the Service objects.

```sh
cnpg-admin cluster service list pg-main -n db              # every Service, its state and addresses
cnpg-admin cluster service add pg-main pg-main-ext --source-range 203.0.113.0/24
cnpg-admin cluster service add pg-main pg-main-int \
  --annotation service.beta.kubernetes.io/azure-load-balancer-internal=true
cnpg-admin cluster service add pg-main pg-main-reports --selector ro --type NodePort
cnpg-admin cluster service remove pg-main pg-main-ext       # asks you to type the name
cnpg-admin cluster service disable pg-main ro               # asks you to type pg-main-ro
cnpg-admin cluster service enable pg-main ro
```

`add` with a name used before changes that Service. A LoadBalancer without
source ranges gets a warning: anyone who can reach it can try to log in, so
limit it with `--source-range` or make it internal with your cloud's
annotation (`service.beta.kubernetes.io/aws-load-balancer-scheme=internal` on
EKS, `networking.gke.io/load-balancer-type=Internal` on GKE). The `rw`
Service cannot be turned off. Each change patches only its own list entry,
after checking it is still where it was read. Needs CNPG 1.24 or later.

Web: the **Services** card on the Config tab. The TUI does not have it yet.

## Scheduling and topology

`cluster scheduling` shows where each instance runs (node and zone) and edits
the settings that decide it: pod anti-affinity between instances, a zone
spread, node selector, tolerations, priority class, the PodDisruptionBudget,
and whether updates reach the primary by restart or switchover.

```sh
cnpg-admin cluster scheduling show pg-main -n db     # placement, matching nodes, warnings
cnpg-admin cluster scheduling set pg-main --anti-affinity required --zone-spread preferred
cnpg-admin cluster scheduling set pg-main --node-selector pool=db \
  --toleration dedicated=postgres:NoSchedule
cnpg-admin cluster scheduling set pg-main --primary-update-method switchover
cnpg-admin cluster scheduling set pg-main --primary-update-strategy supervised
```

`show` warns when instances share a node or a zone, when fewer nodes match
than there are instances, and when the PodDisruptionBudget is off. Changes to
affinity, node selector, tolerations, spread or priority class change the pod
template, so the operator rolls the instances one at a time; every change asks
you to type the cluster name. `--zone-spread` manages one topology spread
constraint on `topology.kubernetes.io/zone` and leaves constraints you set by
hand alone. Node affinity and extra pod affinity rules set in YAML are kept
and shown as present, but edited only in YAML. `required` anti-affinity or
zone spread leaves an instance Pending when no node fits, so check the
matching node count first.

Web: the **Scheduling and topology** card on the Config tab. The TUI does not
have it yet.

## Extensions from images

With PostgreSQL 18 and CloudNativePG 1.27 or later, an extension does not
have to be in the PostgreSQL image. Each extension comes from its own small
image, mounted read-only at `/extensions/NAME` in every instance
(`spec.postgresql.extensions`). The operator adds the image's `/share` to
`extension_control_path` and its `/lib` to `dynamic_library_path`.

The nodes need image volumes: Kubernetes 1.35 or later (1.33 and 1.34 with
the `ImageVolume` feature gate), and containerd 2.1+ or CRI-O 1.31+. The
image must match the cluster's PostgreSQL major version, OS distribution and
CPU architecture.

```sh
cnpg-admin cluster extension list pg-main -n db

# Mount pgvector and create it in database "app" (through its Database object)
cnpg-admin cluster extension add pg-main pgvector \
  --image ghcr.io/cloudnative-pg/pgvector:0.8.1-18-trixie --database app --create vector

# From the cluster's image catalog: name only
cnpg-admin cluster extension add pg-main postgis

# A module that loads at server start
cnpg-admin cluster extension add pg-main pg_ivm --image example.com/pg_ivm:1.13-18 --preload pg_ivm

cnpg-admin cluster extension remove pg-main pg_ivm
```

- Adding, changing or removing an image is a **rolling update**: replicas
  restart first, then the primary after a switchover. The plan says so.
- `--database` adds the extension to that database's Database object, and the
  operator runs `CREATE EXTENSION IF NOT EXISTS`. `--create` gives the SQL
  name when it differs from the image name (pgvector creates `vector`).
- `--preload` adds libraries to `shared_preload_libraries` (a restart).
  `remove` takes a library of the same name out of it too, since PostgreSQL
  does not start with a preload library it cannot find (`--keep-preload`
  leaves it).
- `--ld-library-path`, `--bin-path` changes need a manual
  `cnpg-admin cluster restart`; the operator does not restart for them.
- With an image catalog that lists extensions (CloudNativePG 1.29+),
  `list` shows the ones it offers; add one by name and leave out `--image`.
  Anything you set overrides the catalog's defaults.
- Before removing an image, drop the extension from each database (Database
  object, `ensure: absent`). The plan lists the extensions Database objects
  still create.
- Names that become the same volume name (`pg_ivm` and `pg-ivm`) are
  refused, and so is a cluster older than PostgreSQL 18.

In the web dashboard, the **Extensions** card on the **Databases** tab lists
the images, the catalog's offers and what each database creates, and plans an
add or a removal.

## Connection poolers (PgBouncer)

```sh
cnpg-admin pooler list -A
cnpg-admin pooler create pg-main --type rw --instances 2 --mode transaction --param max_client_conn=1000 -n db
cnpg-admin pooler edit pg-main-pooler-rw --instances 3 --set default_pool_size=40 --unset max_client_conn
cnpg-admin pooler pause pg-main-pooler-rw      # hold clients during maintenance
cnpg-admin pooler resume pg-main-pooler-rw
cnpg-admin pooler delete pg-main-pooler-rw
```

Poolers are CNPG `Pooler` resources; the operator runs PgBouncer and wires
up authentication. `--type rw` points at the primary, `ro` at replicas.
Pausing, scaling down and deleting ask for the pooler's name.

- **TUI:** `P`. **Web:** the **Poolers** tab.

![Poolers tab](../images/web/cluster-poolers.png)

### Pooler stats

```sh
cnpg-admin pooler stats orders-pooler-rw -n db
```

Reads the PgBouncer exporter (port 9127) of every pooler pod through the
Kubernetes API server, like live metrics: clients active and waiting,
server connections against the pool size, the longest wait, and the same
per database. It warns when clients are waiting or the pool is full.
Needs `get` on `pods/proxy`.

- **Web:** the stats card on the **Poolers** tab.

## Upgrades

```sh
cnpg-admin cluster version pg-main -n db
cnpg-admin cluster upgrade pg-main --version 17.7 -n db                               # minor: rolling update
cnpg-admin cluster upgrade pg-main --version 18 --server-name pg-main-pg18 --dry-run  # major, in place
cnpg-admin cluster upgrade pg-main --major 18                                         # via the image catalog
cnpg-admin cluster upgrade pg-main --version 18 --import --new-name pg-main-18        # blue/green by import
```

| Kind | What happens |
| ---- | ------------ |
| **Minor** | The image changes and the operator rolls the instances (replicas first, then the primary by switchover or restart). |
| **Major, in place** | CNPG's offline `pg_upgrade` (CNPG 1.26+). The cluster is **down** while it runs, and the replicas are cloned again afterwards. `--server-name` starts a fresh WAL archive so the old major's archive stays clean. |
| **Major, by import** | `--import` creates a **new** cluster that loads every database and role with `pg_dump`, and leaves the source alone. Switch clients over when you are ready. |
| **Rollback** | Asking for the old image after a failed upgrade plans a rollback. |

Pre-checks refuse what CNPG cannot do (another OS in the image,
PostgreSQL 17.0 to 17.5 with `max_slot_wal_keep_size` set, hibernated,
fenced or replica clusters, an upgrade already running) and warn about
missing backups, extensions and the WAL archive.

- **TUI:** `U`. **Web:** the **Upgrade** tab.

![Upgrade tab](../images/web/cluster-upgrade.png)

### Image catalogs

An image catalog maps each PostgreSQL major to one image. `ImageCatalog`
lives in a namespace; `ClusterImageCatalog` (`--cluster-wide`) is usable from
any namespace. Every cluster on a catalog follows its entry, so changing the
entry moves them all to a new minor in one step, and poolers follow its
component images (such as `pgbouncer`, CNPG 1.30+).

```sh
cnpg-admin catalog list -A                                  # catalogs, entries, and the clusters and poolers on each
cnpg-admin catalog create postgresql -n db \
  --image 18=ghcr.io/cloudnative-pg/postgresql:18.1-system-trixie \
  --component pgbouncer=ghcr.io/cloudnative-pg/pgbouncer:1.25.1
cnpg-admin catalog use postgresql --cluster pg-main -n db   # imageName -> imageCatalogRef, same major
cnpg-admin catalog set postgresql 18 ghcr.io/cloudnative-pg/postgresql:18.2-system-trixie -n db
cnpg-admin catalog set-component postgresql pgbouncer ghcr.io/cloudnative-pg/pgbouncer:1.25.2 -n db
cnpg-admin catalog remove postgresql 16 -n db               # refused while a cluster uses 16
cnpg-admin catalog delete postgresql -n db                  # refused while anything uses it
```

A change that rolls clusters or poolers lists them in the plan and asks you
to type the catalog name. The plan warns when an image is not pinned by
digest, goes back a minor, changes repository, or changes the operating
system (a new glibc can change collation order, so reindex text indexes).
`use` keeps the cluster's major; to change major, use `cluster upgrade
--major`. Each entry change tests that entry is still what was read.

Web: the **Image catalogs** card on the Upgrade tab. The TUI does not have it yet.

