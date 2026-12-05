#!/usr/bin/env bash
# make demo-smoke: the deploy smoke checks of T12 and T13 (plans/phase-0.md, kc-ef8.18, kc-ef8.19)
# on kagent-collab-p<n>, after `make demo-up`. Runs every check, prints each, and
# exits 1 if any failed. In-cluster requests run from one short-lived curl pod
# (deleted on exit), so no port-forward is needed. The owner JWT is never printed.
set -uo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
PHASE=${PHASE:-0}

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

# --- proxy and test Agents (T13)
# Every repo manifest passes server-side validation against the live CRDs.
dry_run() {
  local f files=(
    deploy/manifests/collab/kagent-front.yaml deploy/manifests/collab/rbac.yaml
    deploy/manifests/collab/proxy.yaml deploy/manifests/collab/remotemcpserver.yaml
    deploy/manifests/demo/modelconfig.yaml deploy/manifests/demo/pr-reviewer.yaml
    test/e2e/manifests/echo.yaml test/e2e/manifests/echo-relay.yaml
    deploy/manifests/edge/gateway.yaml deploy/manifests/edge/httproutes.yaml deploy/manifests/edge/tracing-policy.yaml
    deploy/manifests/observability/namespace.yaml deploy/manifests/observability/otel-lgtm.yaml
    deploy/manifests/observability/collab-collector.yaml
  )
  for f in "${files[@]}"; do k apply --dry-run=server -f "$ROOT/$f" >/dev/null || { echo "$f"; return 1; }; done
  echo "${#files[@]} files pass kubectl apply --dry-run=server"
}
check manifests-dry-run "" dry_run

# /readyz 200 means the JWKS loaded through the ClusterTrustBundle, the
# trusted-proxy owner probe passed and the Agent informer synced.
check proxy-readyz "" in_pod curl -fsS --max-time 5 http://kagent-collab.kagent.svc.cluster.local:8090/readyz

# The phase's Agents (hack/lib.sh phase_agents) and the collab tools each lists:
# echo-a and echo-b [collab_whoami, collab_list], plus a2a_send from phase 1
# (A2A); from phase 1 also pr-reviewer [collab_whoami] (role reviewer) and
# echo-relay [a2a_send]. Each must be Ready=True on kagent-default with
# collab-haiku and its prompt key from the phase's render.
agent_tools() { # <agent> -> its collab tools in PHASE, as a sorted JSON array
  case $1 in
    echo-a|echo-b) if (( PHASE >= 1 )); then echo '["a2a_send","collab_list","collab_whoami"]'; else echo '["collab_list","collab_whoami"]'; fi ;;
    pr-reviewer)   echo '["collab_whoami"]' ;;
    echo-relay)    echo '["a2a_send"]' ;;
  esac
}
agents_ready() {
  local a j tools key bad=() summary=()
  for a in $(phase_agents); do
    j=$(k -n kagent get agents.api.kagent.dev "$a" -o json) || { bad+=("$a: missing"); continue; }
    tools=$(agent_tools "$a") key=$(prompt_key "$a")
    jq -e --argjson tools "$tools" --arg key "$key" '([.status.conditions[]? | select(.type=="Ready" and .status=="True")] | length > 0)
           and .spec.harnessRef.name == "kagent-default"
           and .spec.template.inline.modelConfig.name == "collab-haiku"
           and .spec.template.inline.systemPromptFrom.key == $key
           and (.spec.template.inline.tools | length == 1)
           and (.spec.template.inline.tools[0].mcp.server.name == "collab")
           and (.spec.template.inline.tools[0].mcp.tools | sort == $tools)' <<<"$j" >/dev/null \
      || { bad+=("$a: $(jq -c '{conditions: [.status.conditions[]? | "\(.type)=\(.status)"], key: .spec.template.inline.systemPromptFrom.key, tools: .spec.template.inline.tools}' <<<"$j")"); continue; }
    summary+=("$a $(jq -r 'join(",")' <<<"$tools") ($key)")
  done
  if (( PHASE >= 1 )); then
    [[ $(k -n kagent get agents.api.kagent.dev pr-reviewer -o jsonpath='{.metadata.labels.collab\.kagent\.dev/role}' 2>/dev/null) == reviewer ]] \
      || bad+=("pr-reviewer: label collab.kagent.dev/role is not reviewer")
  fi
  (( ${#bad[@]} == 0 )) || { echo "${bad[*]}"; return 1; }
  echo "Ready=True on kagent-default with collab-haiku: $(IFS=';'; echo "${summary[*]}")"
}
check agents-ready "" agents_ready

rmcp() {
  local j
  j=$(k -n kagent get remotemcpserver collab -o json) || return 1
  jq -e '[.status.conditions[]? | select(.type=="Accepted" and .status=="True")] | length > 0' <<<"$j" >/dev/null \
    || { jq -c .status <<<"$j"; return 1; }
  jq -r '"RemoteMCPServer collab " + ([.status.conditions[] | select(.type=="Accepted") | "Accepted=\(.status)/\(.reason)"] | join(","))' <<<"$j"
}
check remotemcpserver-collab "" rmcp

# The proxy runs kagent-collab:<git HEAD>, the image loaded on the node, and the
# binary reports that sha as its build (-ldflags in the Dockerfile).
image_head() {
  local want img id digest build
  want=kagent-collab:$(git -C "$ROOT" rev-parse --short=12 HEAD)
  img=$(k -n kagent get deployment kagent-collab -o jsonpath='{.spec.template.spec.containers[0].image}')
  [[ $img == "$want" ]] || { echo "Deployment runs $img, git HEAD is $want"; return 1; }
  # The pod's imageID is the digest the node keeps under that tag.
  digest=$(docker exec "$CLUSTER-control-plane" crictl images -o json \
    | jq -r --arg t "docker.io/library/$want" '.images[] | select(.repoTags | index($t)) | .repoDigests[0]')
  [[ -n $digest ]] || { echo "$want is not on node $CLUSTER-control-plane"; return 1; }
  id=$(k -n kagent get pod -l app=kagent-collab -o jsonpath='{.items[0].status.containerStatuses[0].imageID}')
  [[ $id == "$digest" ]] || { echo "pod runs $id, the node has $want as $digest"; return 1; }
  build=$(in_pod curl -fsS http://kagent-collab.kagent.svc.cluster.local:8090/ui/api/snapshot | jq -r .build.proxy)
  [[ $build == "${want#kagent-collab:}" ]] || { echo "proxy reports build $build, want ${want#kagent-collab:}"; return 1; }
  echo "$want is on the node and running (${digest##*@sha256:}); snapshot build.proxy $build"
}
check proxy-image-head "" image_head

# The proxy runs the phase demo-up rendered into its config: the snapshot reports
# PHASE, and the ConfigMap has the cluster's loop-guard values (plans/phase-1.md
# owner decision 2).
proxy_phase() {
  local got cfg
  got=$(in_pod curl -fsS http://kagent-collab.kagent.svc.cluster.local:8090/ui/api/snapshot | jq -r .phase) || return 1
  [[ $got == "$PHASE" ]] || { echo "snapshot.phase is $got, want $PHASE"; return 1; }
  cfg=$(k -n kagent get configmap kagent-collab -o jsonpath='{.data.config\.yaml}') || return 1
  grep -qx 'phase: '"$PHASE" <<<"$cfg" || { echo "ConfigMap kagent-collab has no 'phase: $PHASE' line"; return 1; }
  grep -qx '    maxDepth: 4' <<<"$cfg" && grep -qx '    maxFanoutPerRoot: 8' <<<"$cfg" \
    || { echo "ConfigMap kagent-collab lacks a2a.loopGuard maxDepth 4, maxFanoutPerRoot 8"; return 1; }
  echo "snapshot.phase $got; ConfigMap phase $PHASE, a2a.loopGuard maxDepth 4, maxFanoutPerRoot 8"
}
check proxy-phase "" proxy_phase

check proxy-ui "" in_pod sh -c 'curl -fsS http://kagent-collab.kagent.svc.cluster.local:8090/ui/ | grep -q "<div id=\"root\"" && echo "/ui/ serves the embedded app"'

route_writers() {
  local j
  j=$(k -n kagent get httproute collab-writers -o json) || return 1
  jq -e '[.status.parents[]?.conditions[]? | select(.type=="ResolvedRefs" and .status=="True")] | length > 0' <<<"$j" >/dev/null \
    || { jq -c '[.status.parents[]?.conditions[]? | "\(.type)=\(.status)/\(.reason)"]' <<<"$j"; return 1; }
  echo "HTTPRoute collab-writers ResolvedRefs=True (backend kagent-collab:8090)"
}
check httproute-collab-writers "" route_writers

# The image preload (step images): every running container whose image is not
# kagent's or Substrate's own (ghcr.io/kagent-dev), Kubernetes' (registry.k8s.io,
# kindest) or the proxy's (kagent-collab) is on deploy/kind/preload-images.txt,
# and runs at its pinned digest.
preloaded() {
  local list want bad=() n=0 img id
  list=$(grep -Ev '^[[:space:]]*(#|$)' "$ROOT/deploy/kind/preload-images.txt")
  while read -r img id; do
    case $img in ghcr.io/kagent-dev/*|registry.k8s.io/*|docker.io/kindest/*|kindest/*|kagent-collab:*) continue ;; esac
    want=$(awk -v n="${img%@*}" '{ r = $0; sub(/@.*/, "", r); if (r == n) print }' <<<"$list")
    if [[ -z $want ]]; then bad+=("$img is not on preload-images.txt"); continue; fi
    [[ $id == *"@${want#*@}" ]] || { bad+=("$img runs $id, preload pins ${want#*@}"); continue; }
    n=$((n + 1))
  # The image as the pod spec names it (status.image can be a bare image ID),
  # with the imageID of the container of the same name.
  done < <(k get pods -A -o json | jq -r '.items[]
      | ([(.spec.containers + (.spec.initContainers // []))[] | {key: .name, value: .image}] | from_entries) as $img
      | ((.status.containerStatuses // []) + (.status.initContainerStatuses // []))[]
      | "\($img[.name] | sub("^docker.io/(library/)?"; "")) \(.imageID)"' | sort -u)
  (( ${#bad[@]} == 0 )) || { echo "${bad[*]}"; return 1; }
  echo "$n third-party image reference(s) running, all on preload-images.txt at their pinned digests"
}
check preloaded-images "" preloaded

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
