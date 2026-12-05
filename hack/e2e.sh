#!/usr/bin/env bash
# make e2e PHASE=n: the e2e tier (architecture/test-strategy.md, plans/phase-0.md T14)
# against kagent-collab-p<n> with real Haiku. Checks the preconditions first and
# fails fast, then runs `go test -tags e2e` serially (-p 1 -parallel 1) in the
# pinned Go image (hack/tool.sh --kube: host networking for the port-forwards,
# the cluster's own kubeconfig read-only). While the tests run it samples the
# kind node's memory (docker stats) and prints the idle and peak figures.
#
#   E2E_PHASES="1"   phases to run; default every phase 0..PHASE (phases are cumulative)
#   E2E_RUN=regex    passed to go test -run (default: every test)
#
# After the run it prints the run's model spend (hack/spend.sh) and writes
# test/e2e/out/spend-<label>.json.
#
# The API key and the owner token are never printed: the key is only checked
# for presence, and the tests read the token from the cluster into memory.
set -uo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

: "${PHASE:?PHASE is not set}"
: "${MODEL_KEY_FILE:?MODEL_KEY_FILE is not set}"
PROXY_URL=${E2E_PROXY_URL:-http://localhost:8090}
NODE=$CLUSTER-control-plane

# --- preconditions (test-strategy.md "Running on the laptop")
fail() { printf 'e2e precondition failed: %s\n' "$*" >&2; exit 2; }
log "e2e PHASE=$PHASE on $CLUSTER"
k get --raw /readyz >/dev/null 2>&1 || fail "context $CONTEXT ($KUBECONFIG_FILE) does not answer; run make demo-up PHASE=$PHASE"
[[ -s $MODEL_KEY_FILE ]] || fail "the API key file $MODEL_KEY_FILE is missing or empty"
health=$(curl -fsS --max-time 10 "$PROXY_URL/ui/api/health") || fail "$PROXY_URL/ui/api/health does not answer; run make demo-forward PHASE=$PHASE"
jq -e '.ok and ([.checks[] | .ok] | all)' <<<"$health" >/dev/null \
  || fail "/ui/api/health is not all ok: $(jq -c '[.checks | to_entries[] | select(.value.ok | not) | {(.key): .value.detail}]' <<<"$health")"
snap_phase=$(curl -fsS --max-time 10 "$PROXY_URL/ui/api/snapshot" | jq -r .phase) || fail "no /ui/api/snapshot"
(( snap_phase >= PHASE )) || fail "snapshot.phase is $snap_phase, want >= $PHASE"
# The CRDs the phases need: kagent's in phase 0; collab CRDs arrive in phase 1 (A2A).
k get crd agents.api.kagent.dev remotemcpservers.api.kagent.dev >/dev/null || fail "kagent CRDs missing"
log "preconditions ok: context, /ui/api/health all ok, key file present, snapshot.phase $snap_phase >= $PHASE"

# --- memory sampler
mem_gib() {
  docker stats --no-stream --format '{{.MemUsage}}' "$NODE" | awk '{v=$1
    if (v ~ /GiB/) { sub("GiB", "", v); printf "%.2f\n", v } else if (v ~ /MiB/) { sub("MiB", "", v); printf "%.2f\n", v/1024 } }'
}
idle=$(mem_gib)
samples=$(mktemp)
( while :; do mem_gib >>"$samples"; sleep 5; done ) &
sampler=$!
trap 'kill $sampler 2>/dev/null; rm -f "$samples"' EXIT
log "node $NODE memory before the run (no turns running): ${idle} GiB"

# --- the tests, serially
phases=${E2E_PHASES:-$(seq -s " " 0 "$PHASE")}
pkgs=()
for p in $phases; do pkgs+=("./test/e2e/phase$p/..."); done
run=()
[[ -n ${E2E_RUN:-} ]] && run=(-run "$E2E_RUN")
mkdir -p "$ROOT/test/e2e/out"
start=$SECONDS
start_unix=$(date +%s)
E2E_PHASE=$PHASE E2E_CLUSTER=$CLUSTER E2E_PROXY_URL=$PROXY_URL \
  "$ROOT/hack/tool.sh" --kube go test -tags e2e -count=1 -p 1 -parallel 1 -timeout 40m -v "${run[@]}" "${pkgs[@]}" 2>&1 \
  | tee "$ROOT/test/e2e/out/e2e.log"
code=${PIPESTATUS[0]}
elapsed=$((SECONDS - start))

kill $sampler 2>/dev/null
peak=$(sort -n "$samples" | tail -1)
log "e2e finished in ${elapsed}s, exit $code"
log "node $NODE memory: idle ${idle} GiB, peak during the run ${peak:-?} GiB ($(grep -c . "$samples") samples, every 5 s)"
printf '{"idle_gib": %s, "peak_gib": %s, "elapsed_s": %s, "exit": %s}\n' "${idle:-null}" "${peak:-null}" "$elapsed" "$code" \
  >"$ROOT/test/e2e/out/memory.json"
echo "--- e2e summary"
grep -E '^\s*--- (PASS|FAIL|SKIP)' "$ROOT/test/e2e/out/e2e.log" || true
# The run's model spend, from the generate_content spans in Tempo
# (test-strategy.md "Spend cap"). A measurement: it never changes the exit code.
echo "--- spend"
"$ROOT/hack/spend.sh" "$start_unix" "e2e PHASES=${phases// /,}" | grep -E 'SPEND|^ {8}' || log "spend measurement failed"
exit "$code"
