#!/usr/bin/env bash
# make demo-down PHASE=<n>: deletes kind cluster kagent-collab-p<n> and its
# kubeconfig file, and stops the port-forward units (hack/demo-forward.sh) if
# they point at this cluster (deployment-spec 2.10). Images stay: other kind
# users on the host share them.
set -euo pipefail
: "${CLUSTER:?CLUSTER is not set}"
: "${KUBECONFIG_FILE:?KUBECONFIG_FILE is not set}"
[[ $CLUSTER == kagent-collab-* ]] || { echo "demo-down: refusing to delete '$CLUSTER' (not kagent-collab-*)" >&2; exit 1; }

# Port-forward instances whose env file names this cluster.
for env in "$HOME"/.config/kagent-collab/pf-*.env; do
  [[ -e $env ]] || continue
  grep -qx "CLUSTER=$CLUSTER" "$env" || continue
  inst=${env##*/pf-}; inst=${inst%.env}
  systemctl --user disable --now --quiet "kagent-collab-pf@$inst" || true
  echo "demo-down: stopped port-forward kagent-collab-pf@$inst"
done

if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  kind delete cluster --name "$CLUSTER" --kubeconfig "$KUBECONFIG_FILE"
else
  echo "demo-down: no cluster $CLUSTER"
fi
rm -f "$KUBECONFIG_FILE"
echo "demo-down: $CLUSTER and $KUBECONFIG_FILE are gone"
