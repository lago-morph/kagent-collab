#!/usr/bin/env bash
# make demo-smoke: the deploy smoke checks of T12 (plans/phase-0.md, kc-ef8.18)
# on kagent-collab-p<n>, after `make demo-up`. Runs every check, prints each, and
# exits 1 if any failed. In-cluster requests run from one short-lived curl pod
# (deleted on exit), so no port-forward is needed. The owner JWT is never printed.
set -uo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

CURL_IMAGE=curlimages/curl:8.17.0@sha256:935d9100e9ba842cdb060de42472c7ca90cfe9a7c96e4dacb55e79e560b3ff40
POD=kagent-collab-smoke
TEMPO=http://otel-lgtm.observability.svc:3200
LOKI=http://otel-lgtm.observability.svc:3100

failed=()
ok()   { printf '  ok    %-30s %s\n' "$1" "$2"; }
fail() { printf '  FAIL  %-30s %s\n' "$1" "$2"; failed+=("$1"); }
check() { # <name> <detail-on-ok> <command...>
  local name=$1 detail=$2; shift 2
  if out=$("$@" 2>&1); then ok "$name" "${detail:-$out}"; else fail "$name" "$(tr '\n' ' ' <<<"$out")"; fi
}
in_pod() { k -n kagent exec "$POD" -- "$@"; }

echo "demo-smoke for $CLUSTER"

# --- cluster: node Ready, feature gates and runtimeConfig accepted by kubeadm 1.37
check node-ready "" k wait --for=condition=Ready node --all --timeout=10s
gates() {
  local args
  args=$(k -n kube-system get pod -l component=kube-apiserver -o jsonpath='{.items[0].spec.containers[0].command}')
  for g in ClusterTrustBundle=true ClusterTrustBundleProjection=true PodCertificateRequest=true; do
    grep -q "$g" <<<"$args" || { echo "kube-apiserver lacks feature gate $g"; return 1; }
  done
  grep -q 'certificates.k8s.io/v1beta1=true' <<<"$args" || { echo "runtime-config lacks certificates.k8s.io/v1beta1"; return 1; }
  k api-resources --api-group=certificates.k8s.io -o name | grep -q '^clustertrustbundles' || { echo "no clustertrustbundles API"; return 1; }
  k api-resources --api-group=certificates.k8s.io -o name | grep -q '^podcertificaterequests' || { echo "no podcertificaterequests API"; return 1; }
  echo "ClusterTrustBundle, ClusterTrustBundleProjection, PodCertificateRequest on; certificates.k8s.io/v1beta1 served"
}
check feature-gates "" gates

# --- kagent
check harness-kagent-default "Harness kagent-default exists" k -n kagent get harness kagent-default
controller_config() { k -n kagent get configmap kagent-controller -o jsonpath='{.data.controller\.yaml}'; }
auth_mode() { controller_config | grep -A1 'auth:' | grep -q 'mode: trusted-proxy'; }
ask_user_off() { controller_config | grep -q 'disableAskUser: true'; }
check kagent-trusted-proxy "controller config auth mode trusted-proxy" auth_mode
check disable-ask-user "runtimeDefaults.builtinTools.disableAskUser: true" ask_user_off

# --- edge
check gateway-programmed "Gateway kagent-edge Programmed=True" \
  k -n kagent wait --for=condition=Programmed gateway/kagent-edge --timeout=10s
check service-kagent-edge "" \
  k -n kagent get service kagent-edge -o jsonpath='{.metadata.name}:{.spec.ports[0].port}'
policy() {
  local j
  j=$(k -n kagent get agentgatewaypolicy kagent-edge-tracing -o json) || return 1
  jq -e '[.status.ancestors[]? | select(.ancestorRef.kind=="Gateway" and .ancestorRef.name=="kagent-edge")
          | .conditions[] | select(.type=="Accepted" and .status=="True")] | length > 0' <<<"$j" >/dev/null \
    || { jq -c .status <<<"$j"; return 1; }
  jq -r '[.status.ancestors[] | "\(.ancestorRef.kind)/\(.ancestorRef.name): " + ([.conditions[] | "\(.type)=\(.status)"] | join(","))] | join("; ")' <<<"$j"
}
check tracing-policy "" policy

# --- in-cluster requests from one curl pod
k -n kagent delete pod "$POD" --ignore-not-found --wait=true >/dev/null 2>&1
trap 'k -n kagent delete pod "$POD" --ignore-not-found --wait=false >/dev/null 2>&1' EXIT
k -n kagent run "$POD" --image="$CURL_IMAGE" --restart=Never --command -- sleep 900 >/dev/null
k -n kagent wait --for=condition=Ready "pod/$POD" --timeout=120s >/dev/null || fail curl-pod "pod $POD not Ready"

check collector-health "collab-collector :13133 answers" \
  in_pod curl -fsS -o /dev/null http://collab-collector.observability.svc:13133/
check grafana-subpath "" \
  in_pod sh -c 'curl -fsS http://otel-lgtm.observability.svc:3000/grafana/api/health | tr -d "\n "; code=$(curl -s -o /dev/null -w "%{http_code}" http://otel-lgtm.observability.svc:3000/grafana/login); [ "$code" = 200 ] && echo " /grafana/login 200"'

# kagent UI through kagent-front (token injected) vs straight to kagent-ui (no
# token). The UI calls the controller with gRPC-Web under /api/; an empty
# ListAgentsRequest is one 5-byte frame. Every Agent in namespace kagent must be
# in the listing through the front; without the token the controller refuses
# (grpc-status 16), so nothing is listed.
list_agents() { # <service> -> response headers and body as text
  in_pod sh -c "printf '\\0\\0\\0\\0\\0' | curl -sS -D - --data-binary @- \
    -H 'content-type: application/grpc-web+proto' -H 'x-grpc-web: 1' \
    http://$1.kagent.svc:8080/api/kagent.api.v1.AgentService/ListAgents" | LC_ALL=C tr -c '[:print:]\n' '.'
}
front() {
  local with without agents a missing=()
  with=$(list_agents kagent-front) || return 1
  without=$(list_agents kagent-ui) || return 1
  grep -qi 'grpc-status: *0' <<<"$with" || { echo "through kagent-front: $(grep -i grpc- <<<"$with" | tr '\r\n' '  ')"; return 1; }
  grep -qi 'grpc-status: *16' <<<"$without" || { echo "kagent-ui without a token was not refused: $(grep -i grpc- <<<"$without" | tr '\r\n' '  ')"; return 1; }
  agents=$(k -n kagent get agents.api.kagent.dev -o jsonpath='{.items[*].metadata.name}')
  for a in $agents; do grep -q -- "$a" <<<"$with" || missing+=("$a"); done
  (( ${#missing[@]} == 0 )) || { echo "Agents missing through kagent-front: ${missing[*]}"; return 1; }
  for a in $agents; do grep -q -- "$a" <<<"$without" && { echo "kagent-ui without a token listed $a"; return 1; }; done
  echo "through kagent-front grpc-status 0, lists [${agents:-no Agents yet}]; without the token grpc-status 16 (invalid credentials), lists none"
}
check kagent-front "" front

# A request through kagent-edge with a traceparent gives agentgateway spans in Tempo
# that parent the controller's spans.
edge_trace() {
  local tid sid code json services
  tid=$(openssl rand -hex 16) sid=$(openssl rand -hex 8)
  code=$(in_pod curl -sS -o /dev/null -w '%{http_code}' -X POST \
    -H "traceparent: 00-$tid-$sid-01" -H 'Content-Type: application/json' -H 'A2A-Version: 1.0' \
    -d '{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"smoke"}}' \
    http://kagent-edge.kagent.svc:8080/agents/kagent/smoke-no-such-agent) || return 1
  local deadline=$((SECONDS + 30))
  while :; do
    json=$(in_pod curl -fsS "$TEMPO/api/traces/$tid" 2>/dev/null) && \
      services=$(jq -r '[(.batches // .resourceSpans)[] | .resource.attributes[] | select(.key=="service.name") | .value.stringValue] | unique | join(",")' <<<"$json" 2>/dev/null) && \
      [[ $services == *agentgateway* && $services == *kagent-controller* ]] && break
    (( SECONDS < deadline )) || { echo "trace $tid (edge HTTP $code) in Tempo has services [${services:-none}] after 30 s"; return 1; }
    sleep 2
  done
  # parent check: some kagent-controller span's parent is an agentgateway span
  local parented
  parented=$(jq -r '
    [(.batches // .resourceSpans)[] | {svc: ([.resource.attributes[] | select(.key=="service.name") | .value.stringValue][0]),
      spans: [(.scopeSpans // .instrumentationLibrarySpans)[] | .spans[]]}] as $b
    | ([$b[] | select(.svc=="agentgateway") | .spans[] | .spanId]) as $agw
    | [$b[] | select(.svc=="kagent-controller") | .spans[] | select(.parentSpanId as $p | $agw | index($p))] | length' <<<"$json")
  local agwnames
  agwnames=$(jq -r '[(.batches // .resourceSpans)[] | select(any(.resource.attributes[]; .key=="service.name" and .value.stringValue=="agentgateway"))
    | (.scopeSpans // .instrumentationLibrarySpans)[] | .spans[] | .name] | join(",")' <<<"$json")
  (( parented > 0 )) || { echo "trace $tid: agentgateway spans [$agwnames] parent no kagent-controller span"; return 1; }
  echo "trace $tid: services [$services]; agentgateway spans [$agwnames]; $parented controller span(s) parented by agentgateway (edge HTTP $code)"
}
check edge-trace-in-tempo "" edge_trace

loki() {
  local n
  n=$(in_pod curl -fsS -G "$LOKI/loki/api/v1/query_range" --data-urlencode 'query={k8s_namespace_name="kagent"}' \
      --data-urlencode 'limit=5' --data-urlencode "start=$(( $(date +%s) - 900 ))000000000" | jq '[.data.result[].values[]] | length')
  (( n > 0 )) || { echo "no kagent lines in Loki in the last 15 min"; return 1; }
  echo "$n line(s) for {k8s_namespace_name=\"kagent\"} (filelog)"
}
check loki-pod-logs "" loki

# A wrong bin/kagent checksum stops `make demo-up` before it touches anything.
mismatch() {
  local out
  if out=$(cd "$ROOT" && KAGENT_SHA256=0000000000000000000000000000000000000000000000000000000000000000 make -s demo-up 2>&1); then
    echo "make demo-up succeeded with a wrong pin"; return 1
  fi
  grep -q 'CHECKSUM MISMATCH' <<<"$out" || { echo "${out:0:300}"; return 1; }
  echo "make demo-up stopped: $(grep -m1 'CHECKSUM MISMATCH' <<<"$out")"
}
check kagent-cli-checksum "" mismatch

echo
if (( ${#failed[@]} )); then
  echo "demo-smoke FAILED (${#failed[@]}): ${failed[*]}"
  exit 1
fi
echo "demo-smoke passed"
