# Team mode: a shared dashboard with SSO

By default the web dashboard is a single-user tool on `127.0.0.1` using your
own kubeconfig. **Team mode** (`serve --auth oidc`) runs one shared
dashboard: people sign in with your identity provider, and every Kubernetes
call impersonates the signed-in person.

| Signed out | Signed in, acting as the person |
| --- | --- |
| ![Sign-in page](../images/web/team-sign-in.png) | ![Signed in](../images/web/team-signed-in.png) |

- [How it works](#how-it-works)
- [Deploy in a cluster](#deploy-in-a-cluster)
- [Register the OIDC client](#register-the-oidc-client)
- [Map identities like your API server does](#map-identities-like-your-api-server-does)
- [Give people access](#give-people-access)
- [Reaching several clusters](#reaching-several-clusters)
- [Operating it](#operating-it)
- [Flags](#flags)

## How it works

```mermaid
sequenceDiagram
  actor P as Person
  participant W as cnpg-admin serve --auth oidc
  participant I as Identity provider
  participant A as Kubernetes API server
  P->>W: open https://cnpg-admin.example.com
  W->>I: authorization code flow (PKCE, state, nonce)
  I-->>W: ID token (email, groups)
  W->>W: map claims to user + groups (prefixes), check allowed groups
  P->>W: list clusters / switch over ...
  W->>A: request with Impersonate-User / Impersonate-Group
  A->>A: RBAC for that person
  A-->>W: allowed or denied
```

- Each person's own RBAC decides what they see and change; buttons are
  greyed out per person.
- The API server's audit log names the person (with the impersonating
  service account recorded alongside).
- cnpg-admin's audit records carry the person's identity.
- A plan can only be viewed and applied by the person who made it.
- Identities that map to a `system:` user or group are refused.

## Deploy in a cluster

1. Build and push the image (see [Installation](installation.md#container-image)).
2. Apply the RBAC that lets cnpg-admin impersonate, and nothing else:

   ```sh
   kubectl apply -f deploy/team-mode/rbac.yaml
   ```

   [`rbac.yaml`](../../deploy/team-mode/rbac.yaml) creates the
   `cnpg-admin` namespace and service account and a ClusterRole with only
   `impersonate` on `users` and `groups`, plus an example RoleBinding for a
   `dba` group.

3. Edit and apply the Deployment:

   ```sh
   # set the image, --external-url, --oidc-issuer, --oidc-client-id, claims and allowed groups,
   # and the client secret and audit signing key in the cnpg-admin-oidc Secret
   kubectl apply -f deploy/team-mode/deployment.yaml
   ```

   [`deployment.yaml`](../../deploy/team-mode/deployment.yaml) runs one
   replica as non-root with a read-only root filesystem, and mounts a
   PersistentVolumeClaim for the audit log (cnpg-admin refuses changes when
   it cannot write its audit log).

4. Put HTTPS in front of the `cnpg-admin` Service (Ingress, Gateway or a
   cloud load balancer). With an `https` external URL the server sends
   `Strict-Transport-Security`.

The same thing by hand:

```sh
CNPG_ADMIN_OIDC_CLIENT_SECRET=... cnpg-admin serve --auth oidc --in-cluster \
  --addr :8484 --external-url https://cnpg-admin.example.com \
  --oidc-issuer https://login.example.com --oidc-client-id cnpg-admin \
  --oidc-username-prefix oidc: --oidc-groups-prefix oidc: \
  --oidc-scopes profile,email,offline_access --oidc-allowed-groups dba,platform \
  --audit-log /var/lib/cnpg-admin/audit.jsonl --audit-key-file /etc/cnpg-admin/audit-key
```

## Register the OIDC client

Any OIDC provider works (Entra ID, Okta, Google, Keycloak, Dex, Auth0...).

- Client type: confidential web application, authorization code flow.
- Redirect URI: `<external-url>/auth/callback`, for example
  `https://cnpg-admin.example.com/auth/callback`.
- Scopes: `openid` plus `profile` and `email` by default (`--oidc-scopes`);
  add `offline_access` so the provider issues a refresh token (sessions are
  re-checked with it), and `groups` if your provider needs it to include
  the groups claim.
- Put the client secret in `CNPG_ADMIN_OIDC_CLIENT_SECRET` (the Deployment
  reads it from the `cnpg-admin-oidc` Secret). It is never a flag, so it
  does not show in process lists.

Provider notes:

| Provider | Notes |
| -------- | ----- |
| Entra ID (AKS) | Issuer `https://login.microsoftonline.com/<tenant>/v2.0`. Add a groups claim (security groups, as object IDs). Use `--oidc-username-claim oid` or `upn` and group object IDs to match how your AKS RoleBindings name people. Users in more than ~200 groups get a "group overage" token without groups; see limitations below. |
| Okta | Add a `groups` claim to the ID token in the authorization server, and `--oidc-scopes profile,email,groups`. |
| Google | No groups in the ID token; bind RoleBindings to users (`email`) and leave `--oidc-groups-claim -`. |
| Keycloak / Dex | Add a group membership mapper (Keycloak) or use Dex's `groups` scope. |
| EKS | Match the user and group names your access entries or OIDC identity provider configuration use. |

`email_verified` must be true when the user name comes from the `email`
claim.

## Map identities like your API server does

RoleBindings name users and groups as the **API server** sees them. If your
clusters authenticate people with OIDC directly, use the same settings in
cnpg-admin, so the same RoleBindings work for `kubectl` and the dashboard:

| API server flag | cnpg-admin flag | Default |
| --------------- | --------------- | ------- |
| `--oidc-username-claim` | `--oidc-username-claim` | `email` |
| `--oidc-username-prefix` | `--oidc-username-prefix` | **required** (`-` for none) |
| `--oidc-groups-claim` | `--oidc-groups-claim` | `groups` |
| `--oidc-groups-prefix` | `--oidc-groups-prefix` | **required** unless `--oidc-groups-claim -` (`-` for none) |

The prefixes are required because the server can act as anyone: without
one, a name your identity provider controls could match a user or group
that already has rights in the cluster. Pass `-` only once you have checked
that cannot happen.

`--oidc-allowed-groups` admits only members of the listed groups (claim
values, before the prefix). Use it: without it, anyone your provider lets
sign in reaches the dashboard (and then only has the RBAC their identity
has).

## Give people access

Ordinary RBAC on their identities; see [Permissions](permissions.md) and the
example roles in [`deploy/rbac/roles.yaml`](../../deploy/rbac/roles.yaml).
For example, with `--oidc-groups-prefix oidc:`:

```yaml
kind: RoleBinding
apiVersion: rbac.authorization.k8s.io/v1
metadata: { name: dba, namespace: orders }
roleRef: { apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: cnpg-admin-dba }
subjects: [{ kind: Group, name: "oidc:dba", apiGroup: rbac.authorization.k8s.io }]
```

## Reaching several clusters

- `--in-cluster` uses the pod's service account and serves the cluster the
  pod runs in.
- Without `--in-cluster`, cnpg-admin uses a kubeconfig (mount it and set
  `KUBECONFIG` or `--kubeconfig`). Give it one context per cluster, each with
  credentials that can impersonate there. Every context is shown on the
  fleet, and impersonation applies in each.

## Operating it

- **One replica.** Sessions are kept in memory: run one replica, and a
  restart signs everyone out. The Deployment uses the `Recreate` strategy.
- **Sessions** last at most `--session-ttl` (default 8h). Every
  `--session-recheck` (default 15m) a session is checked again with the
  provider using its refresh token: someone removed there, or from the
  allowed groups, is signed out, and group changes take effect. Without a
  refresh token (no `offline_access`; Google uses `access_type=offline`
  instead and is not covered) a sign-in lasts at most an hour. If the
  provider is unreachable, a session carries on for up to an hour.
- **Plans**: each person can have at most 20 waiting.
- **Metrics backends** are queried with the server's credentials, so the
  server first checks that the person may `get` `pods/proxy` in the
  cluster's namespace.
- **Audit key**: the Deployment reads a signing key from the
  `cnpg-admin-oidc` Secret (`CNPG_ADMIN_AUDIT_KEY`), so someone who can
  reach the audit volume but not the Secret cannot rewrite the log.
- **Audit log.** One file on the server's volume, so point `--audit-log` at
  a volume that outlives the pod. Kubernetes RBAC does not cover that file,
  so the Audit page shows each person only their own records; the shared
  view is the Events on each cluster, which RBAC does cover. Admins can read
  the whole file from the volume or with `kubectl exec ... cnpg-admin audit
  log --audit-log /var/lib/cnpg-admin/audit.jsonl`. See [Audit
  logging](audit.md).
- **Health check.** `GET /` with the external host name in the `Host`
  header (the Deployment's readiness probe does this).
- **Logs.** One line per applied change and password reveal on stderr,
  with `user=`.

## Flags

| Flag | Meaning |
| ---- | ------- |
| `--auth oidc` | Turn on team mode. |
| `--addr :8484` | Listen address (the default `127.0.0.1:8484` is for single-user mode). |
| `--external-url` | The `https` URL people open; the redirect URI is this plus `/auth/callback`. |
| `--in-cluster` | Use the pod's service account instead of a kubeconfig. |
| `--oidc-issuer`, `--oidc-client-id` | Your provider and client. Secret from `CNPG_ADMIN_OIDC_CLIENT_SECRET`. |
| `--oidc-scopes` | Scopes besides `openid` (default `profile,email`). |
| `--oidc-username-claim`, `--oidc-username-prefix` | How the user name is formed. |
| `--oidc-groups-claim`, `--oidc-groups-prefix` | How groups are formed (`-` for no groups claim). |
| `--oidc-allowed-groups` | Only admit members of these groups. |
| `--session-ttl` | How long a sign-in lasts at most (default 8h). |
| `--session-recheck` | How often a session is re-checked with the provider (default 15m). |
| `--audit-log` | Where the audit file lives; must be writable. |
| `--audit-key-file` | Key that signs audit records (or `CNPG_ADMIN_AUDIT_KEY`). |
| `--allowed-host` | Extra host names the browser may use. |

See also [Security](security.md) for what to protect and the current
limitations of team mode.
