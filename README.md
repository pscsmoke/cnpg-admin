# cnpg-admin

One tool to manage [CloudNativePG](https://cloudnative-pg.io/) clusters and
databases, from a CLI, a TUI and a web UI. All three sit on one shared Go
core, ship as one binary, and act as you: Kubernetes RBAC decides what you
can do.

Status: early. The CLI can list kubeconfig contexts, check what each cluster
serves, and list CNPG clusters with their health. The TUI and web UI come next.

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

Layout: `internal/core` holds all Kubernetes and CNPG logic; `internal/cli`
(and later `internal/tui`, `internal/web`) only parse input and render core
results. Interfaces never call the Kubernetes API directly.

Targets CloudNativePG 1.30 and later. CNPG types come from
[`github.com/cloudnative-pg/api`](https://pkg.go.dev/github.com/cloudnative-pg/api).

## License

Apache 2.0
