CNPG_VERSION      ?= 1.31.0
ENVTEST_K8S       ?= 1.37.0
CACHE             := $(CURDIR)/.cache
CNPG_MANIFEST     := $(CACHE)/cnpg-$(CNPG_VERSION).yaml
PROMOP_VERSION    ?= 0.95.2
PROMOP_CRDS       := $(CACHE)/prometheus-operator-$(PROMOP_VERSION)
BARMAN_VERSION    ?= 0.16.0
BARMAN_CRD        := $(CACHE)/barman-cloud-$(BARMAN_VERSION)-objectstores.yaml
VERSION           ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS           := -X github.com/pscsmoke/cnpg-admin/internal/cli.Version=$(VERSION)

.PHONY: build test test-integration e2e-operator test-e2e lint fmt web web-check envtest demo screenshots docs docs-check

build:
	go build -ldflags "$(LDFLAGS)" -o bin/cnpg-admin ./cmd/cnpg-admin

test:
	go test ./...

$(CNPG_MANIFEST):
	mkdir -p $(CACHE)
	curl -sSLf -o $@ https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v$(CNPG_VERSION)/cnpg-$(CNPG_VERSION).yaml

# The Prometheus Operator's PodMonitor and Prometheus CRDs, for monitoring setup.
$(PROMOP_CRDS)/podmonitors.yaml $(PROMOP_CRDS)/prometheuses.yaml $(PROMOP_CRDS)/prometheusrules.yaml:
	mkdir -p $(PROMOP_CRDS)
	curl -sSLf -o $@ https://raw.githubusercontent.com/prometheus-operator/prometheus-operator/v$(PROMOP_VERSION)/example/prometheus-operator-crd/monitoring.coreos.com_$(notdir $@)

# Downloads the API server and etcd binaries envtest runs.
envtest:
	mkdir -p $(CACHE)
	go run sigs.k8s.io/controller-runtime/tools/setup-envtest@latest use $(ENVTEST_K8S) --bin-dir $(CACHE)/envtest -p path > $(CACHE)/envtest-path

# The Barman Cloud plugin's ObjectStore CRD, for backup targets.
$(BARMAN_CRD):
	mkdir -p $(CACHE)
	curl -sSLf -o $@ https://raw.githubusercontent.com/cloudnative-pg/plugin-barman-cloud/v$(BARMAN_VERSION)/config/crd/bases/barmancloud.cnpg.io_objectstores.yaml

# Runs the CLI against a real API server (envtest) with the CNPG CRDs installed.
test-integration: envtest $(CNPG_MANIFEST) $(PROMOP_CRDS)/podmonitors.yaml $(PROMOP_CRDS)/prometheuses.yaml $(PROMOP_CRDS)/prometheusrules.yaml $(BARMAN_CRD)
	KUBEBUILDER_ASSETS="$$(cat $(CACHE)/envtest-path)" CNPG_CRDS=$(CNPG_MANIFEST) PROMOP_CRDS=$(PROMOP_CRDS) BARMAN_CRD=$(BARMAN_CRD) \
		go test -tags integration -count=1 ./test/integration/...

# e2e-operator installs the CloudNativePG operator into the current
# kubeconfig context and waits for it. Use a scratch cluster such as kind.
e2e-operator: $(CNPG_MANIFEST)
	kubectl apply --server-side -f $(CNPG_MANIFEST)
	kubectl -n cnpg-system rollout status deployment/cnpg-controller-manager --timeout=5m

# test-e2e runs test/e2e against the current kubeconfig context: it creates,
# changes and deletes a cluster in E2E_NAMESPACE (default cnpg-admin-e2e).
test-e2e:
	go test -tags e2e -count=1 -timeout 90m -v ./test/e2e/...

lint:
	go vet ./...
	go vet -tags integration ./test/...
	go vet -tags e2e ./test/...
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)

fmt:
	gofmt -w .

# Rebuilds the embedded web frontend into internal/web/dist.
web:
	cd web && npm ci && npm run build

# Fails if internal/web/dist does not match a fresh build of web/.
web-check: web
	@git diff --exit-code --stat -- internal/web/dist || (echo "internal/web/dist is stale: run make web and commit it"; exit 1)
	@test -z "$$(git status --porcelain -- internal/web/dist)" || (echo "untracked files in internal/web/dist: run make web and commit them"; git status --porcelain -- internal/web/dist; exit 1)

# A throwaway fleet to try cnpg-admin on, or to take screenshots from: API
# servers with the CNPG CRDs and seeded clusters (hack/demo). Prints a
# kubeconfig path; use it with KUBECONFIG=... cnpg-admin serve. Ctrl+C stops it.
demo: envtest $(CNPG_MANIFEST)
	KUBEBUILDER_ASSETS="$$(cat $(CACHE)/envtest-path)" CNPG_CRDS=$(CNPG_MANIFEST) go run ./hack/demo

# Regenerates docs/images from the demo (needs Playwright and tmux; see
# hack/screenshots/run.sh).
screenshots: build envtest $(CNPG_MANIFEST)
	KUBEBUILDER_ASSETS="$$(cat $(CACHE)/envtest-path)" CNPG_CRDS=$(CNPG_MANIFEST) hack/screenshots/run.sh

# Regenerates the CLI reference from the commands' help.
docs:
	go run ./hack/clidocs docs/reference/cli.md
	go run ./hack/openapi docs/reference/openapi.json

# Fails if docs/reference (CLI reference, OpenAPI document) is stale.
docs-check: docs
	@git diff --exit-code --stat -- docs/reference || (echo "docs/reference is stale: run make docs and commit it"; exit 1)
