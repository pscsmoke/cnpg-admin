# cnpg-admin

One tool to manage [CloudNativePG](https://cloudnative-pg.io/) clusters and
databases, from a CLI, a TUI and a web UI. All three sit on one shared Go
core, ship as one binary, and act as you: Kubernetes RBAC decides what you
can do.

Status: early. The CLI can list kubeconfig contexts, check what each cluster
serves, and list CNPG clusters with their health. The TUI shows a live fleet
view of every CNPG cluster across your contexts. The web UI comes next.

## Install

```sh
go install github.com/pscsmoke/cnpg-admin/cmd/cnpg-admin@latest
```

## Use

```sh
cnpg-admin context list                      # kubeconfig contexts
cnpg-admin capabilities                      # CNPG resources and Barman plugin per context
cnpg-admin cluster list                      # clusters in the context's namespace
cnpg-admin cluster list -A                   # every namespace
cnpg-admin cluster list -A --context prod,staging -o json
```

### Fleet view (TUI)

```sh
cnpg-admin tui                               # every context, every namespace
cnpg-admin tui --context prod,staging -n db  # some contexts, one namespace
cnpg-admin tui --refresh 30s --timeout 5s    # refresh interval, per-context timeout
```

The dashboard lists every cluster with its context, health, ready instances,
primary, last backup and age, problems first. Contexts are read in parallel,
and one that can't be reached is listed under the table without hiding the
rest. Keys: `↑/↓` move, `enter` details, `/` filter, `p` only problems,
`s` sort (health, context, name, age), `r` refresh, `?` help, `q` quit.

`--kubeconfig`, `KUBECONFIG` and `~/.kube/config` are read the same way as
`kubectl`, so exec plugins (EKS, GKE, AKS, OIDC) work unchanged.

Health is rolled up from the Cluster status:

| Health   | Meaning |
| -------- | ------- |
| Healthy  | Operator reports a healthy cluster and every instance is ready. |
| Degraded | Some instances are not ready, or none are. |
| Working  | The operator is acting: a switchover, upgrade or new replica. |
| Unknown  | The operator has not reported status yet. |

## Develop

```sh
make test               # unit tests
make test-integration   # CLI against a real API server with the CNPG CRDs (envtest)
make lint
make build              # bin/cnpg-admin
```

Layout: `internal/core` holds all Kubernetes and CNPG logic; `internal/cli`,
`internal/tui` (and later `internal/web`) only parse input and render core
results. Interfaces never call the Kubernetes API directly.

Targets CloudNativePG 1.30 and later. CNPG types come from
[`github.com/cloudnative-pg/api`](https://pkg.go.dev/github.com/cloudnative-pg/api).

## License

Apache 2.0
