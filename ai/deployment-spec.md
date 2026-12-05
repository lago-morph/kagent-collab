# Deployment spec (v0.3)

Owner: bead kc-5yj.12.3. This file covers two environments that run the same recipe:

1. **The laptop**: the WSL2 ai-sandbox host, for development, phase demos and the owner's review.
2. **EC2 behind an external ALB**: a temporary AWS account, deleted afterwards, for demos to other people.

Neither is secure or production. This is a controlled demo: nothing has to survive a restart, and there are no recovery procedures. If something breaks, rebuild it with `make demo-down demo-up demo-seed`. Component behaviour is in [architecture/](architecture/README.md); this file covers only what to install, in what order, with which names.

Implementers read [owner-decisions.md](owner-decisions.md) first. Names follow the [glossary](glossary.md) exactly.

## 1. Names and layout

Everything we add lives in namespace `kagent`, unless a row says otherwise.

| Thing | Name | Notes |
| --- | --- | --- |
| kind cluster | `kagent-collab-p<n>`, one per phase (`$CLUSTER` in the commands below) | Named `<repo>-<name>`, as the host's kind skill requires. Each phase builds a new one from scratch, reruns the earlier phases' e2e tests on it, then deletes the previous one ([glossary](glossary.md), [plans/phase-0.md](plans/phase-0.md)). The phase-0 spikes used `kagent-collab-dev`; the old name `kagent-collab-demo` is retired. Its context is `kind-$CLUSTER`. kind 0.33.0, node image `$(ai-sandbox-kind-image)` (Kubernetes 1.37.0). |
| kubeconfig | `~/.kube/$CLUSTER.yaml` | A file of its own. `~/.kube/config` is never touched. |
| Collab proxy | Deployment and Service `kagent-collab` | Port 8090 `http` serves `/mcp`, `/agents/`, `/ui/`, `/v1/*`, `/healthz` and `/readyz`. The proxy has no OTLP receiver. |
| Trusted-proxy front | Deployment and Service `kagent-front` (nginx) | Sits in front of `kagent-ui:8080` and injects the shared owner JWT. It is not a login. |
| Shared owner JWT | Secret `kagent-collab-identity`, key `token` | Read by both `kagent-front` and the proxy (`owner.tokenFile`; see `architecture/identity.md`). |
| Edge gateway | Gateway `kagent-edge` (agentgateway), listener on 8080 | HTTPRoutes `collab-writers` and `kagent-a2a`; AgentgatewayPolicy `kagent-edge-tracing` (2.5). |
| MCP wiring | RemoteMCPServer `collab` | |
| Model | ModelConfig `collab-haiku` | Anthropic, `claude-haiku-4-5`. |
| Harness | Harness `kagent-default` | kagent harness (Go ADK), rendered by `kagent install`; we create no Harness. Reasoning off. |
| Model key | Secret `kagent-anthropic`, key `ANTHROPIC_API_KEY` | Created by `kagent install`. |
| Object bucket | `kagent-collab` on the bundled RustFS | |
| RustFS credentials | Secret `collab-rustfs-credentials` | Copied from `ate-system/kagent-rustfs-credentials`. From phase 5 (objects). |
| RustFS access | Service `collab-rustfs` and NetworkPolicy `collab-rustfs-ingress` (both in `ate-system`), EgressPolicy `collab-rustfs` | `collab-rustfs` is port 80 → 9000, so claim-check URLs carry no port (2.7). From phase 5 (objects). |
| Seeding | ConfigMap `collab-demo-objects`, Job `collab-demo-seed` | |
| Observability | Namespace `observability`: DaemonSet and Service `collab-collector`, Deployment and Service `otel-lgtm` | |
| Proxy image | `kagent-collab:<git-sha>` | Built locally and put on the node with `kind load docker-image` (2.8). No local registry. |

Proposed repo layout. The implementation creates it; this spec only names it:

```
Makefile                         demo-* targets (section 2.10); KIND_NODE_IMAGE pin
deploy/kind/kind-config.yaml     our copy of kagent's scripts/kind/kind-config.yaml settings
deploy/kind/kagent-cli.yaml      kagent CLI config for `kagent install`
deploy/kind/kagent-values.yaml   kagent chart overrides (auth mode, telemetry)
deploy/kind/ec2-ports.yaml       kind extraPortMappings for EC2
deploy/manifests/observability/  collab-collector, otel-lgtm
deploy/manifests/edge/           Gateway kagent-edge, HTTPRoutes, AgentgatewayPolicy kagent-edge-tracing
deploy/manifests/collab/         proxy, kagent-front, RBAC, RemoteMCPServer; RustFS Service, NetworkPolicy, EgressPolicy (phase 5)
deploy/manifests/demo/           ModelConfig, Harness, Agents, KVStore/Channel/ObjectStore CRs
deploy/overlays/{laptop,ec2}/    kustomize: ClusterIP (laptop) vs NodePort (ec2)
deploy/ec2/terraform/            Terraform module: main.tf, variables.tf, outputs.tf (section 3)
deploy/ec2/bootstrap.sh          run by user-data on the instance
hack/mint-demo-jwt.sh            writes Secret kagent-collab-identity
hack/get-kagent.sh               downloads the kagent CLI v1.0.1 into bin/ and checks its SHA-256
hack/tool.sh                     runs Go, Node and Playwright in pinned Docker images
bin/                             repo-local kagent CLI, gitignored
```

Add `bin/` to `.gitignore`. The model key lives outside the repo, at `~/.secrets/claude-api-key` (mode 600), so it can never be committed.

## 2. Laptop (WSL2 ai-sandbox host)

### 2.1 Prerequisites and checks

The owner installs and manages kind, kubectl and Docker through ai-sandbox. Sessions never install them. The rest are checked, not installed.

| Item | Expected | Check |
| --- | --- | --- |
| kind | v0.33.0 | `kind version` |
| Node image | the ai-sandbox pin, today `kindest/node:v1.37.0@sha256:a1ed56cf…` (Kubernetes 1.37.0) | `ai-sandbox-kind-image` prints it; it must equal the Makefile's `KIND_NODE_IMAGE` |
| Docker | running, cgroup v2 | `ai-sandbox-docker-status` |
| kubectl, helm | kubectl present (1.37.3 on the host), helm 3.16.4 | `kubectl version --client`, `helm version --short` |
| jq, make, git, openssl | present | `command -v jq make git openssl` |
| inotify | `fs.inotify.max_user_instances` of 512 or more | `sysctl fs.inotify.max_user_instances` (512 today) |
| Memory | enough free for the cluster (section 2.12) | `free -h` |
| Existing clusters | no `$CLUSTER` owned by another session | `kind get clusters` |
| Ports on 127.0.0.1 | 8082, 8090, 3000 free, or held by this repo's port-forward units | `ss -ltn` |
| Network | ghcr.io, cr.agentgateway.dev, raw.githubusercontent.com, github.com, Docker Hub, api.anthropic.com | first install |
| Model key | `~/.secrets/claude-api-key` exists, mode 600 | `test -s ~/.secrets/claude-api-key` |
| kagent CLI | `bin/kagent` v1.0.1, matching the SHA-256 pinned in the repo | `make bin/kagent` downloads it if missing; `bin/kagent version` |
| Toolchain images | the pinned Go 1.27, Node 24 (yarn 4.9.0) and Playwright images that `hack/tool.sh` uses | `docker image inspect`; if one is missing, preflight fails and says to run `hack/tool.sh pull` (the proxy image's distroless runtime base is checked the same way) |

Notes:

- kubectl 1.37.3 matches the 1.37.0 server. The owner has run kagent on Kubernetes 1.37.0.
- `make demo-preflight` runs every check above and fails with a clear message. It never fixes anything. Pods that fail with "too many open files" mean the inotify limit is too low; tell the owner.

- The host has no Go, Node 22 and no yarn, so Go, the UI build and Playwright run in pinned Docker images through `hack/tool.sh` (owner decision, 2026-11-30). Contract tests mount the Docker socket into the Go container for testcontainers; e2e and ui-e2e use host networking to reach the port-forwards.

One-time setup: none beyond the repo. `make bin/kagent` (`hack/get-kagent.sh`) downloads the released kagent CLI v1.0.1 for linux/amd64 from the kagent GitHub release into the gitignored `bin/` and checks it against the SHA-256 pinned in the repo; a mismatch stops it. No kagent source checkout is needed.

### 2.2 Cluster: kind with the ai-sandbox node image

We use the host's pinned kind (0.33.0) and node image (Kubernetes 1.37.0), following the host's `kind` skill: look before creating, always pass `--context kind-$CLUSTER`, never run `kubectl config use-context`, and never install kind or kubectl ourselves.

kagent v1.0.1's `make create-kind-cluster` is **not** used. It runs `scripts/kind/setup-kind.sh`, which hardcodes `--image="kindest/node:v${KIND_IMAGE_VERSION}"` with an older default version and no digest, so it can't take the ai-sandbox image. We create the cluster ourselves and apply kagent's settings:

```bash
export KUBECONFIG=$HOME/.kube/$CLUSTER.yaml
kind get clusters                                   # must not already list $CLUSTER
kind create cluster --name $CLUSTER --image "$(ai-sandbox-kind-image)" \
  --config deploy/kind/kind-config.yaml --wait 60s
kubectl --context kind-$CLUSTER get nodes
```

`deploy/kind/kind-config.yaml` is a copy of kagent's `scripts/kind/kind-config.yaml` (v1.0.1), with a header naming the source:

- `containerdConfigPatches` setting the registry `config_path = "/etc/containerd/certs.d"`;
- one control-plane node, with the API server on `apiServerAddress: 127.0.0.1`;
- feature gates `ClusterTrustBundle`, `ClusterTrustBundleProjection` and `PodCertificateRequest`, which Substrate's pod certificates need;
- `runtimeConfig`: `api/alpha: "false"`, `certificates.k8s.io/v1beta1: "true"`;
- the kubeadm patch that adds `docker` to the API server's `certSANs`.

Measured in phase 0 (foundations) on `kagent-collab-p0` (bead `kc-ef8.18`): kubeadm on 1.37.0 accepts all three feature gates and the `runtimeConfig` unchanged. The API server runs with them, and `clustertrustbundles` and `podcertificaterequests` are served. `make demo-smoke` checks this on every build.

`make demo-up` writes the cluster's context only into `~/.kube/$CLUSTER.yaml` (`kind create cluster --kubeconfig`), so `~/.kube/config` is never touched; every later command passes `--kubeconfig` and `--context kind-$CLUSTER`.

There is no local registry: the only image of ours is the proxy's, and `make demo-up` puts it on the node with `kind load docker-image` (2.8). No actor image is local, so atelet needs no registry replacement either. The `containerdConfigPatches` line stays because it is part of kagent's file and harmless.

MetalLB (`setup-metallb.sh`) is not installed; nothing here uses a LoadBalancer Service.

Don't run kagent's `make use-kind-cluster`, which merges into `~/.kube/config`. Every command in this file passes `--context kind-$CLUSTER`.

### 2.3 kagent v1.0.1: the released `kagent install`

`kagent install` (`go/core/cli/internal/commands/install.go`, `go/core/pkg/install/plan.go`) installs these, in order:

1. the kagent and Substrate CRDs;
2. the Substrate prerequisites, including Secret `ate-system/kagent-rustfs-credentials`;
3. the pod-certificate signer;
4. the bundled Postgres;
5. atelet;
6. Substrate, including RustFS at `rustfs.ate-system.svc:9000` with the `ate-snapshots` bucket;
7. kagent, with the WorkerPool `kagent-default` and the Harnesses `kagent-default`, `codex-default` and `claude-default`. The demo Agents **depend on** Harness `kagent-default` existing (confirmed in phase 0).

Verified facts that shape the commands:

- The provider key is read **only from an environment variable**: `ANTHROPIC_API_KEY` for `--provider Anthropic` (`go/core/pkg/env/providers.go`). The install stops if it is empty. The CLI writes the key to a values file on stdin, not to argv (`plan.go`, "A final values file preserves --set precedence without putting the key in argv"). The key ends up in Secret `kagent-anthropic` and in the helm release Secret. That is accepted (the key is capped at about $40).
- Chart overrides come from the **CLI config file**, not from flags: `install.kagent.valuesFiles` and `install.atelet.valuesFiles` (`proto/kagent/config/v1/config.proto`, `InstallConfig`/`ChartConfig`). Paths are resolved relative to the config file. Our files are applied after the CLI's own inline values, so they win, except over the CLI's `--set` values: `providers.default` and the Postgres client certificate.
- Flags: `--provider`, `--profile`, `--skip-database-setup`, `--dry-run`, `--output-dir`, plus the global `--config`. Use `--dry-run --output-dir /tmp/kagent-dryrun` to inspect the rendered helm commands first. It needs no key.
- The CLI loads the kubeconfig through controller-runtime and runs `helm` and `kubectl`, so all three honour `KUBECONFIG`.
- Unlike `make kagent-cli-deploy`, the release install does **not** add the kind registry replacement for atelet (the Makefile's `KIND_SUBSTRATE_HELM_ARGS`). We don't need it: no actor image comes from a local registry (the spike's atelet ran without it).

`deploy/kind/kagent-cli.yaml`:

```yaml
install:
  defaultModelProvider: Anthropic
  kagent:
    valuesFiles: [kagent-values.yaml]
```

`deploy/kind/kagent-values.yaml`:

```yaml
config:
  server:
    auth:
      mode: trusted-proxy          # 2.4; userIdClaim defaults to sub
  telemetry:                       # the controller process (2.6)
    traces:  { endpoint: http://collab-collector.observability.svc:4317, protocol: grpc }
    metrics: { endpoint: http://collab-collector.observability.svc:4317, protocol: grpc }
    logs:    { endpoint: http://collab-collector.observability.svc:4317, protocol: grpc }
  runtimeDefaults:
    telemetry:                     # every managed agent runtime
      # runs inside the sandbox: FQDN only (short names don't resolve there), OTLP over HTTP
      traces:  { endpoint: http://collab-collector.observability.svc.cluster.local:4318/v1/traces,  protocol: http/protobuf }
      metrics: { endpoint: http://collab-collector.observability.svc.cluster.local:4318/v1/metrics, protocol: http/protobuf }
      # content capture stays off: message and review text never go into telemetry
    builtinTools:                  # kagent harness built-ins, cluster-wide (no per-Agent switch)
      disableAskUser: true         # ask_user would park a turn in input-required with nobody to answer
```

- `builtinTools` must live in this values file, because a bare `helm upgrade` is not allowed (below) and would reset it. It is cluster-wide, so it also applies to any other kagent-harness Agent on the cluster. `disableBash` stays `false`: claim checks run through the `bash` tool.

Install. The key goes from the file into the environment of one process, never onto a command line. `$(<file)` is a bash builtin, so no `cat` process appears in `ps`:

```bash
export KUBECONFIG=$HOME/.kube/$CLUSTER.yaml
ANTHROPIC_API_KEY="$(<~/.secrets/claude-api-key)" \
  bin/kagent --config deploy/kind/kagent-cli.yaml install --provider Anthropic
kubectl --context kind-$CLUSTER -n kagent get harness,workerpool,modelconfig
```

- Re-running the same command is an idempotent upgrade: every step is `helm upgrade --install`, and existing keys and secrets are preserved. It re-supplies the key from `~/.secrets/claude-api-key`, so Secret `kagent-anthropic` stays current.
- **Any other `helm upgrade` of the kagent release must re-supply the key.** Measured in phase 0: a `helm upgrade --reuse-values` of the kagent release reset Secret `kagent-anthropic` to the install-time key, and turns then failed with "Invalid API key". So every such upgrade adds `--set-file providers.anthropic.apiKey=$HOME/.secrets/claude-api-key`, or re-applies the Secret afterwards without printing the key:

  ```bash
  kubectl --context kind-$CLUSTER -n kagent create secret generic kagent-anthropic \
    --from-file=ANTHROPIC_API_KEY=$HOME/.secrets/claude-api-key --dry-run=client -o yaml \
    | kubectl --context kind-$CLUSTER apply -f -
  ```

  The demo's own steps change the kagent release only by re-running `kagent install` (2.3, 2.4), never with a bare `helm upgrade`.
- Measured in phase 0 (foundations): `kagent install` took about 2.5 minutes on `kagent-collab-p0`, and the whole of `make demo-up` steps 1 to 5 plus `kagent-front` about 5 minutes on a fresh cluster (most of it image pulls onto the node; the numbers are in bead `kc-ef8.18`).
- The telemetry endpoints point at `collab-collector`, which section 2.6 installs first.

### 2.4 Auth mode: trusted-proxy only

**Trusted-proxy.** The controller takes the user from `Authorization: Bearer <JWT>`, reading the `sub` claim **without checking the signature** (`go/core/internal/httpserver/auth/proxy_authn.go`). It checks `exp` only when the claim is present.

- So the laptop needs no identity provider. `kagent-front` injects one fixed token on every UI request.
- The proxy sends the same token, so the sessions it creates belong to the UI's user. See `architecture/identity.md`, "Owner credentials".

Mint the token and store it once per cluster (`hack/mint-demo-jwt.sh`):

```bash
b64url() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }
h=$(printf '{"alg":"HS256","typ":"JWT"}' | b64url)
p=$(printf '{"iss":"kagent-collab-demo","sub":"admin@kagent.dev","email":"admin@kagent.dev","name":"Demo admin"}' | b64url)
s=$(printf '%s.%s' "$h" "$p" | openssl dgst -sha256 -hmac "$(openssl rand -hex 32)" -binary | b64url)
printf '%s.%s.%s' "$h" "$p" "$s" | kubectl --context kind-$CLUSTER -n kagent \
  create secret generic kagent-collab-identity --from-file=token=/dev/stdin \
  --dry-run=client -o yaml | kubectl --context kind-$CLUSTER apply -f -
```

The token has no `exp`, so it never expires. It is not a secret in any real sense: anyone who reaches the controller can forge one. That is why section 3 never exposes the controller.

`kagent-front` is nginx (`nginx:1.29-alpine`, pinned by digest at implementation), 1 replica, Service port 8080. Its config template uses the nginx image's built-in envsubst, with `DEMO_TOKEN` taken from the Secret:

```nginx
server {
  listen 8080;
  location = /healthz { return 200 "ok\n"; }
  location / {
    proxy_pass http://kagent-ui.kagent.svc:8080;
    proxy_set_header Authorization "Bearer ${DEMO_TOKEN}";   # replaces any client value
    proxy_set_header Host $host;
    proxy_http_version 1.1;
    proxy_set_header Connection "";
    proxy_buffering off;                                      # chat is SSE
    proxy_read_timeout 1800s;
    proxy_send_timeout 1800s;
  }
}
```

The kagent UI calls the controller's gRPC services as gRPC-Web under `/api/` (for example `POST /api/kagent.api.v1.AgentService/ListAgents`, `ui/src/api/transport.ts`). The kagent UI's nginx always forwards `Authorization` to the controller on `/api/`, `/a2a/` and `/mcp` (`helm/kagent/values.yaml`, `ui.additionalForwardedHeaders`). The UI's `/oauth2/userinfo` lookup gets `index.html` back, which the UI treats as "unsecured": no user is shown and no redirect happens (`docs/architecture/oidc-proxy-authentication.md`). The phase-0 spike "trusted-proxy works with the UI and the proxy" checks that chat, the session sidebar and proxy-created sessions all work this way.

Spike result (2026-11-29, `ai/spikes/README.md`): with the token injected, the UI lists Agents; without it, it lists none. A bare `X-User-Id` gets 401. **Switch the mode before creating any demo sessions.** Sessions created in insecure mode are owned by the raw user ID and can't be seen by the trusted-proxy principal (`PrincipalID(trusted-proxy:<iss>, sub)`).

**No insecure fallback.** The owner dropped it (2026-11-30, bead `kc-ef8.2`): trusted-proxy passed for the UI, A2A sends and gRPC `CreateSession`, so there is no `kagent-values-insecure.yaml`, no `AUTH_MODE` switch and no insecure owner mode in the proxy. If the controller rejects the owner token, the proxy stays not ready and logs "owner token rejected by the controller; it must run in trusted-proxy mode" (`identity.md`), and the demo is broken until that is fixed.

### 2.5 agentgateway and routes

agentgateway is the product, a Gateway API controller (v1.7.0; Substrate's egress also runs `cr.agentgateway.dev/agentgateway:v1.7.0`). It fronts every external A2A request.

```bash
kubectl --context kind-$CLUSTER apply --server-side \
  -f https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.6.3/standard-install.yaml
helm --kube-context kind-$CLUSTER upgrade -i --create-namespace -n agentgateway-system \
  --version v1.7.0 agentgateway-crds oci://cr.agentgateway.dev/charts/agentgateway-crds
helm --kube-context kind-$CLUSTER upgrade -i -n agentgateway-system \
  --version v1.7.0 agentgateway oci://cr.agentgateway.dev/charts/agentgateway
kubectl --context kind-$CLUSTER get gatewayclass agentgateway
```

The Gateway and routes are in `deploy/manifests/edge/`. kagent's public A2A HTTP path is `POST /agents/{namespace}/{name}` on `:8083` (`go/core/internal/a2agateway/http.go`). The proxy serves the same path for writer Agents, so no rewrite is needed.

```yaml
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata: {name: kagent-edge, namespace: kagent}
spec:
  gatewayClassName: agentgateway
  listeners:
  - {name: http, protocol: HTTP, port: 8080, allowedRoutes: {namespaces: {from: Same}}}
---
# Writer Agents (channel writers, and the PR reviewer for its per-session queue) go to the proxy.
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: collab-writers, namespace: kagent}
spec:
  parentRefs: [{name: kagent-edge}]
  rules:
  - matches:
    - path: {type: PathPrefix, value: /agents/kagent/platform-incident-responder}
    - path: {type: PathPrefix, value: /agents/kagent/edge-incident-responder}
    - path: {type: PathPrefix, value: /agents/kagent/pr-reviewer}
    backendRefs: [{name: kagent-collab, port: 8090}]
---
# Everything else goes to the controller.
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: kagent-a2a, namespace: kagent}
spec:
  parentRefs: [{name: kagent-edge}]
  rules:
  - matches: [{path: {type: PathPrefix, value: /agents/}}]
    backendRefs: [{name: kagent-controller, port: 8083}]
```

- Gateway API precedence picks the longest matching prefix, so writer paths go to the proxy.
- All writer-Agent traffic goes, by path, to the proxy's external entry, which puts requests that carry a session into that session's queue. This is the plan, not a fallback: the phase-0 spike found agentgateway route matches are path, method, headers and query only (CEL `request.body` exists only for policies and transformations), so it can't route on the A2A body.
- The demo controls don't go through agentgateway. The visualizer backend is the proxy itself, and its demo buttons call the external-entry code in-process, so every button press passes the proxy's queue. agentgateway is the front door for any other external A2A client (curl, tests).
- agentgateway names the Deployment and Service it creates for a Gateway after the Gateway: `kagent-edge.kagent.svc:8080` (confirmed in phase 0; the Service is type LoadBalancer and stays pending on kind, which is fine because only in-cluster callers and port-forwards use it).
- agentgateway's tracing is configured from phase 0 and its spans are required in the phase-0 trace check (owner decision, 2026-11-30). It exports to `collab-collector` by FQDN and continues an incoming `traceparent`. In agentgateway v1.7.0 this is an `AgentgatewayPolicy` attached to the Gateway, with `spec.frontend.tracing` (fields from `controller/api/v1alpha1/agentgateway/agentgateway_policy_types.go`, type `Tracing`, and `examples/datadog/kubernetes/gateway.yaml` at tag `v1.7.0`):

  ```yaml
  apiVersion: agentgateway.dev/v1alpha1
  kind: AgentgatewayPolicy
  metadata: {name: kagent-edge-tracing, namespace: kagent}
  spec:
    targetRefs:
    - {group: gateway.networking.k8s.io, kind: Gateway, name: kagent-edge}
    frontend:
      tracing:
        url: http://collab-collector.observability.svc.cluster.local:4317   # FQDN; a url needs no ReferenceGrant
        protocol: GRPC                 # or HTTP with :4318 (path defaults to /v1/traces)
        randomSampling: "true"         # start a trace when the request has no traceparent
        # clientSampling is unset: 100%, so an incoming sampled traceparent is always continued
        resources:
        - {name: service.name, expression: '"agentgateway"'}
  ```

  `url` and `backendRef` are mutually exclusive; a `backendRef` to the collector Service would cross namespaces. **Measured in phase 0 (bead `kc-ef8.18`): the gRPC `url` form works**, so the HTTP variant is not used. The policy reports `Accepted=True` and `Attached=True` for Gateway `kagent-edge`. A `POST /agents/kagent/<name>` through `kagent-edge` with a `traceparent` gives one trace in Tempo with service `agentgateway` (spans `POST /agents/*` and the upstream call `POST kagent-controller.kagent.svc.cluster.local:8083`) whose span parents the `kagent-controller` spans. `make demo-smoke` checks this on every build.
- The edge is never published outside the cluster, on either environment. Only in-cluster callers (tests) and `kubectl port-forward` reach it.

### 2.6 Observability: collab-collector and otel-lgtm

Everything is in namespace `observability`; the manifests are in `deploy/manifests/observability/`. The pipeline design (receivers, processors, what the UI queries) is in `architecture/observability.md`. Deployment needs:

- **`otel-lgtm`**: Deployment with image `grafana/otel-lgtm:0.41.2`, pinned, 1 replica.
  - Storage is emptyDir: the data is lost when the pod restarts, which is accepted.
  - Limits 2 GiB of memory and 1 CPU.
  - Service `otel-lgtm` ports: 3000 Grafana, 4317 and 4318 OTLP, 3200 Tempo, 3100 Loki (the upstream manifest leaves it out), 9090 Prometheus.
  - Grafana is served under a sub-path everywhere, so deep links work the same on both environments:
    - `GF_SERVER_SERVE_FROM_SUB_PATH=true`
    - `GF_SERVER_ROOT_URL=%(protocol)s://%(domain)s:%(http_port)s/grafana/` on the laptop
    - `https://<demo-host>/grafana/` on EC2
  - The UI's `grafanaBaseUrl` is `http://localhost:3000/grafana` on the laptop and `https://<demo-host>/grafana` on EC2.
- **`collab-collector`**: DaemonSet with image `otel/opentelemetry-collector-contrib`, pinned. kind has one node.
  - Mounts hostPath `/var/log/pods` read-only, for the `filelog` receiver that collects pod logs centrally.
  - Service `collab-collector` ports: 4317 (gRPC), 4318 (HTTP), 13133 (health).
  - ServiceAccount with a ClusterRole for `k8sattributes`: `get`, `list` and `watch` on `pods`, `namespaces` and `replicasets` (apps).
  - Exports to `otel-lgtm:4317` only. The visualizer does not read telemetry; it is driven by the proxy's own events.
  - Its traces pipeline runs `transform/drop_tool_payloads`, which deletes the tool arguments and results the kagent harness records on spans whatever the capture setting (`architecture/observability.md`).
  - Its config is its own file, `deploy/manifests/observability/collector/config.yaml`, which `make demo-up` turns into ConfigMap `collab-collector`; the DaemonSet carries the file's hash as an annotation, so a config change restarts the collector. The same file is what `contract: telemetry/collector` runs in an `otelcol-contrib` testcontainer.
- **Producers**: the controller (`kagent-values.yaml`, 2.3), the proxy (its config, `architecture/observability.md`) and agentgateway (2.5) send OTLP gRPC to `collab-collector.observability.svc:4317`. The runtimes run inside the sandbox, so they use the FQDN over OTLP HTTP, `http://collab-collector.observability.svc.cluster.local:4318/v1/<signal>` (`http/protobuf`): measured in phase 0, short names don't resolve there and the export fails silently.
  - The endpoint must be a DNS name.
  - The kagent compiler adds a runtime's OTLP endpoint to that runtime's egress destinations (`docs/architecture/telemetry.md`, "Enabling export"), so sessions reach the collector through the Substrate egress gateway.
  - The phase-0 spike "trace continuity" confirms this path works.

Apply the observability stack **before** `kagent install` in `make demo-up`, so the first controller start already exports.

### 2.7 RustFS bucket and credentials for the proxy

RustFS (`rustfs.ate-system.svc:9000`, path-style, region `us-east-1`) comes with Substrate. The proxy and sessions reach it through our own Service `collab-rustfs` (port 80, step 2).

- Its credentials, `rustfsadmin`/`rustfsadmin` by default, are in Secret `ate-system/kagent-rustfs-credentials` with keys `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` (`go/core/pkg/install/substrate_values.go`, `substrate_init.go`).
- Substrate's NetworkPolicies deny all ingress in `ate-system`. RustFS admits only `ate-api-server`, `atelet` and its bucket-init Job (`substrate/charts/substrate/templates/rustfs.yaml`, `ate-system-networkpolicies.yaml`).
- kind v0.33's kindnet enforces NetworkPolicy.

Steps (in `make demo-up` from phase 5 (objects) on, bead `kc-i4u.6`; phase 0 to 4 clusters have none of this; the bucket itself is created by `make demo-seed`):

1. Copy the credentials into `kagent` without printing them:

   ```bash
   kubectl --context kind-$CLUSTER -n ate-system get secret kagent-rustfs-credentials -o json \
     | jq '{apiVersion, kind, type, data, metadata: {name: "collab-rustfs-credentials", namespace: "kagent"}}' \
     | kubectl --context kind-$CLUSTER apply -f -
   ```

   These are RustFS root credentials. That is acceptable for a throwaway demo; they never reach a session.
2. Apply Service `collab-rustfs` in `ate-system`: port 80 → targetPort 9000, selector `app=rustfs`. The proxy presigns against `http://collab-rustfs.ate-system.svc.cluster.local`, with no port. Both reasons were measured in phase 0: the egress gateway strips the port from the `Host` header, which breaks SigV4 for a URL signed for `:9000` (403); and short Service names don't resolve inside the sandbox, so always use the FQDN. The YAML is in [architecture/object-store.md](architecture/object-store.md#download-path-from-the-session).
3. Apply NetworkPolicy `collab-rustfs-ingress` in `ate-system` (the phase-0 spike confirmed it is necessary: Substrate's own policy admits only ate-api-server, atelet and the bucket-init Job). It admits, on TCP 9000 (the pod port that Service `collab-rustfs` forwards to), pods labelled `app=atenet-egress` (claim-check downloads from sessions) and pods in `kagent` labelled `collab.kagent.dev/rustfs-client: "true"` (the proxy and the seed Job). The full YAML is in [architecture/object-store.md](architecture/object-store.md). NetworkPolicies are additive, so Substrate's chart is not edited.
4. Apply EgressPolicy `collab-rustfs` in `kagent` with origin `http://collab-rustfs.ate-system.svc.cluster.local` and no authentication block. The Agents that download objects reference it from phase 5 (objects): `pr-reviewer` (`object_fetch`) and the two responders (reading incident reports). The specialists don't: their uploads go to the proxy. The signed host must be exactly `collab-rustfs.ate-system.svc.cluster.local`, with no port, everywhere.
5. `make demo-seed` (2.10) creates bucket `kagent-collab` if it is missing and uploads the seeded objects.

Downloads use a presigned GET straight from RustFS (measured in phase 0: it works; tampered and expired URLs are rejected). The harness image has no client that can PUT, so uploads post the base64-encoded tarball (busybox `wget --post-file` truncates binary at the first NUL byte) with `wget --post-file` to a single-use claim URL on the proxy (`/v1/claims/{token}`), and the proxy streams it into RustFS with its own credentials ([architecture/object-store.md](architecture/object-store.md#object_upload)).

### 2.8 The proxy: Deployment, Service, RBAC, RemoteMCPServer

Image: a multi-stage `docker build`, which needs no host Go or buildx (the host has no buildx), with an immutable tag, loaded straight onto the kind node (no registry; the Deployment uses `imagePullPolicy: IfNotPresent`):

```bash
tag=$(git rev-parse --short HEAD)
docker build -t kagent-collab:$tag .
kind load docker-image kagent-collab:$tag --name $CLUSTER
```

**Deployment `kagent-collab`:**

- 1 replica, strategy `Recreate`. All state is in memory (queues, channel instances, KV contents, the claim-check record); a second replica would split it.
- ServiceAccount `kagent-collab`.
- Runs as non-root with a read-only root filesystem and all capabilities dropped. The image's `USER` is numeric (`65532:65532`, distroless `nonroot`): with `USER nonroot` the kubelet refuses to start the container under `runAsNonRoot` ("image has non-numeric user").
The Dockerfile compiles the Go packages the proxy imports in a layer of their own, keyed on the list of those packages (`go list -deps`), so a source change recompiles only our own packages: `make proxy-image` after a source change takes about 45 s, and the whole proxy step of a rebuild (build, `kind load`, rollout) went from 392 s to 114 s (bead `kc-ef8.22`, measured in phase 1 (A2A)). The classic builder has no cache mounts, so the cache is that layer.

- Manifests: `deploy/manifests/collab/{rbac,proxy,remotemcpserver}.yaml` and the config file `deploy/manifests/collab/config/config.yaml`. `make demo-up` writes the ConfigMap from that file, with `phase: <PHASE>` written in front of it, and stamps the checksum of the result on the pod template, so a config change restarts the proxy. The file itself sets neither `phase` nor `mcp.tools`, so the served tool groups follow the phase (`[core]` in phase 0 (foundations), `[core, a2a]` from phase 1 (A2A)). It sets the loop guard to `a2a.loopGuard.maxDepth: 4` and `maxFanoutPerRoot: 8`, the lowered e2e values, as the cluster's only config: the demo and the e2e tests share the cluster, and neither scenario comes near them ([plans/phase-1.md](plans/phase-1.md) §9, answer 2). The proxy reads them at start; a change is an edit there plus `make demo-up`.
- Pod labels `app: kagent-collab`, plus `collab.kagent.dev/rustfs-client: "true"` from phase 5 (objects).
- Container port `http` 8090 (MCP, external entry, and the visualizer backend: `/ui` and `/ui/api`).
- Env from Secret `collab-rustfs-credentials`, from phase 5 (objects).
- Volumes:
  - ConfigMap `kagent-collab`, mounted at `/etc/collab/config.yaml`. This holds the proxy config: controller address `kagent-controller.kagent:8083`, `owner.tokenFile`, policy modes, loop-guard limits and KV seeds. The keys are defined in the architecture files.
  - Secret `kagent-collab-identity`, mounted at `/etc/collab/identity/` (`owner.tokenFile: /etc/collab/identity/token`).
  - Projected volume `substrate-servicedns`, copied verbatim from the controller Deployment (`helm/kagent/templates/controller-deployment.yaml`). Its source is `clusterTrustBundle` with signer `servicedns.podcert.ate.dev/identity`, label `podcert.ate.dev/canarying: live`, path `trust-bundle.pem`, mounted at `/run/substrate-servicedns/`. It gives the proxy TLS trust for `idp.ate-system.svc`, where the actor-JWT JWKS lives.
- Probes: liveness `GET /healthz`, readiness `GET /readyz` (`identity.md` defines when readiness turns true).
- Resources: requests 100m CPU / 128 MiB; limits 1 CPU / 512 MiB.

**Service `kagent-collab`:** ClusterIP on the laptop, port 8090 `http`. On EC2, a second Service `kagent-collab-public` (NodePort 30090 → 8090) exposes HTTP only; see 3.6.

**RBAC.** A ClusterRole bound to SA `kagent-collab`:

- `agents.api.kagent.dev`: get, list, watch.
- `channels`, `kvstores` and `objectstores` in `collab.kagent.dev`: get, list, watch. Their `/status` subresources: get, update, patch.
- `events` (core): create, patch, for Kubernetes events on our CRs.

The proxy needs no Secret RBAC: it reads its Secrets as mounted files.

**CRDs:** `deploy/manifests/collab/crds/` holds `Channel`, `KVStore` and `ObjectStore` (`collab.kagent.dev/v1alpha1`, categories `kagent,collab`), per `architecture/crds.md`. They are applied before the proxy.

**RemoteMCPServer `collab`:**

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: RemoteMCPServer
metadata: {name: collab, namespace: kagent}
spec:
  description: Collaboration tools - A2A between sessions, channels, KV stores, object claim checks.
  protocol: STREAMABLE_HTTP
  url: http://kagent-collab.kagent.svc.cluster.local:8090/mcp   # FQDN: the session runtime calls it, and short names don't resolve in the sandbox
  timeout: 30s
  actorJwt:
    audiences: [kagent-collab, kagent-agent-info]
    expirationSeconds: 900
```

`kagent-agent-info` is the audience that `AgentIdentityService/ResolveAgentIdentity` needs (owner decisions, identity facts). The egress gateway injects the actor JWT, so its value never enters the runtime (`go/api/v1alpha3/actor_jwt_types.go`).

Network path checklist (all verified in phase 0):

- session → egress gateway → `kagent-collab.kagent.svc.cluster.local:8090/mcp` (FQDN; also the origin of the upload claim URL);
- proxy → `kagent-controller:8083` (h2c gRPC and A2A HTTP);
- proxy → `idp.ate-system.svc:443` (allowed by Substrate's `ate-idp-server` policy, which admits any source);
- proxy → `collab-rustfs.ate-system.svc.cluster.local:80` → RustFS pod :9000 (`collab-rustfs-ingress`);
- proxy → Kubernetes API;
- session → egress gateway → `collab-rustfs.ate-system.svc.cluster.local:80` → RustFS pod :9000 (claim checks, phase 5 (objects)).

We add no NetworkPolicies to the `kagent` namespace. It has one, `substrate-kagent-default`, which kagent's WorkerPool creates; it selects only the worker pods (admitting `atenet-router`), so the proxy and the controller are unaffected (seen in the phase-0 spike export).

### 2.9 Demo model, harness and Agents

All of these are in `deploy/manifests/demo/`, in namespace `kagent`. They sit there because `Agent.spec.harnessRef` is namespace-local, and a ModelConfig's key Secret must be in its own namespace (`go/api/v1alpha3`). Agent prompts, tool lists and access annotations are owned by `architecture/agents-and-harness.md`; this section covers only the wiring.

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: ModelConfig
metadata: {name: collab-haiku, namespace: kagent}
spec:
  provider: Anthropic
  model: claude-haiku-4-5
  apiKeySecret: kagent-anthropic          # created by kagent install
  apiKeySecretKey: ANTHROPIC_API_KEY
  stream: false                           # one task-store write per turn (kagent #3328); the reply is 1 part either way
```

There is no Harness manifest: the Agents use kagent's own `kagent-default`. There is no reasoning setting either: the kagent harness sends no `thinking` to Anthropic (`go/adk/pkg/models/anthropic_adk.go`), so reasoning is off.

Demo Agents. All use `harnessRef: {name: kagent-default}` and `spec.template.inline.modelConfig: {name: collab-haiku}`. Tools are under `spec.template.inline.tools` as `mcp: {server: {kind: RemoteMCPServer, name: collab}, tools: [...]}`.

| Agent | Scenario | Phase | Extra |
| --- | --- | --- | --- |
| `pr-reviewer` | A | 1 (A2A) | `egressPolicyRefs: [collab-rustfs]` from phase 5 (objects) |
| `platform-incident-responder` | C, writer of `platform-incidents` | 3 (channels) | `egressPolicyRefs: [collab-rustfs]` from phase 5 (objects), so it can read incident reports |
| `edge-incident-responder` | C, writer of `edge-incidents` | 3 (channels) | as above |
| `kubernetes-specialist` | C, listener on `platform-incidents` | 3 (channels) | none (incident-report uploads go to the proxy) |
| `infrastructure-specialist`, `security-specialist` | C, listeners on both channels (separate sessions per channel) | 3 (channels) | as above |
| `echo-a`, `echo-b` | test Agents: spikes and e2e tests only | 0 | `a2a_send` in their tools from phase 1 (A2A) |
| `echo-relay` | test Agent: the phase 1 (A2A) e2e test `P1/loop-guard` only | 1 (A2A) | tools `[a2a_send]` |

[architecture/agents-and-harness.md](architecture/agents-and-harness.md) owns the prompts, tools and access annotations.

Files and how step `agents` applies them:

- Demo Agents are in `deploy/manifests/demo/<agent>.yaml` (phase 1 (A2A): `pr-reviewer.yaml`), with their prompts in `demo/prompts/<agent>.p<n>.md`, applied as ConfigMap `kagent/collab-prompts`. Test Agents are in `test/e2e/manifests/` (`echo.yaml` for `echo-a` and `echo-b`, `echo-relay.yaml`), with their prompts in `test/e2e/manifests/prompts/<agent>.p<n>.md`, applied as ConfigMap `kagent/collab-test-prompts`. Step `agents` writes both ConfigMaps from those directories.
- `PHASE` selects the Agents (`hack/lib.sh` `phase_agent_files`): `echo-a` and `echo-b` from phase 0 (foundations); `pr-reviewer` and `echo-relay` from phase 1 (A2A). Step `wait` waits for each of them `Ready=True`.
- Each manifest is rendered for `PHASE` before it is applied (`render_agents`): its prompt key `<agent>.p<n>.md` becomes that agent's newest prompt file with n ≤ `PHASE`, so each phase runs a fixed prompt, and in phase 0 `a2a_send` is dropped from the tool lists, because the phase 0 proxy doesn't serve it. The files themselves hold the newest form, which `kubectl apply --dry-run=server` checks as is.
- A later phase's test prompt is a superset of the earlier one, so the earlier phases' e2e tests still pass on a new phase's cluster. Apply the CRs for the current phase together with the Agents: `Channel` (phase 3), `KVStore` (phase 2), and the ObjectStores `pr-context` and `incident-reports` (phase 5).

### 2.10 Make targets

The Makefile lives at the repo root. Each target is idempotent and passes `--context kind-$(CLUSTER)` and `KUBECONFIG=$(KUBECONFIG_FILE)` everywhere.

Variables:

- `PHASE=0..7`, which selects which demo manifests and prompts are applied (2.9), sets `phase` in the proxy config (2.8), and names the cluster
- `CLUSTER=kagent-collab-p$(PHASE)`
- `KIND_NODE_IMAGE`: the ai-sandbox pin, recorded in the repo (today `kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5`). On the laptop `demo-preflight` checks it equals `$(ai-sandbox-kind-image)`; on EC2, where that command doesn't exist, it is used as is.
- `KUBECONFIG_FILE=$(HOME)/.kube/$(CLUSTER).yaml`
- `MODEL_KEY_FILE=$(HOME)/.secrets/claude-api-key`: the model key file. `demo-preflight` checks it exists, is non-empty and has mode 600, without reading it; point it at a dummy path to test the failure message.
- `DEMO_ENV=laptop|ec2`

| Target | Does |
| --- | --- |
| `demo-preflight` | The checks in 2.1. |
| `demo-up` | `demo-preflight`, then: (1) `kind create cluster --name $(CLUSTER) --image $(KIND_NODE_IMAGE) --config deploy/kind/kind-config.yaml` (2.2; skipped if the cluster exists); (1b) the **image preload**: each third-party image in `deploy/kind/preload-images.txt` (otel-lgtm, the collector, nginx for `kagent-front`, the agentgateway controller and data plane, and the Postgres, RustFS and aws-cli images that `kagent install` pins, plus demo-smoke's curl), pinned by digest, is pulled into the host's Docker once and put on the node, so a rebuild needs the network for them only the first time (see below); (2) observability (2.6); (3) `kagent install` with the key from `~/.secrets/claude-api-key` (2.3, 2.4), which re-supplies the key on every run, so Secret `kagent-anthropic` is never left at an old key; (4) Gateway API CRDs, agentgateway, `kagent-edge`, its routes and its tracing policy (2.5); (5) from phase 5 (objects) only: the RustFS secret copy, Service `collab-rustfs`, NetworkPolicy and EgressPolicy (2.7); (6) the owner JWT Secret if missing, `kagent-front`, the collab CRDs, RBAC, ConfigMap, proxy image build and `kind load`, the proxy Deployment and RemoteMCPServer (2.8); (7) ModelConfig, Agents and CRs for `PHASE` (2.9); (8) wait for every Deployment to be Available, for every demo Agent to be Ready (its golden snapshot built), and for the proxy's `/readyz` (through the API server's Service proxy); (9) the port-forward units, as `demo-forward` (2.11). `hack/demo-up.sh <step>...` runs single steps (`cluster images observability kagent edge front proxy agents wait forward`).<br><br>**Image preload, and why it is not `kind load`.** Owner decision 5 of [plans/phase-1.md](plans/phase-1.md) §9 (bead `kc-ef8.22`): a rebuild failed when the node pulled otel-lgtm at about 1 MB/s. kagent's and Substrate's own images (`ghcr.io/kagent-dev/...`) stay with `kagent install`. `kind load docker-image` can't do this job on this host: it imports with `--all-platforms`, which fails for a multi-platform image in Docker's containerd image store, because the host holds only linux/amd64 (`ctr: content digest ... not found`, measured in phase 1 (A2A)); and the image it loads has no registry digest name, so a pod that pins the digest pulls it again anyway. Step `images` therefore pipes `docker save` into the node's `ctr -n k8s.io images import` (the command kind load runs, for the node's own platform only) and adds the `<repo>@sha256:<digest>` name the kubelet looks up. An image already on the node under that name is skipped. The proxy image keeps using `kind load`: it is single-platform and pinned by tag.<br><br>**Measured** (phase 1 (A2A), `make demo-down PHASE=1 && make demo-up demo-seed PHASE=1`, host images already pulled): 504 s, against 944 s before the preload and the Dockerfile's dependency layer. By step, before → after: cluster 65 → 31, images (new) 112 (otel-lgtm alone 65), observability 188 → 11, kagent 252 → 172, edge 22 → 17, front 8 → 2, proxy 392 → 114, agents 0 → 2, wait 13 → 28, forward 3 → 3. The node's events show every preloaded image "already present on machine"; the only pulls left are kagent's and Substrate's own images during `kagent install` (`kagent/tools` 34 s, the controller 13 s, the rest under 8 s each). |
| `demo-seed` | The steps in [architecture/object-store.md](architecture/object-store.md), "make demo-seed": tar each `demo/objects/<store>/<object>/` reproducibly; put the tarballs into ConfigMap `collab-demo-objects`; run Job `collab-demo-seed` (aws-cli image, label `collab.kagent.dev/rustfs-client: "true"`), which creates bucket `kagent-collab` if missing and uploads the `pr-context` objects to `s3://kagent-collab/objectstores/<ns>/<store>/<object>.tar.gz` with `--metadata sha256=<hex>`; apply the `ObjectStore` (`pr-context`, and `incident-reports`, which starts empty and is filled by specialist uploads) and `KVStore` manifests; render the KV seed entries into the proxy ConfigMap. Before phase 5 (objects) it seeds KV only. |
| `demo-reset` | Clears demo state but keeps the cluster and the seeded objects. It calls `POST /v1/admin/kv/{ns}/{name}/clear` for each KVStore (a clear re-applies the seeds; [architecture/kv-store.md](architecture/kv-store.md)) and `POST /ui/api/demo/forget-sessions` (the visualizer's repo → session and responder caches). Both go over a short-lived port-forward to `kagent-collab:8090` (`hack/demo-reset.sh`). By phase: phase 0 (foundations) prints that there is nothing to clear; phase 1 (A2A) forgets the `pr` cache; the KV clears join in phase 2 (KV) and the `incident` forget in phase 3 (channels). Live sessions are left to kagent's normal expiry. For a fully clean state, `kubectl rollout restart deploy/kagent-collab` drops every in-memory queue and channel instance. Target: under a minute. |
| `demo-down` | `kind delete cluster --name $(CLUSTER)` (so `make demo-down PHASE=<n>` deletes only `kagent-collab-p<n>`), then deletes `KUBECONFIG_FILE`, and stops the port-forward units if they point at that cluster. Leaves images alone, because other kind users on the host may share them. |
| `demo-forward` | Installs and starts the port-forward units (2.11), pointed at `$(CLUSTER)`, and waits until each local port answers. `demo-up` runs it as its last step. |
| `demo-status` | Pods that are not Ready, the Agents, proxy `/readyz`, the port-forward units and the cluster each points at, the URLs. |
| `demo-smoke` | The deploy smoke checks (`hack/demo-smoke.sh`), from one short-lived curl pod in `kagent`, no port-forward: node Ready with the feature gates, Harness `kagent-default`, trusted-proxy and `disableAskUser` in the controller config, Gateway `kagent-edge` Programmed and its Service, `kagent-edge-tracing` Accepted, a request through the edge with a `traceparent` giving an agentgateway span that parents the controller's spans in Tempo, the collector's `:13133`, Grafana under `/grafana/`, Loki pod logs, the kagent UI's Agent list through `kagent-front` (and refused, `grpc-status 16`, without the token), and a wrong `bin/kagent` checksum stopping `make demo-up`. The proxy's checks: every repo manifest passes `kubectl apply --dry-run=server`; the proxy's `/readyz` 200 (the JWKS loaded through the ClusterTrustBundle, the trusted-proxy owner probe passed, the Agent informer synced); the phase's Agents `Ready=True` on `kagent-default` with `collab-haiku`, the prompt key for the phase, and their tools (`echo-a`, `echo-b`: `[collab_whoami, collab_list]` in phase 0 (foundations), plus `a2a_send` from phase 1 (A2A); from phase 1 also `pr-reviewer` with `[collab_whoami]` and label `collab.kagent.dev/role: reviewer`, and `echo-relay` with `[a2a_send]`); RemoteMCPServer `collab` `Accepted=True` (reason `DiscoveryDisabled`); the Deployment runs `kagent-collab:<git HEAD>`, the node holds that tag under the pod's image digest, and `/ui/api/snapshot` reports the same sha as `build.proxy`; `/ui/api/snapshot` reports `phase` = `PHASE`, and the ConfigMap has `phase: <PHASE>` and the loop guard `maxDepth: 4`, `maxFanoutPerRoot: 8`; `/ui/` serves the app; HTTPRoute `collab-writers` `ResolvedRefs=True`; every running container with a third-party image (not `ghcr.io/kagent-dev`, `registry.k8s.io`, kindest or `kagent-collab`) uses an image on `preload-images.txt` and runs its pinned digest. Because of the image check, run `make demo-up` after each commit before `demo-smoke`. In phase 0, `demo-reset` and `demo-seed` only print that there is nothing to do. |
| `test` (prompt lints) | `make test` also runs `test/lint` (Go, no cluster): every prompt key an Agent names exists and every prompt file has an Agent; every collab tool a prompt tells the agent to use is in that Agent's `tools` for the prompt's phase; no demo prompt names `a2a_send` except to forbid it; every demo prompt has the lines every prompt includes; `pr-reviewer.p1.md` has the one-line review rule; each test prompt keeps every rule of the phase before; the proxy config file sets neither `phase` nor `mcp.tools`, and rendered for each phase it parses, with `mcp.tools` following the phase and the loop guard at 4 and 8. |
| `bin/kagent` | `hack/get-kagent.sh`: downloads the kagent CLI v1.0.1 if missing and checks its SHA-256 against the pin in that script on every run; a mismatch stops it (and `demo-up`, which runs it first). `demo-preflight` runs the same check. |

Phase demos use `make demo-up demo-seed PHASE=<n>`, the one command that rebuilds a phase's cluster from nothing. A new phase then runs `make acceptance PHASE=<n-1>` on it, deletes the previous cluster with `make demo-down PHASE=<n-1>`, and moves the port-forwards with `make demo-forward PHASE=<n>`. Rehearse from `make demo-reset`.

### 2.11 Port-forwards and URLs

Port-forwards follow the host convention: systemd user units with `Restart=always`, bound to 127.0.0.1. WSL's localhost forwarding makes them reachable from the Windows browser. The ports are fixed, so they always follow the newest phase cluster: `make demo-forward PHASE=<n>` writes `CLUSTER` and `KUBECONFIG` for `kagent-collab-p<n>` into each instance's env file and restarts the units (owner decision, 2026-11-30). The template unit is `~/.config/systemd/user/kagent-collab-pf@.service`; `make demo-forward` (`hack/demo-forward.sh`) writes it with the absolute path of the `kubectl` on PATH (the ai-sandbox one in `~/.local/bin`; systemd doesn't search the user's PATH) and runs one instance per row; `make demo-down` stops the instances whose env file names its cluster:

```ini
[Unit]
Description=kagent-collab port-forward %i
[Service]
# pf-%i.env sets CLUSTER, KUBECONFIG, NS, SVC and PORTS
EnvironmentFile=%h/.config/kagent-collab/pf-%i.env
ExecStart=<kubectl on PATH, e.g. /home/claude/.local/bin/kubectl> --context kind-${CLUSTER} -n ${NS} port-forward --address 127.0.0.1 svc/${SVC} ${PORTS}
Restart=always
RestartSec=3
[Install]
WantedBy=default.target
```

| Instance | Service | Local URL | What |
| --- | --- | --- | --- |
| `ui` | `kagent/kagent-front` `8082:8080` | http://localhost:8082/ | The kagent UI, as the shared owner identity |
| `collab` | `kagent/kagent-collab` `8090:8090` | http://localhost:8090/ui/ | Our visualizer and demo controls |
| `grafana` | `observability/otel-lgtm` `3000:3000` | http://localhost:3000/grafana/ | Traces, logs, metrics |
| `edge` (optional) | `kagent/kagent-edge` `8088:8080` | http://localhost:8088/agents/kagent/<agent> | External A2A from curl and tests |

Never forward the controller's `:8083` except briefly, for debugging. Forwarding straight to `kagent-ui` bypasses the front and breaks trusted-proxy mode.

### 2.12 Capacity on the laptop

These are estimates from [reviews/infra.md](reviews/infra.md). Phase 5 (objects) replaces them with measured numbers (method in 3.3), which also size the EC2 instance; phase 0 (foundations) records idle memory only:

| Item | Estimate |
| --- | --- |
| Baseline (control plane, kagent, Postgres, Substrate, RustFS) | ~5-6 GiB |
| otel-lgtm, collector, agentgateway, proxy, front | ~2-3 GiB |
| Sessions: kagent quiesces after every turn, so memory tracks concurrent turns; each actor's limit is 1 CPU / 1 GiB (`config.runtimeDefaults`). Scenario C peaks at 2 responders + 6 listeners, plus 2 PR sessions | up to ~10 GiB by the limits; **measured on the kagent harness: +0.42 GiB for 10 concurrent sessions** (Claude harness: +1.44 GiB) |
| **Peak** | **~17-19 GiB** by the estimates; measured so far (phase 0, kagent harness): 6.26 GiB node peak for the full spike stack plus 10 concurrent sessions |

The host has about 17 GiB available alongside other tenants, so don't run scenario C's full fan-out at the same time as another kind cluster. If the node squeezes the host, cap it with `docker update --memory 16g --memory-swap 16g kagent-collab-p5-control-plane`. That is a bare cgroup cap: it should OOM sessions, not etcd, but measure first.

### 2.13 After a WSL or Docker restart

Nothing is expected to survive. Proxy state (queues, channel instances, KV contents, claim-check records, demo caches) is in memory and gone. Start again with `make demo-down demo-up demo-seed`. A demo run never relies on state from before a restart.

### 2.14 Teardown

```bash
make demo-down                     # cluster, kubeconfig file, port-forward units
systemctl --user disable --now 'kagent-collab-pf@*'   # if demo-down was skipped
```

Never remove the kind node image: it is the host's shared ai-sandbox pin.

Never run `kind delete clusters --all` or `docker system prune` on this host. kind clusters and images from other repos live there too.

## 3. EC2 behind an internet-facing ALB (temporary AWS account)

### 3.1 Assumptions and tooling

- **Account:** a fresh, disposable AWS sandbox account that the owner gets for the demo. It is short-lived and deleted afterwards. One operator with an admin role. The AWS CLI v2 runs on the laptop with a profile for that account (`AWS_PROFILE=kagent-demo`).
- **Region:** `us-east-1` unless the sandbox account says otherwise (`region` variable).
- **Tooling: Terraform only.** One module in `deploy/ec2/terraform/` (`main.tf`, `variables.tf`, `outputs.tf`) with the AWS provider. `terraform apply` stands it up and `terraform destroy` removes all of it. The state file stays local in that directory (gitignored); it is thrown away with the account.
- **No login front.** The demo is public for its short life. Anyone with the URL is the shared admin user inside kagent (owner decisions). Access can be restricted later through the `allowed_cidr` variable (default `0.0.0.0/0`) if ever needed.
- **DNS and certificate.** The DNS name and TLS certificate come with the temporary sandbox account and are handled by the owner. Terraform takes the certificate as the `certificate_arn` variable and the host name as `demo_host`.
- **Same recipe as the laptop.** The instance runs the same `make demo-up demo-seed` with `DEMO_ENV=ec2`. The only differences:
  - Three NodePorts reachable from the ALB, through kind `extraPortMappings`.
  - The model key comes from SSM Parameter Store.
  - kind and kubectl are installed by the bootstrap at the laptop's versions, and the node image is the repo's `KIND_NODE_IMAGE` pin.

### 3.2 Network

- VPC `10.42.0.0/16`, with two public subnets: `10.42.0.0/24` and `10.42.1.0/24` in two AZs. An ALB needs two AZs.
- An internet gateway and one public route table.
- **No NAT gateway.** The instance sits in a public subnet with a public IPv4 address for outbound pulls. Its security group admits nothing from the internet (3.5).
- No SSH. Operators use **SSM Session Manager** (`aws ssm start-session`), which needs no inbound port and no key pair.

### 3.3 Instance sizing: decide from memory measured on the laptop in phase 5 (objects)

There is no fixed instance type. `instance_type` is a Terraform variable with no default, chosen from numbers measured on the laptop in phase 5 (objects), the first phase where both full scenarios run (owner decision, 2026-11-30; bead `kc-i4u.7`). Phase 0 (foundations) records only idle memory and the memory during its own e2e run:

1. Bring the phase 5 laptop cluster up with `make demo-up demo-seed PHASE=5`.
2. Start sampling, every 5 s, into a file:

   ```bash
   while sleep 5; do
     date +%T
     docker stats --no-stream --format '{{.Name}} {{.MemUsage}} {{.CPUPerc}}' kagent-collab-p5-control-plane
     free -m | sed -n 2p
   done > /tmp/kagent-collab-capacity.log
   ```

3. While it runs, play both scenario scripts in full: the PR script (repo A, repo B, A again, A three times quickly) and the four-button incident script, back to back.
4. Take the peak node memory and the peak CPU (in cores) from the log.
5. Add headroom: peak memory × 1.5, plus about 2 GiB for the OS and Docker.
6. Pick the smallest x86_64 instance type with at least that memory and at least the peak CPU cores seen (rounded up). Avoid burstable types (`t3`), whose CPU credits run out during scenario C's session restores.
7. Record the numbers and the chosen type in `ai/spikes/capacity.md`.

Inputs measured so far (phase 0, on the kagent harness the demo uses; [spikes/README.md](spikes/README.md)): the full spike stack idles at 5.84 GiB of node memory; 10 concurrent sessions, each running a 40 s `bash` call, add **0.42 GiB** (peak 6.26 GiB), about 0.04 GiB per active session; CPU peaks at about 5.5 cores during session start, then falls under 0.5. The same load on the Claude harness added 1.44 GiB. A re-run on the switched config (`collab-haiku`, `stream: false`, 2026-11-30) gave +0.38 GiB (6.28 → 6.66 GiB) and a 3.8-core CPU peak. These replace the Claude-harness inputs; the full-scenario run above still decides the type.

Other fixed choices:

- Architecture: x86_64, because the kagent, Substrate and harness images are tested there.
- Sandboxing: gVisor (`ateworker-gvisor`, the default `sandboxClass`) runs on ordinary Nitro instances with its systrap platform, with no nested KVM. The microvm class is not used. The phase-0 gVisor spike on WSL2 also de-risks EC2.
- Disk: EBS gp3 100 GiB, encrypted, deleted with the instance. It covers kind images (the `golang-adk` harness image is about 238 MB, half the Claude harness image), RustFS and the registry.

### 3.4 AMI and bootstrap (user-data)

- **AMI:** Ubuntu 26.04 LTS, the same as the laptop, resolved from Canonical's public SSM parameter `/aws/service/canonical/ubuntu/server/26.04/stable/current/amd64/hvm/ebs-gp3/ami-id` (Terraform `data "aws_ssm_parameter"`, variable `ami_parameter`).
- IMDSv2 is required.

The user-data is short and only fetches and runs `deploy/ec2/bootstrap.sh` from the repo, so the logic is versioned and reviewable. The bootstrap, as root:

```bash
#!/bin/bash
set -euo pipefail            # no -x: the key must never reach cloud-init-output.log
# kernel limits for kind (inotify per kind's known issues)
cat >/etc/sysctl.d/90-kind.conf <<'EOT'
fs.inotify.max_user_instances=1024
fs.inotify.max_user_watches=1048576
EOT
sysctl --system
apt-get update
apt-get install -y docker.io make jq git curl unzip openssl
usermod -aG docker ubuntu
systemctl enable --now docker
# pinned tools, same versions as the laptop (kind 0.33.0, kubectl 1.37.3)
curl -fsSLo /usr/local/bin/kind https://kind.sigs.k8s.io/dl/v0.33.0/kind-linux-amd64
curl -fsSLo /usr/local/bin/kubectl https://dl.k8s.io/release/v1.37.3/bin/linux/amd64/kubectl
chmod +x /usr/local/bin/kind /usr/local/bin/kubectl
curl -fsSL https://get.helm.sh/helm-v3.16.4-linux-amd64.tar.gz | tar -xz -C /tmp && install /tmp/linux-amd64/helm /usr/local/bin/helm
curl -fsSLo /tmp/awscli.zip https://awscli.amazonaws.com/awscli-exe-linux-x86_64.zip && unzip -q /tmp/awscli.zip -d /tmp && /tmp/aws/install
# sources
sudo -iu ubuntu git clone --branch "$REPO_REF" "$REPO_URL" /home/ubuntu/kagent-collab
cd /home/ubuntu/kagent-collab
sudo -u ubuntu make -C /home/ubuntu/kagent-collab bin/kagent      # release v1.0.1, SHA-256 checked
# model key: SSM SecureString -> the same file the laptop uses, mode 600
install -d -o ubuntu -m 700 /home/ubuntu/.secrets
( umask 077; aws ssm get-parameter --region "$AWS_REGION" --name "$KEY_PARAM" --with-decryption \
    --query Parameter.Value --output text > /home/ubuntu/.secrets/claude-api-key )
chown ubuntu /home/ubuntu/.secrets/claude-api-key
sudo -iu ubuntu make -C /home/ubuntu/kagent-collab demo-up demo-seed DEMO_ENV=ec2 PHASE=7
```

With `DEMO_ENV=ec2`, `make demo-up` appends `deploy/kind/ec2-ports.yaml` to a temporary copy of `deploy/kind/kind-config.yaml` before `kind create cluster`. It continues the control-plane node entry:

```yaml
    extraPortMappings:
    - {containerPort: 30080, hostPort: 30080, listenAddress: "0.0.0.0"}   # kagent-front (kagent UI)
    - {containerPort: 30090, hostPort: 30090, listenAddress: "0.0.0.0"}   # kagent-collab-public (/ui)
    - {containerPort: 30300, hostPort: 30300, listenAddress: "0.0.0.0"}   # otel-lgtm-grafana
```

The API server stays on 127.0.0.1 (`kind-config.yaml`, `apiServerAddress`). No mapping exists for the controller, the edge gateway or MCP.

`DEMO_ENV=ec2` also applies `deploy/overlays/ec2`:

- **NodePort Services:**
  - `kagent-front-public`: 30080 → `kagent-front:8080`
  - `kagent-collab-public`: 30090 → `kagent-collab:8090`, HTTP only
  - `otel-lgtm-grafana`: 30300 → 3000
- `GF_SERVER_ROOT_URL=https://<demo-host>/grafana/` (from the `demo_host` variable, written to `/etc/kagent-collab/demo-host` by user-data).
- The UI's `grafanaBaseUrl=https://<demo-host>/grafana`.

The bootstrap takes 20 to 30 minutes. Follow it with:

```bash
aws ssm start-session --target <instance-id>
sudo tail -f /var/log/cloud-init-output.log
```

### 3.5 Security groups: what is never exposed

| SG | Inbound | Outbound |
| --- | --- | --- |
| `alb` | TCP 443 and 80 from `allowed_cidr` (default `0.0.0.0/0`: public) | to `host` on 30080, 30090, 30300 |
| `host` | TCP 30080, 30090, 30300 **from the `alb` SG only** | all (image pulls, api.anthropic.com, SSM) |

Never reachable from outside, by construction:

- The controller's `:8083`: no host mapping, ClusterIP only.
- MCP: the ALB returns 403 for `/mcp` and `/mcp/*`, which covers both the kagent UI nginx's `/mcp` and the proxy's. The published NodePort reaches the proxy only through the ALB's `/ui` rule.
- The proxy's `/v1/*` (curl and test API, including `/v1/admin/*`): 403 at the ALB.
- The Kubernetes API: 127.0.0.1 inside the instance.
- SSH: no port 22 and no key pair.

One exposure remains and is accepted: the kagent UI's `/api/` and `/a2a/` reach the controller **as the shared owner identity**, because `kagent-front` injects the token. Anyone with the URL is the admin user. That is acceptable for a public, disposable, short-lived account with a capped model key.

### 3.6 ALB, listeners and target groups

One internet-facing ALB on one hostname, routed by path:

| Priority | Condition | Action |
| --- | --- | --- |
| 10 | path `/mcp`, `/mcp/*`, `/v1/*` | fixed 403 |
| 20 | path `/ui`, `/ui/*` | forward to target group `collab` (port 30090, health check `/healthz`) |
| 30 | path `/grafana`, `/grafana/*` | forward to target group `grafana` (port 30300, health check `/grafana/api/health`) |
| default | anything else | forward to target group `kagent` (port 30080, health check `/healthz` on `kagent-front`) |

- The visualizer backend is the proxy itself. Every browser-facing proxy path is under `/ui/`: the page, `/ui/api/snapshot`, `/ui/api/events` (SSE), `/ui/api/demo/*`, `/ui/api/kv/*` and `/ui/api/objects/*` ([architecture/ui.md](architecture/ui.md)). One rule covers them.
- The ALB idle timeout is 3600 s, because the kagent chat and `/ui/api/events` are long-lived SSE streams. `drop_invalid_header_fields = true`.
- HTTPS on 443 with the owner's `certificate_arn` and policy `ELBSecurityPolicy-TLS13-1-2-2021-06`. Port 80 redirects to 443.

### 3.7 The API key, the stand-up commands and teardown

**The key** goes into SSM Parameter Store as a SecureString, using the AWS-managed `aws/ssm` key, from the laptop file. `file://` makes the CLI read the value from the file, so the key never appears on a command line:

```bash
export AWS_PROFILE=kagent-demo AWS_REGION=us-east-1
aws ssm put-parameter --name /kagent-collab/anthropic-api-key --type SecureString \
  --value "file://$HOME/.secrets/claude-api-key" --overwrite
```

- The instance role may call `ssm:GetParameter` on that one parameter only.
- The key never goes into user-data or Terraform state.
- On the instance the key ends up where it does on the laptop: `~/.secrets/claude-api-key`, then the Secret `kagent-anthropic`.

**Stand-up** (Terraform comes from the ai-sandbox host tooling; don't install it into the repo):

```bash
cd deploy/ec2/terraform
terraform init
terraform apply \
  -var instance_type=<from 3.3> \
  -var certificate_arn=<from the owner> \
  -var demo_host=<from the owner> \
  -var repo_ref=main
terraform output
```

Then open:

- `https://<demo-host>/`: the kagent UI
- `https://<demo-host>/ui/`: our visualizer
- `https://<demo-host>/grafana/`: Grafana

**Teardown.** Run this before the account goes away:

```bash
terraform destroy -var instance_type=<same> -var certificate_arn=<same> -var demo_host=<same>
aws ssm delete-parameter --name /kagent-collab/anthropic-api-key
```

Afterwards, rotate or revoke the Anthropic key if it was exposed.

**What `deploy/ec2/terraform/` contains:**

`variables.tf`:

| Variable | Default | What |
| --- | --- | --- |
| `region` | `us-east-1` | AWS region |
| `instance_type` | none (required) | from the phase-0 measurement (3.3) |
| `certificate_arn` | none (required) | the owner's certificate for `demo_host` |
| `demo_host` | none (required) | the host name viewers use |
| `allowed_cidr` | `0.0.0.0/0` | who may reach the ALB; narrow it only if ever needed |
| `ami_parameter` | `/aws/service/canonical/ubuntu/server/26.04/stable/current/amd64/hvm/ebs-gp3/ami-id` | Ubuntu AMI SSM parameter |
| `repo_url`, `repo_ref` | `https://github.com/lago-morph/kagent-collab.git`, `main` | what the bootstrap clones |
| `key_parameter_name` | `/kagent-collab/anthropic-api-key` | the SSM parameter holding the model key |

`main.tf` resources (all tagged `Name = kagent-collab-demo`):

- `aws_vpc`, `aws_internet_gateway`, two `aws_subnet` (public, two AZs, `map_public_ip_on_launch`), `aws_route_table` with a default route to the gateway, two `aws_route_table_association` (3.2);
- `aws_security_group` `alb` and `host` with the rules in 3.5;
- `aws_iam_role` for EC2 with `AmazonSSMManagedInstanceCore` and an inline policy allowing `ssm:GetParameter` on `key_parameter_name` only; `aws_iam_instance_profile`;
- `data "aws_ssm_parameter"` for the AMI; `aws_instance` with `instance_type`, the `host` SG, the profile, `metadata_options { http_tokens = "required" }`, a 100 GiB encrypted gp3 root volume deleted on termination, and user-data that writes `demo_host` to `/etc/kagent-collab/demo-host`, fetches `deploy/ec2/bootstrap.sh` at `repo_ref` and runs it with `REPO_URL`, `REPO_REF`, `KEY_PARAM` and `AWS_REGION`;
- three `aws_lb_target_group` (`kagent` 30080, `collab` 30090, `grafana` 30300; health checks as in 3.6) and their `aws_lb_target_group_attachment` to the instance;
- `aws_lb` (internet-facing, both subnets, the `alb` SG, `idle_timeout = 3600`, `drop_invalid_header_fields = true`);
- `aws_lb_listener` 443 (HTTPS, `certificate_arn`, default forward to `kagent`) and 80 (redirect to 443);
- three `aws_lb_listener_rule` on 443: priority 10 fixed 403, 20 forward to `collab`, 30 forward to `grafana` (3.6).

`outputs.tf`: `alb_dns_name` (for the owner's DNS record) and `instance_id`.

Before first use, run `terraform fmt -check` and `terraform validate`.

### 3.8 Cost

The instance line depends on the type chosen in 3.3; check it on the AWS pricing page before stand-up. The rest is small: EBS gp3 100 GiB (~$0.27/day), the ALB (~$0.73/day), three public IPv4 addresses (~$0.36/day), data out of a few GB, and free SSM and Session Manager. The Anthropic spend is separate and capped at about $40 by the key. Destroy the stack as soon as the demo window ends.

## 4. Phase-0 checks this file depends on

Phase 0 is foundations and spikes. From the owner's list, plus deployment-specific checks:

- **Node image.** The cluster comes up on the ai-sandbox image (Kubernetes 1.37.0) with kagent's kind config; kubeadm accepts its feature gates and `runtimeConfig` on 1.37, or the rejected ones are dropped and recorded (2.2).
- **Trusted-proxy.** `kagent-front` and the proxy with one token: UI chat works, the sidebar lists proxy-created sessions, and the proxy reaches `/readyz` (2.4). There is no insecure fallback.
- **agentgateway.** Path routing of writer Agents to the proxy (it can't route on the A2A body), the Gateway's Service name, and its tracing: agentgateway spans reach Tempo and parent the controller's spans for a request through `kagent-edge` (2.5; required).
- **Telemetry.** Runtime OTLP through the egress gateway to `collab-collector`, and one coherent trace across proxy-delivered A2A (2.6).
- **RustFS** (moved to phase 5 (objects), bead `kc-i4u.6`). `collab-rustfs-ingress` admits the proxy and `atenet-egress`; a GET presigned against `collab-rustfs.ate-system.svc.cluster.local` downloads from inside a session (measured: it needs the FQDN and the portless Service), and a base64-encoded tarball posted with `wget --post-file` to the proxy's claim URL uploads from inside a session (2.7).
- **gVisor.** It works on WSL2, and a session starts, quiesces and resumes. The same check runs on EC2 at the first stand-up.
- **Harness built-ins and reasoning.** On Harness `kagent-default` with ModelConfig `collab-haiku`: `ask_user` is absent from the model's tools (`disableAskUser`, 2.3), and `generate_content` spans report 0 reasoning tokens (2.9).
- **Capacity.** Phase 0 records idle memory and memory during its e2e run. The peak measurement with the method in 3.3, which updates 2.12 and picks the EC2 instance type, is in phase 5 (objects) (bead `kc-i4u.7`).
