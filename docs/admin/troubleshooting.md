# Troubleshooting

| Symptom | Likely cause | What to do |
| ------- | ------------ | ---------- |
| A context is listed as unreachable | The API server cannot be reached, the credentials expired, or the exec plugin failed. | Run `kubectl --context NAME get ns`. Re-run your cloud CLI's login. Raise `--timeout` for slow VPNs. |
| `the server doesn't have a resource type "clusters"` or the context shows no CNPG | The CNPG CRDs are not installed in that cluster. | `cnpg-admin capabilities` shows what each context serves. |
| A button is greyed out in the web dashboard | RBAC does not allow it for you. | Hover for the reason; see [Permissions](permissions.md). |
| `forbidden: User "..." cannot patch resource "clusters"` | Same, from the CLI or TUI. | As above. The dry run failed, so nothing changed. |
| `strict decoding error: unknown field "spec...."` | The operator's CRDs are older than the field the change uses. | Upgrade CNPG, or avoid that option. The message names the field. |
| The change was refused because something changed since it was planned | A precondition failed: a failover, another person's edit, a recreated pod. | Look at the current state and plan again. |
| `audit log: ... read-only file system` / changes refused | cnpg-admin cannot write its audit log, so it refuses changes. | Point `--audit-log` at a writable path (a volume in a container). |
| Metrics show "unreadable" | No `get pods/proxy` permission, the exporter is down, or exporter TLS is on and the pod proxy cannot reach it. | Check RBAC; `cnpg-admin metrics CLUSTER` shows the error per instance. |
| Transactions per second stays empty | Rates need two readings 30s apart. | Wait a minute, or use `metrics --watch`. |
| Metrics backend shows no data | Labels differ (`namespace`/`pod`), wrong URL, or the instances are not scraped. | `cnpg-admin monitoring check`; see [Metrics backends](metrics-backends.md#labels-cnpg-admin-needs). |
| Logs are empty | The pod restarted (try `--previous`), or no `get pods/log`. | |
| Query audit shows nothing | pgaudit is off, the classes do not cover the statements, the image lacks pgaudit, or the logs rotated. | `cnpg-admin cluster query-audit show`; check the instance log for `pgaudit`. |
| Version check says "unknown" | The version is newer than cnpg-admin's built-in release table. | Upgrade cnpg-admin. |
| A certificate warning inside 7 days | The operator renews its own certificates 7 days before expiry; one still inside that window was not renewed. | Check the operator's log. |
| Web: "Open the dashboard link" | The browser has no session cookie. | Open the exact link `serve` printed, with `?token=`. |
| Web: blank page or 403 behind a proxy or port-forward | The `Host` header is not loopback. | Add the name with `--allowed-host`. |
| Team mode: sign-in loops or fails | Redirect URI mismatch, wrong issuer, clock skew, or the person is not in `--oidc-allowed-groups`. | Register `<external-url>/auth/callback`; check the server's log line for the reason. |
| Team mode: signed in but sees nothing | The impersonated identity has no RBAC, or the names do not match your RoleBindings (claims, prefixes). | `kubectl auth can-i list clusters.postgresql.cnpg.io -A --as USER --as-group GROUP`; align `--oidc-*` flags with your API server. |
| `audit verify` exits 3 | A line was edited, removed or inserted, a signature does not match, or (with `--events`) the file does not match the Events. | Compare with a backup or shipped copy; the output names the first bad line. Pass the same key the log was written with. |
| `audit verify` lists actions with no outcome | cnpg-admin stopped between starting a change and recording its result. | Check the cluster: the API server's audit log says whether the change happened. |
| Team mode refuses to start: prefix required | `--oidc-username-prefix` / `--oidc-groups-prefix` are required. | Set them as your API server does, or `-` for none. |
| Team mode: people are signed out after an hour | No refresh token. | Add `offline_access` to `--oidc-scopes`. |
| Failover column or card says blocked | The failover quorum is not met (R + W ≤ N), or no instance can be promoted. | `cnpg-admin cluster replication CLUSTER` explains each standby; rebuild diverged instances with `cluster destroy`. |

## Getting a diagnostics report

For anything that looks like a cluster problem, attach a report:

```sh
cnpg-admin cluster report CLUSTER -n NAMESPACE --file report.md          # Markdown, with recent logs
cnpg-admin cluster report CLUSTER -n NAMESPACE --no-logs --file report.md   # to share outside your team
```

It never reads Secrets.
