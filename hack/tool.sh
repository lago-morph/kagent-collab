#!/usr/bin/env bash
# Runs the toolchain in pinned Docker images, so the host needs no Go, Node,
# yarn or Playwright (plans/phase-0.md, owner decision 1).
#
#   hack/tool.sh [--docker] [--kube] go <args>  go, in the Go image, in the repo root
#   hack/tool.sh yarn <args>                   yarn 4.9.0 (corepack), in the Node image, in ui/
#   hack/tool.sh playwright <cmd> <args>       any command, in the Playwright image, in ui/
#   hack/tool.sh image go|node|playwright|runtime   print a pinned image
#   hack/tool.sh pull                          pull every pinned image
#
# Every container:
#   - runs as the host user, so files it writes in the repo are yours;
#   - mounts the repo at its own host path, so paths in test output, and host
#     paths handed to testcontainers bind mounts, are the same inside and out;
#   - uses host networking, so tests reach testcontainers' mapped ports and the
#     demo port-forwards on 127.0.0.1;
#   - keeps Go, corepack and yarn caches in ${XDG_CACHE_HOME:-~/.cache}/kagent-collab.
# --docker also mounts the Docker socket, for testcontainers in contract tests.
# --kube mounts the cluster's own kubeconfig file ($KUBECONFIG_FILE) read-only
# as $KUBECONFIG and passes the E2E_* variables, for the e2e tier (hack/e2e.sh).
set -euo pipefail

# Pinned by tag and by the multi-arch index digest.
GO_IMAGE=golang:1.27.3-bookworm@sha256:dc0963f32053e4bc451d24d87e3892d42d01021b61f093e98eb95c0352bb84b0
NODE_IMAGE=node:24.22.3-bookworm-slim@sha256:873f586f3794f52281bd039bf02c048a0be08fde619338f9941bad1eb6b34530
# Must match @playwright/test in ui/package.json exactly. This image ships Node 26
# and no corepack: run tools from ui/node_modules/.bin, installed by `yarn install`.
PLAYWRIGHT_IMAGE=mcr.microsoft.com/playwright:v1.65.1-noble@sha256:1507cbfc550a63a6b7396791ca4f00df17beb56342d2447b3f106c306f525579
# The runtime stage of the proxy image (Dockerfile).
RUNTIME_IMAGE=gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
CACHE=${XDG_CACHE_HOME:-$HOME/.cache}/kagent-collab
DOCKER_SOCK=/var/run/docker.sock

die() { echo "tool.sh: $*" >&2; exit 2; }

with_docker=0 with_kube=0
while [[ ${1:-} == --docker || ${1:-} == --kube ]]; do
  case $1 in --docker) with_docker=1 ;; --kube) with_kube=1 ;; esac
  shift
done
[[ $# -ge 1 ]] || die "usage: hack/tool.sh [--docker] [--kube] go|yarn|playwright|image|pull ..."
cmd=$1; shift

case $cmd in
  image)
    case ${1:-} in
      go) echo "$GO_IMAGE" ;;
      node) echo "$NODE_IMAGE" ;;
      playwright) echo "$PLAYWRIGHT_IMAGE" ;;
      runtime) echo "$RUNTIME_IMAGE" ;;
      *) die "image: want go, node, playwright or runtime" ;;
    esac
    exit 0 ;;
  pull)
    for img in "$GO_IMAGE" "$NODE_IMAGE" "$PLAYWRIGHT_IMAGE" "$RUNTIME_IMAGE"; do
      docker pull -q "$img"
    done
    exit 0 ;;
esac

mkdir -p "$CACHE/home" "$CACHE/go-mod" "$CACHE/go-build" "$CACHE/corepack"

args=(run --rm --init --network host
  --user "$(id -u):$(id -g)"
  -v "$ROOT:$ROOT" -v "$CACHE:/cache"
  -e HOME=/cache/home -e CI)
if [[ -t 0 && -t 1 ]]; then args+=(-it); fi
if (( with_docker )); then
  [[ -S $DOCKER_SOCK ]] || die "--docker: no Docker socket at $DOCKER_SOCK"
  args+=(-v "$DOCKER_SOCK:$DOCKER_SOCK" --group-add "$(stat -c %g "$DOCKER_SOCK")"
    -e DOCKER_HOST="unix://$DOCKER_SOCK"
    -e TESTCONTAINERS_HOST_OVERRIDE=localhost
    -e TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE="$DOCKER_SOCK")
fi

if (( with_kube )); then
  : "${KUBECONFIG_FILE:?--kube: KUBECONFIG_FILE is not set}"
  [[ -r $KUBECONFIG_FILE ]] || die "--kube: cannot read $KUBECONFIG_FILE"
  args+=(-v "$KUBECONFIG_FILE:/kube/config:ro" -e KUBECONFIG=/kube/config)
  for v in E2E_PHASE E2E_CLUSTER E2E_PROXY_URL E2E_EDGE_URL E2E_SPEND_SINCE E2E_SPEND_UNTIL E2E_SPEND_LABEL; do
    [[ -n ${!v:-} ]] && args+=(-e "$v=${!v}")
  done
fi

case $cmd in
  go)
    # -buildvcs=false: in a git worktree the real .git dir is outside the mount.
    args+=(-w "$ROOT" -e GOMODCACHE=/cache/go-mod -e GOCACHE=/cache/go-build
      -e GOFLAGS=-buildvcs=false -e GOTOOLCHAIN=local "$GO_IMAGE" go) ;;
  yarn)
    args+=(-w "$ROOT/ui" -e COREPACK_HOME=/cache/corepack
      -e COREPACK_ENABLE_DOWNLOAD_PROMPT=0 "$NODE_IMAGE" corepack yarn) ;;
  playwright)
    args+=(--ipc host -w "$ROOT/ui" "$PLAYWRIGHT_IMAGE") ;;
  *) die "unknown command '$cmd'" ;;
esac

exec docker "${args[@]}" "$@"
