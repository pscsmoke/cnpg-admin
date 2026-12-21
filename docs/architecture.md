# Architecture

cnpg-admin is one Go binary with three interfaces (CLI, TUI and web
dashboard) on one shared core. It talks only to the Kubernetes API server:
it never writes to PostgreSQL, and it installs nothing in your clusters.
Read-only inspection runs psql through `pods/exec`, and the read-only query
console connects through `pods/portforward`.
Every change is a CloudNativePG (CNPG) or Kubernetes resource that the CNPG
operator then acts on.

- [Goals and constraints](#goals-and-constraints)
- [The big picture](#the-big-picture)
- [Code layout](#code-layout)
- [How a change flows: plans](#how-a-change-flows-plans)
- [Reading the fleet](#reading-the-fleet)
- [Identity and permissions](#identity-and-permissions)
- [The web server](#the-web-server)
- [Audit](#audit)
- [Metrics](#metrics)
- [Logs and query audit](#logs-and-query-audit)
- [Configuration and state on disk](#configuration-and-state-on-disk)
- [Testing](#testing)
- [Design decisions](#design-decisions)

## Goals and constraints

| Goal | How |
| ---- | --- |
| One tool for every CNPG cluster you can reach | Reads every kubeconfig context in parallel; one unreachable context never hides the others. |
| Three interfaces that behave the same | All Kubernetes and CNPG logic lives in `internal/core`; the CLI, TUI and web only parse input and render results. |
| Nothing new to trust | Acts with your own credentials (kubeconfig, or impersonation of the signed-in person in team mode). Kubernetes RBAC is the permission model. |
| Safe changes | Every change is a plan: built by the core, dry-run by the API server (and CNPG's admission webhooks), shown in full, confirmed, then applied exactly as shown. |
| Declarative, GitOps-friendly | Changes are CNPG resources (`Cluster`, `Database`, `DatabaseRole`, `Backup`, `ScheduledBackup`, `Pooler`). `-o yaml` prints the manifest instead of applying it. |
| Nothing to install in clusters | Metrics come from each instance's exporter through the API server's pod proxy; logs through `pods/log`. A Prometheus-compatible backend is optional. |
| Auditable | Every change and password reveal is written to a hash-chained local log and, optionally, as a Kubernetes Event on the cluster. |

Targets: CloudNativePG 1.30 and later (some features need 1.31, such as
operator-generated role passwords); PostgreSQL 13 to 19.

## The big picture

```mermaid
flowchart LR
  subgraph you[Your machine or a pod]
    direction TB
    CLI[CLI<br/>Cobra]
    TUI[TUI<br/>Bubble Tea]
    WEB[Web server<br/>net/http + embedded React]
    CORE[internal/core<br/>clusters, plans, backups, restore,<br/>metrics, audit, support checks]
    CLI --> CORE
    TUI --> CORE
    WEB --> CORE
    AUDIT[(audit.jsonl<br/>hash-chained)]
    CORE --> AUDIT
  end
  BROWSER[Browser] -- HTTPS / loopback --> WEB
  IDP[OIDC identity provider] -. team mode sign-in .-> WEB
  subgraph k8s[Each Kubernetes context]
    direction TB
    API[API server<br/>RBAC, dry run, webhooks]
    OP[CNPG operator]
    PG[(PostgreSQL instances<br/>+ exporter :9187)]
    API --> OP --> PG
    API -- pod proxy / pods/log --> PG
  end
  CORE -- client-go, as you --> API
  CORE -. optional PromQL .-> PROM[(Prometheus / Azure Monitor /<br/>Amazon Managed Prometheus)]
```

The binary embeds the built web frontend, so `go install` gives you all
three interfaces with no Node.js and no other files.

## Code layout

```
cmd/cnpg-admin/          main: calls internal/cli
internal/cli/            Cobra commands; flags, prompts, table/JSON/YAML output
internal/tui/            Bubble Tea v2 models and views (fleet, detail, ops, metrics, ...)
internal/web/            HTTP API, auth (token or OIDC), plan store, embedded dist/
web/                     React 19 + TypeScript + Vite + Tailwind v4 + shadcn/ui
internal/core/
  kube/                  kubeconfig loading, clients per context, impersonation (ConnectAs)
  fleet/                 parallel, per-context-timeout reads across contexts
  cluster/               list/summarize/health, detail, lifecycle (switchover, scale,
                         hibernate, fence, restart, replica clusters), config, upgrade, delete
  change/                Plan, Step, dry run with strict field validation, apply, diff
  provision/             new-cluster presets (dev, ha, ha-sync) and backups
  restore/  backup/      restore and PITR planning; Backups, ScheduledBackups, backup health
  database/ role/        Database and DatabaseRole resources, spec.managed.roles
  pooler/                PgBouncer Pooler resources
  credentials/           connection details from the app/superuser Secret
  podlog/                instance logs (one or all instances), pgaudit record parsing
  metrics/               exporter and PromQL sources, signals, thresholds, history store
  monitoring/            PodMonitor / Azure / OTel Collector / scrape config generation
  support/               PostgreSQL and operator end-of-life table, certificate expiry
  report/                diagnostics report (Markdown or JSON)
  audit/                 hash-chained JSONL log, Kubernetes Events, verify
  access/                SelfSubjectAccessReview checks (what buttons to grey out)
  capability/            which CNPG CRDs and plugins a context serves
  config/                ~/.config/cnpg-admin/config.yaml
hack/demo/               seeded envtest fleet for trying the tool and taking screenshots
test/integration/        CLI against a real API server with the CNPG CRDs (envtest)
deploy/team-mode/        RBAC and Deployment for a shared, SSO-protected dashboard
```

The rule that keeps the interfaces consistent: **interfaces never call the
Kubernetes API directly.** If the web dashboard needs something, the core
gets a function for it, and the CLI and TUI can use it too.

## How a change flows: plans

Every write goes through `internal/core/change.Plan`. A plan is a list of
API calls (`Steps`), a human description (`Title`, `Details`, `Warnings`,
an optional field-by-field `Diff`), and whether it is destructive and what
must be typed to confirm it.

```mermaid
sequenceDiagram
  autonumber
  actor U as You
  participant I as CLI / TUI / Web
  participant C as core (planner)
  participant A as API server + CNPG webhooks
  participant L as Audit log
  U->>I: switch over orders-db to orders-db-2
  I->>C: PlanSwitchover(...)
  C->>A: read Cluster, pods, ...
  C-->>I: Plan{steps, details, warnings, confirm}
  I->>A: dry run every step (dryRun=All, strict fields)
  A-->>I: ok, or the exact error
  I-->>U: show plan, API calls, manifest, diff
  U->>I: type "orders-db-2" to confirm
  I->>L: append a "started" record (refuse if it can't be written)
  I->>A: apply steps (patches carry test ops / preconditions)
  A-->>I: result
  I->>L: append the outcome record (+ Kubernetes Event on the cluster)
```

Properties every planner keeps:

- **Dry run first.** The API server and CNPG's admission webhooks check
  the change before you see it. Strict field validation makes an older
  CNPG reject a field it does not know rather than silently dropping it.
- **Apply exactly what was shown.** Patches carry JSON-patch `test`
  operations or UID preconditions, so a change is refused if what it was
  based on moved (a failover since the switchover was planned, a pod
  recreated since its restart was planned, a parameter edited by someone
  else).
- **Confirmation scales with risk.** Destructive plans (drops, deletes,
  scale down, switchover, restore, major upgrades) ask you to type a name;
  `--yes` skips that in scripts.
- **Creates never overwrite.** Restore and create refuse names that exist,
  and restores never write WAL into the archive they restored from.
- **Retain by default.** New `Database` and `DatabaseRole` resources use
  the `retain` reclaim policy, so deleting one by hand never drops data;
  cnpg-admin's drop sets `delete` explicitly as one of its steps.

In the web server, plans live server-side (see below), so the browser can
only apply a plan the server built and checked.

## Reading the fleet

`internal/core/fleet` fans out one goroutine per kubeconfig context with a
per-context timeout, lists `Cluster` resources (and, for the fleet's
columns, Backups, ScheduledBackups, the operator Deployment and pods), and
returns per-context errors alongside the results. `cluster.Summarize`
turns each Cluster's status into a health:

| Health | From the Cluster status |
| ------ | ----------------------- |
| Healthy | The operator reports a healthy phase and every instance is ready. |
| Degraded | Some instances are not ready, or none are; or failover is blocked or an instance diverged (see [failover readiness](user/monitoring.md#failover-readiness)). |
| Working | The operator is acting: a switchover, upgrade, new replica. |
| Unknown | No status yet. |

Backup health (`backup.Assess`) and support checks (`support.CheckCluster`)
are pure functions over what was read, so the fleet can grade many
clusters from one list of each kind. The TUI polls (default 15s); the web
frontend polls the JSON API.

## Identity and permissions

cnpg-admin has no permission system of its own. Every call is made as a
Kubernetes identity, and the API server's RBAC decides:

- **CLI, TUI and single-user web:** your kubeconfig, loaded the same way as
  `kubectl` (`--kubeconfig`, `KUBECONFIG`, `~/.kube/config`), so exec
  plugins for EKS, GKE, AKS and OIDC work unchanged.
- **Team mode web (`serve --auth oidc`):** people sign in with OIDC; the
  server's own credentials can only `impersonate`, and every call carries
  the signed-in person's user name and groups (`kube.Loader.ConnectAs`).
  Identities that map to `system:` users or groups are refused.

To grey out buttons, the web server asks the API server what the current
identity may do with `SelfSubjectAccessReview` (`internal/core/access`).
That is a convenience; the real check is the API server refusing the call.
See [admin/permissions.md](admin/permissions.md) for the verbs each feature
needs.

## The web server

```mermaid
flowchart TB
  subgraph server[cnpg-admin serve]
    G[Guard<br/>token cookie or OIDC session,<br/>Host + Origin checks, CSRF header] --> R[JSON API /api/...]
    R --> P[Plan store<br/>id → plan, owner, expiry 10 min,<br/>apply once]
    R --> M[Metrics collectors<br/>one per context or per person]
    R --> CORE[internal/core]
    S[Static SPA<br/>embedded dist/, CSP with per-response nonce] 
  end
```

- **Single-user mode (default).** Listens on `127.0.0.1:8484`. The printed
  link carries a random token that becomes an `HttpOnly`, `SameSite=Strict`
  cookie. API writes need a custom header and a same-origin `Origin`; the
  `Host` header must be loopback or listed with `--allowed-host`.
- **Team mode.** OIDC authorization code flow with PKCE, state and nonce
  (`coreos/go-oidc`); sign-ins in progress live in an encrypted cookie.
  Sessions are in memory (one replica; restart signs everyone out) and are
  re-checked with the provider via the refresh token. Plans are bound to
  the person who made them, at most 20 waiting each. HSTS when
  the external URL is `https`.
- **Plans are server-side.** `POST .../plan` builds and dry-runs a plan and
  returns its id; `POST /api/plans/{id}/apply` applies it once, within 10
  minutes, only for its owner. The browser cannot submit arbitrary
  manifests.
- **Frontend.** React + TypeScript built by Vite into `internal/web/dist`,
  committed and embedded with `go:embed`. Routes are in the URL hash, so
  the server serves one page. A strict Content-Security-Policy allows
  scripts and styles only from the binary plus a per-response nonce.
- **Hardening.** `http.Server` read/write/idle timeouts, gzip for assets,
  terminal control characters stripped from logs before they are shown.

## Audit

Two separate trails, both described in [admin/audit.md](admin/audit.md):

- **Admin audit (what cnpg-admin changed).** `internal/core/audit` writes
  two JSON lines per change or password reveal, under one ID: `started`
  before it runs (fail-closed: if that cannot be written, the change does
  not run) and the outcome after. Each line carries the SHA-256 of the
  previous line and, with a key (`--audit-key-file`), an HMAC-SHA256, to
  `~/.local/state/cnpg-admin/audit.jsonl` (or `--audit-log`). With `--audit-events` (default on)
  each record is also a Kubernetes Event on the PostgreSQL `Cluster`
  (`reportingController: cnpg-admin`), which RBAC covers and every admin
  can see. Each Event carries a hash of the file as it stood when the
  action began, so `audit verify --events` can anchor the file to them.
- **Query audit (statements inside PostgreSQL).** pgaudit, turned on by
  writing `pgaudit.*` parameters into the Cluster spec; CNPG loads the
  library and creates the extension. cnpg-admin reads the pgaudit JSON
  records back from the instance logs.

## Metrics

```mermaid
flowchart LR
  subgraph src[metrics.Source]
    E[Exporter source<br/>GET pods/NAME:9187/proxy/metrics]
    Q[Query source<br/>PromQL instant and range queries<br/>Prometheus, Azure, AWS SigV4]
  end
  E --> RAW[Raw samples]
  Q --> RAW
  RAW --> SIG[Signals<br/>lag, connections, TPS, archiving,<br/>slots, XID age, cache hit, ...]
  SIG --> LVL[Levels and findings<br/>warn / critical thresholds]
  SIG --> ST[(In-memory history<br/>1 hour, exporter source only)]
```

By default each instance's built-in exporter is read through the API
server's pod proxy, so nothing is installed and access is `get pods/proxy`.
Rates (TPS, cache hit ratio, deadlocks, temp writes) need two readings
30s+ apart; history lasts while cnpg-admin runs. With a
Prometheus-compatible backend configured per context, history and volume
usage come from the backend instead. `internal/core/monitoring` writes the
PodMonitor, Azure Monitor PodMonitor, OpenTelemetry Collector or scrape
config that gets the metrics there. See
[admin/metrics-backends.md](admin/metrics-backends.md).

## Logs and query audit

`internal/core/podlog` reads `pods/log` for one instance, or all instances
merged by time (with follow). CNPG writes JSON lines; cnpg-admin renders the
PostgreSQL record (`logger: postgres`) and pgaudit records (`logger:
pgaudit`) readably, and strips terminal control characters from every field
so a crafted log line cannot repaint your terminal.

## Configuration and state on disk

| What | Where |
| ---- | ----- |
| Kubeconfig | `--kubeconfig`, `$KUBECONFIG`, `~/.kube/config` |
| Settings (metrics backends) | `~/.config/cnpg-admin/config.yaml` or `--config` |
| Admin audit log | `~/.local/state/cnpg-admin/audit.jsonl`, `$XDG_STATE_HOME`, `$CNPG_ADMIN_AUDIT_LOG` or `--audit-log` |
| Audit signing key | `--audit-key-file`, `$CNPG_ADMIN_AUDIT_KEY_FILE` or `$CNPG_ADMIN_AUDIT_KEY` |
| Team mode client secret | `$CNPG_ADMIN_OIDC_CLIENT_SECRET` |

Nothing else is stored: no database, no cache, no session files.

## Testing

| Layer | How |
| ----- | --- |
| Core logic | Unit tests with controller-runtime's fake client and golden inputs (`make test`). |
| CLI end to end | `make test-integration`: envtest starts a real kube-apiserver and etcd with the CNPG release CRDs (CI runs CNPG 1.30 and 1.31), so dry runs, strict field validation and RBAC are real. |
| Live operator | `make test-e2e` (E2E workflow on kind): the CLI creates, changes and deletes a real cluster and waits for the operator to act on each change. |
| Web | Go handler tests per API; `make web-check` fails if the committed frontend build is stale. |
| CLI reference | `make docs-check` fails if `docs/reference/cli.md` does not match the commands. |
| Manual and screenshots | `make demo` seeds a fake fleet (envtest plus a fake exporter and kubelet); `make screenshots` drives the web UI with Playwright and the TUI in tmux. |

There is no CNPG operator in these tests, so behaviour that depends on the
operator acting on a change is checked against CNPG's documentation and
source, not executed.

## Design decisions

| Decision | Why |
| -------- | --- |
| Go, one binary | Same language as Kubernetes and CNPG; CNPG's API types come from `github.com/cloudnative-pg/api`; easy to ship. |
| CRDs only for changes; SQL only to read | No database credentials for changes, works through RBAC and the API server, matches CNPG's declarative model. Inspection and drift read PostgreSQL through `pods/exec`; the console uses a read-only role through `pods/portforward`. |
| Kubernetes RBAC as the permission model | Teams already manage it; the API server audit log names the real person; no second policy to keep in sync. |
| Server-side dry run for every change | CNPG's webhooks validate the change before anyone confirms it. |
| Local hash-chained audit file plus Events | Works with no extra infrastructure; Events give a shared team view that RBAC protects; the file is the lasting record. |
| Exporter through pod proxy by default | Live metrics with nothing installed; a query backend adds history when you have one. |
| Polling, not watches or SSE | Simple, robust across many contexts and proxies; refresh intervals are short. |
| Embedded, committed frontend build | `go install` works without Node.js; CI checks the build is current. |
