# Benchmarks: pgbench and fio

cnpg-admin runs benchmarks as Kubernetes Jobs next to the cluster, like
`kubectl cnpg pgbench` and `kubectl cnpg fio`. The result is in the Job's
log. Everything a benchmark creates carries the label
`cnpg-admin.io/bench=NAME`, and Jobs delete themselves after a day
(`--ttl`). `--node-selector` places the Job.

## pgbench

```sh
cnpg-admin bench pgbench orders --init --scale 100 --clients 16 --threads 4 --duration 5m -n db
cnpg-admin bench pgbench orders --read-only --duration 2m -n db
cnpg-admin bench pgbench orders -n db -- -c 8 -T 60 -P 10    # arguments after -- go to pgbench
kubectl logs -n db job/JOB -f                                 # the result
```

It uses the cluster's own image and the application user's Secret
(`CLUSTER-app`), and connects to the `-rw` service, or to `-ro` with
`--read-only` (the select-only script). On a replica cluster only
`--read-only` is allowed, because a replica cluster refuses writes.
`--init` creates and fills the `pgbench_*` tables in the application
database, dropping them if they exist: run it against a test cluster, not
production data. The API server checks the Job first (dry run), and you
type the cluster name to confirm (`--yes` skips that).

- **Web:** **pgbench…** on the cluster page.

## fio

```sh
cnpg-admin bench fio --storage-class premium-ssd --size 50Gi -n db
cnpg-admin bench fio disk-test --storage-class gp3 --duration 2m -n db
```

Creates a volume of the storage class, a ConfigMap with the fio job file
(random 8k reads and writes, and WAL-style sequential writes with
`fdatasync`) and a Job that runs it, to check a storage class before
putting PostgreSQL on it. The image is
`docker.io/wallnerryan/fiotools-aio:v2` unless `--image` says otherwise.

## Clean up

```sh
cnpg-admin bench cleanup NAME -n db
```

Deletes the Job (and its pods), volume and ConfigMap with that label.

Benchmarks need `create` on `jobs` (group `batch`); fio also needs `create`
on `persistentvolumeclaims` and `configmaps`. See
[Permissions](../admin/permissions.md).
