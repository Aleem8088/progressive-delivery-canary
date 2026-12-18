# Everything CI does can be run from here. Run `make help` for the list.
#
# Needs: go, helm, docker, kubectl, kind, bash. golangci-lint and kubeconform
# fall back to their container images when not installed.

SHELL := bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help

GO ?= go
GOLANGCI_LINT_IMAGE := golangci/golangci-lint:v2.16.0@sha256:8e228091f8898f4c47250baee41ec2a45efe3a4e8d34872a3d041b05ce86ff93
export KIND ?= kind

.PHONY: help
help: ## Show this help
	@grep -hE '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-14s %s\n", $$1, $$2}'

##@ Local checks (no cluster needed)

.PHONY: test
test: ## Run Go unit tests with the race detector
	cd app && $(GO) test -race -count=1 -cover ./...

.PHONY: fmt
fmt: ## Format Go code
	cd app && $(GO) fmt ./...

.PHONY: lint
lint: lint-go lint-chart ## Run all linters

.PHONY: lint-go
lint-go: ## gofmt check, go vet and golangci-lint
	cd app && test -z "$$(gofmt -l .)" || { gofmt -l .; echo "run make fmt"; exit 1; }
	cd app && $(GO) vet ./...
	@if command -v golangci-lint >/dev/null 2>&1; then \
		cd app && golangci-lint run ./...; \
	else \
		docker run --rm -v "$(CURDIR)/app:/src" -w /src $(GOLANGCI_LINT_IMAGE) golangci-lint run ./...; \
	fi

.PHONY: lint-chart
lint-chart: ## helm lint, kubeconform and negative value tests
	./scripts/validate-chart.sh

.PHONY: image
image: ## Build the container image (no kind load)
	SKIP_KIND_LOAD=1 ./scripts/build-image.sh

##@ Kind demo

.PHONY: kind-up
kind-up: ## Create the kind cluster
	./scripts/kind-up.sh

.PHONY: platform
platform: ## Install Prometheus and Argo Rollouts
	./scripts/install-platform.sh

.PHONY: load-images
load-images: ## Build the image and load it into kind as 1.0.0, 2.0.0, 3.0.0
	./scripts/build-image.sh

.PHONY: up
up: kind-up platform load-images ## Cluster + platform + images

.PHONY: deploy-v1 deploy-v2 deploy-v3
deploy-v1: ## Deploy release v1
	./scripts/deploy.sh v1
deploy-v2: ## Roll out the good release v2
	./scripts/deploy.sh v2
deploy-v3: ## Roll out the bad release v3
	./scripts/deploy.sh v3

.PHONY: loadgen
loadgen: ## Start the in-cluster load generator
	kubectl -n demo apply -f deploy/kind/loadgen.yaml

.PHONY: watch
watch: ## Watch the rollout (needs the kubectl-argo-rollouts plugin)
	kubectl argo rollouts get rollout canary-demo -n demo --watch

.PHONY: e2e
e2e: ## Full end-to-end test: v1, promote v2, abort v3
	./scripts/e2e.sh

.PHONY: diagnostics
diagnostics: ## Dump rollout, analysis and controller state
	./scripts/diagnostics.sh

.PHONY: kind-down
kind-down: ## Delete the kind cluster
	$(KIND) delete cluster --name canary
