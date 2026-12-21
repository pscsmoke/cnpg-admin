# Terminal UI (TUI)

```sh
cnpg-admin tui                               # every context, every namespace
cnpg-admin tui --context prod,staging -n db  # some contexts, one namespace
cnpg-admin tui --refresh 30s --timeout 5s    # refresh interval, per-context timeout
```

The TUI is a live dashboard of every CNPG cluster across your contexts,
with screens to operate the selected cluster. It does everything the web
dashboard does, with the same plans and checks. Press `?` at any time on
the fleet screen for the keys; every other screen shows its keys at the
bottom.

- [Fleet](#fleet)
- [Cluster screens](#cluster-screens)
- [Making a change](#making-a-change)
- [Key reference](#key-reference)

## Fleet

![TUI fleet](../images/tui/tui-fleet.png)

Every cluster with its context, namespace, health, ready instances,
primary, last backup, backup grade, version check and age, problems first.
Contexts are read in parallel; one that cannot be reached is listed under
the table with its error and never hides the rest.

- `/` filters by context, namespace, name or health. Words are combined,
  so `prod-eu orders-db` finds one cluster.
- `p` shows only clusters that are not healthy or have backup, version or
  certificate warnings.
- `s` cycles the sort: health, context, name, age.
- `enter` (or `d`) opens the details of the selected cluster.

![TUI filter and details](../images/tui/tui-detail.png)

## Cluster screens

Select a cluster and press a key:

| Key | Screen |
| --- | ------ |
| `O` | **Operate**: instances, and back up now, switch over, scale, restart, fence, destroy, hibernate, maintenance window, promote/demote, config, logs, credentials, query audit, report, delete |
| `M` | **Metrics**: live signals per instance with warning and critical marks |
| `B` | **Backups**: health, schedules, Backups |
| `D` | **Databases and roles** |
| `P` | **Poolers** (PgBouncer) |
| `C` | **Client certificates** |
| `L` | **Logical replication and foreign data** |
| `U` | **Upgrade** PostgreSQL |
| `R` | **Restore** into a new cluster, optionally to a point in time |
| `N` | **New cluster** from a preset |
| `A` | **Admin audit log** (not tied to a cluster) |

### Operate

![TUI operate screen](../images/tui/tui-operate.png)

The instances of the cluster with role and status; `↑/↓` picks the
instance that per-instance actions (switch over, restart, fence) apply to.

### Metrics

![TUI metrics](../images/tui/tui-metrics.png)

Every signal per instance and for the cluster, refreshed while you watch.
Rates (TPS, cache hit ratio, deadlocks, temp writes) appear after two
readings 30 seconds apart.

### Backups

![TUI backups](../images/tui/tui-backups.png)

### Databases and roles

![TUI databases and roles](../images/tui/tui-databases.png)

### Admin audit log

![TUI audit log](../images/tui/tui-audit.png)

`enter` shows a record in full: plan details, API calls, result and error.

## Making a change

Every action builds a plan and shows it: what will happen, the API calls,
warnings and, for configuration, a diff. The plan has already passed the
API server's dry run. Then:

- `y` applies a plan that does not need typing, `n` or `esc` goes back.
- For risky changes, type the name shown (the cluster, instance, database or
  role) and press `enter`.

Nothing changes until you confirm. See [Getting
started](README.md#every-change-is-a-plan).

## Key reference

### Fleet

| Key | Action |
| --- | ------ |
| `↑/k` `↓/j` | move |
| `pgup` `pgdn` | page |
| `g` `G` | first, last |
| `enter` `d` | show or hide cluster details |
| `/` | filter by context, namespace, name or health |
| `esc` | close details, clear the filter |
| `p` | only clusters with problems |
| `s` | sort by health, context, name or age |
| `r` | refresh now |
| `?` | help |
| `q` | quit |
| `N` `R` `D` `O` `B` `P` `C` `L` `U` `M` `A` | screens, see above |

### Operate (`O`)

| Key | Action |
| --- | ------ |
| `↑/↓` | pick an instance |
| `b` | back up now |
| `B` | backups and schedules |
| `w` | switch over to the selected instance |
| `i` | scale (change the number of instances) |
| `x` / `X` | restart the selected instance / the whole cluster (rolling) |
| `f` / `F` | fence or unfence the selected instance / all instances |
| `h` | hibernate or wake the cluster |
| `z` / `Z` | destroy the selected instance, keeping / deleting its volumes |
| `m` / `M` | open or close the node maintenance window / open it with reusePVC off, or flip reusePVC |
| `p` | promote or demote a replica cluster |
| `e` | configuration: parameters, resources, volumes |
| `l` | logs |
| `c` | connection credentials |
| `a` | query audit (pgaudit) |
| `P` | poolers |
| `u` | upgrade |
| `D` | write a diagnostics report to the current directory |
| `d` | delete the cluster |
| `r` | refresh |
| `R` | reload the cluster (reread Secrets and ConfigMaps) |
| `esc` | back |

Inside the operate screen:

| Screen | Keys |
| ------ | ---- |
| Logs (`l`) | `↑/↓` `pgup/pgdn` scroll · `g/G` oldest/newest · `tab` next instance · `a` all instances · `f` follow · `r` reload |
| Credentials (`c`) | `v` show or hide the password (audited) · `s` app or superuser |
| Config (`e`) | type edits on one line, such as `work_mem=16MB -max_wal_size resources.requests.memory=8Gi storage.size=100Gi`; `↑/↓` picks a parameter, `tab` copies it to the edit line; `enter` checks; `ctrl+r` reloads |
| Query audit (`a`) | `e` turn on or change classes · `o` turn off · `r` reload |
| Scale (`i`) | `+/-` or type a number · `enter` check |

### Backups (`B`)

| Key | Action |
| --- | ------ |
| `↑/↓` | pick a schedule |
| `n` | new schedule (6-field cron with seconds first, or `@daily`; `tab` changes the method) |
| `e` | edit the cron |
| `s` | suspend or resume |
| `x` | delete the schedule |
| `b` | back up now |
| `a` | archive to a backup target (ObjectStore) |
| `A` | stop archiving |
| `m` | migrate in-core Barman Cloud to the plugin |

### Databases and roles (`D`)

| Key | Action |
| --- | ------ |
| `n` | new database |
| `a` | add a role |
| `x` | drop (type the name to confirm) |
| `K` | stop managing, keep the data |

### Poolers (`P`)

| Key | Action |
| --- | ------ |
| `n` | new pooler |
| `p` | pause or resume |
| `+` / `-` | instances |
| `t` | session or transaction pool mode |
| `x` | delete |

### Client certificates (`C`)

Every client certificate the cluster's CA signed, who renews it (the
operator or nobody), its expiry and whether a pg_hba `cert` rule lets it in.

| Key | Action |
| --- | ------ |
| `n` | new certificate: issued by the operator (a `DatabaseRole`) or signed by cnpg-admin, optionally with a pg_hba rule |
| `R` | renew (certificates cnpg-admin signed) |
| `x` / `X` | revoke / revoke and remove the user's pg_hba rule |
| `r` | reload |

See [Client certificates](databases-and-roles.md#client-certificates-passwordless-login).

### Logical replication and foreign data (`L`)

One list of the cluster's publications, subscriptions, foreign data
wrappers and foreign servers, with their status.

| Key | Action |
| --- | ------ |
| `n` | new publication (tables as `schema.table, …`, or `*` for all tables) |
| `s` | new subscription (from a source of this cluster, or a CNPG cluster) |
| `f` | add a foreign data wrapper to a database |
| `v` | add a foreign server (options as `host=… dbname=…`) |
| `x` | drop the selected item |
| `K` | drop a publication or subscription's resource, keep the object |
| `r` | reload |

See [Logical replication and foreign data](logical-replication-and-fdw.md).

### Help

![TUI help](../images/tui/tui-help.png)

The help screen also explains each health, backup and check grade.
