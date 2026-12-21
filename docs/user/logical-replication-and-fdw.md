# Logical replication and foreign data

cnpg-admin declares logical replication and foreign data wrappers the way
CloudNativePG does: as `Publication` and `Subscription` resources, and as the
`fdws` and `servers` lists of a `Database` resource. The operator runs the
SQL. As for every change, the plan is dry-run by the API server first, and
drops ask you to type the name.

In the TUI press `L` (fleet or Operate screen); on the web use the
**Logical** and **FDW** tabs of a cluster.

## Publications

A publication says which tables of a database other servers can subscribe to.

```sh
cnpg-admin publication create orders_pub -c pg-main -n db --table sales.orders --table 'sales.items(id, sku, qty)'
cnpg-admin publication create everything -c pg-main --database shop --all-tables
cnpg-admin publication create sales_schema -c pg-main --schema sales --param publish=insert,update
cnpg-admin publication list -A
```

- A table is `schema.table` or `table`; `only schema.table` leaves out
  partitions and children; `(col, …)` publishes some columns (PostgreSQL 15+).
- `--schema` publishes every table in a schema (PostgreSQL 15+). PostgreSQL
  does not allow column lists in the same publication.
- `--all-tables` includes tables created later.
- The database defaults to the cluster's bootstrap database.

## Subscriptions

A subscription copies a publication's rows into a database of this cluster
and keeps them up to date. It connects through one of the cluster's
`externalClusters` entries (a *source*).

```sh
# Subscribe to a CNPG cluster: adds it as a source in the same change
cnpg-admin subscription create orders_sub -c pg-new -n db --publication orders_pub --from-cluster pg-main

# Through an existing source
cnpg-admin subscription create orders_sub -c pg-new --publication orders_pub --source legacy-db

cnpg-admin subscription sources pg-new     # sources, wal_level, slot sync
cnpg-admin subscription list -A
```

`--from-cluster NAME` (or `NAMESPACE/NAME`) adds an entry pointing at the
publisher's `-rw` service, connecting as `postgres` with the password in
Secret `PUBLISHER-superuser`, which exists only when the publisher has
`enableSuperuserAccess`. To connect as a role with the `REPLICATION`
attribute instead, pass `--source-user` and `--source-secret` (a Secret in
the subscriber's namespace with key `password`). The plan warns when the
Secret or the publication is missing.

![Logical tab](../images/web/cluster-logical.png)

Two things logical replication does not do:

- **Table definitions are not copied.** Create the tables on the
  subscriber first (for example with an `import` bootstrap or a migration).
- **Sequence values are not replicated.** Before moving writers to the
  subscriber, copy them. The kubectl cnpg plugin's
  `subscription sync-sequences` does this with SQL; cnpg-admin does not run
  SQL, so it leaves this out.

## Keeping logical replication through a failover

A logical replication slot lives on the primary. Without slot sync, a
failover or switchover leaves subscribers without their slot, and they must
be set up again. `cluster slots` edits `spec.replicationSlots`:

```sh
cnpg-admin cluster slots show pg-main -n db                 # does logical replication survive a failover?
cnpg-admin cluster slots set pg-main --logical-sync         # copy logical slots to the standbys
cnpg-admin cluster slots set pg-main --sync-replicas --exclude '^tmp_'   # copy user physical slots too
cnpg-admin cluster slots set pg-main --logical-sync=false   # asks you to type the cluster name
```

Logical slot sync needs PostgreSQL 17, or the `pg_failover_slots` extension in
`shared_preload_libraries` before 17 (otherwise the plan is refused). On 17
the plan also sets `hot_standby_feedback = on`, which PostgreSQL needs to copy
slots (`--no-feedback` leaves it), and warns that only slots created with
`failover = true` are copied: create subscriptions with the `failover: "true"`
parameter. It needs the operator's standby slots, which are on by default;
turning those off (`--ha=false`) asks for the cluster name. Changes take
effect by reload.

Web: the **Replication slots** card on the Config tab.

## Dropping

```sh
cnpg-admin subscription drop orders_sub -c pg-new      # DROP SUBSCRIPTION: stops replication, drops its slot
cnpg-admin publication drop orders_pub -c pg-main      # DROP PUBLICATION: subscribers stop receiving changes
cnpg-admin publication drop orders_pub -c pg-main --keep   # delete the resource only
```

A drop sets the reclaim policy to `delete` and deletes the resource, so the
operator drops the object. `--keep` deletes only the resource and leaves the
object in PostgreSQL, unmanaged. No table data is removed either way.

## Foreign data wrappers and servers

Wrappers and foreign servers let a database query other servers, such as
another PostgreSQL through `postgres_fdw`.

```sh
cnpg-admin fdw set postgres_fdw -c pg-main -d shop --grant app        # also declares the extension
cnpg-admin foreign-server set erp -c pg-main -d shop --fdw postgres_fdw \
  --option host=erp.example.com --option dbname=erp --grant app
cnpg-admin foreign-server set erp -c pg-main -d shop --option port=5433 --remove-option dbname --revoke public
cnpg-admin fdw list -A
cnpg-admin foreign-server remove erp -c pg-main -d shop
cnpg-admin fdw remove postgres_fdw -c pg-main -d shop
```

- `set` adds or changes; only what you pass changes. The database must be
  declared by a `Database` resource.
- A new wrapper also declares the extension of the same name
  (`--no-extension` to skip). `postgres_fdw` and `file_fdw` ship with
  PostgreSQL; others must be in the cluster's image.
- A server cannot move to another wrapper, and a wrapper cannot be removed
  while a declared server uses it.
- Remove sets the object to `ensure: absent`; the operator drops it.
- **User mappings are not managed by CNPG.** Create them with SQL. For the
  same reason, credential options such as `password` are refused: they would
  be stored in the Database resource in plain text.

![FDW tab](../images/web/cluster-fdw.png)
