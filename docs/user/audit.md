# Audit

cnpg-admin keeps two kinds of audit trail:

- **Admin audit**: what was changed *with cnpg-admin*: every change it
  applied and every password it revealed, from the CLI, the TUI or the web
  dashboard.
- **Query audit**: what was run *inside PostgreSQL*, recorded by the
  pgaudit extension, which cnpg-admin turns on and reads back for you.

How the admin audit trail is stored, kept and protected is in the admin
guide: [Audit logging](../admin/audit.md).

## Admin audit: what cnpg-admin changed

```sh
cnpg-admin audit log --since 24h                     # every change and password reveal, newest first
cnpg-admin audit log --cluster db/orders --result failed -o json
cnpg-admin audit verify                              # check the chain and signatures (exit 3 if broken)
cnpg-admin audit verify --events                     # and compare with the Events on the clusters
cnpg-admin audit events -A                           # Events cnpg-admin wrote, from every admin
```

Each record has the time, the Kubernetes user the API server authenticated,
the local account and host, the interface (`cli`, `tui`, `web`), context,
cluster, the plan (title, details, API calls), the result and any error. A
failed change is recorded too.

Records go to a file on the machine where cnpg-admin runs, so `audit log`
shows what was done from *this* machine (or, in team mode, from the shared
server). To see changes made by other admins from their machines, look at
the **Events**: each change is also a Kubernetes Event on the PostgreSQL
cluster (reason such as `AdminDatabaseDropApplied`, reporting controller
`cnpg-admin`), visible with `cnpg-admin audit events` or `kubectl describe
cluster`. The API server keeps Events for about an hour by default.

- **TUI:** `A` on the fleet; `enter` shows a record in full.
- **Web:** **Audit log** in the sidebar (filters, **Verify chain**, and
  Events from every admin per context), and on each cluster's **Audit**
  tab, the changes made to that cluster.

![Audit log page](../images/web/audit-log.png)

## Query audit: statements inside PostgreSQL

```sh
cnpg-admin cluster query-audit show orders -n db
cnpg-admin cluster query-audit set orders --log ddl,role,write -n db   # first time restarts PostgreSQL
cnpg-admin cluster query-audit logs orders --since 1h --class DDL
cnpg-admin cluster query-audit logs orders --user orders_app --grep "DROP"
cnpg-admin cluster query-audit off orders -n db
```

`query-audit set` writes `pgaudit.*` parameters into the Cluster's
`spec.postgresql.parameters`; CNPG then adds pgaudit to
`shared_preload_libraries` and runs `CREATE EXTENSION` in every database.

- **Turning it on or off restarts PostgreSQL.** The plan says how (from
  `primaryUpdateStrategy` and `primaryUpdateMethod`) and asks you to type
  the cluster name. Changing classes later is a reload.
- **Classes:** `read`, `write`, `function`, `role`, `ddl`, `misc`,
  `misc_set` and `all` (prefix with `-` to exclude). The default is
  `ddl,role`: schema changes and permission changes, which are low volume.
  `read` and `write` log every query and can produce a lot of log.
- **The image must include pgaudit.** CNPG's standard images do; minimal
  ones do not.
- `query-audit logs` reads the pgaudit records from every instance's log
  and filters them by user, database, class, command or text.

Pod logs are short-lived: when a pod restarts or its log rotates, older
records are gone. Ship instance logs to your log store (Loki, Elasticsearch,
CloudWatch, Azure Monitor...) to keep query audit records.

- **TUI:** `O` then `a`: settings and audited statements; `e` change
  classes, `o` turn off.
- **Web:** the cluster's **Audit** tab.

![Query audit tab](../images/web/cluster-query-audit.png)
