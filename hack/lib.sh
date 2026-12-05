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

# --- the phase's Agents (deployment-spec 2.9). PHASE selects them.

# phase_agent_files: the Agent manifests `make demo-up` applies in PHASE.
phase_agent_files() {
  echo test/e2e/manifests/echo.yaml
  if (( ${PHASE:-0} >= 1 )); then
    echo deploy/manifests/demo/pr-reviewer.yaml
    echo test/e2e/manifests/echo-relay.yaml
  fi
}

# phase_agents: the Agents in those manifests.
phase_agents() {
  echo echo-a; echo echo-b
  if (( ${PHASE:-0} >= 1 )); then echo pr-reviewer; echo echo-relay; fi
}

# render_agents <manifest>: the manifest for PHASE. Each prompt key
# `<agent>.p<n>.md` becomes the newest prompt file of that agent with n <= PHASE
# (a prompt that changes by phase gets a new key, so each phase's e2e test runs
# a fixed prompt; agents-and-harness.md). In phase 0 (foundations) a2a_send is
# dropped from the tool lists, because the phase 0 proxy doesn't serve it.
render_agents() {
  local line agent
  while IFS= read -r line; do
    if [[ $line =~ key:\ ([a-z0-9-]+)\.p[0-9]\.md ]]; then
      agent=${BASH_REMATCH[1]}
      line=${line/"${BASH_REMATCH[0]}"/key: $(prompt_key "$agent")}
    fi
    (( ${PHASE:-0} >= 1 )) || line=${line/, a2a_send]/]}
    printf '%s\n' "$line"
  done <"$1"
}

# prompt_key <agent>: <agent>.p<n>.md for the highest n <= PHASE that exists in
# demo/prompts/ or test/e2e/manifests/prompts/.
prompt_key() {
  local n
  for (( n = ${PHASE:-0}; n >= 0; n-- )); do
    if [[ -f $ROOT/demo/prompts/$1.p$n.md || -f $ROOT/test/e2e/manifests/prompts/$1.p$n.md ]]; then
      echo "$1.p$n.md"; return
    fi
  done
  die "no prompt for $1 at phase ${PHASE:-0} or earlier"
}
