IMG ?= clusterview:dev
KIND_CLUSTER ?= clusterview
NAMESPACE ?= clusterview-system

LOCALBIN ?= $(CURDIR)/bin
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
SETUP_ENVTEST ?= $(LOCALBIN)/setup-envtest
CONTROLLER_TOOLS_VERSION ?= v0.23.0
ENVTEST_K8S_VERSION ?= 1.37.x

.PHONY: help
help: ## Show targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'

##@ Development

.PHONY: generate
generate: $(CONTROLLER_GEN) ## Generate deepcopy code, CRD and ClusterRole from Go markers
	$(CONTROLLER_GEN) object paths=./api/...
	$(CONTROLLER_GEN) crd paths=./api/... output:crd:artifacts:config=deploy/crd
	$(CONTROLLER_GEN) rbac:roleName=clusterview-manager paths=./internal/... output:rbac:artifacts:config=deploy/rbac

.PHONY: fmt vet
fmt: ## go fmt
	go fmt ./...
vet: ## go vet
	go vet ./...

.PHONY: lint
lint: ## Run golangci-lint
	golangci-lint run ./...

.PHONY: unit
unit: ## Run unit tests only (no envtest binaries needed)
	go test ./... -race -count=1 -short

.PHONY: test
test: generate vet $(SETUP_ENVTEST) ## Run unit + envtest controller tests
	KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" \
		go test ./... -race -count=1

.PHONY: build
build: generate ## Build the operator binary
	go build -o bin/clusterview ./cmd

.PHONY: run
run: generate ## Run the operator against the current kubeconfig (no leader election); UI at http://localhost:8080
	kubectl apply -f deploy/crd
	go run ./cmd --leader-elect=false

##@ Deployment

.PHONY: docker-build docker-push
docker-build: ## Build the container image ($(IMG))
	docker build -t $(IMG) .
docker-push: ## Push the container image ($(IMG))
	docker push $(IMG)

.PHONY: deploy undeploy
deploy: ## Deploy CRD, RBAC, operator and a sample ClusterView, using image $(IMG)
	kubectl kustomize deploy | sed 's#image: clusterview:dev#image: $(IMG)#' | kubectl apply -f -
	kubectl -n $(NAMESPACE) rollout status deploy/clusterview --timeout=120s
undeploy: ## Remove everything deployed by `make deploy`
	kubectl delete -k deploy --ignore-not-found

.PHONY: kind-up kind-deploy
kind-up: ## Create a local multi-node kind cluster
	kind get clusters | grep -qx $(KIND_CLUSTER) || kind create cluster --name $(KIND_CLUSTER) --config hack/kind.yaml
kind-deploy: kind-up docker-build ## Build image, load into kind, deploy
	kind load docker-image $(IMG) --name $(KIND_CLUSTER)
	$(MAKE) deploy IMG=$(IMG)

##@ Tools

$(CONTROLLER_GEN):
	GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION)
$(SETUP_ENVTEST):
	GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.25
