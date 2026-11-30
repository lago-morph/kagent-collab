#!/usr/bin/env bash
# make bin/kagent: the released kagent CLI v1.0.1 for linux/amd64, checked
# against the SHA-256 pinned here (plans/phase-0.md, owner decision 2). No
# kagent checkout is needed.
#
#   hack/get-kagent.sh           download into bin/kagent if missing, then verify it
#   hack/get-kagent.sh --check   verify bin/kagent only; never downloads (demo-preflight)
#
# A mismatch, of a fresh download or of an existing bin/kagent, stops with exit 1
# and never leaves a bad binary in place of a good one. Delete bin/kagent to
# download it again. KAGENT_SHA256 and KAGENT_BIN override the pin and the path,
# for the checksum-mismatch test only.
set -euo pipefail

KAGENT_VERSION=v1.0.1
# sha256 of kagent-linux-amd64 in the kagent-dev/kagent v1.0.1 release (it matches
# the release's own kagent-linux-amd64.sha256 asset and GitHub's asset digest).
KAGENT_SHA256=${KAGENT_SHA256:-f188182aaf445e5707ab8d3458f394fa30f875cc1786ec4f12a30b9fa0a8d77f}
KAGENT_URL=https://github.com/kagent-dev/kagent/releases/download/$KAGENT_VERSION/kagent-linux-amd64

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
KAGENT_BIN=${KAGENT_BIN:-$ROOT/bin/kagent}

die() { echo "get-kagent: $*" >&2; exit 1; }

verify() { # <file>
  local got
  got=$(sha256sum "$1" | cut -d' ' -f1)
  if [[ $got != "$KAGENT_SHA256" ]]; then
    echo "get-kagent: CHECKSUM MISMATCH for $1" >&2
    echo "get-kagent:   want $KAGENT_SHA256 (kagent $KAGENT_VERSION linux/amd64, pinned in hack/get-kagent.sh)" >&2
    echo "get-kagent:   got  $got" >&2
    return 1
  fi
}

if [[ ${1:-} == --check ]]; then
  [[ -f $KAGENT_BIN ]] || die "$KAGENT_BIN is missing; run make bin/kagent"
  verify "$KAGENT_BIN" || exit 1
  echo "$KAGENT_BIN: kagent $KAGENT_VERSION, sha256 ok"
  exit 0
fi

if [[ -f $KAGENT_BIN ]]; then
  verify "$KAGENT_BIN" || die "refusing to use $KAGENT_BIN; delete it to download $KAGENT_VERSION again"
  echo "$KAGENT_BIN: kagent $KAGENT_VERSION, sha256 ok"
  exit 0
fi

mkdir -p "$(dirname "$KAGENT_BIN")"
tmp=$(mktemp "$KAGENT_BIN.download.XXXXXX")
trap 'rm -f "$tmp"' EXIT
echo "get-kagent: downloading $KAGENT_URL"
curl -fsSL --retry 3 -o "$tmp" "$KAGENT_URL"
verify "$tmp" || die "the download does not match the pin; nothing installed"
chmod 0755 "$tmp"
mv "$tmp" "$KAGENT_BIN"
trap - EXIT
echo "$KAGENT_BIN: kagent $KAGENT_VERSION, sha256 ok"
