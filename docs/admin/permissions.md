# Permissions (RBAC)

cnpg-admin has no permission system of its own. Every read and change is
made with a Kubernetes identity, and the API server's RBAC decides:

- **CLI, TUI and the single-user web dashboard** use the caller's
  kubeconfig.
- **Team mode** impersonates the person who signed in (user name and
  groups). The server's own identity only needs `impersonate`; see [Team
  mode](team-mode.md).

So giving someone access to cnpg-admin means giving their Kubernetes
identity the right RBAC. The web dashboard asks the API server what the
current identity may do (`SelfSubjectAccessReview`) and greys out the rest,
with the reason on hover; the API server still has the final word.

- [Example roles](#example-roles)
- [What each feature needs](#what-each-feature-needs)
- [Granting access](#granting-access)
- [Checking someone's access](#checking-someones-access)

## Example roles

[`deploy/rbac/roles.yaml`](../../deploy/rbac/roles.yaml) defines three
aggregated ClusterRoles. Each includes the ones above it.

| Role | Can |
| ---- | --- |
| `cnpg-admin-viewer` | See the fleet, clusters, backups, schedules, databases, roles, poolers, events, versions, live metrics and logs. |
| `cnpg-admin-operator` | Viewer, plus back up now, switch over, scale, restart, fence, hibernate, replica cluster promote/demote, PostgreSQL configuration, query audit settings, backup schedules, poolers and image catalogs. |
| `cnpg-admin-dba` | Operator, plus databases and roles, connection credentials, creating and restoring clusters, upgrades by import, destroying instances, deleting clusters, database inspection and the read-only SQL console. |

Kubernetes' built-in `view`, `edit` and `admin` roles do **not** cover CNPG
resources unless CNPG's own aggregated roles are installed; use these or
your own.

## What each feature needs

All CNPG resources are in API group `postgresql.cnpg.io`.

| Feature | Verbs and resources |
| ------- | ------------------- |
| Fleet and cluster list | `list` `clusters` (cluster-wide for `-A` and the TUI/web fleet); `list` `backups`, `scheduledbackups` for backup health |
| Cluster page | `get` `clusters`; `list` `pods`, `events` |
| Operator version check | `list` `deployments` (group `apps`) in any namespace; without it, the version is read from instance pods |
| Backups | `list` `backups`, `scheduledbackups`; `get` `objectstores` (`barmancloud.cnpg.io`) for the recovery window |
| Back up now | `create` `backups` |
| Backup targets | `list`, `create`, `patch`, `delete` `objectstores` (`barmancloud.cnpg.io`); `create` `secrets` for new credentials (`update` to rotate a cnpg-admin Secret); `patch` `clusters` and `scheduledbackups` to attach or migrate |
| Reload | `patch` `clusters` |
| Database and schema permissions | `patch` `databases` |
| Extension images with `--database` (CREATE EXTENSION through the Database object) | `patch` `clusters`, `list` and `patch` `databases` |
| Backup schedules | `create`, `patch`, `delete` `scheduledbackups` |
| Switch over, restart primary | `patch` `clusters/status` |
| Scale, hibernate, fence, rolling restart, configuration, Services, replication slots, extension images, scheduling, query audit, replica clusters, minor/major upgrade in place | `patch` `clusters` |
| Restart one replica | `delete` `pods` |
| Destroy an instance | `delete` `pods`, `jobs` (group `batch`) and `persistentvolumeclaims`; `patch` `persistentvolumeclaims` with `--keep-pvc` |
| Node maintenance window | `patch` `clusters` |
| Failover readiness | `get`, `list` `failoverquorums` |
| Create a replica cluster | `get` the source `clusters`; `create` `clusters`; `patch` the source `clusters` when both are in one namespace |
| Create, restore, upgrade by import, import from outside PostgreSQL | `create` `clusters` (and `create` `scheduledbackups` when the new cluster gets a schedule; `create` `secrets` when an import is given the source password; `get` `secrets` to check a named password or CA Secret) |
| Delete a cluster | `delete` `clusters`; `list` `persistentvolumeclaims` and the CNPG kinds for the plan |
| Databases | `list`, `create`, `patch`, `delete` `databases` |
| Roles | `list`, `create`, `patch`, `delete` `databaseroles`; `patch` `clusters` for roles in `spec.managed.roles` |
| Poolers | `list`, `create`, `patch`, `delete` `poolers` |
| Image catalogs | `list` `imagecatalogs` and `clusterimagecatalogs`, `clusters` and `poolers` (to show who uses them); `create`, `patch`, `delete` the catalog; `patch` `clusters` to move a cluster onto one |
| Logical replication | `list`, `create`, `patch`, `delete` `publications` and `subscriptions`; `patch` `clusters` when a subscription adds a source |
| Foreign data wrappers and servers | `list`, `patch` `databases` |
| Client certificates | `list` `secrets` to list; `create`, `update`, `delete` `secrets` to issue, renew, revoke; `patch` `databaseroles` for operator issuance; `patch` `clusters` for `--add-hba` / `--remove-hba` |
| Inspect databases, drift, sessions, top statements (`database inspect`, `show`, `drift`, `cluster sessions`, `cluster statements`) | `create` `pods/exec` |
| Read-only query console | `create` `pods/portforward`; `get` `secrets` (Secret `CLUSTER-cnpg-admin-readonly`) |
| Console setup | `create` `secrets`; `patch` `clusters`; on CNPG 1.31 and later `list`, `create`, `patch` `databases` |
| Logs, query audit records, diagnostics report logs | `get` `pods/log` |
| Live metrics (exporter), pooler stats | `get` `pods/proxy` |
| Log export (OTEL) | `patch` `clusters` or `poolers`; `get` `secrets` to check the named Secrets exist (optional) |
| Database maintenance (vacuum, analyze, reindex) | `create` `jobs` (group `batch`); `create` `cronjobs` for a schedule; `list` `jobs` and `cronjobs` to list runs; `delete` to remove them. The Job reads the cluster's superuser or app Secret in the pod, not through cnpg-admin |
| pgbench | `create` `jobs` (group `batch`) |
| fio | `create` `jobs`, `persistentvolumeclaims`, `configmaps` |
| Remove a benchmark | `list`, `delete` `jobs`, `persistentvolumeclaims`, `configmaps` |
| Operator status | `list` `deployments` (group `apps`); `get` `configmaps` in the operator's namespace |
| Connection credentials | `get` `secrets` (the cluster's app Secret; the superuser Secret for `--superuser`) |
| New cluster form options | `list` `storageclasses` (`storage.k8s.io`), `volumesnapshotclasses` (`snapshot.storage.k8s.io`), `objectstores` |
| Monitoring setup `--apply` | `create` on what it writes: `podmonitors` (`monitoring.coreos.com` or `azmonitoring.coreos.com`), or the OpenTelemetry Collector's ConfigMap, Deployment and RBAC |
| Alert rules `--apply` | `create`, `get`, `update` `prometheusrules` (`monitoring.coreos.com`); `list` `prometheuses` to find the rule selector labels (optional) |
| Firing alerts in team mode | `get` `pods/proxy` in the namespace, as for metrics from a backend |
| Audit Events | `create` `events` (`events.k8s.io`) on the cluster's namespace; optional, a change is never blocked by it |
| Audit Events from every admin | `list` `events` |
| `audit verify --events` | `list` `events` in every namespace |
| Metrics from a backend, in team mode | `get` `pods/proxy` in the cluster's namespace (checked by the server before it queries the backend with its own credentials) |

Reading metrics from a Prometheus-compatible backend instead of the
exporter uses the backend's credentials; in team mode the server first
checks that the person may `get` `pods/proxy` in the cluster's namespace.

## Granting access

Per namespace, for a group from your identity provider:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: cnpg-admin-operators
  namespace: orders
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: cnpg-admin-operator
subjects:
  - kind: Group
    name: oidc:dba          # as your API server (and team mode) prefix it
    apiGroup: rbac.authorization.k8s.io
```

Seeing the fleet across all namespaces needs `list clusters` cluster-wide;
give viewers a ClusterRoleBinding to `cnpg-admin-viewer`, and bind the
roles that change things per namespace.

On managed Kubernetes, use the platform's identities as subjects: Entra ID
object IDs or UPNs on AKS, IAM principals mapped through access entries (or
`aws-auth`) on EKS, Google accounts or groups on GKE.

## Checking someone's access

```sh
kubectl auth can-i patch clusters.postgresql.cnpg.io -n orders --as alice@example.com --as-group oidc:dba
kubectl auth can-i get pods/proxy -n orders --as alice@example.com
```

In the web dashboard, a greyed-out button shows the reason on hover. In the
CLI, a denied change fails at the dry run with the API server's message,
before anything is applied.
