# Security

- [Security model](#security-model)
- [What to protect](#what-to-protect)
- [Hardening checklist](#hardening-checklist)
- [Web dashboard protections](#web-dashboard-protections)
- [Known limitations](#known-limitations)
- [Reporting a vulnerability](#reporting-a-vulnerability)

## Security model

- **No privileges of its own.** cnpg-admin acts with the caller's Kubernetes
  identity (kubeconfig) or, in team mode, impersonates the signed-in person.
  It cannot do anything the person could not do with `kubectl`.
- **No write access to databases.** All changes are CNPG resources the
  operator applies. Inspection runs fixed `SELECT`s with psql through
  `pods/exec` in a read-only session. The query console logs in as
  `cnpgadmin_readonly` (member of `pg_read_all_data` and `pg_read_all_stats`
  only), in a read-only transaction that is rolled back, one statement at a
  time, through `pods/portforward`; every statement is audited with its SQL.
  Users who may `get` Secret `CLUSTER-cnpg-admin-readonly` can read every
  table, so grant it as you would read access to the data.
  The one exception is [database maintenance](../user/maintenance.md):
  VACUUM, ANALYZE and REINDEX run in a Kubernetes Job that cnpg-admin
  creates, with `vacuumdb` or `reindexdb` from the cluster's image, as the
  superuser or application user from the cluster's Secret. cnpg-admin never
  sees that password, and the Job runs only those tools with fixed flags.
  Withhold `create` on `jobs` and `cronjobs` to turn it off.
- **Nothing installed in clusters.** No agent, no CRDs, no webhooks.
- **Checked, explicit changes.** Every change is dry-run by the API server
  and admission webhooks, shown, confirmed (typed names for risky ones) and
  applied exactly as shown, with optimistic preconditions.
- **Audited.** Every change and password reveal is recorded locally
  (hash-chained, optionally signed, written before the change runs) and as
  a Kubernetes Event; the API server's own audit log
  names the real person.
- **Secrets stay masked.** Passwords are shown only on explicit request,
  which is audited. Diagnostics reports never read Secrets.

## What to protect

| Asset | Why | How |
| ----- | --- | --- |
| Kubeconfigs | cnpg-admin is exactly as powerful as the credentials it runs with. | Prefer short-lived credentials (exec plugins, OIDC); scope RBAC with the [example roles](permissions.md). |
| The team mode service account | It can **impersonate anyone**, including cluster admins. | Run it in its own namespace; nobody else may `exec` into the pod, read its Secrets or create pods with its service account. Treat its token like a cluster-admin credential. |
| The OIDC client secret | Lets someone complete sign-ins as your dashboard. | Keep it in a Secret, rotate it, restrict who can read the `cnpg-admin` namespace. |
| The single-user dashboard link | The token in the link is your session. | Do not paste it in chats or tickets; it only works on the machine and port you started. |
| The audit log | The record of who changed what. | Writable volume, backed up or shipped elsewhere; keep the last `audit verify` hash off the machine. |
| Diagnostics reports and logs | Logs can contain SQL and data. | Use `--no-logs` when sharing a report outside your team. |

## Hardening checklist

Single-user (workstations):

- [ ] Keep `serve` on `127.0.0.1` (the default). For remote access use an
      SSH tunnel or `kubectl port-forward`, plus `--allowed-host` if the
      browser uses a name other than localhost.
- [ ] Use an RBAC role that matches the job (viewer for most people).

Team mode:

- [ ] HTTPS in front, `--external-url https://...` (enables HSTS).
- [ ] `--oidc-allowed-groups` set, so only intended people can sign in.
- [ ] `--oidc-username-prefix` / `--oidc-groups-prefix` set to match your
      API server (they are required; `-` means none).
- [ ] `offline_access` in `--oidc-scopes`, so sessions are re-checked.
- [ ] An audit signing key (`--audit-key-file` or the Secret the shipped
      Deployment reads).
- [ ] `deploy/team-mode/rbac.yaml` unchanged (impersonate only), the
      namespace locked down as above.
- [ ] Pod security as in the shipped Deployment: non-root, read-only root
      filesystem, no privilege escalation, all capabilities dropped,
      `RuntimeDefault` seccomp.
- [ ] A NetworkPolicy allowing ingress only from your ingress controller,
      and egress only to the API server, your IdP and metrics backends.
- [ ] A PersistentVolume for `--audit-log`, and log shipping for it.
- [ ] Control plane audit logging enabled in each cluster.
- [ ] A reasonable `--session-ttl` (default 8h).

## Web dashboard protections

| Threat | Protection |
| ------ | ---------- |
| Another local process or website using your session | Random token in the link becomes an `HttpOnly`, `SameSite=Strict` cookie; API writes require a custom header and a same-origin `Origin`. |
| Scripts calling the API | `Authorization: Bearer` with the session token (single-user; `CNPG_ADMIN_TOKEN`, at least 32 characters, fixes it across restarts) or an OIDC ID token issued to the dashboard's client ID (team mode, mapped and impersonated like a browser sign-in). Browsers never send this header by themselves, so these requests skip the cross-site checks; a refused token is logged. |
| DNS rebinding | The `Host` header must be loopback or listed with `--allowed-host` (team mode: the external URL's host). |
| Cross-site scripting | Strict Content-Security-Policy: scripts and styles only from the binary plus a per-response nonce; React escapes content; no inline handlers. |
| Malicious log content | Terminal control characters are stripped from log and pgaudit fields before display, in the TUI, CLI and web. |
| Forged or replayed changes | The browser applies a plan id, not a manifest; plans are built and dry-run server-side, applied once, expire after 10 minutes, and in team mode belong to the person who made them. |
| Sign-in attacks | Authorization code flow with PKCE, `state` and `nonce` (kept in an encrypted cookie); ID token verified against the issuer; `email_verified` required when the user name is an email; `system:` identities refused; user and group prefixes required. |
| Slow clients | `http.Server` read, write and idle timeouts. |

## Known limitations

These are known and documented; decide whether they matter for you:

- **Audit signing is opt-in.** Without `--audit-key-file`, someone who can
  write the audit file can rewrite the whole chain consistently;
  `audit verify --events` only catches that within the Events' lifetime
  (about an hour). Set a key in team mode, and ship the file elsewhere.
- **Sessions are in memory:** one replica only, and a restart signs everyone
  out.
- **Session re-checks need a refresh token.** Without `offline_access` (and
  for Google, which is not covered) a sign-in lasts at most an hour and
  signing in again is the check. If the provider is unreachable, a session
  carries on for up to an hour.
- **Metrics backends use the server's credentials.** The server checks the
  person may `get` `pods/proxy` in the cluster's namespace first, but the
  backend's own access control is not consulted per person.
- **No rate limiting on sign-in.** Put the dashboard behind your ingress's
  rate limiting. (Plans are capped at 20 waiting per person.)
- **Entra ID group overage** (users in very many groups) is not supported
  yet.

## Reporting a vulnerability

Report security issues privately to the repository owner rather than in a
public issue.
