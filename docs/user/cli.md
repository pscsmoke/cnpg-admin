# CLI

The CLI is the most precise interface: good for one-off changes, scripts,
CI jobs, monitoring checks and producing manifests for GitOps. Every
command and flag is listed in the [CLI reference](../reference/cli.md),
which is generated from `--help`.

- [Command map](#command-map)
- [Global flags](#global-flags)
- [Output formats](#output-formats)
- [Changes: plans, confirmation, dry run](#changes-plans-confirmation-dry-run)
- [Exit codes](#exit-codes)
- [Scripting and CI recipes](#scripting-and-ci-recipes)

## Command map

| Area | Commands | Guide |
| ---- | -------- | ----- |
| Contexts | `context list`, `capabilities` | [Getting started](README.md) |
| Fleet and clusters | `cluster list`, `cluster create`, `cluster delete` | [Clusters](clusters.md) |
| Operations | `cluster switchover`, `scale`, `restart`, `hibernate`, `wake`, `fence`, `unfence`, `destroy`, `maintenance set/unset`, `replica promote/demote` | [Clusters](clusters.md) |
| Backups | `backup list`, `backup create`, `backup health`, `backup schedule ...`, `cluster restore` | [Backups and restore](backups-and-restore.md) |
| Databases and roles | `database list/create/drop`, `role list/create/drop` | [Databases and roles](databases-and-roles.md) |
| Configuration | `cluster config show/set`, `pooler ...`, `cluster version`, `cluster upgrade` | [Configuration](configuration.md) |
| Health | `cluster check`, `cluster replication`, `metrics`, `cluster logs`, `cluster report`, `cluster credentials` | [Monitoring](monitoring.md) |
| Monitoring setup | `monitoring setup`, `monitoring check` | [Metrics backends](../admin/metrics-backends.md) |
| Audit | `audit log`, `audit verify`, `audit events`, `cluster query-audit ...` | [Audit](audit.md) |
| Interfaces | `tui`, `serve` (alias `web`) | [TUI](tui.md), [Web](web.md) |

## Global flags

| Flag | Meaning |
| ---- | ------- |
| `--context a,b` | kubeconfig context(s); repeat or comma-separate. Default: the current context. |
| `--kubeconfig PATH` | Default: `$KUBECONFIG`, then `~/.kube/config`. |
| `-n NAMESPACE` / `-A` | One namespace, or all (on commands that list). Default: the context's namespace. |
| `-o table\|json\|yaml` | Output format. |
| `--audit-log PATH\|off` | Where changes are recorded. Default `~/.local/state/cnpg-admin/audit.jsonl`. |
| `--audit-events=false` | Do not also record changes as Kubernetes Events. |
| `--metrics-url URL` | Read metrics from a Prometheus-compatible backend for every context. |
| `--config PATH` | Settings file. Default `~/.config/cnpg-admin/config.yaml`. |

## Output formats

- `table` (default) is for people. Times are relative ("5h ago") and long
  values are shortened.
- `json` and `yaml` print the full structured result, with absolute
  times, for `jq`, `yq` and scripts. Errors still go to stderr.
- On commands that change something, `-o yaml` together with `--dry-run`
  prints the manifests the change would create, instead of applying it:

  ```sh
  cnpg-admin cluster create ledger --preset ha-sync --dry-run -o yaml > ledger.yaml
  cnpg-admin database create orders -c pg-main --owner orders_app --dry-run -o yaml
  ```

## Changes: plans, confirmation, dry run

A command that changes something prints its plan (the API calls, what they
do, warnings, a diff for configuration), has the API server dry-run it, then
asks before applying:

```
$ cnpg-admin cluster config set orders-db work_mem=16MB -n orders
Change the configuration of cluster orders-db
  Context      prod-eu
  Cluster      orders/orders-db
  Takes effect configuration reload, no restart
Changes:
  - postgresql.parameters.work_mem 8MB
  + postgresql.parameters.work_mem 16MB  [reload]
API calls (checked by the API server):
  - patch Cluster orders/orders-db: set postgresql.parameters.work_mem; refused if any of them changed since they were read
Type "orders-db" to go ahead:
```

| Flag | Effect |
| ---- | ------ |
| `--dry-run` | Build and check the plan, print it, change nothing. |
| `--yes` / `-y` | Do not ask; apply after the dry run passes. For scripts. |
| `-o yaml` with `--dry-run` | Print the manifests instead of the plan. |

If the plan's basis changed between the dry run and the apply (a failover,
another person's edit), the apply is refused; run the command again.

## Exit codes

| Code | Meaning |
| ---- | ------- |
| `0` | Success. |
| `1` | An error: bad flags, not found, RBAC denied, dry run refused, an unreachable context. |
| `3` | A check found a problem at or above `--fail-on` (`cluster check`, `cluster replication`, `backup health`, `metrics`), `monitoring check` found instances without metrics, `alerts list --fail-on` found firing alerts, or `audit verify` found a broken chain. |

Exit code 3 is meant for monitoring and CI: the command worked, and what it
found is the failure.

## Scripting and CI recipes

```sh
# Nightly: fail if any cluster has critical version, certificate or backup problems
cnpg-admin cluster check -A --context prod-eu,prod-us --fail-on critical
cnpg-admin backup health -A --context prod-eu,prod-us --fail-on critical

# A cron-style metrics check, one line per cluster
cnpg-admin metrics -A --fail-on critical

# Every cluster's primary and image, as JSON
cnpg-admin cluster list -A -o json | jq -r '.[] | [.context, .namespace, .name, .primary, .image] | @tsv'

# Take a backup before a migration, without a prompt
cnpg-admin backup create orders-db -n orders --yes

# Generate a cluster manifest for review in Git instead of applying it
cnpg-admin cluster create orders --preset ha --pg-version 18 --dry-run -o yaml > clusters/orders.yaml

# Check the audit log has not been tampered with, and keep the last hash elsewhere
cnpg-admin audit verify
```

Changes made from scripts are audited like any other, with the interface
recorded as `cli`.
