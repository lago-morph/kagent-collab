#!/usr/bin/env bash
# make demo-up: builds kagent-collab-p<n> from nothing, using only files in this
# repo (deployment-spec 2.10, plans/phase-0.md "The one-command rebuild"). Every
# step is idempotent, so re-running it on a live cluster converges.
#
#   hack/demo-up.sh            every step, in order
#   hack/demo-up.sh <step>...  only the named steps
#                              (cluster images observability kagent edge front proxy agents wait forward)
#
# Make runs demo-preflight and bin/kagent first. RustFS (step 5) arrives in
# phase 5 (objects).
#
# Inputs (the Makefile exports them): CLUSTER, KUBECONFIG_FILE, KIND_NODE_IMAGE,
# MODEL_KEY_FILE, PHASE (which phase's proxy config, Agents and prompts),
# PROXY_IMAGE (default kagent-collab:<git-sha>).
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
: "${KIND_NODE_IMAGE:?KIND_NODE_IMAGE is not set}"
: "${MODEL_KEY_FILE:?MODEL_KEY_FILE is not set}"
: "${PHASE:?PHASE is not set}"
[[ $PHASE =~ ^[0-7]$ ]] || die "PHASE=$PHASE is not 0..7"
PROXY_IMAGE=${PROXY_IMAGE:-kagent-collab:$(git -C "$ROOT" rev-parse --short=12 HEAD)}

GATEWAY_API_VERSION=v1.6.3
AGENTGATEWAY_VERSION=v1.7.0

# 1. kind cluster (deployment-spec 2.2). Skipped if it exists; the kubeconfig
# file is (re)written either way. kind writes only to KUBECONFIG_FILE.
step_cluster() {
  if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
    log "cluster $CLUSTER exists; reusing it"
    mkdir -p "$(dirname "$KUBECONFIG_FILE")"
    (umask 077; kind get kubeconfig --name "$CLUSTER" >"$KUBECONFIG_FILE")
  else
    log "creating cluster $CLUSTER ($KIND_NODE_IMAGE)"
    mkdir -p "$(dirname "$KUBECONFIG_FILE")"
    kind create cluster --name "$CLUSTER" --image "$KIND_NODE_IMAGE" \
      --config "$ROOT/deploy/kind/kind-config.yaml" --kubeconfig "$KUBECONFIG_FILE" --wait 120s
  fi
  k wait --for=condition=Ready node --all --timeout=120s
}

# 1b. The image preload (deployment-spec 2.10; plans/phase-1.md owner decision
# 5, bead kc-ef8.22). Every third-party image in deploy/kind/preload-images.txt
# is pulled into the host's Docker once, by digest, and put on each node, so the
# later steps never wait for the node to pull it. Not `kind load docker-image`:
# kind imports with --all-platforms, which fails for a multi-platform image in
# Docker's containerd image store (the host holds only linux/amd64: "ctr:
# content digest ... not found"), and the image it loads has no registry digest
# name, so a pod that pins the digest would pull it again anyway. So this step
# pipes `docker save` into the node's `ctr images import` (what kind load runs,
# for the node's own platform only) and adds the <repo>@<digest> name the
# kubelet looks up. An image already on a node under that name is skipped.
step_images() {
  local list=$ROOT/deploy/kind/preload-images.txt ref repo name digest full node nodes
  nodes=$(kind get nodes --name "$CLUSTER")
  log "images: preload $(grep -cEv '^[[:space:]]*(#|$)' "$list") third-party images onto $CLUSTER"
  while read -r ref; do
    [[ -z $ref || $ref == \#* ]] && continue
    name=${ref%@*} digest=${ref#*@} repo=${ref%%@*}; repo=${repo%:*}
    [[ $name != "$ref" && $digest == sha256:* && $repo != "$name" ]] \
      || die "preload-images.txt: '$ref' is not <repo>:<tag>@sha256:<digest>"
    if ! docker image inspect "$repo@$digest" >/dev/null 2>&1; then
      log "  pull $repo@$digest (first time on this host)"
      docker pull -q "$repo@$digest" >/dev/null
    fi
    docker tag "$repo@$digest" "$name"
    full=$(full_name "$repo")
    for node in $nodes; do
      if [[ -n $(docker exec "$node" ctr -n k8s.io images ls -q "name==$full@$digest") ]]; then
        log "  $name already on $node"
        continue
      fi
      docker save "$name" | docker exec -i "$node" ctr -n k8s.io images import --snapshotter=overlayfs - >/dev/null
      docker exec "$node" ctr -n k8s.io images tag --force "$full:${name##*:}" "$full@$digest" >/dev/null
      log "  $name -> $node"
    done
  done <"$list"
}

# full_name <repo>: the name containerd uses (nginx -> docker.io/library/nginx,
# grafana/otel-lgtm -> docker.io/grafana/otel-lgtm; a registry host stays).
full_name() {
  local first=${1%%/*}
  if [[ $1 != */* ]]; then echo "docker.io/library/$1"
  elif [[ $first == *.* || $first == *:* || $first == localhost ]]; then echo "$1"
  else echo "docker.io/$1"; fi
}

# 2. observability (deployment-spec 2.6), before kagent so the controller's first
# start already exports. The collector's config lives in its own file; the
# DaemonSet carries its hash, so a config change restarts the collector.
step_observability() {
  local dir=$ROOT/deploy/manifests/observability
  log "observability: otel-lgtm and collab-collector"
  k apply -f "$dir/namespace.yaml"
  k -n observability create configmap collab-collector \
    --from-file=config.yaml="$dir/collector/config.yaml" --dry-run=client -o yaml | k apply -f -
  k apply -f "$dir/otel-lgtm.yaml" -f "$dir/collab-collector.yaml"
  local sum
  sum=$(sha256sum "$dir/collector/config.yaml" | cut -c1-16)
  k -n observability patch daemonset collab-collector --type merge \
    -p "{\"spec\":{\"template\":{\"metadata\":{\"annotations\":{\"collab.kagent.dev/config-sha256\":\"$sum\"}}}}}"
  k -n observability rollout status deployment/otel-lgtm --timeout=300s
  k -n observability rollout status daemonset/collab-collector --timeout=180s
}

# 3. kagent v1.0.1 through the released CLI (deployment-spec 2.3, 2.4). The key
# goes from the file into the environment of this one process only; $(<file) is
# a bash builtin, so no other process sees it, and xtrace is off.
step_kagent() {
  log "kagent install (bin/kagent v1.0.1, trusted-proxy, telemetry to collab-collector)"
  "$ROOT/hack/get-kagent.sh" --check
  [[ -s $MODEL_KEY_FILE ]] || die "$MODEL_KEY_FILE is missing or empty"
  (
    set +x
    export KUBECONFIG=$KUBECONFIG_FILE
    ANTHROPIC_API_KEY="$(<"$MODEL_KEY_FILE")" \
      "$ROOT/bin/kagent" --config "$ROOT/deploy/kind/kagent-cli.yaml" install --provider Anthropic </dev/null
  )
  k -n kagent rollout status deployment/kagent-controller --timeout=300s
  wait_for 120 "Harness kagent-default" k -n kagent get harness kagent-default
  k -n kagent get harness,workerpool,modelconfig
}

# 4. Gateway API CRDs, agentgateway, Gateway kagent-edge, its routes and its
# tracing policy (deployment-spec 2.5).
step_edge() {
  local dir=$ROOT/deploy/manifests/edge
  log "edge: Gateway API $GATEWAY_API_VERSION, agentgateway $AGENTGATEWAY_VERSION, kagent-edge"
  k apply --server-side \
    -f "https://github.com/kubernetes-sigs/gateway-api/releases/download/$GATEWAY_API_VERSION/standard-install.yaml"
  h upgrade -i --create-namespace -n agentgateway-system --version "$AGENTGATEWAY_VERSION" \
    agentgateway-crds oci://cr.agentgateway.dev/charts/agentgateway-crds
  h upgrade -i -n agentgateway-system --version "$AGENTGATEWAY_VERSION" --wait --timeout 5m \
    agentgateway oci://cr.agentgateway.dev/charts/agentgateway
  wait_for 120 "GatewayClass agentgateway Accepted" \
    k wait --for=condition=Accepted gatewayclass/agentgateway --timeout=5s
  k apply -f "$dir/gateway.yaml" -f "$dir/httproutes.yaml" -f "$dir/tracing-policy.yaml"
  k -n kagent wait --for=condition=Programmed gateway/kagent-edge --timeout=180s
  wait_for 120 "Deployment kagent-edge" k -n kagent get deployment kagent-edge
  k -n kagent rollout status deployment/kagent-edge --timeout=180s
  wait_for 60 "AgentgatewayPolicy kagent-edge-tracing Accepted" policy_accepted
}

policy_accepted() {
  k -n kagent get agentgatewaypolicy kagent-edge-tracing -o json \
    | jq -e '[.status.ancestors[]?.conditions[]? | select(.type=="Accepted" and .status=="True")] | length > 0'
}

# 6 (T12 part). The shared owner JWT, if missing, and kagent-front (deployment-spec 2.4).
step_front() {
  log "kagent-front (trusted-proxy front for the kagent UI)"
  "$ROOT/hack/mint-demo-jwt.sh"
  k apply -f "$ROOT/deploy/manifests/collab/kagent-front.yaml"
  k -n kagent rollout status deployment/kagent-front --timeout=120s
}

# 6 (T13 part). The proxy (deployment-spec 2.8): image kagent-collab:<git-sha>
# built with `make proxy-image` and put on the node with `kind load` (no
# registry, owner decision 3), RBAC, ConfigMap kagent-collab (its checksum on
# the pod template, so a config change restarts the proxy), Deployment, Service
# and RemoteMCPServer collab. No RustFS wiring until phase 5 (objects). The
# config is config/config.yaml with `phase: <PHASE>` written in front, so the
# served tool groups follow the phase (plans/phase-1.md §3).
step_proxy() {
  local dir=$ROOT/deploy/manifests/collab sum cfg
  log "proxy: build $PROXY_IMAGE, kind load, RBAC, config (phase $PHASE), Deployment, Service, RemoteMCPServer collab"
  make -C "$ROOT" --no-print-directory proxy-image PROXY_IMAGE="$PROXY_IMAGE"
  kind load docker-image "$PROXY_IMAGE" --name "$CLUSTER"
  k apply -f "$dir/rbac.yaml"
  cfg=$(render_proxy_config)
  k -n kagent create configmap kagent-collab \
    --from-literal=config.yaml="$cfg" --dry-run=client -o yaml | k apply -f -
  sum=$(sha256sum <<<"$cfg" | cut -c1-16)
  sed -e "s|image: kagent-collab:unset|image: $PROXY_IMAGE|" \
      -e "s|collab.kagent.dev/config-sha256: \"unset\"|collab.kagent.dev/config-sha256: \"$sum\"|" \
      "$dir/proxy.yaml" | k apply -f -
  k apply -f "$dir/remotemcpserver.yaml"
  k -n kagent rollout status deployment/kagent-collab --timeout=180s
}

# render_proxy_config: the proxy's config.yaml for PHASE.
render_proxy_config() {
  printf 'phase: %s\n' "$PHASE"
  cat "$ROOT/deploy/manifests/collab/config/config.yaml"
}

# 7. ModelConfig collab-haiku and the phase's Agents (deployment-spec 2.9), with
# their prompts: demo prompts (demo/prompts/) in ConfigMap collab-prompts, test
# prompts (test/e2e/manifests/prompts/) in ConfigMap collab-test-prompts. Phase
# 0 (foundations): the test Agents echo-a and echo-b. From phase 1 (A2A): also
# pr-reviewer and the test Agent echo-relay. Each manifest is rendered for PHASE
# (render_agents).
step_agents() {
  local f
  log "agents (phase $PHASE): ModelConfig collab-haiku, prompts, $(phase_agents | xargs)"
  k apply -f "$ROOT/deploy/manifests/demo/modelconfig.yaml"
  k -n kagent create configmap collab-prompts \
    --from-file="$ROOT/demo/prompts/" --dry-run=client -o yaml | k apply -f -
  k -n kagent create configmap collab-test-prompts \
    --from-file="$ROOT/test/e2e/manifests/prompts/" --dry-run=client -o yaml | k apply -f -
  for f in $(phase_agent_files); do
    render_agents "$ROOT/$f" | k apply -f -
  done
}

# 8. Wait: every Deployment Available, every demo Agent Ready (its golden
# snapshot built), the proxy's /readyz 200 (through the API server's Service
# proxy, so no pod or port-forward is needed). Not RemoteMCPServer tool
# discovery: with actorJwt it is Accepted=True/DiscoveryDisabled for good.
step_wait() {
  log "wait: Deployments Available, Agents Ready, proxy /readyz"
  k wait --for=condition=Available deployment --all --all-namespaces --timeout=300s
  k -n kagent wait --for=condition=Ready $(phase_agents | sed 's|^|agents.api.kagent.dev/|') --timeout=300s
  k get --raw "/api/v1/namespaces/kagent/services/http:kagent-collab:http/proxy/readyz"
}

# 9. The port-forward units (deployment-spec 2.11), moved to this cluster, the
# newest kagent-collab-p<n> (owner decision 13).
step_forward() {
  "$ROOT/hack/demo-forward.sh"
}

ALL_STEPS=(cluster images observability kagent edge front proxy agents wait forward)
steps=("$@")
(( ${#steps[@]} )) || steps=("${ALL_STEPS[@]}")
for s in "${steps[@]}"; do
  declare -F "step_$s" >/dev/null || die "unknown step '$s' (have: ${ALL_STEPS[*]})"
done

start=$SECONDS
for s in "${steps[@]}"; do
  t=$SECONDS
  "step_$s"
  log "step $s done in $((SECONDS - t)) s"
done
log "demo-up ($CLUSTER, steps: ${steps[*]}) done in $((SECONDS - start)) s"
