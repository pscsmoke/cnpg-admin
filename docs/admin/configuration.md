# Configuration

cnpg-admin needs no configuration: it reads your kubeconfig and works. The
few things you can set come from flags, environment variables and an
optional settings file, in that order of precedence.

## Settings file

`~/.config/cnpg-admin/config.yaml` (on Linux; your OS's user config
directory elsewhere), or `--config PATH`. Today it holds metrics backends
per kubeconfig context:

```yaml
metrics:
  backends:
    aks-prod:                       # kubeconfig context name
      url: https://prod-ws-ab12.westeurope.prometheus.monitor.azure.com
    arn:aws:eks:eu-west-1:123456789012:cluster/prod:
      url: https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1234abcd
    "*":                            # every other context
      url: https://prometheus.example.com
      bearerTokenFile: ~/.config/cnpg-admin/prom-token
      selector: cluster="staging"
```

Every field is described in [Metrics backends](metrics-backends.md). Secrets
never go in this file: use `bearerTokenFile` or `passwordFile`.

## Environment variables

| Variable | Meaning |
| -------- | ------- |
| `KUBECONFIG` | Kubeconfig path(s), as for `kubectl`. |
| `CNPG_ADMIN_AUDIT_LOG` | Audit log path, or `off`. Overridden by `--audit-log`. |
| `XDG_STATE_HOME` | Base for the default audit log (`$XDG_STATE_HOME/cnpg-admin/audit.jsonl`). |
| `XDG_CONFIG_HOME` | Base for the default settings file on Linux. |
| `CNPG_ADMIN_AUDIT_KEY_FILE`, `CNPG_ADMIN_AUDIT_KEY` | A key (file, or the key itself) that signs every audit record. Overridden by `--audit-key-file`. |
| `CNPG_ADMIN_OIDC_CLIENT_SECRET` | Team mode: the OIDC client secret. |
| Azure and AWS SDK variables (`AZURE_*`, `AWS_PROFILE`, `AWS_REGION`, ...) | Sign-in to Azure Monitor and Amazon Managed Prometheus, through their default credential chains. |

## Global flags

| Flag | Default | Meaning |
| ---- | ------- | ------- |
| `--kubeconfig` | `$KUBECONFIG` or `~/.kube/config` | Kubeconfig file. |
| `--context` | current context (CLI); every context (TUI, web) | Context(s) to use. |
| `-o, --output` | `table` | `table`, `json` or `yaml`. |
| `--audit-log` | `~/.local/state/cnpg-admin/audit.jsonl` | Audit file, or `off`. |
| `--audit-events` | `true` | Also record each change as a Kubernetes Event. |
| `--audit-key-file` | `$CNPG_ADMIN_AUDIT_KEY_FILE` | Key that signs audit records. |
| `--config` | `~/.config/cnpg-admin/config.yaml` | Settings file. |
| `--metrics-url`, `--metrics-type` | from the settings file | A metrics backend for every context. |

Interface-specific flags:

| Command | Flags |
| ------- | ----- |
| `tui` | `--refresh` (15s; 0 turns it off), `--timeout` per context (10s), `-n` |
| `serve` | `--addr`, `--allowed-host`, `--timeout`, `-n`, and the team mode flags in [Team mode](team-mode.md#flags) |

The full list is in the [CLI reference](../reference/cli.md).

## Turning the audit log off

`--audit-log off` (or `CNPG_ADMIN_AUDIT_LOG=off`) stops writing the local
file; `--audit-events=false` stops writing Events. Both are on by default
and recommended; see [Audit logging](audit.md).
