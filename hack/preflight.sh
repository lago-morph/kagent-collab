#!/usr/bin/env bash
# make demo-preflight: the host checks of deployment-spec 2.1. It runs every
# check, reports each one, and exits 1 if any failed. It never fixes anything
# and never reads or prints the model key; it only looks at the key file's
# size and mode.
#
# Inputs (the Makefile passes them):
#   CLUSTER          kind cluster name, kagent-collab-p<n>
#   KIND_NODE_IMAGE  the node image pin; must equal `ai-sandbox-kind-image` where that exists
#   MODEL_KEY_FILE   the Anthropic key file, default ~/.secrets/claude-api-key
#   MIN_AVAILABLE_GIB  memory the host must have available, default 8 (deployment-spec 2.12)
set -uo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
: "${CLUSTER:?CLUSTER is not set}"
: "${KIND_NODE_IMAGE:?KIND_NODE_IMAGE is not set}"
MODEL_KEY_FILE=${MODEL_KEY_FILE:-$HOME/.secrets/claude-api-key}
MIN_AVAILABLE_GIB=${MIN_AVAILABLE_GIB:-8}

KIND_VERSION=v0.33.0
HELM_VERSION=v3.16.4

failed=()
ok()   { printf '  ok    %-18s %s\n' "$1" "$2"; }
info() { printf '  info  %-18s %s\n' "$1" "$2"; }
fail() { printf '  FAIL  %-18s %s\n' "$1" "$2"; failed+=("$1: $2"); }

echo "demo-preflight for cluster $CLUSTER"

# kind
if ! command -v kind >/dev/null; then
  fail kind "kind is not installed; the owner installs it through ai-sandbox"
elif v=$(kind version 2>/dev/null) && [[ $v == "kind $KIND_VERSION "* ]]; then
  ok kind "$KIND_VERSION"
else
  fail kind "want $KIND_VERSION, got: $v"
fi

# node image
if command -v ai-sandbox-kind-image >/dev/null; then
  pin=$(ai-sandbox-kind-image)
  if [[ $pin == "$KIND_NODE_IMAGE" ]]; then
    ok node-image "$KIND_NODE_IMAGE"
  else
    fail node-image "Makefile KIND_NODE_IMAGE=$KIND_NODE_IMAGE but ai-sandbox-kind-image prints $pin"
  fi
else
  info node-image "no ai-sandbox-kind-image here; using $KIND_NODE_IMAGE as is"
fi

# Docker
if ! cg=$(docker info --format '{{.CgroupVersion}}' 2>/dev/null); then
  fail docker "docker info fails; Docker is the owner's (ai-sandbox-status), don't work around it"
elif [[ $cg != 2 ]]; then
  fail docker "cgroup v$cg, want v2"
else
  if command -v ai-sandbox-docker-status >/dev/null && ! ai-sandbox-docker-status >/dev/null 2>&1; then
    fail docker "ai-sandbox-docker-status reports a problem"
  else
    ok docker "running, cgroup v2"
  fi
fi

# kubectl, helm
if command -v kubectl >/dev/null; then
  ok kubectl "$(kubectl version --client 2>/dev/null | head -1)"
else
  fail kubectl "kubectl is not installed; the owner installs it through ai-sandbox"
fi
if ! command -v helm >/dev/null; then
  fail helm "helm is not installed; want $HELM_VERSION"
elif v=$(helm version --short 2>/dev/null) && [[ $v == "$HELM_VERSION"* ]]; then
  ok helm "$v"
else
  fail helm "want $HELM_VERSION, got: $v"
fi

# small tools
missing=()
for t in jq make git openssl; do command -v "$t" >/dev/null || missing+=("$t"); done
if (( ${#missing[@]} )); then fail tools "missing: ${missing[*]}"; else ok tools "jq make git openssl"; fi

# inotify
n=$(sysctl -n fs.inotify.max_user_instances 2>/dev/null || echo 0)
if (( n >= 512 )); then
  ok inotify "max_user_instances=$n"
else
  fail inotify "fs.inotify.max_user_instances=$n, want 512 or more; tell the owner"
fi

# memory
avail_kib=$(awk '/^MemAvailable:/ {print $2}' /proc/meminfo)
avail_gib=$(( avail_kib / 1024 / 1024 ))
if (( avail_gib >= MIN_AVAILABLE_GIB )); then
  ok memory "${avail_gib} GiB available (want ${MIN_AVAILABLE_GIB})"
else
  fail memory "${avail_gib} GiB available, want ${MIN_AVAILABLE_GIB} (deployment-spec 2.12)"
fi

# existing clusters
if command -v kind >/dev/null; then
  if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
    info cluster "$CLUSTER already exists; demo-up reuses it, check no other session owns it"
  else
    ok cluster "$CLUSTER does not exist yet"
  fi
fi

# ports: free, or held by this repo's port-forward unit for that port
for pair in 8082:ui 8090:collab 3000:grafana; do
  port=${pair%%:*} inst=${pair##*:}
  if ! ss -Hltn "sport = :$port" 2>/dev/null | grep -q .; then
    ok "port $port" "free"
  elif systemctl --user is-active --quiet "kagent-collab-pf@$inst.service" 2>/dev/null; then
    ok "port $port" "held by kagent-collab-pf@$inst"
  else
    fail "port $port" "127.0.0.1:$port is in use by something other than kagent-collab-pf@$inst"
  fi
done

# model key: exists, non-empty, mode 600. Never read.
if [[ ! -e $MODEL_KEY_FILE ]]; then
  fail model-key "$MODEL_KEY_FILE does not exist; the owner puts the Anthropic key there (mode 600)"
elif [[ ! -s $MODEL_KEY_FILE ]]; then
  fail model-key "$MODEL_KEY_FILE is empty"
elif [[ $(stat -c %a "$MODEL_KEY_FILE") != 600 ]]; then
  fail model-key "$MODEL_KEY_FILE has mode $(stat -c %a "$MODEL_KEY_FILE"), want 600"
else
  ok model-key "$MODEL_KEY_FILE present, mode 600"
fi

# kagent CLI: bin/kagent must match the SHA-256 pinned in hack/get-kagent.sh
if out=$("$ROOT/hack/get-kagent.sh" --check 2>&1); then
  ok kagent-cli "bin/kagent v1.0.1, sha256 matches the pin"
else
  fail kagent-cli "$(printf '%s' "$out" | tr '\n' ' ')"
fi

# toolchain images
for name in go node playwright runtime; do
  img=$("$ROOT/hack/tool.sh" image "$name")
  if docker image inspect "$img" >/dev/null 2>&1; then
    ok "image $name" "${img%%@*}"
  else
    fail "image $name" "${img%%@*} is not pulled; run hack/tool.sh pull"
  fi
done

if (( ${#failed[@]} )); then
  echo
  echo "demo-preflight FAILED (${#failed[@]}):"
  printf '  - %s\n' "${failed[@]}"
  exit 1
fi
echo "demo-preflight passed"
