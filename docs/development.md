# Development

See [Architecture](architecture.md) first for how the code fits together.

## Build and test

```sh
make build              # bin/cnpg-admin
make test               # unit tests
make test-integration   # CLI against a real API server with the CNPG CRDs (envtest)
make test-e2e           # CLI against a live cluster with the operator (see below)
make lint               # go vet + gofmt
make web                # rebuild the web frontend (needs Node.js 22+)
make docs               # regenerate docs/reference/cli.md from the commands
```

CI runs `lint`, `test`, `build`, `docs-check`, `web-check` and the
integration tests against CNPG 1.30 and 1.31.

## End-to-end tests

`test/e2e` drives the CLI against a real Kubernetes cluster running the
CloudNativePG operator, so the operator actually acts on each change: it
creates a two-instance PostgreSQL 18 cluster, adds a role and a database,
reads them back with `database inspect` and `drift`, reads sessions and
`pg_stat_statements`, changes the configuration, switches over, scales to
three and back, restarts, mounts the pgvector extension image and creates
the extension, hibernates and wakes the cluster, writes a report and
deletes it. A run takes about half an hour.

The E2E workflow (`.github/workflows/e2e.yml`) runs it on kind with the
operator from the CNPG release manifest. It runs on pull requests that
change Go code, on `main`, nightly and by hand, where you can pick the
operator version. On failure it uploads the namespace's resources, events,
pod logs and the operator log with the test log.

To run it yourself, point your kubeconfig at a scratch cluster (never one
you care about) on Kubernetes 1.35 or later, for image volumes:

```sh
kind create cluster --name cnpg-admin-e2e
make e2e-operator        # installs CNPG $(CNPG_VERSION) and waits for it
make test-e2e            # E2E_NAMESPACE=... to change the namespace
```

The test refuses to start if the namespace already holds a cluster named
`pg`, and leaves the namespace behind when it ends.

The Build workflow (`.github/workflows/build.yml`) runs on pull requests,
pushes to `main`, `v*` tags and by hand (Actions, Build, Run workflow). It
uploads one artifact per build, on the run's summary page:

- `cnpg-admin-<version>-<os>-<arch>` for linux, darwin and windows on amd64
  and arm64: the binary, `.spdx.json` and `.cdx.json` SBOMs (Syft, read from
  the Go build info), `.sha256` checksums and `.build.log` (toolchain, `go
  env`, `go mod verify`, `go build -v`, the embedded build info and the SBOM
  table).
- `cnpg-admin-source-sbom`: SPDX and CycloneDX SBOMs of the source tree,
  which add the npm packages of the embedded web frontend.
- `cnpg-admin-<version>-image`: the team-mode image as an OCI archive (not
  pushed) with BuildKit's SBOM and provenance attestations, Syft SBOMs of the
  image, checksums and the plain-progress `docker buildx` log.

The build log is uploaded even when the build fails.

## Rules of the codebase

- `internal/core` holds all Kubernetes and CNPG logic. `internal/cli`,
  `internal/tui` and `internal/web` only parse input and render core
  results. Interfaces never call the Kubernetes API directly.
- Every change goes through `change.Plan` (dry run with strict field
  validation, typed confirmation for destructive changes, preconditions on
  apply) and is audited.
- New resources default to the `retain` reclaim policy.

## Web frontend

React 19 and TypeScript in `web/`, built with Vite into
`internal/web/dist`, which is embedded in the binary and committed, so `go
build` and `go install` need no Node.js. After changing `web/`, run `make
web` and commit the result; CI fails if the committed build is stale.

For frontend work, run `cnpg-admin serve` and `npm run dev` in `web/`, which
proxies the API (open the Vite URL with `?token=` from the serve link).

The UI uses [shadcn/ui](https://ui.shadcn.com) components (copied into
`web/src/components/ui`, built on Radix) with Tailwind CSS v4 and Recharts.
Colours are CSS variables in `web/src/index.css`, light under `:root` and
dark under `.dark`; use them (`bg-card`, `text-muted-foreground`,
`text-success`...) rather than fixed colours, so both themes keep their
WCAG AA contrast. Older screens still use the classes in
`web/src/styles.css`, which read the same variables. Two names differ from
shadcn's: `--muted` is muted *text* (shadcn's `--muted-foreground`) and
`--accent` is the brand colour; the surfaces are `--muted-background` and
`--accent-background`. The server's Content-Security-Policy allows styles
only from the binary plus a per-page nonce, so avoid libraries that inject
`<style>` elements without one.

## The demo environment

`make demo` starts throwaway Kubernetes API servers (envtest: a real
kube-apiserver and etcd, no nodes) with the CNPG CRDs, seeds them from
`hack/demo/fixtures`, writes a kubeconfig to `.cache/demo/kubeconfig` and
waits until Ctrl+C.

```sh
make build demo
# in another terminal
export KUBECONFIG=.cache/demo/kubeconfig
bin/cnpg-admin cluster list -A --context prod-eu,staging
bin/cnpg-admin tui
bin/cnpg-admin serve
```

It has two contexts (`prod-eu` with four clusters, `staging` with two) and
an unreachable `dr-west`, with healthy, degraded and working clusters,
backups (one failed), schedules, databases, roles, a pooler, certificates
near expiry and versions past end of life.

There is no operator: every status is written by the demo, plans dry-run
and apply against the real API server, and nothing acts on them afterwards.
For metrics and logs, the demo serves a fake CNPG exporter on each pod IP
and a fake kubelet on each node IP (`hack/demo/fake.go`), so live metrics,
logs and query audit records work. The API server's pod proxy refuses
loopback addresses, so pods use `10.244.x.y`, which must be local to your
machine. On Linux:

```sh
sudo ip route add local 10.244.0.0/16 dev lo
```

Without it, the demo runs and metrics show as unreadable.

Fixtures are Go templates over YAML: `{{ago "5h"}}` and `{{in "720h"}}`
make times relative to start, and `hack/demo/fixtures/blocks.tpl` defines
reusable `cluster`, `backup`, `event` and `operator` blocks. Each
`<context>.yaml` becomes one API server.

## Screenshots

`make screenshots` regenerates `docs/images` from the demo:

1. starts the demo and makes a few changes with the CLI, so the audit log
   and Events have records,
2. runs `cnpg-admin serve`, and polls metrics for `WARMUP` (default 15m) so
   charts have history,
3. drives the dashboard with Playwright (`hack/screenshots/web.cjs`),
4. drives the TUI in tmux and renders the captures to PNG
   (`hack/screenshots/tui.sh`, `hack/screenshots/ansi.cjs`).

Needs Node.js with Playwright (`npm i -g playwright && npx playwright
install chromium`), tmux, and the route above. `WARMUP=1m make screenshots`
is quicker, with shorter charts. Review the images before committing.

## Documentation

Docs are Markdown in `docs/`, rendered by GitHub (diagrams are Mermaid).
`docs/reference/cli.md` is generated from the commands' help by
`hack/clidocs`; change the help text in `internal/cli`, then `make docs`.
CI fails if it is stale. When you add or change a feature, update the user
guide page for it and, if it needs new RBAC, [Permissions](admin/permissions.md)
and `deploy/rbac/roles.yaml`.

## Releasing

1. Check that CI and E2E passed on the `main` commit to release.
2. Tag it and push the tag:

   ```sh
   git tag -a v0.1.0 -m "cnpg-admin v0.1.0" && git push origin v0.1.0
   ```

3. The Build workflow builds the tag and puts the binaries, SBOMs, Headlamp
   plugin, image archive and one `SHA256SUMS` on a draft release with
   generated notes (`hack/release.sh`). A tag with a dash, such as
   `v0.2.0-rc.1`, is marked as a pre-release.
4. Edit the notes and publish the draft on GitHub.

Re-running the workflow updates a draft, and never a published release.
