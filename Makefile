CNPG_VERSION      ?= 1.31.0
ENVTEST_K8S       ?= 1.37.0
CACHE             := $(CURDIR)/.cache
CNPG_MANIFEST     := $(CACHE)/cnpg-$(CNPG_VERSION).yaml
PROMOP_VERSION    ?= 0.95.2
PROMOP_CRDS       := $(CACHE)/prometheus-operator-$(PROMOP_VERSION)
BARMAN_VERSION    ?= 0.16.0
BARMAN_CRD        := $(CACHE)/barman-cloud-$(BARMAN_VERSION)-objectstores.yaml
CERTMANAGER_VERSION ?= 1.22.0
CERTMANAGER_MANIFEST := $(CACHE)/cert-manager-$(CERTMANAGER_VERSION).yaml
BARMAN_MANIFEST   := $(CACHE)/barman-cloud-$(BARMAN_VERSION).yaml
KIND_VERSION      ?= 0.33.0
KIND              := $(CACHE)/bin/kind-$(KIND_VERSION)
E2E_CLUSTER       ?= cnpg-admin-e2e
# Scenarios at once: more than this makes a small machine's control plane
# too slow for the operator to keep its leader lease.
E2E_PARALLEL      ?= 3
E2E_KUBECONFIG    := $(CACHE)/e2e/kubeconfig
E2E_NODE_IMAGE    ?= kindest/node:v1.36.4@sha256:099e049362a1526b2db71494e1947aae99bd16290d7c895f2b7ea312e3cbfaed
E2E_IMAGES        := ghcr.io/cloudnative-pg/cloudnative-pg:$(CNPG_VERSION) \
	ghcr.io/cloudnative-pg/plugin-barman-cloud-sidecar:v$(BARMAN_VERSION) \
	ghcr.io/cloudnative-pg/postgresql:17.6-standard-trixie \
	ghcr.io/cloudnative-pg/postgresql:17-standard-trixie \
	ghcr.io/cloudnative-pg/postgresql:18-standard-trixie \
	ghcr.io/cloudnative-pg/postgresql:18-minimal-trixie
E2E_ENV           := E2E_IMAGES="$(E2E_IMAGES)" KIND=$(KIND) E2E_CLUSTER=$(E2E_CLUSTER) E2E_KUBECONFIG=$(E2E_KUBECONFIG) E2E_NODE_IMAGE=$(E2E_NODE_IMAGE) \
	CNPG_MANIFEST=$(CNPG_MANIFEST) CERTMANAGER_MANIFEST=$(CERTMANAGER_MANIFEST) BARMAN_MANIFEST=$(BARMAN_MANIFEST)
VERSION           ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS           := -X github.com/pscsmoke/cnpg-admin/internal/cli.Version=$(VERSION)

.PHONY: build test test-integration test-e2e e2e-up e2e-down lint fmt web web-check envtest demo screenshots docs docs-check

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

$(CERTMANAGER_MANIFEST):
	mkdir -p $(CACHE)
	curl -sSLf -o $@ https://github.com/cert-manager/cert-manager/releases/download/v$(CERTMANAGER_VERSION)/cert-manager.yaml

$(BARMAN_MANIFEST):
	mkdir -p $(CACHE)
	curl -sSLf -o $@ https://github.com/cloudnative-pg/plugin-barman-cloud/releases/download/v$(BARMAN_VERSION)/manifest.yaml

$(KIND):
	mkdir -p $(dir $@)
	GOBIN=$(CACHE)/bin go install sigs.k8s.io/kind@v$(KIND_VERSION)
	mv $(CACHE)/bin/kind $@

# Creates (or updates) the kind cluster the e2e tests use, with its own
# kubeconfig: yours is never read or changed.
e2e-up: $(KIND) $(CNPG_MANIFEST) $(CERTMANAGER_MANIFEST) $(BARMAN_MANIFEST)
	$(E2E_ENV) test/e2e/up.sh

e2e-down: $(KIND)
	$(KIND) delete cluster --name $(E2E_CLUSTER) --kubeconfig $(E2E_KUBECONFIG)

# Runs the binary against a live CNPG operator in kind (needs Docker and
# kubectl). E2E_RUN=TestUpgrades picks tests; E2E_KEEP=1 keeps the namespaces
# of failed ones. The kind cluster stays up for the next run.
test-e2e: build e2e-up
	E2E_BINARY=$(CURDIR)/bin/cnpg-admin E2E_KUBECONFIG=$(E2E_KUBECONFIG) \
		go test -tags e2e -count=1 -v -timeout 50m -parallel $(E2E_PARALLEL) -run '$(E2E_RUN)' ./test/e2e/...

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
