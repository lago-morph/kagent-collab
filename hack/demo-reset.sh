#!/usr/bin/env bash
# make demo-reset: clear the demo state but keep the cluster (deployment-spec
# 2.10). From phase 1 (A2A) it forgets the visualizer's repo -> session cache
# (POST /ui/api/demo/forget-sessions {"scenario":"pr"}) over a short-lived
# port-forward to kagent-collab:8090. KV clears join in phase 2 (KV). Live
# sessions are left to kagent's normal expiry; for a fully clean state,
# kubectl rollout restart deploy/kagent-collab drops every in-memory queue.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
PHASE=${PHASE:-0}

if (( PHASE < 1 )); then
  echo "demo-reset: phase $PHASE has no demo state to clear yet (the visualizer caches arrive in phase 1, KV stores in phase 2)"
  exit 0
fi

# The port-forward picks a free local port and prints it.
pflog=$(mktemp)
k -n kagent port-forward svc/kagent-collab :8090 >"$pflog" 2>&1 &
pf=$!
trap 'kill "$pf" 2>/dev/null || true; rm -f "$pflog"' EXIT
port=
for _ in $(seq 1 50); do
  port=$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*/\1/p' "$pflog" | head -n1)
  [[ -n $port ]] && break
  kill -0 "$pf" 2>/dev/null || die "port-forward to kagent-collab failed: $(tr '\n' ' ' <"$pflog")"
  sleep 0.2
done
[[ -n $port ]] || die "port-forward to kagent-collab did not start in 10s"

forget() {
  log "demo-reset: forget-sessions $1"
  curl -fsS -X POST -H 'Content-Type: application/json' -d "{\"scenario\":\"$1\"}" \
    "http://127.0.0.1:$port/ui/api/demo/forget-sessions" >/dev/null \
    || die "forget-sessions $1 failed"
}
forget pr
log "demo-reset: done (sessions stay until kagent expires them)"
