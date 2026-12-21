# Headlamp plugin

[Headlamp](https://headlamp.dev/) is a Kubernetes web UI. The
`headlamp-cnpg-admin` plugin adds a **CloudNativePG** section to it, so people
who already use Headlamp see their PostgreSQL clusters next to everything else
in the cluster. It lives in
[`plugins/headlamp-cnpg-admin`](../../plugins/headlamp-cnpg-admin).

The plugin only reads. It shows:

| Page | What it shows |
|------|---------------|
| Clusters | Health (same rules as the cnpg-admin fleet view), ready instances, primary, image, replica cluster |
| Cluster detail | Status, primary and any switchover in progress, storage, last backup and whether it is stale (older than 26 hours), first recoverability point, instances with role and state, Backups, Poolers, conditions and events |
| Backups | Phase, method (plugin name included), how long it took, a link to the cluster |
| Scheduled backups | Schedule, active or suspended, last and next run |
| Poolers | Type, pool mode, instances, paused, PgBouncer parameters |

Anything that changes a cluster (restore, switchover, scaling, config edits
with a diff, tuning advice, upgrades) stays in cnpg-admin. When you set the
cnpg-admin address in the plugin settings, the cluster page shows **Open in
cnpg-admin** and each Backup shows **Restore with cnpg-admin**; both open the
cnpg-admin web dashboard on that cluster.

## Install

The [Build workflow](../../.github/workflows/build.yml) packages the plugin
as `headlamp-cnpg-admin-<version>.tar.gz`, with a `.sha256` file, SPDX and
CycloneDX SBOMs and the build log. Download the `headlamp-cnpg-admin`
artifact from a workflow run, or build it yourself:

```sh
cd plugins/headlamp-cnpg-admin
npm ci
npm run package     # writes headlamp-cnpg-admin-0.1.0.tar.gz
```

Then unpack it into Headlamp's plugins folder:

- **Headlamp desktop:** `~/.config/Headlamp/plugins/` on Linux,
  `~/Library/Application Support/Headlamp/plugins/` on macOS,
  `%APPDATA%\Headlamp\Config\plugins\` on Windows. Restart Headlamp. If
  your version uses another folder, Headlamp's
  [desktop plugin docs](https://headlamp.dev/docs/latest/installation/desktop/plugins-install-desktop)
  name it.
- **Headlamp in a cluster:** mount the unpacked `headlamp-cnpg-admin/` folder
  into the directory you pass to Headlamp with `-plugins-dir` (the Helm chart
  can do this with an init container or a volume). See Headlamp's
  [in-cluster installation docs](https://headlamp.dev/docs/latest/installation/in-cluster/).

```sh
tar -xzf headlamp-cnpg-admin-0.1.0.tar.gz -C ~/.config/Headlamp/plugins/
```

## Settings

In Headlamp open **Settings → Plugins → headlamp-cnpg-admin** and set the
cnpg-admin web UI address, for example `http://127.0.0.1:8484` for
`cnpg-admin serve` on your machine, or your team-mode URL. Leave it empty to
hide the links.

The links pass the Headlamp cluster name as the kubeconfig context.
Headlamp desktop names clusters after kubeconfig contexts, so they match when
cnpg-admin runs with the same kubeconfig. In team mode, give the cluster the
same name in both.

## Permissions

The plugin uses the signed-in Headlamp user's Kubernetes access, like the rest
of Headlamp. It needs `get`, `list` and `watch` on `clusters`, `backups`,
`scheduledbackups` and `poolers` in `postgresql.cnpg.io`, and `get` on the
`clusters.postgresql.cnpg.io` CustomResourceDefinition (used to tell whether
CloudNativePG is installed). The `cnpg-admin-viewer` role in
[deploy/rbac/roles.yaml](../../deploy/rbac/roles.yaml) covers the custom
resources.

## Develop

```sh
cd plugins/headlamp-cnpg-admin
npm ci
npm start          # rebuilds on change; run Headlamp with its plugins dir pointing here
npm run lint && npm run tsc && npm test
```

CI runs lint, type check, tests and a build on every pull request. The status
logic (health, backup staleness, instance roles, links) is in `src/status.ts`
and has unit tests; the views use Headlamp's own list and detail components.
