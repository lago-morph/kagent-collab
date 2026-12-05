#!/usr/bin/env bash
# Model spend of a test run (architecture/test-strategy.md "Spend cap";
# plans/phase-1.md owner decision 4): sums the token usage of the runtime's
# generate_content spans in Tempo for a time window and prices it at Haiku's
# list price (test/e2e/spend). Called by hack/e2e.sh and `make acceptance`.
#
#   hack/spend.sh <since-unix-seconds> [label]
#
# Writes test/e2e/out/spend-<label>.json and prints the totals.
set -uo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

since=${1:?usage: hack/spend.sh <since-unix-seconds> [label]}
label=${2:-run}
E2E_SPEND_SINCE=$since E2E_SPEND_UNTIL=$(date +%s) E2E_SPEND_LABEL=$label E2E_CLUSTER=$CLUSTER \
  "$ROOT/hack/tool.sh" --kube go test -tags e2e -count=1 -run '^TestSpend$' -v ./test/e2e/spend/ 2>&1
