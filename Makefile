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

export CLUSTER KUBECONFIG_FILE KIND_NODE_IMAGE MODEL_KEY_FILE PROXY_IMAGE PHASE

.PHONY: help test test-contract ui ui-test proxy-image demo-preflight bin/kagent demo-up demo-down demo-smoke demo-forward demo-status demo-reset demo-seed ui-e2e e2e acceptance demo-video

help: ## list the targets
	@grep -E '^[a-z0-9/-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-16s %s\n", $$1, $$2}'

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
	$(TOOL) yarn build
	$(TOOL) playwright node_modules/.bin/playwright test

# Runs from ui/ in the Playwright image; NODE_PATH lets test/ui-e2e resolve
# @playwright/test from ui/node_modules. Needs the cluster up and the port-forwards.
# Phases are cumulative: PHASE=n runs the specs of phases 0..n.
ui-e2e: ui/node_modules/.yarn-state.yml ## ui-e2e tier: Playwright (Chrome) against the live cluster $(CLUSTER), phases 0..$(PHASE)
	$(TOOL) playwright env NODE_PATH=$(CURDIR)/ui/node_modules UI_E2E_PHASE=$(PHASE) \
	  node_modules/.bin/playwright test -c $(CURDIR)/test/ui-e2e/playwright.config.ts

# Serial, real Haiku, against the live cluster; checks its preconditions first
# (context, /ui/api/health all ok, key file, snapshot.phase >= PHASE) and prints
# the node's idle and peak memory and the model spend. Phases are cumulative:
# every phase <= PHASE runs unless E2E_PHASES names some. Results: test/e2e/out/.
e2e: ## e2e tier: go test -tags e2e for phases 0..$(PHASE) against $(CLUSTER), serially, then the spend; E2E_PHASES="n ..." E2E_RUN=regex
	hack/e2e.sh

# Phases are cumulative: e2e for every phase <= PHASE, then ui-e2e.
# The run's model spend (tokens and Haiku cost, from Tempo) is printed at the
# end and written to test/e2e/out/spend-acceptance_PHASE_<n>.json.
acceptance: ## e2e for phases 0..$(PHASE), then ui-e2e, then the run's model spend; the phase's acceptance gate
	mkdir -p test/e2e/out && date +%s > test/e2e/out/acceptance-start
	E2E_PHASES="$(shell seq 0 $(PHASE))" hack/e2e.sh
	$(MAKE) ui-e2e PHASE=$(PHASE)
	hack/spend.sh "$$(cat test/e2e/out/acceptance-start)" "acceptance PHASE=$(PHASE)" | grep -E 'SPEND|^ {8}|^(--- |ok|FAIL)'

# Playwright (pinned image) drives the live UIs and records 1280x720; a pinned
# ffmpeg image burns in the subtitles. Writes ai/demos/phase-$(PHASE)/.
demo-video: ui/node_modules/.yarn-state.yml ## record phase $(PHASE)'s subtitled demo video against $(CLUSTER)
	PHASE=$(PHASE) hack/demo-video.sh

proxy-image: ## build kagent-collab:<git-sha> with plain docker build
	docker build \
	  --build-arg NODE_IMAGE=$$($(TOOL) image node) \
	  --build-arg GO_IMAGE=$$($(TOOL) image go) \
	  --build-arg RUNTIME_IMAGE=$$($(TOOL) image runtime) \
	  --build-arg VERSION=$(GIT_SHA) \
	  -t $(PROXY_IMAGE) .

demo-preflight: ## host checks of deployment-spec 2.1; never fixes anything
	hack/preflight.sh

# Phony on purpose: the checksum is verified on every run, not only on download.
bin/kagent: ## download the kagent CLI v1.0.1 into bin/ and verify its pinned SHA-256
	hack/get-kagent.sh

demo-up: ## build kind cluster $(CLUSTER) from nothing (or converge it): image preload, proxy and the phase's Agents; PHASE=n
	hack/get-kagent.sh
	hack/preflight.sh
	hack/demo-up.sh

demo-down: ## delete kind cluster $(CLUSTER), its kubeconfig file, and the port-forward units if they point at it
	hack/demo-down.sh

demo-smoke: ## deploy smoke checks on $(CLUSTER) (cluster, observability, kagent, edge, front, proxy, the phase's Agents, preloaded images); PHASE=n
	hack/demo-smoke.sh

demo-forward: ## install and (re)start the port-forward units (localhost 8082, 8090, 3000, 8088), pointed at $(CLUSTER)
	hack/demo-forward.sh

demo-status: ## pods that are not Ready, proxy /readyz, port-forward units and the URLs
	hack/demo-status.sh

demo-reset: ## clear demo state, keep the cluster (phase 1: forget the repo -> session cache; phase 0: nothing)
	hack/demo-reset.sh

demo-seed: ## seed the demo objects and KV entries (phase 0: nothing to seed)
	@echo "demo-seed: phase $(PHASE) has nothing to seed (KV seeds arrive in phase 2, objects in phase 5)"
