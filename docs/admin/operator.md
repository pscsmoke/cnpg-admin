# Installing and upgrading the CloudNativePG operator

cnpg-admin does not install the operator itself. It writes the release
manifest, changed the way you ask, and tells you what applying it does.
You review it and apply it with `kubectl`.

## Status

```sh
cnpg-admin operator status
```

Shows the installed version and its support status, replicas,
control-plane placement, whether Helm or OLM manages it (then use those
instead), the operator ConfigMap and log export settings, and how many
clusters the next upgrade touches.

## Install or upgrade manifest

```sh
cnpg-admin operator manifest > cnpg.yaml                       # latest release, current settings
cnpg-admin operator manifest --version 1.31.0 -n cnpg-system \
    --replicas 2 --control-plane --watch-namespace db,analytics \
    --in-place-updates=true > cnpg.yaml
cnpg-admin operator manifest --otel-endpoint https://otel.obs.svc:4317 --otel-protocol grpc > cnpg.yaml
cnpg-admin operator manifest --from-file cnpg-1.31.0.yaml --offline > cnpg.yaml   # air-gapped
```

The YAML goes to standard output; the summary goes to standard error:

- install, upgrade, reapply or downgrade, and from which version;
- warnings from the support table (end of life, known issues);
- the clusters that roll, wait for a supervised switchover, or restart
  their only instance; clusters still using in-core Barman Cloud before
  1.32 removes it;
- links to the release notes of every minor version crossed;
- the `kubectl apply --server-side` and `rollout status` commands.

When the operator is already installed, its namespace, replicas,
placement, ConfigMap (`cnpg-controller-manager-config`) and log export
settings are kept unless a flag changes them. `--in-place-updates`
sets `ENABLE_INSTANCE_MANAGER_INPLACE_UPDATES`, so an upgrade replaces the
instance manager without restarting PostgreSQL.

The release is read from GitHub. Without access to `api.github.com` the
newest release in cnpg-admin's built-in support table is used, and the
summary says so; `--from-file` uses a manifest you downloaded.

- **Web:** the **Operator** page (sidebar), which shows the status and
  downloads the manifest.

Reading the status needs `list` `deployments` (group `apps`) and
`get` `configmaps` in the operator's namespace. Applying the manifest
needs cluster-admin, as with any operator install.
