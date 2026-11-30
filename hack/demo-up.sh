#!/usr/bin/env bash
# make demo-up: builds kagent-collab-p<n> from nothing, using only files in this
# repo (deployment-spec 2.10, plans/phase-0.md "The one-command rebuild"). Every
# step is idempotent, so re-running it on a live cluster converges.
#
#   hack/demo-up.sh            every step, in order
#   hack/demo-up.sh <step>...  only the named steps (cluster observability kagent edge front)
#
# Make runs demo-preflight and bin/kagent first. Steps 6 to 8 (the proxy, the
# demo Agents, the final wait) arrive with T13 (kc-ef8.19); RustFS from phase 5
# (objects).
#
# Inputs (the Makefile exports them): CLUSTER, KUBECONFIG_FILE, KIND_NODE_IMAGE,
# MODEL_KEY_FILE.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
: "${KIND_NODE_IMAGE:?KIND_NODE_IMAGE is not set}"
: "${MODEL_KEY_FILE:?MODEL_KEY_FILE is not set}"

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

ALL_STEPS=(cluster observability kagent edge front)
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
