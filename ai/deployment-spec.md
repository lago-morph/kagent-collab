# Deployment spec (v0.3)

Owner: bead kc-5yj.12.3. This file covers two environments that run the same recipe:

1. **The laptop**: the WSL2 ai-sandbox host, for development, phase demos and the owner's review.
2. **EC2 behind an external ALB**: a temporary AWS account, deleted afterwards, for demos to other people.

Neither is secure or production. Nothing has to survive a restart. Component behaviour is in `ai/architecture/`; this file covers only what to install, in what order, with which names.

Open items that affect this file:

- **kc-5yj.12.19 (owner question):** kind node image. The decisions say `kindest/node:v1.35.0`. The host's ai-sandbox pin is `v1.37.0`. This file uses v1.35.0 for now (pending kc-5yj.12.19).
- **kc-5yj.12.20 (owner question):** the login front for EC2.
- **kc-5yj.12.21 (owner question):** the DNS name and TLS certificate for the ALB.
- **kc-5yj.12.14:** a ModelConfig can't set the reasoning level for the Claude harness, so low reasoning is set on the Harness instead.
- **kc-5yj.12.15:** the NetworkPolicy that opens RustFS to the proxy and to the egress gateway.

## 1. Names and layout

Everything we add lives in namespace `kagent`, unless a row says otherwise. These names match the glossary in `ai/architecture/README.md`.

| Thing | Name | Notes |
| --- | --- | --- |
| kind cluster | `kagent-collab-demo` | Named `<repo>-<name>`, as the host's kind skill requires. Its context is `kind-kagent-collab-demo`. |
| kubeconfig | `~/.kube/kagent-collab-demo.yaml` | A file of its own. `~/.kube/config` is never touched. |
| Collab proxy | Deployment and Service `kagent-collab` | Port 8090 `http` serves `/mcp`, `/ui/`, `/v1/*`, `/healthz` and `/readyz`. Port 4317 `otlp-grpc` is the live-view tap. |
| Login front | Deployment and Service `kagent-front` (nginx) | Sits in front of `kagent-ui:8080` and injects the shared owner JWT. |
| Shared owner JWT | Secret `kagent-collab-identity`, key `token` | Read by both `kagent-front` and the proxy (`owner.tokenFile`; see `architecture/identity.md`). |
| Edge gateway | Gateway `kagent-edge` (agentgateway), listener on 8080 | HTTPRoutes `collab-writers` and `kagent-a2a`. |
| MCP wiring | RemoteMCPServer `collab` | |
| Model | ModelConfig `collab-haiku` | Anthropic, `claude-haiku-4-5`. |
| Harness | Harness `collab-claude` | Claude harness, low reasoning. |
| Model key | Secret `kagent-anthropic`, key `ANTHROPIC_API_KEY` | Created by `kagent install`. |
| Object bucket | `kagent-collab` on the bundled RustFS | |
| RustFS credentials | Secret `collab-rustfs-credentials` | Copied from `ate-system/kagent-rustfs-credentials`. |
| RustFS access | NetworkPolicy `collab-rustfs-ingress` (in `ate-system`), EgressPolicy `collab-rustfs` | |
| Seeding | ConfigMap `collab-demo-objects`, Job `collab-demo-seed` | |
| Observability | Namespace `observability`: DaemonSet and Service `collab-collector`, Deployment and Service `otel-lgtm` | |
| Proxy image | `localhost:5001/kagent-collab:<git-sha>` | Pushed to the `kind-registry` that `make create-kind-cluster` starts. |

Proposed repo layout. The implementation creates it; this spec only names it:

```
Makefile                         demo-* targets (section 2.10)
deploy/kind/kagent-cli.yaml      kagent CLI config for `kagent install`
deploy/kind/kagent-values.yaml   kagent chart overrides (auth mode, telemetry)
deploy/kind/kagent-values-insecure.yaml   overlay for the insecure fallback
deploy/kind/atelet-kind.yaml     atelet registry replacement for kind
deploy/kind/ec2-ports.yaml       kind extraPortMappings for EC2
deploy/manifests/observability/  collab-collector, otel-lgtm
deploy/manifests/edge/           Gateway kagent-edge, HTTPRoutes
deploy/manifests/collab/         proxy, kagent-front, RBAC, RemoteMCPServer, NetworkPolicy, EgressPolicy
deploy/manifests/demo/           ModelConfig, Harness, Agents, KVStore/Channel/ObjectStore CRs
deploy/overlays/{laptop,ec2}/    kustomize: ClusterIP (laptop) vs NodePort (ec2)
deploy/ec2/demo-stack.yaml       CloudFormation (section 3)
deploy/ec2/bootstrap.sh          run by user-data on the instance
hack/mint-demo-jwt.sh            writes Secret kagent-collab-identity
.secrets/Claude-API-key          owner-provided, gitignored, never committed
bin/                             repo-local kagent CLI, gitignored
```

Add `.secrets/` and `bin/` to `.gitignore` before the key file appears.

## 2. Laptop (WSL2 ai-sandbox host)

### 2.1 Prerequisites and checks

The owner installs and manages kind, kubectl and Docker through ai-sandbox. Sessions never install them. The rest are checked, not installed.

| Item | Expected | Check |
| --- | --- | --- |
| kind | v0.33.0 | `kind version` |
| Node image | `kindest/node:v1.35.0` (pending kc-5yj.12.19; the host pin is v1.37.0) | `ai-sandbox-kind-image` shows the pin |
| Docker | running, cgroup v2 | `ai-sandbox-docker-status` |
| kubectl, helm | kubectl present (1.37.3 on the host), helm 3.16.4 | `kubectl version --client`, `helm version --short` |
| jq, make, git, openssl | present | `command -v jq make git openssl` |
| inotify | `fs.inotify.max_user_instances` of 512 or more | `sysctl fs.inotify.max_user_instances` (512 today) |
| Memory | about 14 GiB free for the cluster (section 2.12) | `free -h` |
| Existing clusters | no `kagent-collab-demo` owned by another session | `kind get clusters` |
| Ports on 127.0.0.1 | 5001, 8082, 8090, 3000 free | `ss -ltn` |
| Network | ghcr.io, cr.agentgateway.dev, raw.githubusercontent.com, github.com, Docker Hub, api.anthropic.com | first install |
| Model key | `.secrets/Claude-API-key` exists, mode 600 | `test -s .secrets/Claude-API-key` |
| kagent source | a v1.0.1 checkout at `KAGENT_SRC` (default `/home/claude/src/kagent`) | `git -C $KAGENT_SRC describe --tags` prints `v1.0.1` |

Notes:

- kubectl 1.37 against a 1.35 server is two minor versions apart, which is outside the supported ±1 skew. It is usually fine for the commands used here. kc-5yj.12.19 covers it.
- `make demo-preflight` runs every check above and fails with a clear message. It never fixes anything. Pods that fail with "too many open files" mean the inotify limit is too low; tell the owner.

One-time setup. All of it stays inside the repo or `~/src`:

```bash
git clone --branch v1.0.1 --depth 1 https://github.com/kagent-dev/kagent /home/claude/src/kagent
# released kagent CLI v1.0.1 into the repo-local bin/ (no sudo)
USE_SUDO=false KAGENT_INSTALL_DIR="$PWD/bin" bash /home/claude/src/kagent/scripts/get-kagent --version v1.0.1
bin/kagent version
```

If the owner would rather manage the kagent CLI through ai-sandbox, use that instead. The Makefile looks for `bin/kagent` first and then `kagent` on PATH.

### 2.2 Cluster: `make create-kind-cluster`

Run this from the kagent v1.0.1 checkout. Set the cluster name and a private kubeconfig file, so nothing changes the shared `~/.kube/config` or its current context:

```bash
export KUBECONFIG=$HOME/.kube/kagent-collab-demo.yaml
make -C /home/claude/src/kagent create-kind-cluster \
  KIND_CLUSTER_NAME=kagent-collab-demo KIND_IMAGE_VERSION=1.35.0
kubectl --context kind-kagent-collab-demo get nodes
```

What this does, per `scripts/kind/setup-kind.sh` and `setup-metallb.sh`:

- Starts the `kind-registry` container (`registry:2`, `--restart=always`, `127.0.0.1:5001`) if it isn't already running.
- Creates the cluster from `scripts/kind/kind-config.yaml`:
  - one control-plane node, with the API server on 127.0.0.1;
  - feature gates `ClusterTrustBundle`, `ClusterTrustBundleProjection` and `PodCertificateRequest`, which Substrate's pod certificates need.
- Points containerd at the registry, so `localhost:5001/...` resolves to `kind-registry:5000` inside the node.
- Installs MetalLB. We don't use it; it is harmless.

Don't run `make use-kind-cluster`, which merges into `~/.kube/config`. Every command in this file passes `--context kind-kagent-collab-demo`.

### 2.3 kagent v1.0.1: the released `kagent install`

`kagent install` (`go/core/cli/internal/commands/install.go`, `go/core/pkg/install/plan.go`) installs these, in order:

1. the kagent and Substrate CRDs;
2. the Substrate prerequisites, including Secret `ate-system/kagent-rustfs-credentials`;
3. the pod-certificate signer;
4. the bundled Postgres;
5. atelet;
6. Substrate, including RustFS at `rustfs.ate-system.svc:9000` with the `ate-snapshots` bucket;
7. kagent, with the WorkerPool `kagent-default` and the Harnesses `kagent-default`, `codex-default` and `claude-default`.

Verified facts that shape the commands:

- The provider key is read **only from an environment variable**: `ANTHROPIC_API_KEY` for `--provider Anthropic` (`go/core/pkg/env/providers.go`). The install stops if it is empty. The CLI writes the key to a values file on stdin, not to argv (`plan.go`, "A final values file preserves --set precedence without putting the key in argv"). The key ends up in Secret `kagent-anthropic` and in the helm release Secret. That is accepted (the key is capped at about $40).
- Chart overrides come from the **CLI config file**, not from flags: `install.kagent.valuesFiles` and `install.atelet.valuesFiles` (`proto/kagent/config/v1/config.proto`, `InstallConfig`/`ChartConfig`). Paths are resolved relative to the config file. Our files are applied after the CLI's own inline values, so they win, except over the CLI's `--set` values: `providers.default` and the Postgres client certificate.
- Flags: `--provider`, `--profile`, `--skip-database-setup`, `--dry-run`, `--output-dir`, plus the global `--config`. Use `--dry-run --output-dir /tmp/kagent-dryrun` to inspect the rendered helm commands first. It needs no key.
- The CLI loads the kubeconfig through controller-runtime and runs `helm` and `kubectl`, so all three honour `KUBECONFIG`.
- Unlike `make kagent-cli-deploy`, the release install does **not** add the kind registry replacement for atelet (the Makefile's `KIND_SUBSTRATE_HELM_ARGS`). We add it ourselves in `atelet-kind.yaml`, so actor images can come from `localhost:5001`.

`deploy/kind/kagent-cli.yaml`:

```yaml
install:
  defaultModelProvider: Anthropic
  kagent:
    valuesFiles: [kagent-values.yaml]        # add kagent-values-insecure.yaml for the fallback (2.4)
  atelet:
    valuesFiles: [atelet-kind.yaml]
```

`deploy/kind/atelet-kind.yaml` (from `substrate/charts/substrate-atelet/values.yaml` `atelet.extraArgs`):

```yaml
atelet:
  extraArgs:
  - --localhost-registry-replacement=kind-registry:5000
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
      traces:  { endpoint: http://collab-collector.observability.svc:4317, protocol: grpc }
      metrics: { endpoint: http://collab-collector.observability.svc:4317, protocol: grpc }
      captureContent: true
      maxCaptureBytes: 16384
```

Install. The key goes from the file into the environment of one process, never onto a command line. `$(<file)` is a bash builtin, so no `cat` process appears in `ps`:

```bash
export KUBECONFIG=$HOME/.kube/kagent-collab-demo.yaml
ANTHROPIC_API_KEY="$(<.secrets/Claude-API-key)" \
  bin/kagent --config deploy/kind/kagent-cli.yaml install --provider Anthropic
kubectl --context kind-kagent-collab-demo -n kagent get harness,workerpool,modelconfig
```

- Re-running the same command is an idempotent upgrade: every step is `helm upgrade --install`, and existing keys and secrets are preserved.
- Expect 10 to 20 minutes on a cold cache, mostly image pulls. Record the time in phase 0.
- The telemetry endpoints point at `collab-collector`, which section 2.6 installs. Until it exists, exports fail quietly and are retried; kagent doesn't stop.

### 2.4 Auth mode: trusted-proxy first, insecure as the fallback

**Trusted-proxy.** The controller takes the user from `Authorization: Bearer <JWT>`, reading the `sub` claim **without checking the signature** (`go/core/internal/httpserver/auth/proxy_authn.go`). It checks `exp` only when the claim is present.

- So the laptop needs no identity provider. `kagent-front` injects one fixed token on every UI request.
- The proxy sends the same token, so the sessions it creates belong to the UI's user. See `architecture/identity.md`, "Owner credentials".

Mint the token and store it once per cluster (`hack/mint-demo-jwt.sh`):

```bash
b64url() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }
h=$(printf '{"alg":"HS256","typ":"JWT"}' | b64url)
p=$(printf '{"iss":"kagent-collab-demo","sub":"admin@kagent.dev","email":"admin@kagent.dev","name":"Demo admin"}' | b64url)
s=$(printf '%s.%s' "$h" "$p" | openssl dgst -sha256 -hmac "$(openssl rand -hex 32)" -binary | b64url)
printf '%s.%s.%s' "$h" "$p" "$s" | kubectl --context kind-kagent-collab-demo -n kagent \
  create secret generic kagent-collab-identity --from-file=token=/dev/stdin \
  --dry-run=client -o yaml | kubectl --context kind-kagent-collab-demo apply -f -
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

The kagent UI's nginx always forwards `Authorization` to the controller on `/api/`, `/a2a/` and `/mcp` (`helm/kagent/values.yaml`, `ui.additionalForwardedHeaders`). The UI's `/oauth2/userinfo` lookup gets `index.html` back, which the UI treats as "unsecured": no user is shown and no redirect happens (`docs/architecture/oidc-proxy-authentication.md`). The phase-0 spike "trusted-proxy works with the UI and the proxy" checks that chat, the session sidebar and proxy-created sessions all work this way.

**Fallback to insecure.** Use it if the spike fails. Three changes, and nothing else moves:

1. `deploy/kind/kagent-values-insecure.yaml` contains only `config: {server: {auth: {mode: insecure}}}`. List it after `kagent-values.yaml` in `kagent-cli.yaml`, then re-run the install command from 2.3.
2. Set the proxy config `owner.mode: insecure`. The proxy then sends `X-User-Id: admin@kagent.dev`, which is what the UI resolves to in insecure mode (`authn.go`).
3. Leave `kagent-front` as it is. In insecure mode the controller ignores `Authorization`, so the front works unchanged.

`make demo-up AUTH_MODE=insecure` does all three. If the modes don't match, the proxy stays not-ready and logs "owner.mode does not match controller auth mode" (`identity.md`).

### 2.5 agentgateway and routes

agentgateway is the product, a Gateway API controller (v1.7.0; Substrate's egress also runs `cr.agentgateway.dev/agentgateway:v1.7.0`). It fronts every external A2A request.

```bash
kubectl --context kind-kagent-collab-demo apply --server-side \
  -f https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.6.3/standard-install.yaml
helm --kube-context kind-kagent-collab-demo upgrade -i --create-namespace -n agentgateway-system \
  --version v1.7.0 agentgateway-crds oci://cr.agentgateway.dev/charts/agentgateway-crds
helm --kube-context kind-kagent-collab-demo upgrade -i -n agentgateway-system \
  --version v1.7.0 agentgateway oci://cr.agentgateway.dev/charts/agentgateway
kubectl --context kind-kagent-collab-demo get gatewayclass agentgateway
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
- This is the decisions' **fallback** routing: all writer-agent traffic goes to the proxy, which passes requests that carry a session straight through to the controller.
- The **ideal** routing splits on whether the A2A body carries a `contextId`: with one, to the controller; without, to the proxy. That is the phase-0 spike "agentgateway routing on the A2A session field". If it works, `collab-writers` gets a second rule with that match, and the writer prefixes for session requests move to `kagent-a2a`. kc-5yj.12.11 and kc-5yj.12.12 cover the queueing side.
- agentgateway names the Service it creates for a Gateway after the Gateway. Confirm the name (expected `kagent-edge.kagent.svc:8080`) in phase 0. The visualizer's "external" calls use this URL.
- Configure agentgateway's tracing to export to `collab-collector:4317` and propagate `traceparent` (spike S-OBS-1 in `architecture/observability.md`).
- The edge is never published outside the cluster, on either environment. Only in-cluster callers (the visualizer, tests) and `kubectl port-forward` reach it.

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
  - Exports to `otel-lgtm:4317`, and to the proxy's live-view tap at `kagent-collab.kagent.svc:4317`.
- **Producers**: the controller and the runtimes (`kagent-values.yaml`, 2.3), the proxy (its config, `architecture/observability.md`) and agentgateway (2.5) all send OTLP to `collab-collector.observability.svc:4317`.
  - The endpoint must be a DNS name.
  - The kagent compiler adds a runtime's OTLP endpoint to that runtime's egress destinations (`docs/architecture/telemetry.md`, "Enabling export"), so sessions reach the collector through the Substrate egress gateway.
  - The phase-0 spike "trace continuity" confirms this path works.

Apply the observability stack **before** `kagent install` in `make demo-up`, so the first controller start already exports.

### 2.7 RustFS bucket and credentials for the proxy

RustFS (`rustfs.ate-system.svc:9000`, path-style, region `us-east-1`) comes with Substrate.

- Its credentials, `rustfsadmin`/`rustfsadmin` by default, are in Secret `ate-system/kagent-rustfs-credentials` with keys `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` (`go/core/pkg/install/substrate_values.go`, `substrate_init.go`).
- Substrate's NetworkPolicies deny all ingress in `ate-system`. RustFS admits only `ate-api-server`, `atelet` and its bucket-init Job (`substrate/charts/substrate/templates/rustfs.yaml`, `ate-system-networkpolicies.yaml`).
- kind v0.33's kindnet enforces NetworkPolicy.

Steps (in `make demo-up`; the bucket itself is created by `make demo-seed`):

1. Copy the credentials into `kagent` without printing them:

   ```bash
   kubectl --context kind-kagent-collab-demo -n ate-system get secret kagent-rustfs-credentials -o json \
     | jq '{apiVersion, kind, type, data, metadata: {name: "collab-rustfs-credentials", namespace: "kagent"}}' \
     | kubectl --context kind-kagent-collab-demo apply -f -
   ```

   These are RustFS root credentials. That is acceptable for a throwaway demo; they never reach a session.
2. Apply NetworkPolicy `collab-rustfs-ingress` in `ate-system` (pending kc-5yj.12.15). It admits, on TCP 9000, pods labelled `app=atenet-egress` (presigned downloads from sessions) and pods in `kagent` labelled `collab.kagent.dev/rustfs-client: "true"` (the proxy and the seed Job). The full YAML is in `architecture/object-store.md`. NetworkPolicies are additive, so Substrate's chart is not edited.
3. Apply EgressPolicy `collab-rustfs` in `kagent` with origin `http://rustfs.ate-system.svc:9000` and no authentication block. Only Agents that fetch objects reference it (`pr-reviewer`, from phase 5). The signed host must be exactly `rustfs.ate-system.svc:9000` everywhere.
4. `make demo-seed` (2.10) creates bucket `kagent-collab` if it is missing and uploads the demo objects.

If the phase-0 presign spike fails, `object-store.md` has the fallback: the proxy serves the bytes itself. Steps 2 and 3 then reduce to admitting the proxy alone.

### 2.8 The proxy: Deployment, Service, RBAC, RemoteMCPServer

Image: a multi-stage `docker build`, which needs no host Go or buildx (the host has no buildx), pushed to the kind registry with an immutable tag:

```bash
tag=$(git rev-parse --short HEAD)
docker build -t localhost:5001/kagent-collab:$tag .
docker push localhost:5001/kagent-collab:$tag
```

**Deployment `kagent-collab`:**

- 1 replica, strategy `Recreate`. All state is in memory (queues, channel instances, KV contents, the claim-check record); a second replica would split it.
- ServiceAccount `kagent-collab`.
- Pod labels `app: kagent-collab` and `collab.kagent.dev/rustfs-client: "true"`.
- Container ports `http` 8090 and `otlp-grpc` 4317.
- Env from Secret `collab-rustfs-credentials`.
- Volumes:
  - ConfigMap `kagent-collab`, mounted at `/etc/collab/config.yaml`. This holds the proxy config: controller address `kagent-controller.kagent:8083`, `owner.{mode,tokenFile,user}`, policy modes, loop-guard limits and KV seeds. The keys are defined in the architecture files.
  - Secret `kagent-collab-identity`, mounted at `/etc/collab/identity/` (`owner.tokenFile: /etc/collab/identity/token`).
  - Projected volume `substrate-servicedns`, copied verbatim from the controller Deployment (`helm/kagent/templates/controller-deployment.yaml`). Its source is `clusterTrustBundle` with signer `servicedns.podcert.ate.dev/identity`, label `podcert.ate.dev/canarying: live`, path `trust-bundle.pem`, mounted at `/run/substrate-servicedns/`. It gives the proxy TLS trust for `idp.ate-system.svc`, where the actor-JWT JWKS lives.
- Probes: liveness `GET /healthz`, readiness `GET /readyz` (`identity.md` defines when readiness turns true).
- Resources: requests 100m CPU / 128 MiB; limits 1 CPU / 512 MiB.

**Service `kagent-collab`:** ClusterIP on the laptop, ports 8090 `http` and 4317 `otlp-grpc`. On EC2, a second Service `kagent-collab-public` (NodePort 30090 → 8090) exposes HTTP only; see 3.6.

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
  url: http://kagent-collab.kagent.svc:8090/mcp
  timeout: 30s
  actorJwt:
    audiences: [kagent-collab, kagent-agent-info]
    expirationSeconds: 900
```

`kagent-agent-info` is the audience that `AgentIdentityService/ResolveAgentIdentity` needs (owner decisions, identity facts). The egress gateway injects the actor JWT, so its value never enters the runtime (`go/api/v1alpha3/actor_jwt_types.go`).

Network path checklist (all verified in phase 0):

- session → egress gateway → `kagent-collab:8090/mcp`;
- proxy → `kagent-controller:8083` (h2c gRPC and A2A HTTP);
- proxy → `idp.ate-system.svc:443` (allowed by Substrate's `ate-idp-server` policy, which admits any source);
- proxy → `rustfs.ate-system.svc:9000` (`collab-rustfs-ingress`);
- proxy → Kubernetes API;
- `collab-collector` → `kagent-collab:4317`.

The `kagent` namespace has no NetworkPolicies of its own.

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
---
apiVersion: api.kagent.dev/v1alpha3
kind: Harness
metadata: {name: collab-claude, namespace: kagent}
spec:
  claude: {}
  env:
  - {name: MAX_THINKING_TOKENS, value: "1024"}   # low reasoning (pending kc-5yj.12.14; variable verified in phase 0)
  substrate:
    workerPoolRef: {name: kagent-default}
    snapshotPolicy: {location: s3://ate-snapshots/kagent/}
```

Why low reasoning lives on the Harness:

- The kagent Claude compiler rejects every Anthropic ModelConfig option except `baseUrl` (`go/core/internal/translator/claude/compiler.go`), and passes only `--model` to Claude Code.
- So the ModelConfig carries the model and the key, and the Harness carries the reasoning level. Each is a one-line change.
- `MAX_THINKING_TOKENS` is not one of the environment variables the harness owns (`go/harness/claude/config/config.go`, `OwnsEnvironment`), so it is allowed.

Demo Agents. All use `harnessRef: {name: collab-claude}` and `spec.template.inline.modelConfig: {name: collab-haiku}`. Tools are under `spec.template.inline.tools` as `mcp: {server: {kind: RemoteMCPServer, name: collab}, tools: [...]}`.

| Agent | Scenario | Phase | Extra |
| --- | --- | --- | --- |
| `pr-reviewer` | A | 1 | `egressPolicyRefs: [collab-rustfs]` from phase 5 |
| `platform-incident-responder` | C, writer | 3 | |
| `edge-incident-responder` | C, writer | 3 | |
| `kubernetes-specialist`, `infrastructure-specialist`, `security-specialist` | C, listeners in both channels (separate sessions per channel) | 3 | |
| `echo-a`, `echo-b` | phase-0 spikes only | 0 | |

`architecture/agents-and-harness.md` fixes the final names. Apply the CRs (`Channel`, `KVStore`, `ObjectStore`) for the current phase together with the Agents.

### 2.10 Make targets

The Makefile lives at the repo root. Each target is idempotent and passes `--context kind-$(CLUSTER)` and `KUBECONFIG=$(KUBECONFIG_FILE)` everywhere.

Variables:

- `CLUSTER=kagent-collab-demo`
- `KAGENT_SRC=/home/claude/src/kagent`
- `KUBECONFIG_FILE=$(HOME)/.kube/kagent-collab-demo.yaml`
- `DEMO_ENV=laptop|ec2`
- `AUTH_MODE=trusted-proxy|insecure`
- `PHASE=0..7`, which selects which demo manifests are applied

| Target | Does |
| --- | --- |
| `demo-preflight` | The checks in 2.1. |
| `demo-up` | `demo-preflight`, then: (1) `make -C $(KAGENT_SRC) create-kind-cluster` (skipped if the cluster exists); (2) observability (2.6); (3) `kagent install` with the key from `.secrets/Claude-API-key` (2.3, 2.4); (4) Gateway API CRDs, agentgateway, `kagent-edge` and its routes (2.5); (5) the RustFS secret copy, NetworkPolicy and EgressPolicy (2.7); (6) the owner JWT Secret if missing, `kagent-front`, the collab CRDs, RBAC, ConfigMap, proxy image build and push, the proxy Deployment and RemoteMCPServer (2.8); (7) ModelConfig, Harness, Agents and CRs for `PHASE` (2.9); (8) wait for every Deployment to be Available and for the proxy's `/readyz`. Re-running after a failure or a restart converges. |
| `demo-seed` | The steps in `architecture/object-store.md`, "make demo-seed": tar each `demo/objects/<store>/<object>/` reproducibly; put the tarballs into ConfigMap `collab-demo-objects`; run Job `collab-demo-seed` (aws-cli image, label `collab.kagent.dev/rustfs-client: "true"`), which creates bucket `kagent-collab` if missing and uploads to `s3://kagent-collab/objectstores/<ns>/<store>/<object>.tar.gz` with `--metadata sha256=<hex>`; apply the `ObjectStore`/`KVStore` manifests; render the KV seed entries into the proxy ConfigMap. Before phase 5 it seeds KV only. |
| `demo-reset` | Clears demo state but keeps the cluster and the objects. It calls `POST /v1/admin/kv/{ns}/{name}/clear` for each KVStore (a clear re-applies the seeds; `kv-store.md`) and `POST /ui/api/demo/forget-sessions` (the visualizer's repo → session and responder caches). Both go over a short-lived port-forward to `kagent-collab:8090`. Live sessions are left to kagent's normal expiry. For a fully clean state, `kubectl rollout restart deploy/kagent-collab` drops every in-memory queue and channel instance. Target: under a minute. |
| `demo-down` | `kind delete cluster --name kagent-collab-demo`, then deletes `KUBECONFIG_FILE` and stops the port-forward units. Leaves `kind-registry` and images alone, because other kind users on the host may share them. |
| `demo-forward` | Installs and starts the port-forward units (2.11). |
| `demo-status` | Pods that are not Ready, proxy `/readyz`, the URLs. |

Phase demos use `make demo-up PHASE=<n> && make demo-seed`. Rehearse from `make demo-reset`.

### 2.11 Port-forwards and URLs

Port-forwards follow the host convention: systemd user units with `Restart=always`, bound to 127.0.0.1. WSL's localhost forwarding makes them reachable from the Windows browser. The template unit is `~/.config/systemd/user/kagent-collab-pf@.service`; `make demo-forward` installs it and runs one instance per row:

```ini
[Unit]
Description=kagent-collab port-forward %i
[Service]
Environment=KUBECONFIG=%h/.kube/kagent-collab-demo.yaml
EnvironmentFile=%h/.config/kagent-collab/pf-%i.env
ExecStart=/usr/bin/kubectl --context kind-kagent-collab-demo -n ${NS} port-forward --address 127.0.0.1 svc/${SVC} ${PORTS}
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

These are estimates from `ai/reviews/infra.md`, to be measured in phase 0:

| Item | Estimate |
| --- | --- |
| Baseline (control plane, kagent, Postgres, Substrate, RustFS) | ~5-6 GiB |
| otel-lgtm, collector, agentgateway, proxy, front | ~2-3 GiB |
| Sessions: kagent quiesces after every turn, so memory tracks concurrent turns; each actor's limit is 1 CPU / 1 GiB (`config.runtimeDefaults`). Scenario C peaks at 2 responders + 6 listeners, plus 2 PR sessions | up to ~10 GiB |
| **Peak** | **~17-19 GiB** |

The host has about 17 GiB available alongside other tenants, so don't run scenario C's full fan-out at the same time as another kind cluster. If the node squeezes the host, cap it with `docker update --memory 16g --memory-swap 16g kagent-collab-demo-control-plane`. That is a bare cgroup cap: it should OOM sessions, not etcd, but measure first.

### 2.13 What survives a WSL restart

A host sleep, `wsl --shutdown`, a Windows update or a Docker restart:

| Survives | Lost |
| --- | --- |
| The `kind-registry` container (`--restart=always`) and its images. | Everything in the proxy's memory: per-session queues, channel instances, KV contents (re-seeded from the ConfigMap at start), the claim-check record, the visualizer caches. |
| The kind node container, which normally comes back under its restart policy, and with it the cluster, Agents, CRs and Secrets. | Running turns: those sessions resume from their last snapshot. |
| Postgres, so kagent sessions and history. RustFS, so snapshots and our objects. Both are on local-path PVCs in the node's `/var`. | otel-lgtm data (emptyDir). |
| The port-forward units, which restart themselves once the API answers. | Port-forwards started by hand. |

This is not guaranteed and doesn't need to be.

Recovery:

1. Wait for the clock to resync. WSL skew after a sleep breaks JWT time checks until it does.
2. Run `make demo-up` (idempotent).
3. If the cluster doesn't come back, run `make demo-down demo-up demo-seed`.

Phase 0 records one `wsl --shutdown` recovery and how long it takes.

### 2.14 Teardown

```bash
make demo-down                     # cluster, kubeconfig file, port-forward units
systemctl --user disable --now 'kagent-collab-pf@*'   # if demo-down was skipped
```

These are only for when the owner says nobody else on the host uses them:

- `docker rm -f kind-registry`
- `docker image rm kindest/node:v1.35.0`

Never run `kind delete clusters --all` or `docker system prune` on this host. kind clusters and images from other repos live there too.

## 3. EC2 behind an internet-facing ALB (temporary AWS account)

### 3.1 Assumptions and tooling choice

- **Account:** a fresh AWS account that the owner creates for the demo and closes afterwards. One operator with an admin role. The AWS CLI v2 runs on the laptop (`aws --version` shows 2.42 there) with a profile for that account (`AWS_PROFILE=kagent-demo`).
- **Region:** `us-east-1`. It has the broadest instance availability and the reference prices used in 3.9. Any region with `m7i` works.
- **Tooling: one CloudFormation template plus the AWS CLI.** Recommended over Terraform and over raw CLI calls:
  - Nothing new to install on the host (Terraform would come through ai-sandbox).
  - No state file to keep or lose.
  - The whole environment is one stack, so `aws cloudformation delete-stack` is the teardown and the console shows anything left over.
  - Raw CLI calls would need a dozen IDs threaded between commands, and a hand-written teardown in reverse order.
- **Same recipe as the laptop.** The instance runs the same `make demo-up` with `DEMO_ENV=ec2`. The only differences:
  - Three NodePorts reachable from the ALB, through kind `extraPortMappings`.
  - The model key comes from SSM Parameter Store.
  - A login gate in front of the ALB (open item, 3.7).

### 3.2 Network

- VPC `10.42.0.0/16`, with two public subnets: `10.42.0.0/24` and `10.42.1.0/24` in two AZs. An ALB needs two AZs.
- An internet gateway and one public route table.
- **No NAT gateway** (it saves about $33/month). The instance sits in the public subnet with a public IPv4 address for outbound pulls. Its security group admits nothing from the internet (3.5).
- No SSH. Operators use **SSM Session Manager** (`aws ssm start-session`), which needs no inbound port and no key pair.

### 3.3 Instance type and sizing

**`m7i.2xlarge`: 8 vCPU, 32 GiB, EBS gp3 100 GiB.**

Memory:

- The laptop budget (2.12) peaks at about 17-19 GiB for one kind cluster with otel-lgtm and about 10 concurrent Haiku sessions: 2 responders + 6 channel listeners + 2 PR sessions, each actor limited to 1 GiB.
- Add Docker, containerd, page cache for image layers and RustFS snapshots, and gVisor's per-sandbox overhead, and 32 GiB leaves about 35% headroom.
- 16 GiB would run out at scenario C's fan-out.

CPU:

- Each Claude-harness turn is mostly waiting on the model, but session restores (golden snapshot → gVisor sandbox) and Node.js start-up are bursty, and scenario C restores up to 8 sessions at once.
- 8 vCPU absorbs that without the throttling a burstable `t3`/`t4g` would hit once its credits run out.
- `r7i.xlarge` (4 vCPU / 32 GiB, about 35% cheaper) is the fallback if the cost matters more than fan-out latency.

Architecture: x86_64, because the kagent, Substrate and harness images are tested there.

Sandboxing:

- gVisor (`ateworker-gvisor`, the default `sandboxClass`) runs on ordinary Nitro instances with its systrap platform, with no nested KVM.
- The microvm class is not used.
- The phase-0 gVisor spike on WSL2 also de-risks EC2.

Disk: 100 GiB covers kind images (harness images are large), RustFS and the registry. The volume is encrypted and deleted with the instance.

### 3.4 AMI and bootstrap (user-data)

- **AMI:** Ubuntu 26.04 LTS, the same as the laptop, resolved at deploy time from Canonical's public SSM parameter `/aws/service/canonical/ubuntu/server/26.04/stable/current/amd64/hvm/ebs-gp3/ami-id`.
- Check it before deploying:

  ```bash
  aws ssm get-parameters --names /aws/service/canonical/ubuntu/server/26.04/stable/current/amd64/hvm/ebs-gp3/ami-id
  ```

- If 26.04 isn't published under that path, pass the `24.04` path as `AmiParameter`.
- IMDSv2 is required.

The user-data is short and only fetches and runs `deploy/ec2/bootstrap.sh` from the repo, so the logic is versioned and reviewable. The bootstrap, as root:

```bash
#!/bin/bash
set -euo pipefail            # no -x: the key must never reach cloud-init-output.log
# kernel limits for kind (inotify per kind's known issues)
cat >/etc/sysctl.d/90-kind.conf <<'EOF'
fs.inotify.max_user_instances=1024
fs.inotify.max_user_watches=1048576
EOF
sysctl --system
apt-get update
apt-get install -y docker.io make jq git curl unzip openssl
usermod -aG docker ubuntu
systemctl enable --now docker
# pinned tools, same versions as the laptop recipe
curl -fsSLo /usr/local/bin/kind https://kind.sigs.k8s.io/dl/v0.33.0/kind-linux-amd64
curl -fsSLo /usr/local/bin/kubectl https://dl.k8s.io/release/v1.35.5/bin/linux/amd64/kubectl
chmod +x /usr/local/bin/kind /usr/local/bin/kubectl
curl -fsSL https://get.helm.sh/helm-v3.16.4-linux-amd64.tar.gz | tar -xz -C /tmp && install /tmp/linux-amd64/helm /usr/local/bin/helm
curl -fsSLo /tmp/awscli.zip https://awscli.amazonaws.com/awscli-exe-linux-x86_64.zip && unzip -q /tmp/awscli.zip -d /tmp && /tmp/aws/install
# sources
sudo -iu ubuntu git clone --branch v1.0.1 --depth 1 https://github.com/kagent-dev/kagent /home/ubuntu/kagent
sudo -iu ubuntu git clone --branch "$REPO_REF" "$REPO_URL" /home/ubuntu/kagent-collab
cd /home/ubuntu/kagent-collab
sudo -u ubuntu env USE_SUDO=false KAGENT_INSTALL_DIR=/home/ubuntu/kagent-collab/bin bash /home/ubuntu/kagent/scripts/get-kagent --version v1.0.1
# kind node port mappings for the ALB (same append technique setup-kind.sh uses for microvm)
cat deploy/kind/ec2-ports.yaml >> /home/ubuntu/kagent/scripts/kind/kind-config.yaml
# model key: SSM SecureString -> the same file the laptop uses, mode 600
install -d -o ubuntu -m 700 .secrets
( umask 077; aws ssm get-parameter --region "$AWS_REGION" --name "$KEY_PARAM" --with-decryption \
    --query Parameter.Value --output text > .secrets/Claude-API-key )
chown ubuntu .secrets/Claude-API-key
sudo -iu ubuntu make -C /home/ubuntu/kagent-collab demo-up demo-seed DEMO_ENV=ec2 KAGENT_SRC=/home/ubuntu/kagent
```

`deploy/kind/ec2-ports.yaml` continues the control-plane node entry in `kind-config.yaml`:

```yaml
    extraPortMappings:
    - {containerPort: 30080, hostPort: 30080, listenAddress: "0.0.0.0"}   # kagent-front (kagent UI)
    - {containerPort: 30090, hostPort: 30090, listenAddress: "0.0.0.0"}   # kagent-collab-public (/ui)
    - {containerPort: 30300, hostPort: 30300, listenAddress: "0.0.0.0"}   # otel-lgtm-grafana
```

The API server stays on 127.0.0.1 (`kind-config.yaml`, `apiServerAddress`). No mapping exists for the controller, the edge gateway or MCP.

`DEMO_ENV=ec2` applies `deploy/overlays/ec2`:

- **NodePort Services:**
  - `kagent-front-public`: 30080 → `kagent-front:8080`
  - `kagent-collab-public`: 30090 → `kagent-collab:8090`, HTTP only, not 4317
  - `otel-lgtm-grafana`: 30300 → 3000
- `GF_SERVER_ROOT_URL=https://<demo-host>/grafana/` (from the `DemoHost` stack parameter, written to `/etc/kagent-collab/demo-host` by user-data).
- The UI's `grafanaBaseUrl=https://<demo-host>/grafana`.

The bootstrap takes 20 to 30 minutes. Follow it with:

```bash
aws ssm start-session --target <instance-id>
sudo tail -f /var/log/cloud-init-output.log
```

### 3.5 Security groups: what is never exposed

| SG | Inbound | Outbound |
| --- | --- | --- |
| `AlbSg` | TCP 443 and 80 from `AllowedCidr` only (the presenter's and viewers' IPs; 3.7) | to `HostSg` on 30080, 30090, 30300 |
| `HostSg` | TCP 30080, 30090, 30300 **from `AlbSg` only** | all (image pulls, api.anthropic.com, SSM) |

Never reachable from outside, by construction:

- The controller's `:8083`: no host mapping, ClusterIP only.
- MCP: the ALB returns 403 for `/mcp` and `/mcp/*`, which covers both the kagent UI nginx's `/mcp` and the proxy's. The proxy's MCP port is not published at all; the published NodePort reaches the proxy only through the ALB's `/ui` rule.
- The Kubernetes API: 127.0.0.1 inside the instance.
- SSH: no port 22 and no key pair.

The proxy's `/v1/*` (curl and test API, including `/v1/admin/*`) also gets a 403 rule.

One exposure remains and is accepted: the kagent UI's `/api/` and `/a2a/` reach the controller **as the shared owner identity**, because `kagent-front` injects the token. Anyone past the gate is the admin user. That is why the gate (3.7) matters.

### 3.6 ALB, listeners, target groups and HTTPS

One internet-facing ALB on one hostname, routed by path:

| Priority | Condition | Action |
| --- | --- | --- |
| 10 | path `/mcp`, `/mcp/*`, `/v1/*` | fixed 403 |
| 20 | path `/ui`, `/ui/*` | forward to `TgCollab` (port 30090, health check `/healthz`) |
| 30 | path `/grafana`, `/grafana/*` | forward to `TgGrafana` (port 30300, health check `/grafana/api/health`) |
| default | anything else | forward to `TgKagent` (port 30080, health check `/healthz` on `kagent-front`) |

- Every browser-facing proxy path is under `/ui/`: the page, `/ui/api/snapshot`, `/ui/api/events` (SSE), `/ui/api/demo/*`, `/ui/api/kv/*` and `/ui/api/objects/loaded` (`architecture/ui.md`). One rule covers them.
- The ALB idle timeout is set to 3600 s, because the kagent chat and `/ui/api/events` are long-lived SSE streams. `routing.http.drop_invalid_header_fields.enabled=true`.
- Port 80 redirects to 443.

HTTPS in a throwaway account (pending kc-5yj.12.21). The template takes a `CertificateArn` parameter, so either of these works:

- **(a) Recommended, if the owner has a domain:** delegate a subdomain (for example `kagent-demo.<owner-domain>`) to a Route 53 hosted zone in the account. Then request a free ACM certificate with DNS validation and add an alias record to the ALB:

  ```bash
  aws route53 create-hosted-zone --name kagent-demo.example.org --caller-reference $(date +%s)
  # add the 4 NS records at the parent domain, then:
  aws acm request-certificate --domain-name kagent-demo.example.org --validation-method DNS
  aws acm describe-certificate --certificate-arn <arn> --query 'Certificate.DomainValidationOptions[0].ResourceRecord'
  # create that CNAME in the hosted zone; wait for ISSUED
  ```

- **(b) No domain:** import a self-signed certificate. Browsers warn once per viewer. The ALB's own DNS name is the demo host:

  ```bash
  openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=kagent-demo" \
    -keyout /tmp/demo.key -out /tmp/demo.crt
  aws acm import-certificate --certificate fileb:///tmp/demo.crt --private-key fileb:///tmp/demo.key
  rm /tmp/demo.key
  ```

HTTP-only is ruled out, because the recommended login front (ALB Cognito authentication) requires HTTPS.

### 3.7 Login front: open item (kc-5yj.12.20)

The owner hasn't decided. Everyone shares one kagent identity (owner decisions), so the front decides only **who may reach the demo**, not who they are inside kagent. `kagent-front` always injects the shared owner JWT behind it.

| Option | Notes |
| --- | --- |
| (a) ALB `authenticate-cognito` action, with a Cognito user pool in the throwaway account. The admin creates the users; no self sign-up. | The recommended add-on. No cluster changes. Needs HTTPS. Free at this scale. Deleted with the stack. |
| (b) The kagent chart's oauth2-proxy with Dex static users | More moving parts inside the cluster, and redirect URLs tied to the hostname. |
| (c) nginx basic auth in `kagent-front`, with one shared password | Simple, but a shared secret has to be passed around. |
| (d) Security-group allow-list (`AllowedCidr`) only | Already in the template. |

Until the owner decides, the stack uses **(d)**: `AllowedCidr` is the presenter's `/32` for the first stand-up and the rehearsal. Before anyone else gets in, add (a) (pending kc-5yj.12.20): one extra resource set (`AWS::Cognito::UserPool`, client and domain) plus an `authenticate-cognito` action ahead of each forward rule.

### 3.8 The API key, the stand-up commands and teardown

**The key** goes into SSM Parameter Store as a SecureString, using the AWS-managed `aws/ssm` key, from the laptop file. `file://` makes the CLI read the value from the file, so the key never appears on a command line:

```bash
export AWS_PROFILE=kagent-demo AWS_REGION=us-east-1
aws ssm put-parameter --name /kagent-collab/anthropic-api-key --type SecureString \
  --value file://.secrets/Claude-API-key --overwrite
```

- The instance role may call `ssm:GetParameter` on that one parameter only.
- The key never goes into user-data, which `describe-instance-attribute` shows to anyone with EC2 read access.
- On the instance the key ends up where it does on the laptop: `.secrets/Claude-API-key`, then the Secret `kagent-anthropic`.

**Stand-up:**

```bash
aws cloudformation deploy --stack-name kagent-collab-demo \
  --template-file deploy/ec2/demo-stack.yaml --capabilities CAPABILITY_IAM \
  --parameter-overrides AllowedCidr=$(curl -fsS https://checkip.amazonaws.com)/32 \
    CertificateArn=<acm-arn> DemoHost=<kagent-demo.example.org or the ALB name after first deploy> \
    RepoRef=main
aws cloudformation describe-stacks --stack-name kagent-collab-demo --query 'Stacks[0].Outputs'
```

With option (b), the ALB's name is known only after the first deploy. Deploy once, then run the same command again with `DemoHost=<AlbDnsName>`. The bootstrap reads the value at run time, so `make demo-up DEMO_ENV=ec2` on the instance picks up the change.

Then open:

- `https://<demo-host>/`: the kagent UI
- `https://<demo-host>/ui/`: our visualizer
- `https://<demo-host>/grafana/`: Grafana

Pause and resume between sessions. A stopped instance costs only its EBS volume. kind comes back as it does after a WSL restart (2.13); run `make demo-up` through SSM if it doesn't:

```bash
aws ec2 stop-instances --instance-ids <id>
aws ec2 start-instances --instance-ids <id>
```

**Teardown.** Run this before closing the account; closing alone stops new billing only at the end of the month:

```bash
aws cloudformation delete-stack --stack-name kagent-collab-demo
aws cloudformation wait stack-delete-complete --stack-name kagent-collab-demo
aws ssm delete-parameter --name /kagent-collab/anthropic-api-key
aws acm delete-certificate --certificate-arn <arn>          # after the stack is gone
aws route53 delete-hosted-zone --id <zone-id>                # option (a), after removing its records
```

Afterwards:

- Remove the NS delegation at the parent domain.
- Rotate or revoke the Anthropic key if it was exposed.
- Close the account.

**`deploy/ec2/demo-stack.yaml`:**

```yaml
AWSTemplateFormatVersion: "2010-09-09"
Description: kagent-collab throwaway demo - one kind host behind an internet-facing ALB
Parameters:
  AllowedCidr: {Type: String, Description: "Who may reach the ALB, e.g. 203.0.113.7/32"}
  CertificateArn: {Type: String}
  DemoHost: {Type: String, Description: "Hostname viewers use (DNS name or ALB name)"}
  InstanceType: {Type: String, Default: m7i.2xlarge}
  AmiParameter:
    Type: AWS::SSM::Parameter::Value<AWS::EC2::Image::Id>
    Default: /aws/service/canonical/ubuntu/server/26.04/stable/current/amd64/hvm/ebs-gp3/ami-id
  RepoUrl: {Type: String, Default: https://github.com/lago-morph/kagent-collab.git}
  RepoRef: {Type: String, Default: main}
  KeyParameterName: {Type: String, Default: /kagent-collab/anthropic-api-key}
Resources:
  Vpc:
    Type: AWS::EC2::VPC
    Properties: {CidrBlock: 10.42.0.0/16, EnableDnsSupport: true, EnableDnsHostnames: true}
  Igw: {Type: AWS::EC2::InternetGateway}
  IgwAttach:
    Type: AWS::EC2::VPCGatewayAttachment
    Properties: {VpcId: !Ref Vpc, InternetGatewayId: !Ref Igw}
  SubnetA:
    Type: AWS::EC2::Subnet
    Properties: {VpcId: !Ref Vpc, CidrBlock: 10.42.0.0/24, MapPublicIpOnLaunch: true,
                 AvailabilityZone: !Select [0, !GetAZs ""]}
  SubnetB:
    Type: AWS::EC2::Subnet
    Properties: {VpcId: !Ref Vpc, CidrBlock: 10.42.1.0/24, MapPublicIpOnLaunch: true,
                 AvailabilityZone: !Select [1, !GetAZs ""]}
  RouteTable: {Type: AWS::EC2::RouteTable, Properties: {VpcId: !Ref Vpc}}
  DefaultRoute:
    Type: AWS::EC2::Route
    DependsOn: IgwAttach
    Properties: {RouteTableId: !Ref RouteTable, DestinationCidrBlock: 0.0.0.0/0, GatewayId: !Ref Igw}
  AssocA: {Type: AWS::EC2::SubnetRouteTableAssociation, Properties: {SubnetId: !Ref SubnetA, RouteTableId: !Ref RouteTable}}
  AssocB: {Type: AWS::EC2::SubnetRouteTableAssociation, Properties: {SubnetId: !Ref SubnetB, RouteTableId: !Ref RouteTable}}
  AlbSg:
    Type: AWS::EC2::SecurityGroup
    Properties:
      GroupDescription: ALB - viewers only
      VpcId: !Ref Vpc
      SecurityGroupIngress:
      - {IpProtocol: tcp, FromPort: 443, ToPort: 443, CidrIp: !Ref AllowedCidr}
      - {IpProtocol: tcp, FromPort: 80, ToPort: 80, CidrIp: !Ref AllowedCidr}
  HostSg:
    Type: AWS::EC2::SecurityGroup
    Properties:
      GroupDescription: kind host - NodePorts from the ALB only, no SSH
      VpcId: !Ref Vpc
      SecurityGroupIngress:
      - {IpProtocol: tcp, FromPort: 30080, ToPort: 30080, SourceSecurityGroupId: !Ref AlbSg}
      - {IpProtocol: tcp, FromPort: 30090, ToPort: 30090, SourceSecurityGroupId: !Ref AlbSg}
      - {IpProtocol: tcp, FromPort: 30300, ToPort: 30300, SourceSecurityGroupId: !Ref AlbSg}
  HostRole:
    Type: AWS::IAM::Role
    Properties:
      AssumeRolePolicyDocument:
        Version: "2012-10-17"
        Statement: [{Effect: Allow, Principal: {Service: ec2.amazonaws.com}, Action: sts:AssumeRole}]
      ManagedPolicyArns: [arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore]
      Policies:
      - PolicyName: read-model-key
        PolicyDocument:
          Version: "2012-10-17"
          Statement:
          - Effect: Allow
            Action: ssm:GetParameter
            Resource: !Sub arn:aws:ssm:${AWS::Region}:${AWS::AccountId}:parameter${KeyParameterName}
  HostProfile: {Type: AWS::IAM::InstanceProfile, Properties: {Roles: [!Ref HostRole]}}
  Host:
    Type: AWS::EC2::Instance
    Properties:
      ImageId: !Ref AmiParameter
      InstanceType: !Ref InstanceType
      SubnetId: !Ref SubnetA
      SecurityGroupIds: [!Ref HostSg]
      IamInstanceProfile: !Ref HostProfile
      MetadataOptions: {HttpTokens: required, HttpEndpoint: enabled}
      BlockDeviceMappings:
      - DeviceName: /dev/sda1
        Ebs: {VolumeSize: 100, VolumeType: gp3, Encrypted: true, DeleteOnTermination: true}
      Tags: [{Key: Name, Value: kagent-collab-demo}]
      UserData:
        Fn::Base64: !Sub |
          #!/bin/bash
          set -euo pipefail
          mkdir -p /etc/kagent-collab && echo "${DemoHost}" > /etc/kagent-collab/demo-host
          curl -fsSL "https://raw.githubusercontent.com/lago-morph/kagent-collab/${RepoRef}/deploy/ec2/bootstrap.sh" -o /root/bootstrap.sh
          REPO_URL="${RepoUrl}" REPO_REF="${RepoRef}" KEY_PARAM="${KeyParameterName}" AWS_REGION="${AWS::Region}" bash /root/bootstrap.sh
  TgKagent:
    Type: AWS::ElasticLoadBalancingV2::TargetGroup
    Properties: {VpcId: !Ref Vpc, Protocol: HTTP, Port: 30080, TargetType: instance,
                 HealthCheckPath: /healthz, Targets: [{Id: !Ref Host}]}
  TgCollab:
    Type: AWS::ElasticLoadBalancingV2::TargetGroup
    Properties: {VpcId: !Ref Vpc, Protocol: HTTP, Port: 30090, TargetType: instance,
                 HealthCheckPath: /healthz, Targets: [{Id: !Ref Host}]}
  TgGrafana:
    Type: AWS::ElasticLoadBalancingV2::TargetGroup
    Properties: {VpcId: !Ref Vpc, Protocol: HTTP, Port: 30300, TargetType: instance,
                 HealthCheckPath: /grafana/api/health, Targets: [{Id: !Ref Host}]}
  Alb:
    Type: AWS::ElasticLoadBalancingV2::LoadBalancer
    Properties:
      Scheme: internet-facing
      Subnets: [!Ref SubnetA, !Ref SubnetB]
      SecurityGroups: [!Ref AlbSg]
      LoadBalancerAttributes:
      - {Key: idle_timeout.timeout_seconds, Value: "3600"}
      - {Key: routing.http.drop_invalid_header_fields.enabled, Value: "true"}
  Https:
    Type: AWS::ElasticLoadBalancingV2::Listener
    Properties:
      LoadBalancerArn: !Ref Alb
      Port: 443
      Protocol: HTTPS
      SslPolicy: ELBSecurityPolicy-TLS13-1-2-2021-06
      Certificates: [{CertificateArn: !Ref CertificateArn}]
      DefaultActions: [{Type: forward, TargetGroupArn: !Ref TgKagent}]
  Http:
    Type: AWS::ElasticLoadBalancingV2::Listener
    Properties:
      LoadBalancerArn: !Ref Alb
      Port: 80
      Protocol: HTTP
      DefaultActions: [{Type: redirect, RedirectConfig: {Protocol: HTTPS, Port: "443", StatusCode: HTTP_301}}]
  RuleBlock:
    Type: AWS::ElasticLoadBalancingV2::ListenerRule
    Properties:
      ListenerArn: !Ref Https
      Priority: 10
      Conditions: [{Field: path-pattern, PathPatternConfig: {Values: [/mcp, /mcp/*, /v1/*]}}]
      Actions: [{Type: fixed-response, FixedResponseConfig: {StatusCode: "403", ContentType: text/plain, MessageBody: forbidden}}]
  RuleCollab:
    Type: AWS::ElasticLoadBalancingV2::ListenerRule
    Properties:
      ListenerArn: !Ref Https
      Priority: 20
      Conditions: [{Field: path-pattern, PathPatternConfig: {Values: [/ui, /ui/*]}}]
      Actions: [{Type: forward, TargetGroupArn: !Ref TgCollab}]
  RuleGrafana:
    Type: AWS::ElasticLoadBalancingV2::ListenerRule
    Properties:
      ListenerArn: !Ref Https
      Priority: 30
      Conditions: [{Field: path-pattern, PathPatternConfig: {Values: [/grafana, /grafana/*]}}]
      Actions: [{Type: forward, TargetGroupArn: !Ref TgGrafana}]
Outputs:
  AlbDnsName: {Value: !GetAtt Alb.DNSName}
  InstanceId: {Value: !Ref Host}
```

Before first use, check the template with `aws cloudformation validate-template --template-body file://deploy/ec2/demo-stack.yaml` and with `cfn-lint` if it's available.

### 3.9 Cost estimate

These are us-east-1 on-demand list prices as of late 2026, to be rechecked on the AWS pricing pages before stand-up. The Anthropic spend is separate and capped at about $40 by the key.

| Item | Rate | Per day running | Per day stopped |
| --- | --- | --- | --- |
| `m7i.2xlarge` | ~$0.403/h | ~$9.68 | $0 |
| EBS gp3 100 GiB | $0.08/GB-month | ~$0.27 | ~$0.27 |
| ALB | $0.0225/h + ~1 LCU × $0.008/h | ~$0.73 | ~$0.73 (delete the stack to stop it) |
| Public IPv4 (1 instance + 2 ALB) | $0.005/h each | ~$0.36 | ~$0.24 |
| Data out | $0.09/GB; demo traffic is a few GB at most | <$0.50 | $0 |
| SSM Parameter (standard), Session Manager, ACM certificate, Cognito (under 50k MAU) | free | $0 | $0 |
| Route 53 hosted zone (option a) | $0.50/month | ~$0.02 | ~$0.02 |
| **Total** | | **~$11-12/day** | **~$1.3/day** |

Examples:

- A two-week window running around the clock is about $160.
- Running only on demo days (say 5 days × 10 h) and stopped otherwise is about $40-50.
- `r7i.xlarge` cuts the instance line by about 35%.

Delete the stack as soon as the window ends. The ALB and the IPv4 addresses bill even while the instance is stopped.

## 4. Phase-0 checks this file depends on

From the owner's list, plus deployment-specific checks:

- **Node image.** `kindest/node:v1.35.0` versus the host pin `v1.37.0`, with kagent's kind config and feature gates (kc-5yj.12.19).
- **Trusted-proxy.** `kagent-front` and the proxy with one token: UI chat works, the sidebar lists proxy-created sessions, and the proxy reaches `/readyz` (2.4).
- **agentgateway.** It routes on the A2A session field, and the Gateway's Service name is confirmed (2.5).
- **Telemetry.** Runtime OTLP through the egress gateway to `collab-collector`, and one coherent trace across proxy-delivered A2A (2.6).
- **RustFS.** `collab-rustfs-ingress` admits the proxy and `atenet-egress`, and a presigned URL downloads from inside a session (2.7).
- **gVisor.** It works on WSL2, and a session starts, quiesces and resumes. The same check runs on EC2 at the first stand-up.
- **Reasoning.** `MAX_THINKING_TOKENS` takes effect in the Claude harness with Haiku (kc-5yj.12.14).
- **Restart.** Record one `wsl --shutdown` recovery and its time (2.13).
- **Capacity.** Measure idle and peak memory for 2.12 and 3.3.
