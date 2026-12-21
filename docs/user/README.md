# Getting started

This guide gets you from nothing to looking at your CloudNativePG fleet, and
explains the few ideas every part of cnpg-admin shares. If you are setting
cnpg-admin up for a team, read the [admin guide](../admin/installation.md)
as well.

- [What you need](#what-you-need)
- [Install](#install)
- [First run](#first-run)
- [Pick an interface](#pick-an-interface)
- [Ideas that apply everywhere](#ideas-that-apply-everywhere)
- [Try it without a cluster](#try-it-without-a-cluster)
- [Where to go next](#where-to-go-next)

## What you need

- A kubeconfig that reaches one or more Kubernetes clusters running the
  CloudNativePG operator, **1.30 or later**. Older operators are listed,
  but some features are refused (the error says which version is needed).
- Permission in those clusters to read CNPG resources. What else you can
  do depends on your RBAC; see [Permissions](../admin/permissions.md).
- Nothing installed in the clusters. cnpg-admin talks only to the
  Kubernetes API server.

## Install

```sh
go install github.com/pscsmoke/cnpg-admin/cmd/cnpg-admin@latest
```

Or build from a checkout with `make build` (the binary lands in
`bin/cnpg-admin`). The web frontend is embedded, so there is nothing else
to install. See [Installation](../admin/installation.md) for the container
image.

## First run

cnpg-admin reads your kubeconfig exactly as `kubectl` does: `--kubeconfig`,
then `$KUBECONFIG`, then `~/.kube/config`. Exec plugins (EKS, GKE, AKS,
OIDC) work unchanged.

```sh
cnpg-admin context list                 # your kubeconfig contexts
cnpg-admin capabilities                 # which CNPG resources and plugins each context serves
cnpg-admin cluster list -A              # every CNPG cluster in the current context
cnpg-admin cluster list -A --context prod-eu,staging
```

```
CONTEXT   NAMESPACE   NAME          HEALTH    READY   PRIMARY         IMAGE                                     LAST BACKUP   BACKUPS   AGE
prod-eu   analytics   warehouse     Healthy   2/2     warehouse-1     ghcr.io/cloudnative-pg/postgresql:14.25   20h ago       warning   3d
prod-eu   orders      ledger        Working   3/3     ledger-1        ghcr.io/cloudnative-pg/postgresql:18.7    3h ago        warning   7d
prod-eu   orders      orders-db     Healthy   3/3     orders-db-1     ghcr.io/cloudnative-pg/postgresql:18.7    5h ago        ok        7d
prod-eu   payments    payments-db   Degraded  2/3     payments-db-2   ghcr.io/cloudnative-pg/postgresql:17.12   29h ago       warning   30d
```

Then open the interface you like:

```sh
cnpg-admin tui        # terminal dashboard of every context
cnpg-admin serve      # web dashboard on http://127.0.0.1:8484 (open the printed link)
```

## Pick an interface

All three do the same things with the same checks. Use whichever fits the
moment.

| | Best for | Guide |
| --- | --- | --- |
| **Web dashboard** | Looking around, charts, sharing a screen, people who prefer a UI. Can run for a whole team with SSO. | [web.md](web.md) |
| **TUI** | Living in a terminal, SSH sessions, a quick fleet glance. | [tui.md](tui.md) |
| **CLI** | Scripts, CI, monitoring checks, GitOps (`-o yaml`), precise one-off changes. | [cli.md](cli.md), [reference](../reference/cli.md) |

![The web dashboard's cluster page](../images/web/cluster-overview.png)

## Ideas that apply everywhere

### Contexts and namespaces

- `--context` picks kubeconfig contexts; repeat it or comma-separate for
  several (`--context prod-eu,prod-us`). The TUI and web dashboard read
  **every** context by default; the CLI uses the current one.
- `-n NAMESPACE` picks a namespace; `-A` means all namespaces.
- Contexts are read in parallel. One that cannot be reached is reported
  on its own and never hides the others.

### Health

Each cluster's health is rolled up from its CNPG status:

| Health | Meaning |
| ------ | ------- |
| **Healthy** | The operator reports a healthy cluster and every instance is ready. |
| **Degraded** | Some instances are not ready, or none are; or failover is blocked or an instance diverged (see [failover readiness](monitoring.md#failover-readiness)). |
| **Working** | The operator is acting: a switchover, an upgrade, a new replica. |
| **Unknown** | The operator has not reported status yet. |

Alongside health, the fleet views grade **backups** (last good backup, WAL
archiving, failures, schedules), **versions and certificates** (PostgreSQL
and operator end of life, certificate expiry) and **live metrics** (lag,
connections, archiving, wraparound...). Each is `ok`, `warning` or
`critical`.

### Every change is a plan

Nothing changes the moment you press a button or run a command. Instead:

1. cnpg-admin builds a **plan**: the exact API calls it will make, what
   they do in words, warnings, and for configuration a field-by-field diff.
2. The Kubernetes API server checks the plan in a **dry run**, including
   CNPG's admission webhooks, with strict field validation (so an older
   operator cannot silently ignore part of a change).
3. You see the plan and **confirm**. Risky changes (drops, deletes,
   restores, switchovers, scaling down, restarts) ask you to type a name.
   In the CLI, `--yes` skips the question and `--dry-run` stops after the
   check.
4. It is **applied exactly as shown**. If what the plan was based on
   changed in the meantime (for example a failover happened since you
   planned a switchover), the change is refused instead.

![A switchover plan: dry run passed, the API call, warnings, and the name to type](../images/web/plan-switchover.png)

### It acts as you

cnpg-admin has no permissions of its own. It uses your kubeconfig, so your
Kubernetes RBAC decides what you can see and change. In the web dashboard,
actions you are not allowed to take are greyed out. In team mode, it acts
as the person who signed in.

### It changes resources, not databases

cnpg-admin never writes to PostgreSQL. It creates and edits CNPG
resources (`Cluster`, `Database`, `DatabaseRole`, `Backup`,
`ScheduledBackup`, `Pooler`) and the CNPG operator does the work. That
means your changes are declarative, visible with `kubectl`, and can be
exported as YAML to commit to Git instead (`-o yaml --dry-run`). It reads
PostgreSQL only for [inspection, drift and the read-only
console](databases-and-roles.md#inspect-databases-find-drift-run-read-only-sql).

### Everything is audited

Every change cnpg-admin applies and every password it reveals is recorded
in a local, tamper-evident log and as a Kubernetes Event on the cluster.
See [Audit](audit.md).

## Try it without a cluster

The repository includes a demo: throwaway Kubernetes API servers with the
CNPG CRDs and a seeded fleet (healthy, degraded and working clusters,
backups, databases, roles, a pooler, an unreachable context). It is what
the screenshots in these docs are taken from.

```sh
git clone https://github.com/pscsmoke/cnpg-admin && cd cnpg-admin
make build demo                         # prints a kubeconfig path and keeps running
# in another terminal:
KUBECONFIG=.cache/demo/kubeconfig bin/cnpg-admin serve
```

There is no operator behind the demo: plans dry-run and apply for real, but
nothing acts on them afterwards. See [Development](../development.md#the-demo-environment).

## Where to go next

- Tour the [web dashboard](web.md) or the [TUI](tui.md).
- Common jobs: [create and operate clusters](clusters.md),
  [backups and restore](backups-and-restore.md),
  [databases and roles](databases-and-roles.md).
