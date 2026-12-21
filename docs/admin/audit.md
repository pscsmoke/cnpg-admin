# Audit logging

cnpg-admin keeps an **admin audit** trail of what was changed with it, and
can turn on and read a **query audit** trail of statements run inside
PostgreSQL (pgaudit). How people use them is in the user guide's
[Audit](../user/audit.md); this page is about where they live, how they are
protected, and how to keep them.

- [Admin audit: the local file](#admin-audit-the-local-file)
- [Admin audit: Kubernetes Events](#admin-audit-kubernetes-events)
- [Other audit trails you already have](#other-audit-trails-you-already-have)
- [Query audit: pgaudit](#query-audit-pgaudit)
- [Retention and shipping](#retention-and-shipping)

## Admin audit: the local file

Every change cnpg-admin applies (CLI, TUI or web) and every password it
reveals is appended as two JSON lines under one ID (a `started` line before
it runs, then the outcome) to:

1. `--audit-log PATH`, else
2. `$CNPG_ADMIN_AUDIT_LOG`, else
3. `$XDG_STATE_HOME/cnpg-admin/audit.jsonl`, else
4. `~/.local/state/cnpg-admin/audit.jsonl`.

`off` turns it off. The file is created with owner-only permissions.

A record:

```json
{
  "id": "172f7fea30dd3b44",
  "time": "2026-12-21T02:57:00.207306584Z",
  "interface": "cli",
  "actor": { "kubeUser": "admin@example.com", "source": "kubeconfig", "osUser": "alice", "host": "alice-laptop" },
  "context": "prod-eu",
  "action": "database.create",
  "namespace": "orders",
  "cluster": "orders-db",
  "title": "Create database analytics on cluster orders/orders-db",
  "details": [{ "label": "Owner", "value": "reporting_ro" }],
  "steps": [{ "verb": "create", "kind": "Database", "namespace": "orders", "name": "orders-db-analytics" }],
  "result": "applied",
  "durationMs": 4,
  "event": "written",
  "prev": "…sha256 of the previous line…",
  "mac": "…HMAC-SHA256, when a key is set…"
}
```

| Field | Meaning |
| ----- | ------- |
| `actor.kubeUser`, `actor.groups` | The Kubernetes identity the API server authenticated (from `SelfSubjectReview`), or in team mode the signed-in person. |
| `actor.source` | `kubeconfig` or `oidc`. |
| `actor.osUser`, `actor.host`, `actor.remote` | The local account and machine, or the browser's address in team mode. |
| `interface` | `cli`, `tui` or `web`. |
| `action` | Such as `cluster.switchover`, `database.drop`, `credentials.reveal`, `clientcert.reveal`. |
| `details`, `diff`, `steps` | What the plan said and the exact API calls. |
| `result`, `error` | `started`, then `applied`, `failed` or `revealed`, and the error for a failure. |
| `event` | Whether the Kubernetes Event was written (or why not). |
| `prev` | SHA-256 of the previous line: the hash chain. |

**Fail-closed.** The `started` line is written before the change runs; if
it cannot be written, the change is refused. So nothing takes effect
unrecorded, even if cnpg-admin is killed half way: `audit verify` lists
actions that started and have no outcome. In a container, mount a writable
volume for the file (the team mode Deployment does).

**Tamper evidence.** Each line carries the hash of the line before it, so
`cnpg-admin audit verify` detects edited, removed or inserted lines and
exits 3 if the chain is broken. It prints the last hash: keep it somewhere
else (a ticket, a log store) to also notice lines cut from the end.

The chain alone only shows careless edits, because someone who can write the
file can change a record and recompute every hash after it. Two things close
that gap:

- **A signing key.** Put at least 16 random bytes in a file and pass
  `--audit-key-file` (or `$CNPG_ADMIN_AUDIT_KEY_FILE`, or the key itself in
  `$CNPG_ADMIN_AUDIT_KEY`). Every record then carries an HMAC-SHA256, and
  `audit verify` with the key finds any record that was changed, forged or
  written without it. Keep the key where the log's writers cannot read it,
  such as a Kubernetes Secret (the team mode Deployment reads one) or a
  root-owned file. Generate one with `openssl rand -hex 32`.
- **Events as anchors.** Each Event carries a hash of the file as it stood
  when the action began. `audit verify --events` compares the file with the
  Events on your clusters, so a file that was rewritten or shortened does
  not match. This covers the last hour or so, unless you ship Events
  elsewhere.

**Who sees it.** The file is local. In single-user mode, each admin's
records are on their own machine. In team mode it is one file on the
server; the web Audit page shows each person only their own records,
because Kubernetes RBAC does not cover the file.

## Admin audit: Kubernetes Events

With `--audit-events` (on by default), each record is also written as a
Kubernetes Event (`events.k8s.io/v1`) on the PostgreSQL `Cluster`:

- reason such as `AdminDatabaseDropApplied`, reporting controller
  `cnpg-admin`, label `app.kubernetes.io/managed-by=cnpg-admin`,
- visible with `kubectl describe cluster`, `kubectl get events`,
  `cnpg-admin audit events -A` and the web Audit page,
- protected by RBAC like any Event, and shared: everyone sees changes made
  from every admin's machine.

The API server keeps Events for about an hour by default (`--event-ttl`),
so they are a live team view, not a lasting record. Not being allowed to
create Events never blocks a change; the record notes it.

## Other audit trails you already have

Because cnpg-admin acts as the caller (or impersonates them), the
**Kubernetes API server audit log** records every call with the real user
(and, in team mode, the impersonating service account). On managed
Kubernetes this is the control plane audit log (AKS diagnostic settings,
EKS control plane logging, GKE Cloud Audit Logs). It is the authoritative
record of what changed in the cluster; cnpg-admin's log adds the intent
(the plan in words) and password reveals, which the API server only sees as
a Secret read.

## Query audit: pgaudit

`cnpg-admin cluster query-audit set` writes `pgaudit.*` parameters into the
Cluster's `spec.postgresql.parameters`; CNPG adds pgaudit to
`shared_preload_libraries` and creates the extension in every database.

| Decision | Recommendation |
| -------- | -------------- |
| Classes | Start with the default `ddl,role` (schema and permission changes, low volume). Add `write` for data changes on sensitive clusters. `read` and `all` log every query: use with care. |
| Parameters | `--log-parameter` logs bind values, which can include personal data. Off by default. |
| Restarts | Turning pgaudit on or off restarts PostgreSQL; changing classes later does not. Do it in a maintenance window. |
| Images | CNPG's standard images include pgaudit; minimal images do not. |

pgaudit writes to the instance logs as JSON records (`logger: pgaudit`).
cnpg-admin reads them back from the pod logs, which are short-lived.

## Retention and shipping

| Trail | Lasts | To keep it |
| ----- | ----- | ---------- |
| Local audit file | Until you delete it | Back it up, or ship it with your log agent (Fluent Bit, Vector, the OpenTelemetry Collector `filelog` receiver) to your log store. Keep the last `audit verify` hash elsewhere. |
| Events | About an hour | An event exporter (for example the OpenTelemetry Collector `k8sobjects` receiver watching events) or your platform's event export. Filter on `reportingController=cnpg-admin`. |
| pgaudit records | Until the pod's log rotates or the pod is replaced | Collect instance logs cluster-wide (Loki, Elasticsearch, CloudWatch, Azure Monitor Logs). Filter on `logger=pgaudit`. |
| API server audit log | Your platform's setting | Enable control plane audit logging. |
