#!/usr/bin/env bash
# make demo-forward PHASE=<n> (also the last step of make demo-up): installs the
# systemd user template kagent-collab-pf@.service and points one instance per
# Service at kagent-collab-p<n> (deployment-spec 2.11). The local ports are
# fixed, so they always follow the newest phase cluster (owner decision 13).
# Bound to 127.0.0.1; Restart=always is the host convention for port-forwards.
#
#   ui       kagent/kagent-front    http://localhost:8082/
#   collab   kagent/kagent-collab   http://localhost:8090/ui/
#   grafana  observability/otel-lgtm http://localhost:3000/grafana/
#   edge     kagent/kagent-edge     http://localhost:8088/agents/kagent/<agent>
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

KUBECTL=$(command -v kubectl) || die "kubectl is not on PATH (ai-sandbox installs it)"
UNIT_DIR=$HOME/.config/systemd/user
ENV_DIR=$HOME/.config/kagent-collab
mkdir -p "$UNIT_DIR" "$ENV_DIR"

# The template: one kubectl port-forward per instance, configured by its env file.
cat >"$UNIT_DIR/kagent-collab-pf@.service" <<EOF
[Unit]
Description=kagent-collab port-forward %i
[Service]
# pf-%i.env sets CLUSTER, KUBECONFIG, NS, SVC and PORTS (hack/demo-forward.sh)
EnvironmentFile=%h/.config/kagent-collab/pf-%i.env
ExecStart=$KUBECTL --context kind-\${CLUSTER} -n \${NS} port-forward --address 127.0.0.1 svc/\${SVC} \${PORTS}
Restart=always
RestartSec=3
[Install]
WantedBy=default.target
EOF

# instance namespace service ports
FORWARDS=(
  "ui kagent kagent-front 8082:8080"
  "collab kagent kagent-collab 8090:8090"
  "grafana observability otel-lgtm 3000:3000"
  "edge kagent kagent-edge 8088:8080"
)
systemctl --user daemon-reload
for f in "${FORWARDS[@]}"; do
  read -r inst ns svc ports <<<"$f"
  printf 'CLUSTER=%s\nKUBECONFIG=%s\nNS=%s\nSVC=%s\nPORTS=%s\n' \
    "$CLUSTER" "$KUBECONFIG_FILE" "$ns" "$svc" "$ports" >"$ENV_DIR/pf-$inst.env"
  systemctl --user enable --quiet "kagent-collab-pf@$inst"
  systemctl --user restart "kagent-collab-pf@$inst"
done

# Each local port must answer before this returns.
local_ok() { curl -fsS -o /dev/null --max-time 2 "$1"; }
wait_for 30 "localhost:8082 (kagent UI through kagent-front)" local_ok http://127.0.0.1:8082/
wait_for 30 "localhost:8090 (proxy /ui/)" local_ok http://127.0.0.1:8090/ui/
wait_for 30 "localhost:3000 (Grafana)" local_ok http://127.0.0.1:3000/grafana/api/health
wait_for 30 "localhost:8088 (kagent-edge)" sh -c 'curl -sS -o /dev/null --max-time 2 http://127.0.0.1:8088/'
log "port-forwards point at $CLUSTER: http://localhost:8082/ (kagent UI), http://localhost:8090/ui/ (visualizer), http://localhost:3000/grafana/, http://localhost:8088/agents/kagent/<agent> (edge)"
