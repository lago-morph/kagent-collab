# Sourced by the demo-* scripts. Every kubectl and helm call names the cluster's
# own kubeconfig file and context explicitly (host kind skill); ~/.kube/config is
# never read or written.
: "${CLUSTER:?CLUSTER is not set}"
: "${KUBECONFIG_FILE:?KUBECONFIG_FILE is not set}"
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
CONTEXT=kind-$CLUSTER

k() { kubectl --kubeconfig "$KUBECONFIG_FILE" --context "$CONTEXT" "$@"; }
h() { helm --kubeconfig "$KUBECONFIG_FILE" --kube-context "$CONTEXT" "$@"; }

log() { printf '[%s] %s\n' "$(date +%T)" "$*"; }
die() { printf '[%s] ERROR: %s\n' "$(date +%T)" "$*" >&2; exit 1; }

# wait_for <timeout-seconds> <description> <command...>: poll every 2 s until the
# command succeeds. Only for objects whose status a controller fills in later
# (kubectl wait can't wait for an object that doesn't exist yet).
wait_for() {
  local timeout=$1 what=$2; shift 2
  local deadline=$((SECONDS + timeout))
  until "$@" >/dev/null 2>&1; do
    (( SECONDS < deadline )) || die "timed out after ${timeout}s waiting for $what"
    sleep 2
  done
}
