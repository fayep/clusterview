IMG ?= clusterview:dev

# Build metadata, compiled into the binary (internal/version). Release builds pass VERSION
# explicitly (the semver from the tag); local builds derive it from `git describe`, e.g.
# "0.1.0", "0.1.0-3-gabc1234" (3 commits after v0.1.0) or "0.1.0-dirty".
VERSION ?= $(shell git describe --tags --match 'v[0-9]*' --dirty 2>/dev/null | sed 's/^v//' || true)
ifeq ($(VERSION),)
VERSION := 0.0.0-dev.$(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
endif
COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
# Outputs of `make generate`; verify-generated and the pre-commit hook check only these.
GENERATED := api/v1alpha1/zz_generated.deepcopy.go deploy/crd deploy/rbac/role.yaml
VERSION_PKG := github.com/fayep/clusterview/internal/version
LDFLAGS := -X $(VERSION_PKG).Version=$(VERSION) -X $(VERSION_PKG).Commit=$(COMMIT) -X $(VERSION_PKG).BuildDate=$(BUILD_DATE)
KIND_CLUSTER ?= clusterview
# kind names its kube context after the cluster; the kind targets always use it explicitly.
KIND_CONTEXT := kind-$(KIND_CLUSTER)
NAMESPACE ?= clusterview-system
# Local port for the UI (make dev, make run, make port-forward).
PORT ?= 8080
# Kube context for deploy, undeploy and port-forward; empty means the current context.
KUBE_CONTEXT ?=

LOCALBIN ?= $(CURDIR)/bin
KIND ?= $(LOCALBIN)/kind
# Use kubectl from PATH if present, otherwise a project-local download.
KUBECTL ?= $(shell command -v kubectl 2>/dev/null || echo $(LOCALBIN)/kubectl)
KUBECTL_CTX = $(KUBECTL)$(if $(KUBE_CONTEXT), --context $(KUBE_CONTEXT))
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
SETUP_ENVTEST ?= $(LOCALBIN)/setup-envtest
GOLANGCI_LINT ?= $(LOCALBIN)/golangci-lint
CONTROLLER_TOOLS_VERSION ?= v0.23.0
GOLANGCI_LINT_VERSION ?= v2.15.0
ENVTEST_K8S_VERSION ?= 1.37.x
ACTIONLINT_VERSION ?= v1.7.7
KUSTOMIZE_VERSION ?= v5.7.1
KUBECONFORM_VERSION ?= v0.7.0
ESBUILD_VERSION ?= v0.28.2
KIND_VERSION ?= v0.33.0
GO_LICENSES_VERSION ?= v2.0.1
SHELLCHECK_VERSION ?= v0.10.0
SHELLCHECK ?= $(LOCALBIN)/shellcheck-$(SHELLCHECK_VERSION)
KUBECTL_VERSION ?= v1.37.4

.DEFAULT_GOAL := help
.PHONY: help
help: ## Show this help
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z0-9_-]+:.*?##/ { printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)

##@ Development

.PHONY: generate
generate: $(CONTROLLER_GEN) ## Generate deepcopy code, CRD and ClusterRole from Go markers
	$(CONTROLLER_GEN) object paths=./api/...
	$(CONTROLLER_GEN) crd paths=./api/... output:crd:artifacts:config=deploy/crd
	$(CONTROLLER_GEN) rbac:roleName=clusterview-manager paths=./internal/... output:rbac:artifacts:config=deploy/rbac

.PHONY: lint
lint: $(GOLANGCI_LINT) $(SHELLCHECK) lint-manifests lint-licenses ## Lint Go (incl. gofmt/goimports), JS, shell, workflows and manifests
	$(GOLANGCI_LINT) run ./...
	$(SHELLCHECK) hack/*.sh hack/hooks/pre-commit
	go run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION) -shellcheck=$(SHELLCHECK)
	go run github.com/evanw/esbuild/cmd/esbuild@$(ESBUILD_VERSION) web/static/app.js --log-level=warning --log-override:empty-glob=silent > /dev/null

.PHONY: lint-licenses
lint-licenses: ## Fail if any dependency compiled into the binary has a non-permissive or unknown license
	@mkdir -p dist
	@go run github.com/google/go-licenses/v2@$(GO_LICENSES_VERSION) check ./cmd \
		--disallowed_types=forbidden,restricted,reciprocal,unknown 2>dist/licenses.log \
		&& echo "licenses: ok (all dependencies permissive)" \
		|| { grep -v '^W' dist/licenses.log; exit 1; }

.PHONY: lint-manifests
lint-manifests: ## Render the kustomization and schema-validate all manifests
	@mkdir -p dist
	go run sigs.k8s.io/kustomize/kustomize/v5@$(KUSTOMIZE_VERSION) build deploy > dist/lint-render.yaml
	go run github.com/yannh/kubeconform/cmd/kubeconform@$(KUBECONFORM_VERSION) -strict -summary \
		-ignore-missing-schemas dist/lint-render.yaml deploy/samples deploy/optional

.PHONY: unit
unit: test-scripts ## Fast unit tests (no envtest binaries needed)
	go test ./... -race -count=1 -short

.PHONY: test-scripts
test-scripts: ## Test the release versioning and release-notes scripts
	@bash hack/release-scripts_test.sh

.PHONY: print-generated
print-generated:
	@echo $(GENERATED)

.PHONY: print-version
print-version: ## Print the build version only (used by CI)
	@echo $(VERSION)

.PHONY: version
version: ## Print the version a build from this tree would get, and the next release version
	@echo "build version: $(VERSION)"
	@hack/next-version.sh HEAD | sed 's/^/next release: /'

.PHONY: test
test: $(SETUP_ENVTEST) test-scripts ## All tests incl. envtest controller tests and release scripts, with coverage
	KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" REQUIRE_ENVTEST=1 \
		go test ./... -race -count=1 -coverprofile=cover.out

FUZZTIME ?= 30s
FUZZ_TARGETS := ./internal/cluster:FuzzBuild ./internal/server:FuzzHandler

.PHONY: fuzz
fuzz: ## Run each fuzz target for FUZZTIME (default 30s); failing inputs are saved under testdata/fuzz/
	@set -e; for t in $(FUZZ_TARGETS); do \
		pkg=$${t%%:*}; name=$${t##*:}; \
		echo "fuzz $$name ($$pkg) for $(FUZZTIME)"; \
		go test $$pkg -run '^$$' -fuzz "^$$name$$" -fuzztime $(FUZZTIME); \
	done

.PHONY: verify-generated
verify-generated: generate ## Fail if generated code/manifests are out of date
	@git diff --exit-code -- $(GENERATED) || { echo "Generated files are stale: run 'make generate' and commit."; exit 1; }

.PHONY: verify
verify: verify-generated lint test ## Everything CI checks (except e2e)

.PHONY: check-commits
check-commits: ## Check that commits since BASE (default origin/main) are Conventional Commits
	hack/check-commits.sh $(or $(BASE),origin/main)..HEAD

.PHONY: hooks
hooks: ## Install git hooks: pre-commit (credentials, generated files, lint, unit tests), commit-msg (Conventional Commits)
	git config core.hooksPath hack/hooks
	@echo "pre-commit hook installed"

.PHONY: check-port
# check-port fails if something already listens on 127.0.0.1:$(PORT).
check-port:
	@curl -s -o /dev/null --max-time 2 http://127.0.0.1:$(PORT)/; rc=$$?; \
	if [ $$rc -ne 7 ]; then echo "error: port $(PORT) is already in use; choose another with PORT=<port>" >&2; exit 1; fi

.PHONY: dev
# The UI binds 127.0.0.1:$(PORT) and the health and metrics servers are off, so a port that's
# already in use fails loudly instead of being shared with another listener.
dev: $(SETUP_ENVTEST) ## No-cluster dev loop: fake API server with seeded, changing data + operator; UI at http://localhost:8080 (PORT=… to change)
	@$(MAKE) -s check-port
	@go build -o bin/devcluster ./hack/devcluster && go build -ldflags "$(LDFLAGS)" -o bin/clusterview ./cmd
	@rm -f bin/devcluster.kubeconfig
	@export KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)"; \
	bin/devcluster bin/devcluster.kubeconfig & DC=$$!; \
	trap 'kill $$DC 2>/dev/null; wait $$DC 2>/dev/null' EXIT INT TERM; \
	until [ -s bin/devcluster.kubeconfig ]; do sleep 0.5; done; \
	echo "UI: http://localhost:$(PORT)"; \
	KUBECONFIG=bin/devcluster.kubeconfig bin/clusterview --leader-elect=false \
		--api-bind-address=127.0.0.1:$(PORT) --health-probe-bind-address=0 --metrics-bind-address=0

.PHONY: build run
build: ## Build the operator binary
	go build -ldflags "$(LDFLAGS)" -o bin/clusterview ./cmd
run: ## Run the operator locally against the current kube context; UI at http://localhost:8080 (PORT=… to change)
	@$(MAKE) -s check-port
	$(KUBECTL) apply -f deploy/crd
	go run -ldflags "$(LDFLAGS)" ./cmd --leader-elect=false \
		--api-bind-address=127.0.0.1:$(PORT) --health-probe-bind-address=0 --metrics-bind-address=0

##@ Container & deployment

.PHONY: docker-build docker-push
docker-build: ## Build the container image ($(IMG))
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg BUILD_DATE=$(BUILD_DATE) -t $(IMG) .
docker-push: ## Push the container image ($(IMG))
	docker push $(IMG)

.PHONY: changelog
changelog: ## Write the changelog for all release tags to dist/CHANGELOG.md
	@mkdir -p dist
	hack/changelog.sh > dist/CHANGELOG.md
	@echo "wrote dist/CHANGELOG.md"

.PHONY: manifests
manifests: ## Render a single install manifest for $(IMG) / $(VERSION) into dist/install.yaml
	@mkdir -p dist
	$(KUBECTL) kustomize deploy \
		| sed -e 's#image: clusterview:dev#image: $(IMG)#' -e 's#app.kubernetes.io/version: dev#app.kubernetes.io/version: "$(VERSION)"#' \
		> dist/install.yaml
	@echo "wrote dist/install.yaml (image $(IMG))"

.PHONY: port-forward
port-forward: ## Forward http://localhost:8080 to the UI, reconnecting across pod restarts (PORT=…, KUBE_CONTEXT=…)
	KUBECTL=$(KUBECTL) KUBECTL_ARGS="$(if $(KUBE_CONTEXT),--context $(KUBE_CONTEXT))" NAMESPACE=$(NAMESPACE) hack/port-forward.sh $(PORT)

.PHONY: deploy undeploy
# ClusterViews (samples) can only be created after the CRD is Established.
deploy: manifests ## Deploy CRD, RBAC, operator and sample ClusterViews using $(IMG) (current context, or KUBE_CONTEXT=…)
	$(KUBECTL_CTX) apply --server-side -f dist/install.yaml
	$(KUBECTL_CTX) wait --for=condition=Established crd/clusterviews.clusterview.example.com --timeout=60s
	$(KUBECTL_CTX) apply -f deploy/samples
	$(KUBECTL_CTX) -n $(NAMESPACE) rollout status deploy/clusterview --timeout=180s
undeploy: ## Remove everything deployed by `make deploy` (current context, or KUBE_CONTEXT=…)
	$(KUBECTL_CTX) delete -f deploy/samples --ignore-not-found
	$(KUBECTL_CTX) delete -k deploy --ignore-not-found

# The kind targets act on the kind cluster's context ($(KIND_CONTEXT)), whatever the current
# context is.
.PHONY: kind-up kind-down kind-deploy kind-port-forward e2e
kind-up: $(KIND) $(LOCALBIN)/kubectl ## Create a local 3-node kind cluster
	$(KIND) get clusters | grep -qx $(KIND_CLUSTER) || $(KIND) create cluster --name $(KIND_CLUSTER) --config hack/kind.yaml --wait 120s
kind-down: $(KIND) ## Delete the kind cluster
	$(KIND) delete cluster --name $(KIND_CLUSTER)
# kind doesn't re-pull a re-loaded tag, so restart the deployment to pick up a rebuilt image.
kind-deploy: kind-up docker-build ## Build image, load it into kind, deploy
	$(KIND) load docker-image $(IMG) --name $(KIND_CLUSTER)
	$(MAKE) deploy IMG=$(IMG) KUBE_CONTEXT=$(KIND_CONTEXT)
	$(KUBECTL) --context $(KIND_CONTEXT) -n $(NAMESPACE) rollout restart deploy/clusterview
	$(KUBECTL) --context $(KIND_CONTEXT) -n $(NAMESPACE) rollout status deploy/clusterview --timeout=180s
kind-port-forward: ## Forward http://localhost:8080 to the UI on the kind cluster (PORT=… to change)
	@$(MAKE) -s port-forward KUBE_CONTEXT=$(KIND_CONTEXT)
e2e: kind-deploy ## Deploy to kind and run the end-to-end smoke test
	KUBECTL=$(KUBECTL) KUBE_CONTEXT=$(KIND_CONTEXT) EXPECTED_VERSION="$(VERSION)" hack/e2e.sh

# Tools, installed into bin/ on first use.

$(CONTROLLER_GEN):
	GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION)
$(SETUP_ENVTEST):
	GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.25
$(KIND):
	GOBIN=$(LOCALBIN) go install sigs.k8s.io/kind@$(KIND_VERSION)
# Only downloaded if kubectl isn't already on PATH.
$(LOCALBIN)/kubectl:
	@command -v kubectl >/dev/null || { mkdir -p $(LOCALBIN) && \
		curl -fsSLo $@ https://dl.k8s.io/release/$(KUBECTL_VERSION)/bin/$$(go env GOOS)/$$(go env GOARCH)/kubectl && chmod +x $@; }
# Pinned shellcheck, used directly and by actionlint, so lint results don't depend on whether
# (or which) shellcheck is installed on the machine.
$(SHELLCHECK):
	mkdir -p $(LOCALBIN)
	hack/install-shellcheck.sh $(SHELLCHECK_VERSION) $@
$(GOLANGCI_LINT):
	GOBIN=$(LOCALBIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
