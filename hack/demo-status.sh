#!/usr/bin/env bash
# make demo-status: pods that are not Ready, the Agents, the proxy's /readyz,
# the port-forward units and the URLs (deployment-spec 2.10). Read-only.
set -uo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

echo "== $CLUSTER"
kind get clusters 2>/dev/null | grep -qx "$CLUSTER" || { echo "no cluster $CLUSTER (make demo-up PHASE=${PHASE:-0})"; exit 1; }

echo "== pods not Ready"
k get pods -A -o json | jq -r '
  [.items[] | select(.status.phase != "Succeeded")
   | select([.status.conditions[]? | select(.type=="Ready" and .status=="True")] | length == 0)
   | "\(.metadata.namespace)/\(.metadata.name) \(.status.phase)"] | if length == 0 then "none" else .[] end'

echo "== Agents"
k get agents.api.kagent.dev -A -o json | jq -r '
  .items[] | "\(.metadata.namespace)/\(.metadata.name) Ready=\([.status.conditions[]? | select(.type=="Ready") | .status][0] // "unknown")"'

echo "== proxy"
if out=$(k get --raw "/api/v1/namespaces/kagent/services/http:kagent-collab:http/proxy/readyz" 2>&1); then
  echo "/readyz 200 ($(tr -d '\n' <<<"$out")); image $(k -n kagent get deployment kagent-collab -o jsonpath='{.spec.template.spec.containers[0].image}')"
else
  echo "/readyz not ready: $(tr '\n' ' ' <<<"$out")"
fi

echo "== port-forwards"
for env in "$HOME"/.config/kagent-collab/pf-*.env; do
  [[ -e $env ]] || { echo "none installed (make demo-forward PHASE=${PHASE:-0})"; break; }
  inst=${env##*/pf-}; inst=${inst%.env}
  printf '%-8s %-8s -> %s %s/%s %s\n' "$inst" "$(systemctl --user is-active "kagent-collab-pf@$inst")" \
    "$(sed -n 's/^CLUSTER=//p' "$env")" "$(sed -n 's/^NS=//p' "$env")" "$(sed -n 's/^SVC=//p' "$env")" "$(sed -n 's/^PORTS=//p' "$env")"
done

cat <<'EOF'
== URLs
  http://localhost:8090/ui/                    visualizer (proxy)
  http://localhost:8082/                       kagent UI through kagent-front
  http://localhost:3000/grafana/               Grafana (Tempo, Loki, Prometheus)
  http://localhost:8088/agents/kagent/<agent>  A2A through kagent-edge
EOF
