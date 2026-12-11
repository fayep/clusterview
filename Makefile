IMG ?= clusterview:dev
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
KIND_CLUSTER ?= clusterview
NAMESPACE ?= clusterview-system

LOCALBIN ?= $(CURDIR)/bin
KIND ?= $(LOCALBIN)/kind
# Use kubectl from PATH if present, otherwise a project-local download.
KUBECTL ?= $(shell command -v kubectl 2>/dev/null || echo $(LOCALBIN)/kubectl)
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
KUBECTL_VERSION ?= v1.37.4

.DEFAULT_GOAL := help
.PHONY: help
help: ## Show this help
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z_-]+:.*?##/ { printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)

##@ Development

.PHONY: generate
generate: $(CONTROLLER_GEN) ## Generate deepcopy code, CRD and ClusterRole from Go markers
	$(CONTROLLER_GEN) object paths=./api/...
	$(CONTROLLER_GEN) crd paths=./api/... output:crd:artifacts:config=deploy/crd
	$(CONTROLLER_GEN) rbac:roleName=clusterview-manager paths=./internal/... output:rbac:artifacts:config=deploy/rbac

.PHONY: lint
lint: $(GOLANGCI_LINT) lint-manifests lint-licenses ## Lint Go (incl. gofmt/goimports), JS, workflows and manifests
	$(GOLANGCI_LINT) run ./...
	go run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)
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
unit: ## Fast unit tests (no envtest binaries needed)
	go test ./... -race -count=1 -short

.PHONY: test
test: $(SETUP_ENVTEST) ## All tests incl. envtest controller tests, with coverage
	KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" REQUIRE_ENVTEST=1 \
		go test ./... -race -count=1 -coverprofile=cover.out

.PHONY: verify-generated
verify-generated: generate ## Fail if generated code/manifests are out of date
	@git diff --exit-code -- api deploy || { echo "Generated files are stale: run 'make generate' and commit."; exit 1; }

.PHONY: verify
verify: verify-generated lint test ## Everything CI checks (except e2e)

.PHONY: hooks
hooks: ## Install the git pre-commit hook (generate drift + lint + unit tests)
	git config core.hooksPath hack/hooks
	@echo "pre-commit hook installed"

.PHONY: dev
dev: $(SETUP_ENVTEST) ## No-cluster dev loop: fake API server with seeded, changing data + operator; UI at http://localhost:8080
	@go build -o bin/devcluster ./hack/devcluster && go build -o bin/clusterview ./cmd
	@rm -f bin/devcluster.kubeconfig
	@export KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)"; \
	bin/devcluster bin/devcluster.kubeconfig & DC=$$!; \
	trap 'kill $$DC 2>/dev/null; wait $$DC 2>/dev/null' EXIT INT TERM; \
	until [ -s bin/devcluster.kubeconfig ]; do sleep 0.5; done; \
	echo "UI: http://localhost:8080"; \
	KUBECONFIG=bin/devcluster.kubeconfig bin/clusterview --leader-elect=false --metrics-bind-address=0

.PHONY: build run
build: ## Build the operator binary
	go build -ldflags "-X main.version=$(VERSION)" -o bin/clusterview ./cmd
run: ## Run the operator locally against the current kubeconfig; UI at http://localhost:8080
	$(KUBECTL) apply -f deploy/crd
	go run ./cmd --leader-elect=false

##@ Container & deployment

.PHONY: docker-build docker-push
docker-build: ## Build the container image ($(IMG))
	docker build --build-arg VERSION=$(VERSION) -t $(IMG) .
docker-push: ## Push the container image ($(IMG))
	docker push $(IMG)

.PHONY: manifests
manifests: ## Render a single install manifest for $(IMG) into dist/install.yaml
	@mkdir -p dist
	$(KUBECTL) kustomize deploy | sed 's#image: clusterview:dev#image: $(IMG)#' > dist/install.yaml
	@echo "wrote dist/install.yaml (image $(IMG))"

.PHONY: deploy undeploy
# ClusterViews (samples) can only be created once the CRD is established, hence the wait.
deploy: manifests ## Deploy CRD, RBAC, operator and sample ClusterViews using $(IMG)
	$(KUBECTL) apply --server-side -f dist/install.yaml
	$(KUBECTL) wait --for=condition=Established crd/clusterviews.clusterview.example.com --timeout=60s
	$(KUBECTL) apply -f deploy/samples
	$(KUBECTL) -n $(NAMESPACE) rollout status deploy/clusterview --timeout=180s
undeploy: ## Remove everything deployed by `make deploy`
	$(KUBECTL) delete -f deploy/samples --ignore-not-found
	$(KUBECTL) delete -k deploy --ignore-not-found

.PHONY: kind-up kind-down kind-deploy e2e
kind-up: $(KIND) $(LOCALBIN)/kubectl ## Create a local 3-node kind cluster
	$(KIND) get clusters | grep -qx $(KIND_CLUSTER) || $(KIND) create cluster --name $(KIND_CLUSTER) --config hack/kind.yaml --wait 120s
kind-down: ## Delete the kind cluster
	$(KIND) delete cluster --name $(KIND_CLUSTER)
# kind doesn't re-pull a re-loaded tag, so restart the deployment to pick up a rebuilt image.
kind-deploy: kind-up docker-build ## Build image, load it into kind, deploy
	$(KIND) load docker-image $(IMG) --name $(KIND_CLUSTER)
	$(MAKE) deploy IMG=$(IMG)
	$(KUBECTL) -n $(NAMESPACE) rollout restart deploy/clusterview
	$(KUBECTL) -n $(NAMESPACE) rollout status deploy/clusterview --timeout=180s
e2e: kind-deploy ## Deploy to kind and run the end-to-end smoke test
	PATH="$(dir $(KUBECTL)):$$PATH" hack/e2e.sh

##@ Tools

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
$(GOLANGCI_LINT):
	GOBIN=$(LOCALBIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
