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
- **No database credentials.** It never connects to PostgreSQL; all changes
  are CNPG resources the operator applies.
- **Nothing installed in clusters.** No agent, no CRDs, no webhooks.
- **Checked, explicit changes.** Every change is dry-run by the API server
  and admission webhooks, shown, confirmed (typed names for risky ones) and
  applied exactly as shown, with optimistic preconditions.
- **Audited.** Every change and password reveal is recorded locally
  (hash-chained) and as a Kubernetes Event; the API server's own audit log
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
      API server, so OIDC names cannot collide with other identities.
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
| DNS rebinding | The `Host` header must be loopback or listed with `--allowed-host` (team mode: the external URL's host). |
| Cross-site scripting | Strict Content-Security-Policy: scripts and styles only from the binary plus a per-response nonce; React escapes content; no inline handlers. |
| Malicious log content | Terminal control characters are stripped from log and pgaudit fields before display, in the TUI, CLI and web. |
| Forged or replayed changes | The browser applies a plan id, not a manifest; plans are built and dry-run server-side, applied once, expire after 10 minutes, and in team mode belong to the person who made them. |
| Sign-in attacks | Authorization code flow with PKCE, `state` and `nonce`; ID token verified against the issuer; `email_verified` required when the user name is an email; `system:` identities refused. |
| Slow clients | `http.Server` read, write and idle timeouts. |

## Known limitations

These are known and documented; decide whether they matter for you:

- **Audit chain is unkeyed** and records are written after the change
  runs. Someone who can write the file can rewrite the whole chain
  consistently, and a crash between the change and the write can lose a
  record (the API server audit log still has the call). Ship the file
  elsewhere for stronger guarantees.
- **Team mode prefixes are optional.** Without `--oidc-*-prefix`, an IdP
  group named like an existing Kubernetes group (other than `system:`) maps
  onto it. Set prefixes.
- **Sessions are not re-checked** against the IdP during `--session-ttl`;
  removing someone from a group takes effect at their next sign-in. Shorten
  the TTL or restart the server to force it.
- **Sessions are in memory:** one replica only.
- **Metrics backends use the server's credentials,** not the signed-in
  person's: anyone who can open a cluster's Metrics tab sees what the
  backend returns for it. RBAC on the Kubernetes side still decides which
  clusters they can open.
- **No rate limiting** on sign-in, and no caps on plans or metrics
  collectors per person. Put the dashboard behind your ingress's rate
  limiting.
- **Refresh tokens, multi-replica sessions and Entra ID group overage**
  (users in very many groups) are not supported yet.

## Reporting a vulnerability

Report security issues privately to the repository owner rather than in a
public issue.
