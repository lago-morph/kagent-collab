#!/usr/bin/env bash
# Writes Secret kagent/kagent-collab-identity (key `token`): the shared, unsigned
# owner JWT that kagent-front and the proxy send in trusted-proxy mode
# (deployment-spec 2.4, architecture/identity.md). Only if the Secret is missing,
# so re-running demo-up keeps the token kagent-front and the proxy already mount.
# The token is never printed.
#
# Inputs: CLUSTER, KUBECONFIG_FILE (the Makefile exports them).
set -euo pipefail
: "${CLUSTER:?CLUSTER is not set}"
: "${KUBECONFIG_FILE:?KUBECONFIG_FILE is not set}"
k() { kubectl --kubeconfig "$KUBECONFIG_FILE" --context "kind-$CLUSTER" "$@"; }

if k -n kagent get secret kagent-collab-identity >/dev/null 2>&1; then
  echo "mint-demo-jwt: Secret kagent-collab-identity exists; kept"
  exit 0
fi

b64url() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }
h=$(printf '{"alg":"HS256","typ":"JWT"}' | b64url)
p=$(printf '{"iss":"kagent-collab-demo","sub":"admin@kagent.dev","email":"admin@kagent.dev","name":"Demo admin"}' | b64url)
s=$(printf '%s.%s' "$h" "$p" | openssl dgst -sha256 -hmac "$(openssl rand -hex 32)" -binary | b64url)
printf '%s.%s.%s' "$h" "$p" "$s" | k -n kagent create secret generic kagent-collab-identity \
  --from-file=token=/dev/stdin --dry-run=client -o yaml | k apply -f - >/dev/null
echo "mint-demo-jwt: Secret kagent-collab-identity created"
