# cnpg-admin

One tool to manage [CloudNativePG](https://cloudnative-pg.io/) clusters and
databases, from a CLI, a TUI and a web UI. All three sit on one shared Go
core, ship as one binary, and act as you: Kubernetes RBAC decides what you
can do.

Status: early. The CLI can list kubeconfig contexts, check what each cluster
serves, list CNPG clusters with their health, list backups, and restore a
cluster to a new one, to the latest point or a point in time, and create and
drop databases and roles. The TUI shows a live fleet view of every CNPG
cluster across your contexts and can start a restore or manage a cluster's
databases and roles from it. The web dashboard (`cnpg-admin serve`) shows the
same fleet and cluster details and does the same restores and database and
role changes, with the same checks.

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

### Create a cluster

`cluster create` starts from a preset and lets you override any value:
`dev` (one instance, 1Gi), `ha` (three instances on different nodes, a
separate WAL volume, switchover on updates) or `ha-sync` (HA plus quorum
synchronous replication). Backups are optional: the Barman Cloud plugin to an
existing ObjectStore, or volume snapshots, with a ScheduledBackup. Like
restore, the plan is dry-run by the API server, it only ever creates, and you
type the cluster's name to confirm. In the TUI press `N`; on the web use
**New cluster** on the fleet page.

```sh
cnpg-admin cluster create scratch -n dev                       # dev preset
cnpg-admin cluster create orders -n db --preset ha --pg-version 18 --cpu 2 --memory 8Gi \
  --backup plugin --object-store s3-store --schedule @daily --immediate
cnpg-admin cluster create ledger --preset ha-sync --dry-run -o yaml > ledger.yaml   # review or GitOps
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

### Databases and roles

cnpg-admin manages databases and roles declaratively and never connects to
PostgreSQL: it writes CNPG resources and the operator runs the SQL.

| What | Declared as |
| ---- | ----------- |
| Databases | `Database` resources |
| New roles | `DatabaseRole` resources (CNPG 1.30+); `--in-cluster-spec` puts them in the Cluster's `spec.managed.roles` instead |
| Existing roles | both kinds are listed and can be dropped |

```sh
cnpg-admin database list -n db                     # declared databases, with status
cnpg-admin role list --cluster pg-main -n db       # DatabaseRole and spec.managed.roles

cnpg-admin role create orders_app --cluster pg-main --login            # password generated by the operator (CNPG 1.31+)
cnpg-admin role create readers -c pg-main                               # a group role
cnpg-admin role create alice -c pg-main --login --in-role readers --password-secret alice-pg
cnpg-admin database create orders -c pg-main --owner orders_app --extension pg_stat_statements --schema sales

cnpg-admin database grant orders -c pg-main --privilege connect,temporary --role orders_app   # CNPG 1.31+
cnpg-admin database revoke orders -c pg-main --privilege connect --role public
cnpg-admin database grant orders -c pg-main --schema sales --privilege usage --role readers
cnpg-admin database grants orders -c pg-main           # what the resource grants and revokes

cnpg-admin database drop orders -c pg-main --dry-run   # show and check only
cnpg-admin database drop orders -c pg-main             # asks you to type "orders"
cnpg-admin role drop alice -c pg-main --keep           # stop managing; the role stays
```

Every change is built as a plan, checked by the API server with a dry run
(with strict field validation, so an older CNPG can't silently drop a field),
and printed before it is applied. `-o yaml` prints the resource to commit to
Git instead.

Drops are the only destructive commands and always ask you to type the name
(`--yes` skips it). A drop of a `Database` or `DatabaseRole` sets its reclaim
policy to `delete` and deletes it, so the operator drops the object; a role in
`spec.managed.roles` is set to `ensure: absent`. `--keep-data` / `--keep`
remove only the declaration. New resources default to the `retain` reclaim
policy, so deleting one by hand never drops data. The plan warns when a role
still owns declared databases or the cluster's bootstrap database.

In the TUI, select a cluster and press `D`: `n` new database, `a` add role,
`x` drop (type the name to confirm), `K` stop managing.

### Day-to-day operations

```sh
cnpg-admin backup create orders -n db                      # on-demand backup, method from the cluster
cnpg-admin backup create orders --method volumeSnapshot --offline
cnpg-admin cluster switchover orders --to orders-2 -n db   # planned switchover (alias: promote)
cnpg-admin cluster scale orders --instances 3 -n db
cnpg-admin cluster logs orders -n db                       # primary's log, readable
cnpg-admin cluster logs orders --instance orders-2 -f --raw
cnpg-admin cluster credentials orders -n db                # app user, password masked
cnpg-admin cluster credentials orders --superuser --reveal
```

Backups create a `Backup` resource, like `kubectl cnpg backup`. A switchover
sets the Cluster status's `targetPrimary`, like `kubectl cnpg promote`; it
needs a healthy replica, asks you to type its name, and is refused if a
failover happened since it was planned. Scaling down removes the
highest-numbered replicas and their volumes and asks for the cluster name.
Every change is dry-run by the API server first, like the others. Logs need
`get` on `pods/log`; credentials need `get` on the Secret, and passwords stay
masked unless you ask (`--reveal`, `v` in the TUI, "Reveal password" in the
web, which is written to the audit log).

In the TUI, select a cluster and press `O`: `b` back up now, `w` switch over
to the instance under the cursor, `i` scale, `l` logs (`tab` next instance,
`f` follow), `c` credentials (`v` show password, `s` superuser).

### Hibernation, fencing, restarts and replica clusters

```sh
cnpg-admin cluster hibernate orders -n db                  # stop every pod, keep the volumes
cnpg-admin cluster wake orders -n db
cnpg-admin cluster fence orders orders-3 -n db             # stop PostgreSQL, keep the pod (or --all)
cnpg-admin cluster unfence orders orders-3 -n db
cnpg-admin cluster restart orders -n db                    # rolling restart
cnpg-admin cluster restart orders orders-2 -n db           # one instance
cnpg-admin cluster replica demote orders-east --to orders-west -n db
cnpg-admin cluster replica promote orders-west -n db       # uses orders-east's demotion token
cnpg-admin cluster replica promote orders-dr --without-token -n db   # disaster recovery
```

These make the same changes as `kubectl cnpg hibernate`, `fencing`, `restart`
and the replica cluster procedure: the `cnpg.io/hibernation` and
`cnpg.io/fencedInstances` annotations, `kubectl.kubernetes.io/restartedAt` for
a rolling restart, the in-place restart phase for the primary, a pod delete
for a replica (only that pod, not one recreated since), and
`spec.replica.primary` plus `promotionToken` for a promotion. The promotion
reads the former primary cluster's `status.demotionToken` itself when it is in
the same namespace; otherwise pass `--token` or `--token-file`. Without a
token it is a failover and the plan says so. A standalone replica cluster
(`spec.replica.enabled`) is promoted by turning `enabled` off, which detaches
it for good. Everything but waking up and unfencing asks you to type the
cluster or instance name.

In the TUI ops screen: `x`/`X` restart instance/cluster, `f`/`F` fence or
unfence the instance/all, `h` hibernate or wake, `p` promote or demote the
cluster. In the web dashboard: Restart…, Fence…, Hibernate… and Promote/Demote
cluster… on the cluster page, and per-instance Restart… and Fence… buttons.

### Diverged replicas and failover quorum

```sh
cnpg-admin cluster replication -A                          # every cluster: sync mode, quorum verdict, diverged instances
cnpg-admin cluster replication orders -n db                # one cluster: R, W, N, each standby and why it does or doesn't count
cnpg-admin cluster replication -A --fail-on critical       # exit 3 when automatic failover is blocked
```

Two things decide whether a standby can take over. A **diverged instance**
(CloudNativePG 1.31+, `status.divergedInstances`) replayed WAL past the point
where the primary's timeline forked from its own; the operator fences it and
never promotes it, and it has to be rebuilt (`cnpg-admin cluster destroy CLUSTER N`,
below, or `kubectl cnpg destroy`).
The **failover quorum** (`spec.postgresql.synchronous.failoverQuorum: true`)
lets the operator promote only when R + W > N: N potentially synchronous
standbys, W that each commit waits for, R of the N that could be promoted now.
cnpg-admin reads N and W from the cluster's FailoverQuorum object and works
out R from the instance states the operator reports (healthy, not diverged,
not fenced, a member of the cluster). A blocked failover is critical, a
diverged instance a warning, and either makes a healthy cluster Degraded. The
TUI shows it in the details pane, the web dashboard in a Failover column on
the fleet page and a Failover readiness card on the cluster overview, and
the diagnostics report has a Replication section.

### Destroying an instance and node maintenance windows

```sh
cnpg-admin cluster destroy orders orders-3 -n db            # pod, jobs and volumes; the operator adds a replacement
cnpg-admin cluster destroy orders 3 --keep-pvc -n db        # keep the volumes, detached from the cluster
cnpg-admin cluster maintenance set orders -n db             # open the node maintenance window (reusePVC kept)
cnpg-admin cluster maintenance set orders --reuse-pvc=false -n db
cnpg-admin cluster maintenance unset orders -n db
```

`destroy` does what `kubectl cnpg destroy` does: it deletes the instance's pod
and jobs, then deletes its PersistentVolumeClaims, or with `--keep-pvc`
removes their Cluster owner reference and marks them
`cnpg.io/pvcStatus=detached`. A later destroy without `--keep-pvc` deletes
those detached volumes. `spec.instances` does not change, so the operator
creates a new instance with a new name: use it to replace a broken replica.
Destroying the primary makes the operator fail over, and the plan says so.

`maintenance` patches `spec.nodeMaintenanceWindow` like `kubectl cnpg
maintenance set|unset`, one cluster at a time. With reusePVC on (CNPG's
default) the operator removes the PodDisruptionBudgets and an instance on a
drained node waits for it; off, it is rebuilt elsewhere on a new volume.
Unlike the plugin, `unset` leaves reusePVC as it is.

In the TUI ops screen: `z`/`Z` destroy the instance keeping/deleting its
volumes, `m` open or close the window, `M` open it with reusePVC off or flip
reusePVC. In the web dashboard: per-instance Destroy… and Node maintenance… on
the cluster page, with a banner while the window is open.

### Versions, certificates, logs, reports and deleting a cluster

```sh
cnpg-admin cluster check -A                                # PostgreSQL + operator vs end of life, cert expiry
cnpg-admin cluster check orders -n db                      # full report for one cluster
cnpg-admin cluster check -A --context prod --fail-on critical   # exit 3, for monitoring
cnpg-admin cluster logs orders -a --since 10m              # every instance, merged by time
cnpg-admin cluster logs orders -a -f                       # follow every instance
cnpg-admin cluster report orders -n db > orders.md         # diagnostics report (Markdown; -o json for all)
cnpg-admin cluster report orders -n db --no-logs --file orders.md
cnpg-admin cluster delete orders-old -n db --dry-run       # what goes and what stays
cnpg-admin cluster delete orders-old -n db                 # type db/orders-old to confirm
```

`check` grades PostgreSQL (past end of life is critical, within 90 days or a
patch behind is a warning), the CloudNativePG operator (found by its
Deployment, or the version it stamps on instance pods when you can't list
Deployments), the CNPG-I plugins a cluster loads, and its TLS certificates
from `status.certificates.expirations`: the operator renews the ones it made
7 days ahead, so one inside that window is a warning; ones you provide warn
at 30 days and are critical at 7. Release dates are a table built into
cnpg-admin, dated in `internal/core/support/eol.go`; a newer version shows as
unknown. The fleet views (CLI `check`, TUI `CHECK` column, web Check column)
use the same grades.

`report` gathers status, conditions, versions, certificates, backup health,
pods (restarts, last termination), volumes, events, the spec and the recent
log of every instance. It never reads a Secret; logs can hold SQL with data,
so `--no-logs` leaves them out.

`delete` removes the Cluster; Kubernetes deletes the pods, volumes, services
and operator-made secrets it owns. Backups in the object store and volume
snapshots are kept. The plan lists the volumes, clusters that replicate from
it, and the Databases, DatabaseRoles, Poolers, ScheduledBackups and Backups
that stay behind, and you type `NAMESPACE/NAME` to confirm.

In the TUI ops screen: `D` writes the diagnostics report to the current directory, `d`
deletes the cluster, and in logs `a` switches to every instance. In the web:
Diagnostics report and Delete… on the cluster page, a Versions and
certificates card on the overview, and "All instances" in the Logs tab.

### Client certificates (passwordless login)

```sh
cnpg-admin client-cert list pg-main -n db                      # every client cert the cluster's CA signed, who renews it, and whether pg_hba takes it
cnpg-admin role create app_user -c pg-main --login --client-cert  # new role; the operator issues and renews its cert (CNPG 1.30+)
cnpg-admin client-cert auto pg-main alice --add-hba            # same for an existing DatabaseRole, plus a pg_hba cert rule
cnpg-admin client-cert issue pg-main etl --days 30 --add-hba   # cnpg-admin signs one with the client CA, like kubectl cnpg certificate
cnpg-admin client-cert renew pg-main pg-main-etl-client-tls    # new key and cert in the same Secret
cnpg-admin client-cert get pg-main pg-main-etl-client-tls --out ~/.pg/etl   # tls.crt, tls.key (0600), ca.crt and a psql connection string
cnpg-admin client-cert revoke pg-main pg-main-etl-client-tls --remove-hba    # asks for the Secret name
```

Prefer `auto`: a `DatabaseRole`'s `spec.clientCertificate` has the operator
issue the certificate into `<databaserole>-client-cert` and renew it before
it expires. `issue` is for roles in `spec.managed.roles` or older CNPG: the
key is made locally, signed with the cluster's client CA (`ca.key` in the CA
Secret, so not when you bring your own CA without its key), and stored with
the server CA in a `kubernetes.io/tls` Secret. Nothing renews it; `list`
warns 30 days ahead.

PostgreSQL only accepts a certificate when a pg_hba rule with the `cert`
method matches the user, and CNPG adds none for your roles. `list` checks the
rules for each user; `--add-hba` puts `hostssl all USER all cert` first in
`spec.postgresql.pg_hba` (a reload). PostgreSQL in CNPG does not check
revocation lists, so `revoke` deletes the Secret and a copy made earlier still
works until it expires, unless `--remove-hba` also removes the user's rule.
Reading a key (`get`, or Download in the web) is written to the audit log.
`list` needs list on Secrets in the namespace. In the TUI press `C`; in the
web dashboard use the Certificates tab.

### Connection poolers (PgBouncer)

```sh
cnpg-admin pooler list -A
cnpg-admin pooler create pg-main --type rw --instances 2 --mode transaction --param max_client_conn=1000 -n db
cnpg-admin pooler edit pg-main-pooler-rw --instances 3 --set default_pool_size=40 --unset max_client_conn
cnpg-admin pooler pause pg-main-pooler-rw      # hold clients during maintenance
cnpg-admin pooler resume pg-main-pooler-rw
cnpg-admin pooler delete pg-main-pooler-rw
```

Poolers are CNPG `Pooler` resources; the operator runs PgBouncer and wires up
authentication. Pause, scaling down and delete ask for the pooler's name.
In the TUI press `P`; in the web dashboard use the Poolers tab.

### PostgreSQL upgrades

```sh
cnpg-admin cluster version pg-main -n db
cnpg-admin cluster upgrade pg-main --version 17.7 -n db                          # minor: rolling update
cnpg-admin cluster upgrade pg-main --version 18 --server-name pg-main-pg18 --dry-run   # major, in place
cnpg-admin cluster upgrade pg-main --major 18                                    # image catalog
cnpg-admin cluster upgrade pg-main --version 18 --import --new-name pg-main-18   # blue/green by import
```

A minor upgrade changes the image and the operator rolls the instances. A
major upgrade in place uses CNPG's offline `pg_upgrade` (CNPG 1.26+): the
cluster is down while it runs and the replicas are cloned again. Pre-checks
refuse what CNPG cannot do (another OS in the image, PostgreSQL 17.0-17.5 with
`max_slot_wal_keep_size` set, hibernated, fenced or replica clusters, an upgrade
already running) and warn about missing backups, extensions and the WAL
archive (`--server-name` keeps the old major's archive clean). Asking for the
old image after a failed upgrade plans a rollback. `--import` instead creates a
new cluster that loads every database and role with pg_dump and leaves the
source alone. In the TUI press `U`; in the web dashboard use the Upgrade tab.
### Backup targets (Barman Cloud plugin ObjectStores)

```sh
ACCESS_KEY_ID=... ACCESS_SECRET_KEY=... cnpg-admin backup target create s3-main \
    --destination s3://acme-pg-backups/prod --credentials-from-env --retention 30d --wal-compression zstd -n db
cnpg-admin backup target create minio --destination s3://pg/backups --endpoint https://minio.minio:9000 \
    --endpoint-ca minio-ca --secret minio-creds -n db
cnpg-admin backup target create eks --destination s3://acme-pg/prod --auth iam -n db          # IRSA / Pod Identity
cnpg-admin backup target create aks --destination https://acme.blob.core.windows.net/pg/prod --auth azure-ad -n db
cnpg-admin backup target create gke --destination gs://acme-pg/prod --auth gke -n db
cnpg-admin backup target list -A                       # stores, their clusters, and clusters still on in-core
cnpg-admin backup target attach pg-main --store s3-main -n db
cnpg-admin backup target edit s3-main --credentials-from-env -n db    # rotate keys
cnpg-admin backup target migrate pg-legacy -n db       # in-core barmanObjectStore -> plugin, same bucket
cnpg-admin backup target detach pg-main -n db
cnpg-admin backup target delete s3-main -n db          # the bucket's files stay
```

A backup target is an `ObjectStore` of the Barman Cloud plugin, in the same
namespace as its clusters. Credentials come from an existing Secret or are
written to a new one from the environment or files (`--credential-file
gcsCredentials=key.json`), never from flags, and are never shown or logged.
Attaching sets the plugin as the cluster's WAL archiver (the operator adds a
sidecar, so pods roll). In-core Barman Cloud is removed in CNPG 1.32:
`migrate` copies its configuration and retention into an ObjectStore, switches
the cluster with the same server name and moves its schedules to the plugin.
In the TUI press `B`, then `t` (attach), `T` (stop archiving) or `m`
(migrate); the web dashboard's Backups tab also creates and edits targets.

### Configuration: parameters, CPU and memory, volume sizes

```sh
cnpg-admin cluster config show orders -n db                 # parameters, resources, volumes
cnpg-admin cluster config set orders work_mem=16MB log_min_duration_statement=250ms -n db
cnpg-admin cluster config set orders shared_buffers=2GB --memory-request 8Gi --memory-limit 8Gi
cnpg-admin cluster config set orders --unset max_wal_size --dry-run
cnpg-admin cluster config set orders --storage-size 100Gi --wal-storage-size 20Gi
cnpg-admin cluster config set orders --cpu-limit none       # remove the CPU limit
cnpg-admin cluster config set orders --resources-update-strategy inPlace --cpu-request 4   # resize running pods
cnpg-admin cluster reload orders -n db                      # as kubectl cnpg reload: reread Secrets/ConfigMaps
```

With `--resources-update-strategy inPlace` (CNPG 1.31+ on Kubernetes 1.33+)
CPU and memory changes are marked **in-place resize**: the running pods are
resized and only recreated when their node cannot fit the new size.

One JSON patch changes `spec.postgresql.parameters`, `spec.resources`,
`spec.storage.size` and `spec.walStorage.size`. The plan shows a diff, each
line marked with what it takes to apply: **reload** (no restart), **restart**
(a parameter PostgreSQL reads only at start, so every instance restarts,
replicas first), **rolling update** (CPU and memory) or **volume resize**.
Which parameters need a restart comes from the PostgreSQL 13 to 19 GUC tables,
for the major version the cluster runs. Parameters the operator manages
(`archive_command`, `port`, `ssl_*`, ...) and names PostgreSQL does not know
are refused before anything is sent, because an unknown parameter stops
PostgreSQL from starting (`--allow-unknown` overrides). Volumes only grow, and
the plan warns when the storage class does not allow expansion. The plan says
what happens to the primary (`primaryUpdateStrategy`/`primaryUpdateMethod`),
is dry-run by the API server and CNPG's webhook, asks you to type the cluster
name, and the patch is refused if the fields changed since they were read.

In the TUI ops screen press `e`: the parameters are listed with restart
markers, and you type edits on one line (`work_mem=16MB -max_wal_size
resources.requests.memory=8Gi storage.size=100Gi`; `tab` copies the selected
parameter). In the web dashboard, the cluster's Config tab edits parameters
in place (with autocomplete and restart markers), CPU, memory and volume
sizes, and the plan dialog shows the diff.

### Audit: what cnpg-admin changed, and statements inside PostgreSQL

```sh
cnpg-admin audit log --since 24h                     # every change and password reveal, newest first
cnpg-admin audit log --cluster db/orders --result failed -o json
cnpg-admin audit verify                              # check the chain and signatures (exit 3 if broken)
cnpg-admin audit verify --events                     # and compare with the Events on the clusters
cnpg-admin audit events -A                           # Events cnpg-admin wrote, from every admin

cnpg-admin cluster query-audit show orders -n db
cnpg-admin cluster query-audit set orders --log ddl,role,write -n db   # pgaudit; first time restarts
cnpg-admin cluster query-audit logs orders --since 1h --class DDL
cnpg-admin cluster query-audit off orders -n db
```

**Admin audit.** Every change cnpg-admin applies (from the CLI, the TUI or the
web dashboard) and every password it reveals is recorded: time, the
Kubernetes user the API server authenticated (`SelfSubjectReview`), the local
account and host, the interface, context, cluster, plan details, API calls,
result and error. A failed change is recorded too. Records go to
`~/.local/state/cnpg-admin/audit.jsonl` (or `$XDG_STATE_HOME`; change it with
`--audit-log` or `$CNPG_ADMIN_AUDIT_LOG`, or turn it off with `off`). Each line
carries the SHA-256 of the line before it, so `audit verify` finds edited,
removed or inserted lines; it prints the last hash so you can keep it
elsewhere and notice lines cut from the end.

Each action is two lines under one ID. The first (`started`) is written
before the change runs, and if it cannot be written the change is refused.
The second is the outcome. So nothing takes effect unrecorded, even if
cnpg-admin is killed half way; `audit verify` lists actions that were
started and have no outcome.

The hash chain alone only shows careless edits, because someone who can
write the file can change a record and recompute every hash after it. Two
things close that gap:

- **A signing key.** Put at least 16 random bytes in a file and pass
  `--audit-key-file` (or `$CNPG_ADMIN_AUDIT_KEY_FILE`, or the key itself in
  `$CNPG_ADMIN_AUDIT_KEY`). Every record then carries an HMAC-SHA256, and
  `audit verify` with the key finds any record that was changed, forged or
  written without it. Keep the key where the log's writers cannot read it,
  such as a Kubernetes Secret or a root-owned file.
- **Events as anchors.** Each Event carries a hash of the file as it stood
  when the action began. `audit verify --events` compares the file with the
  Events on your clusters, so a file that was rewritten or shortened does
  not match. This covers the last hour or so unless you ship Events
  elsewhere.

With `--audit-events` (on by default) each record is also a Kubernetes Event
on the PostgreSQL cluster (reason such as `AdminDatabaseDropApplied`,
reporting controller `cnpg-admin`), so other admins see it with
`kubectl describe cluster` or `cnpg-admin audit events`. The API server keeps
Events for about an hour by default, so the file is the lasting record. Not
being allowed to create Events never blocks a change; the record notes it.

**Query audit.** `query-audit set` writes `pgaudit.*` parameters into
`spec.postgresql.parameters`; CNPG then adds pgaudit to
`shared_preload_libraries` and runs `CREATE EXTENSION` in every database.
Turning it on or off restarts PostgreSQL (the plan says how, from
`primaryUpdateStrategy` and `primaryUpdateMethod`, and asks you to type the
cluster name); changing classes later does not. Classes are `read`, `write`,
`function`, `role`, `ddl`, `misc`, `misc_set` and `all` (with `-x` to exclude);
the default is `ddl,role`. The image must include pgaudit (CNPG's standard
images do, minimal ones do not). `query-audit logs` reads the pgaudit lines
from every instance's log and filters them by user, database, class, command
or text. Pod logs are short-lived: ship them to your log store to keep them.

In the TUI: `A` on the fleet opens the admin audit log; `a` on the ops screen
shows query audit settings and statements (`e` change classes, `o` turn off).
In the web dashboard: the Audit page (filters, chain check, Events from every
admin) and an Audit tab per cluster.

### Live metrics

```sh
cnpg-admin metrics pg-main -n db             # every signal, per instance
cnpg-admin metrics pg-main -n db --watch     # redraw every 15s, with rates
cnpg-admin metrics -A --fail-on critical     # one line per cluster; exit 3 on critical
```

cnpg-admin reads each instance's built-in exporter (port 9187) through the
Kubernetes API server's pod proxy, so nothing needs installing in the
cluster; it needs `get` on `pods/proxy` in the cluster's namespace. It grades
replication lag (seconds on replicas, bytes on the primary), connections
against `max_connections`, transactions per second, WAL archiving, WAL
waiting to archive, WAL held by inactive slots, the longest transaction,
transaction ID age, cache hit ratio, deadlocks, temp file writes and
requested checkpoints. Rates need two readings at least the exporter's cache
TTL apart (30s by default). History is kept in memory for an hour while
cnpg-admin runs. In the TUI press `M`; in the web dashboard open the Metrics
tab, and the fleet table gets a Metrics column with a TPS sparkline.

To read from Prometheus, Azure Monitor managed Prometheus (AKS) or Amazon
Managed Service for Prometheus (EKS) instead, however the metrics got there
(PodMonitor, the Azure add-on, an OpenTelemetry Collector), pass
`--metrics-url` or set a backend per context in
`~/.config/cnpg-admin/config.yaml`. Azure and AWS sign in with their
standard credential chains. History then comes from the backend (`--window
24h` in the CLI, up to 7 days in the web), and volume usage is added. See
[docs/metrics-backends.md](docs/metrics-backends.md).

To get the metrics there, `cnpg-admin monitoring setup` writes (or, with
`--apply`, creates after a dry run) a Prometheus Operator PodMonitor, an AKS
Azure Monitor PodMonitor, an OpenTelemetry Collector that remote-writes to
Prometheus or Amazon Managed Prometheus, or a plain scrape config, with
exporter TLS handled per cluster. `cnpg-admin monitoring check` then says
which instances the backend has. The web Metrics tab has the same, under
"Send metrics to a backend".

```sh
cnpg-admin monitoring setup -n db                      # detects the target, prints YAML
cnpg-admin monitoring setup -A --target otel --apply \
    --remote-write https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1234/api/v1/remote_write \
    --role-arn arn:aws:iam::123456789012:role/cnpg-otel
cnpg-admin monitoring check -A --metrics-url https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1234
```

### Fleet view (TUI)

```sh
cnpg-admin tui                               # every context, every namespace
cnpg-admin tui --context prod,staging -n db  # some contexts, one namespace
cnpg-admin tui --refresh 30s --timeout 5s    # refresh interval, per-context timeout
```

The dashboard lists every cluster with its context, health, ready instances,
primary, last backup and age, problems first. Contexts are read in parallel,
and one that can't be reached is listed under the table without hiding the
rest. Keys: `↑/↓` move, `enter` details, `R` restore, `D` databases and roles, `O` operate, `B` backups, `M` metrics, `A` audit log, `/` filter, `p` only problems,
`s` sort (health, context, name, age), `r` refresh, `?` help, `q` quit.

### Web dashboard

```sh
cnpg-admin serve                             # every context, on http://127.0.0.1:8484
cnpg-admin serve --context prod,staging -n db
cnpg-admin serve --addr 127.0.0.1:9000
```

Open the link it prints. The dashboard shows the fleet (health tiles, a
sortable, filterable table across contexts, unreachable contexts listed
apart) and, per cluster, its instances, conditions, services, recent events,
backups, databases and roles. From a cluster you can restore into a new
cluster (latest, a time, LSN, transaction ID, restore point or end of a
backup), create and drop databases and roles, back up now, switch over,
scale, read instance logs (a Logs tab) and show the connection credentials.

The dashboard has light and dark themes (the sun, moon and screen switch in
the header; the screen follows your system setting) and a command palette:
press ⌘K or Ctrl+K to jump to any cluster, page or cluster tab.

It acts as you, with your kubeconfig, so Kubernetes RBAC decides what it can
do; actions RBAC denies are greyed out (checked with
`SelfSubjectAccessReview`). Every change is built by the same core as the
CLI, checked by the API server in a server-side dry run, and shown with its
API calls and manifest before you apply it. Drops and restores ask you to
type the name. A checked plan is applied exactly as shown, once, within 10
minutes. Each applied change and password reveal goes to the audit log (see
Audit above) and a line on stderr.

Only the browser that opened the printed link can use it: the link's token
becomes an HttpOnly, SameSite=Strict cookie, changes need a custom header and
a same-origin `Origin`, and the `Host` header must be loopback (add names
with `--allowed-host`). It listens on 127.0.0.1 unless you pass `--addr`.

`--kubeconfig`, `KUBECONFIG` and `~/.kube/config` are read the same way as
`kubectl`, so exec plugins (EKS, GKE, AKS, OIDC) work unchanged.

#### Team mode (SSO)

For one shared dashboard, run `serve --auth oidc`. People sign in with your
identity provider (any OIDC provider: Entra ID, Okta, Google, Keycloak, Dex),
and every Kubernetes call impersonates the signed-in person, with their user
name and groups. Their own RBAC decides what they can see and change, buttons
are greyed out per person, the API server's audit log names them, and
cnpg-admin's audit lines carry `user=`. Single-user mode stays the default.

```sh
CNPG_ADMIN_OIDC_CLIENT_SECRET=... cnpg-admin serve --auth oidc --in-cluster \
  --addr :8484 --external-url https://cnpg-admin.example.com \
  --oidc-issuer https://login.example.com --oidc-client-id cnpg-admin \
  --oidc-username-prefix oidc: --oidc-groups-prefix oidc: \
  --oidc-scopes profile,email,offline_access --oidc-allowed-groups dba,platform
```

- Register `<external-url>/auth/callback` as the client's redirect URI.
  Sign-in uses the authorization code flow with PKCE, state and nonce.
- Map claims the way your API server does (`--oidc-username-claim`, default
  `email`; `--oidc-groups-claim`, default `groups`; `--oidc-username-prefix`,
  `--oidc-groups-prefix`), so RoleBindings written for `kubectl` users match.
  On AKS with Entra ID, use `--oidc-username-claim oid` or `upn` and group
  object IDs as your bindings do; on EKS, match your access entries or
  OIDC identity provider config. Identities that map to a `system:` user or
  group are refused.
- `--oidc-username-prefix` and `--oidc-groups-prefix` are required. The
  server can act as anyone, so without a prefix a name that the identity
  provider controls could match a user or group that already has rights in
  the cluster. Pass `-` for no prefix, as for the API server, once you have
  checked that cannot happen. The groups prefix is not needed with
  `--oidc-groups-claim -`.
- `--oidc-allowed-groups` admits only members of those groups.
- cnpg-admin's own credentials (the pod's service account with `--in-cluster`,
  or a kubeconfig) need only `impersonate` on users and groups:
  [`deploy/team-mode/rbac.yaml`](deploy/team-mode/rbac.yaml). That right can
  act as anyone, so guard the service account like a cluster-admin
  credential. [`deploy/team-mode/deployment.yaml`](deploy/team-mode/deployment.yaml)
  runs it (build the image with the `Dockerfile`); put HTTPS in front.
- Sessions live in memory for at most `--session-ttl` (default 8h): run one
  replica, and a restart signs everyone out.
- Every `--session-recheck` (default 15m) a session is checked again with
  the provider, using its refresh token. Someone removed there, or from the
  allowed groups, is signed out, and group changes take effect. Add
  `offline_access` to `--oidc-scopes` so the provider gives a refresh token
  (Google uses `access_type=offline` instead and is not covered). Without
  one a sign-in lasts at most one hour, and signing in again is the check.
  If the provider is unreachable a session carries on for up to an hour.
  A plan can only be viewed and applied by the person who made it.
- The audit log is one file on the server, so point `--audit-log` at a
  volume that outlives the pod (the Deployment mounts one). Kubernetes RBAC
  does not cover that file, so the Audit page shows each person only their
  own records; the shared view is the Events on each cluster, which RBAC
  does cover.
- With an `https` external URL the server sends `Strict-Transport-Security`.
- A metrics backend (Prometheus, Azure Monitor, Amazon Managed Prometheus) is
  queried with the server's own credentials, so the server asks the API
  server first whether the signed-in person may `get` `pods/proxy` in the
  cluster's namespace, the same right the live exporter needs.
- Sign-ins in progress are kept in an encrypted cookie, not on the server,
  and each person can have at most 20 plans waiting.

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
make web                # rebuild the web frontend (needs Node.js 22+)
```

Layout: `internal/core` holds all Kubernetes and CNPG logic; `internal/cli`,
`internal/tui` and `internal/web` only parse input and render core results.
Interfaces never call the Kubernetes API directly.

The web frontend is React and TypeScript in `web/`, built with Vite into
`internal/web/dist`, which is embedded in the binary and committed, so `go
build` and `go install` need no Node.js. After changing `web/`, run `make
web` and commit the result; CI fails if the committed build is stale. For
frontend work, run `cnpg-admin serve` and `npm run dev` in `web/`, which
proxies the API (open the Vite URL with `?token=` from the serve link).

The UI uses [shadcn/ui](https://ui.shadcn.com) components (copied into
`web/src/components/ui`, built on Radix) with Tailwind CSS v4 and Recharts.
Colours are CSS variables in `web/src/index.css`, light under `:root` and dark
under `.dark`; use them (`bg-card`, `text-muted-foreground`, `text-success`…)
rather than fixed colours, so both themes keep their WCAG AA contrast. Older
screens still use the classes in `web/src/styles.css`, which read the same
variables. Note two names differ from shadcn's: `--muted` is muted *text*
(shadcn's `--muted-foreground`) and `--accent` is the brand colour; the
surfaces are `--muted-background` and `--accent-background`. The server's
Content-Security-Policy allows styles only from the binary plus a per-page
nonce, so avoid libraries that inject `<style>` elements without one.

Targets CloudNativePG 1.30 and later. CNPG types come from
[`github.com/cloudnative-pg/api`](https://pkg.go.dev/github.com/cloudnative-pg/api).

## License

Apache 2.0
