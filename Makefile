CNPG_VERSION      ?= 1.31.0
ENVTEST_K8S       ?= 1.37.0
CACHE             := $(CURDIR)/.cache
CNPG_MANIFEST     := $(CACHE)/cnpg-$(CNPG_VERSION).yaml
PROMOP_VERSION    ?= 0.95.2
PROMOP_CRDS       := $(CACHE)/prometheus-operator-$(PROMOP_VERSION)
VERSION           ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS           := -X github.com/pscsmoke/cnpg-admin/internal/cli.Version=$(VERSION)

.PHONY: build test test-integration lint fmt web web-check

build:
	go build -ldflags "$(LDFLAGS)" -o bin/cnpg-admin ./cmd/cnpg-admin

test:
	go test ./...

$(CNPG_MANIFEST):
	mkdir -p $(CACHE)
	curl -sSLf -o $@ https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v$(CNPG_VERSION)/cnpg-$(CNPG_VERSION).yaml

# The Prometheus Operator's PodMonitor and Prometheus CRDs, for monitoring setup.
$(PROMOP_CRDS)/podmonitors.yaml $(PROMOP_CRDS)/prometheuses.yaml:
	mkdir -p $(PROMOP_CRDS)
	curl -sSLf -o $@ https://raw.githubusercontent.com/prometheus-operator/prometheus-operator/v$(PROMOP_VERSION)/example/prometheus-operator-crd/monitoring.coreos.com_$(notdir $@)

# Runs the CLI against a real API server (envtest) with the CNPG CRDs installed.
test-integration: $(CNPG_MANIFEST) $(PROMOP_CRDS)/podmonitors.yaml $(PROMOP_CRDS)/prometheuses.yaml
	go run sigs.k8s.io/controller-runtime/tools/setup-envtest@latest use $(ENVTEST_K8S) --bin-dir $(CACHE)/envtest -p path > $(CACHE)/envtest-path
	KUBEBUILDER_ASSETS="$$(cat $(CACHE)/envtest-path)" CNPG_CRDS=$(CNPG_MANIFEST) PROMOP_CRDS=$(PROMOP_CRDS) \
		go test -tags integration -count=1 ./test/integration/...

lint:
	go vet ./...
	go vet -tags integration ./test/...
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
