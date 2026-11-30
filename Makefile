# kagent-collab. Go, Node/yarn and Playwright run in pinned images through
# hack/tool.sh (plans/phase-0.md, owner decision 1); the host needs only Docker,
# make, git and the ai-sandbox tools (deployment-spec 2.1).
SHELL := /bin/bash
.DEFAULT_GOAL := help

PHASE ?= 0
CLUSTER ?= kagent-collab-p$(PHASE)
KUBECONFIG_FILE ?= $(HOME)/.kube/$(CLUSTER).yaml
# The ai-sandbox node image pin (Kubernetes 1.37.0); demo-preflight checks it.
KIND_NODE_IMAGE ?= kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
MODEL_KEY_FILE ?= $(HOME)/.secrets/claude-api-key

TOOL := hack/tool.sh
GIT_SHA := $(shell git rev-parse --short=12 HEAD)
PROXY_IMAGE ?= kagent-collab:$(GIT_SHA)

export CLUSTER KUBECONFIG_FILE KIND_NODE_IMAGE MODEL_KEY_FILE

.PHONY: help test test-contract ui ui-test proxy-image demo-preflight bin/kagent demo-up demo-down demo-smoke

help: ## list the targets
	@grep -E '^[a-z/-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-16s %s\n", $$1, $$2}'

# yarn install only when package.json or yarn.lock changed.
ui/node_modules/.yarn-state.yml: ui/package.json ui/yarn.lock
	$(TOOL) yarn install --immutable
	@touch $@

test: ui/node_modules/.yarn-state.yml ## unit tier: go test and Vitest unit tests
	$(TOOL) go test ./...
	$(TOOL) yarn test:unit

test-contract: ## contract tier: go test -tags contract, with the Docker socket for testcontainers
	$(TOOL) --docker go test -tags contract ./...

ui: ui/node_modules/.yarn-state.yml ## build the UI into internal/admin/uidist
	$(TOOL) yarn build
	find internal/admin/uidist -mindepth 1 ! -name .gitkeep -delete 2>/dev/null || true
	mkdir -p internal/admin/uidist
	cp -R ui/dist/. internal/admin/uidist/

ui-test: ui/node_modules/.yarn-state.yml ## ui-component tier: Vitest component tests and Playwright with mocks
	$(TOOL) yarn test:component
	$(TOOL) playwright node_modules/.bin/playwright test --pass-with-no-tests tests/playwright

proxy-image: ## build kagent-collab:<git-sha> with plain docker build
	docker build \
	  --build-arg NODE_IMAGE=$$($(TOOL) image node) \
	  --build-arg GO_IMAGE=$$($(TOOL) image go) \
	  --build-arg RUNTIME_IMAGE=$$($(TOOL) image runtime) \
	  -t $(PROXY_IMAGE) .

demo-preflight: ## host checks of deployment-spec 2.1; never fixes anything
	hack/preflight.sh

# Phony on purpose: the checksum is verified on every run, not only on download.
bin/kagent: ## download the kagent CLI v1.0.1 into bin/ and verify its pinned SHA-256
	hack/get-kagent.sh

demo-up: ## build kind cluster $(CLUSTER) from nothing (or converge it); PHASE=n
	hack/get-kagent.sh
	hack/preflight.sh
	hack/demo-up.sh

demo-down: ## delete kind cluster $(CLUSTER) and its kubeconfig file, nothing else
	hack/demo-down.sh

demo-smoke: ## deploy smoke checks on $(CLUSTER) (T12: cluster, observability, kagent, edge, front)
	hack/demo-smoke.sh
