#!/usr/bin/env bash
# make demo-down PHASE=<n>: deletes kind cluster kagent-collab-p<n> and its
# kubeconfig file, nothing else (deployment-spec 2.10). Images stay: other kind
# users on the host share them. (Stopping the port-forward units that point at
# this cluster joins with demo-forward in T13.)
set -euo pipefail
: "${CLUSTER:?CLUSTER is not set}"
: "${KUBECONFIG_FILE:?KUBECONFIG_FILE is not set}"
[[ $CLUSTER == kagent-collab-* ]] || { echo "demo-down: refusing to delete '$CLUSTER' (not kagent-collab-*)" >&2; exit 1; }

if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  kind delete cluster --name "$CLUSTER" --kubeconfig "$KUBECONFIG_FILE"
else
  echo "demo-down: no cluster $CLUSTER"
fi
rm -f "$KUBECONFIG_FILE"
echo "demo-down: $CLUSTER and $KUBECONFIG_FILE are gone"
