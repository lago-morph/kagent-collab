# Architecture: kagent collaboration primitives prototype

This directory describes how the prototype is built. [../spec.md](../spec.md) says what the demo does, [../ui-spec.md](../ui-spec.md) covers the visualizer and demo controls, and [../deployment-spec.md](../deployment-spec.md) covers the laptop and EC2 setup. [../owner-decisions.md](../owner-decisions.md) is the source of truth when anything disagrees.

## Overview

One new process, the **collab proxy** (Deployment and Service `kagent-collab` in namespace `kagent`, port 8090), sits beside an unmodified kagent v1.0.1 install. It does four things:

- serves the collab MCP tools to agent sessions (`/mcp`);
- fronts A2A requests to channel-writer Agents (`/agents/{ns}/{name}`);
- forwards session-to-session A2A through a per-session inbound queue;
- serves the visualizer (`/ui`).

The proxy adds three CRDs (`Channel`, `KVStore`, `ObjectStore`) and one annotation on kagent's `Agent` (`collab.kagent.dev/access`). All state is in memory except objects, which live in RustFS. Nothing needs to survive a restart.

Agents reach the proxy only through the Substrate egress gateway, which injects an actor JWT. The proxy verifies the JWT and asks kagent which session and Agent it belongs to. For its own calls to the controller, it acts as the same user the kagent UI uses.

It's not a secure demo: enforcement is advisory against a compromised session. Core fixes this by enforcing at the egress gateway.

## Component map

```
                        browser (Chrome)                          visualizer demo buttons
                              |                                            |
                     kagent-front (nginx, injects shared                   |
                     unsigned JWT from Secret kagent-collab-identity)      |
                              |                                            |
                 +------------+-------------+                              |
                 |                          |                              |
            kagent UI :8080          /ui (proxy)                           |
                 |                                                         v
                 |                            agentgateway Gateway kagent-edge :8080
                 |                     HTTPRoute collab-writers         HTTPRoute kagent-a2a
                 |                     /agents/kagent/<writer>          /agents/... (everything else)
                 |                             |                                 |
                 v                             v                                 v
   +-------------------------+     +------------------------------------------------+
   | kagent-controller :8083 |<----|  collab proxy  kagent-collab.kagent:8090         |
   |  gRPC (h2c) + HTTP A2A  |     |                                                |
   |  AgentIdentityService   |     |  internal/mcp ----> identity ----> policy      |
   |  SessionService         |     |      |                                          |
   |  A2A /agents/{ns}/{n}   |     |      +--> a2a (forwarder, inbound queue,        |
   +-----------+-------------+     |      |        provenance, loop guard,           |
               |                   |      |        TaskWatcher, external entry)      |
               | dial actor        |      +--> channels (instances, setup)          |
               v                   |      +--> kv (in memory)                        |
   +-------------------------+     |      +--> objects (claim check) ----+           |
   | agent session actors    |     |  reconciler (informers, status) <-+-- k8s API  |
   | (Claude harness, Haiku) |     |  liveview (view model, SSE, OTLP tap :4317)    |
   +-----------+-------------+     |  admin (/ui static, /ui/api, /v1 admin)        |
               |                   +----------------------+-------------------------+
               | all TCP egress                           | presign only
               v                                          v
   Substrate egress gateway --- actor JWT ---> /mcp   RustFS rustfs.ate-system.svc:9000
               |                                          ^
               +---------- presigned GET (wget) ----------+

   Telemetry: controller, agents, agentgateway, proxy --OTLP--> collab-collector (DaemonSet,
   observability ns) --> otel-lgtm (Tempo, Loki, Prometheus, Grafana); filtered copy --> proxy :4317
```

## Request paths

**1. An agent calls a collab tool** ([mcp-layer.md](mcp-layer.md)):

1. The session runtime calls MCP `POST http://kagent-collab.kagent.svc:8090/mcp` with a placeholder `Authorization` header.
2. The egress gateway swaps in an actor JWT with `aud: [kagent-collab, kagent-agent-info]`.
3. The proxy verifies the JWT locally (the ported `actor_jwt.go`). It then calls `ResolveAgentIdentity` with that same token, which gives session, Agent and labels ([identity.md](identity.md)).
4. The owning component reads the target object from the informer cache and asks policy ([policy.md](policy.md)). On allow, it acts.
5. The result goes back as one JSON content block. The call is bounded to 25 s.

**2. Session-to-session A2A** ([a2a.md](a2a.md)):

1. `a2a_send{agent, session_id?, message}` → identity, then policy (`create-session`, or `send` on `caller-sessions`), then the loop guard.
2. Without `session_id`: `CreateSession` as the owner, then record provenance, then enqueue. With it: check that the session belongs to `agent` (owner lookup shim), then enqueue.
3. The tool returns at once. The queue delivers via A2A `SendMessage` to the controller, with the caller envelope as the first line. If kagent rejects the send because the session is busy, the queue retries every 3 s.
4. The TaskWatcher polls `GetTask` every 2 s. When the callee's turn ends, the proxy delivers the reply as a new message (`kind=reply`) into the caller session, which wakes it.

**3. External request to a channel writer, no session** ([channels.md](channels.md)):

1. A visualizer button sends A2A to `kagent-edge`. HTTPRoute `collab-writers` routes `/agents/kagent/<writer>` to the proxy's external entry.
2. The proxy creates one session per listener Agent and waits until they're up. It then creates the channel instance, sends the request to the writer, and returns the writer's session ID.
3. Later requests name that session. They go through the proxy too, so the inbound queue applies (pending kc-5yj.11, kc-5yj.12.12).

**4. `channel_publish`**: the writer session publishes a JSON payload. The proxy wraps it in the envelope (`kind=channel`) and enqueues it to every listener session of that instance. Listeners reply with `a2a_send` to the writer session named in the envelope.

**5. KV**: `kv_*` → policy `read`/`write` on the KVStore → the in-memory store keyed by store UID ([kv-store.md](kv-store.md)).

**6. Claim check**: `object_fetch` → policy `read` on the ObjectStore → the proxy presigns a RustFS GET (about 5 min). It returns `{url, ..., command}`, and records the fetch. The session runs the busybox `command`, which downloads through egress (EgressPolicy `collab-rustfs`) into its data directory ([object-store.md](object-store.md)).

**7. Visualizer**: the browser loads `/ui/`, then `GET /ui/api/snapshot` and SSE `/ui/api/events`. The live view is built from the proxy's own spans and logs (in-process), plus a filtered OTLP copy of kagent's telemetry from `collab-collector` ([observability.md](observability.md), [ui.md](ui.md)). The demo buttons are `POST /ui/api/demo/*`.

## Proxy endpoints

| Path | Who calls it | Owner file |
| --- | --- | --- |
| `POST /mcp` | agent sessions (actor JWT) | [mcp-layer.md](mcp-layer.md) |
| `POST /agents/{namespace}/{name}` | agentgateway (external A2A to writer Agents; session-bearing requests too) | [a2a.md](a2a.md), [channels.md](channels.md) |
| `GET /ui/`, `/ui/*` | browser (SPA, `index.html` fallback) | [ui.md](ui.md) |
| `GET /ui/api/snapshot`, `GET /ui/api/events` (SSE), `GET /ui/api/health` | visualizer | [ui.md](ui.md) |
| `GET /ui/api/sessions/{id}/queue`, `GET /ui/api/messages/{id}` | visualizer inspector | [ui.md](ui.md) |
| `POST /ui/api/demo/pr` `{repo}`, `/ui/api/demo/incident` `{alert}`, `/ui/api/demo/probe` `{probe}` (phase 4+, pending kc-5yj.12.13), `/ui/api/demo/forget-sessions` `{scenario: pr\|incident}` | demo buttons | [ui.md](ui.md) |
| `POST /ui/api/kv/{ns}/{name}/clear` = `POST /v1/admin/kv/{ns}/{name}/clear` | "Clear KV store" button; curl | [kv-store.md](kv-store.md) |
| `GET /ui/api/kv/{ns}/{name}` = `GET /v1/kv/{ns}/{name}` | visualizer; curl | [kv-store.md](kv-store.md) |
| `GET /ui/api/objects/loaded` = `GET /v1/objects/loaded` | visualizer; curl | [object-store.md](object-store.md) |
| `GET /v1/claims/{token}` | fallback download path, only if RustFS can't presign (pending kc-5yj.12.16) | [object-store.md](object-store.md) |
| OTLP gRPC `:4317` | `collab-collector` (live-view tap) | [observability.md](observability.md) |
| `GET /healthz`, `GET /readyz` | kubelet | [identity.md](identity.md#readiness), [crds.md](crds.md) |

Requests to `/ui/api/*` or `/v1/*` that carry an actor JWT are refused, as an accident guard against agents pressing demo buttons ([ui.md](ui.md)).

## Go package layout

Module `kagent-collab/proxy` (Go, controller-runtime, go-sdk MCP v1.8.0 as kagent uses):

```
cmd/collab-proxy/        main: config, manager, HTTP server :8090, OTLP receiver :4317
api/v1alpha1/            Channel, KVStore, ObjectStore Go types (crds.md); generated CRDs -> deploy/crds/
internal/config/         proxy config file (modes, limits, owner, identity, a2a.*, channels.*)
internal/authn/          verifier ported from kagent go/core/internal/substrate/actor_jwt.go
internal/identity/       Resolver, Directory (ResolveAgentIdentity, LookupSession), OwnerAuth, caches
internal/policy/         pure engine: annotation parser, matcher, Decide, Verbs
internal/reconciler/     informers (collab CRDs + Agents), status, Drop/sweep, Cache
internal/kagent/         controller clients: gRPC (h2c :8083) and A2A JSON-RPC, with OwnerAuth
internal/mcp/            MCP server, tool schemas, name resolution, error mapping
internal/a2a/            Forwarder, inbound queue, provenance + Relations, loop guard, TaskWatcher, external entry
internal/channels/       channel instances (Registry), setup, Publisher
internal/kv/             in-memory KV, versions/CAS, admin clear
internal/objects/        RustFS client, presign (claim check), loaded-object tracking
internal/telemetry/      OTel setup, span/log helpers, slog bridge
internal/liveview/       view-model aggregator, SSE, OTLP tap
internal/admin/          /ui static (embed.FS), /ui/api and /v1 handlers, demo controls
ui/                      Vite + React 19 + antd 6 visualizer (ui.md)
internal/testkit/        fakecontroller, fakejwks, spanrecorder (contract tests)
test/e2e/phaseN/         per-phase e2e acceptance tests; test/e2e/e2ekit helpers; test/e2e/manifests (echo-a, echo-b)
test/ui-e2e/             Playwright on Chrome against the cluster
ui/tests/                UI component tests
deploy/                  CRDs, RBAC, proxy manifests (deployment-spec.md)
```

Dependency direction: `mcp` → {`identity`, `policy`, `a2a`, `channels`, `kv`, `objects`, `liveview`}. `a2a`, `channels`, `kv` and `objects` → {`policy`, `reconciler.Cache`, `kagent`, `telemetry`}. `policy` → `identity` types only. `identity` → `authn`, `kagent`. Nothing imports `mcp` or `admin`.

## Components

| Component | File | Package(s) | Phase |
| --- | --- | --- | --- |
| Proxy MCP layer | [mcp-layer.md](mcp-layer.md) | `internal/mcp` | 0 |
| Identity | [identity.md](identity.md) | `internal/authn`, `internal/identity` | 0 |
| Policy | [policy.md](policy.md) | `internal/policy` | 0 (open), 4 and 6 (enforce) |
| CRDs and reconciler | [crds.md](crds.md) | `api/v1alpha1`, `internal/reconciler` | 2, 3, 5 |
| A2A forwarder and queue | [a2a.md](a2a.md) | `internal/a2a`, `internal/kagent` | 1 |
| Channels | [channels.md](channels.md) | `internal/channels` | 3 |
| KV store | [kv-store.md](kv-store.md) | `internal/kv` | 2 |
| Object store / claim check | [object-store.md](object-store.md) | `internal/objects` | 5 |
| Agents and harness | [agents-and-harness.md](agents-and-harness.md) | manifests, prompts | 1 onward |
| Observability | [observability.md](observability.md) | `internal/telemetry`, collector config | 0 |
| UI architecture | [ui.md](ui.md) | `ui/`, `internal/liveview`, `internal/admin` | 0 (minimal), growing per phase |
| Test strategy | [test-strategy.md](test-strategy.md) | `test/` | all |

## Glossary

Names are fixed here. A writer who needs a new name tells the README owner.

### Objects and fields

| Term | Meaning |
| --- | --- |
| `collab.kagent.dev/v1alpha1` | API group and version of the collab CRDs. Categories `kagent` and `collab` |
| `Channel` (`chan`) | CRD: a static definition of pub-sub with one `spec.writer` and 1..16 `spec.listeners` (same-namespace Agent names) |
| `KVStore` (`kvs`) | CRD: a shared key-value store. `spec.description`, `spec.access` |
| `ObjectStore` (`ostore`) | CRD: a set of seeded objects in RustFS. `spec.description`, `spec.access` |
| `spec.access` | List of RBAC-shaped rules `{verbs, subjects}` on KVStore and ObjectStore. Verbs `read`, `write` |
| `collab.kagent.dev/access` | Annotation on kagent's `Agent`: YAML rules granting A2A to that Agent. Verbs `create-session`; `send` on `caller-sessions` |
| subject | `{kind: Agent, name, namespace?}` or `{kind: Agent, selector}` (a selector matches only in the object's namespace) |
| `collab.kagent.dev/role` | Agent label used by the demo: `reviewer`, `responder`, `specialist` |
| `create-session` | Verb: open a new session of the Agent with `a2a_send` without `session_id` |
| `caller-sessions` | Resource for `send`: sessions of the target Agent that delivered a message to the caller session, or that the proxy created for it (pending kc-5yj.12.10) |
| `other-sessions` | Internal resource for a send to any other existing session. No rule can grant it |
| `Ready` | Condition. True/`StorageReady`; False/`StorageError` (ObjectStore, RustFS) or `WriterConflict` (two Channels share a writer, pending kc-5yj.12.23) |
| `ResolvedRefs` | Channel condition. False/`AgentNotFound`. Doesn't affect Ready |
| `InvalidAccessAnnotation` | Warning Event reason on an Agent whose annotation can't be parsed |
| policy mode | Per primitive (`a2a`, `channel`, `kv`, `object`): `open` (rules ignored) or `enforce`. Config `policy.mode.<primitive>` |

### Identity

| Term | Meaning |
| --- | --- |
| actor JWT | Substrate-minted token injected by the egress gateway. `sub` = `actor/<atespace>/session-<uuid>` |
| `kagent-collab`, `kagent-agent-info` | The two audiences on the proxy's RemoteMCPServer `actorJwt`: the proxy verifies the first, kagent's `ResolveAgentIdentity` the second |
| Principal | The resolved caller: session ID, actor UID, Agent `{namespace, name, uid, labels}`, runtime revision |
| owner identity | The user the proxy acts as on controller calls, the same as the kagent UI's. trusted-proxy: the shared JWT from Secret `kagent-collab-identity` (`iss: kagent-collab-demo`, `sub: admin@kagent.dev`). insecure: `X-User-Id: admin@kagent.dev` |
| owner lookup shim | `ListSessions{all_creators, agent}` matched on session ID. The only shim |
| `short_id` | First 8 hex characters of a session UUID. KV key prefix in scenario A |

### A2A and channels

| Term | Meaning |
| --- | --- |
| caller envelope | First line of every forwarded message: `[collab] from agent=<ns>/<name> session=<uuid> kind=<send\|reply\|channel>`, plus ` channel=<ns>/<name>` on channel deliveries |
| message kind | `send`, `reply`, `channel` (in the envelope), plus `external` (telemetry only) |
| auto-reply | The callee's final turn text, delivered by the proxy into the caller session as `kind=reply` |
| unanswered delivery | A `send` or `channel` message from T to X that X hasn't answered. X's next `a2a_send` to T is a `reply` |
| undeliverable notice | A `kind=reply` with `status=undeliverable`, sent to the caller when a message can't be delivered |
| inbound queue | Per-session FIFO in the proxy, in memory. Retries busy sessions every 3 s and never drops |
| provenance record | Per proxy-created session: parent, root, depth, creator session. Written before the first send |
| root | The first session of a chain. The loop guard counts per root |
| loop guard | Spend limits: `a2a.loopGuard.maxDepth` (8), `a2a.loopGuard.maxFanoutPerRoot` (64), off with `a2a.loopGuard.enabled: false` |
| TaskWatcher | Polls `GetTask` every 2 s to detect a callee's turn end. Push isn't used, because the stock install can't set `push.allowHttp` or allowPrivateNetworks |
| Relations | `a2a.Relations.IsCallerSession(T, C)`, which answers `caller-sessions` for policy |
| external entry | The proxy's `POST /agents/{ns}/{name}`, reached through agentgateway |
| channel instance | A runtime, in-proxy pub-sub group: one writer session plus one listener session per listener Agent. Not a Kubernetes object |
| channel setup | What the proxy does for a sessionless request to a writer: create listener sessions, wait, create the instance, send to the writer, return its session ID |
| writer session, listener session | Sessions in a channel instance. Listener sessions belong to exactly one instance |

### Objects and demo

| Term | Meaning |
| --- | --- |
| claim check | The short-lived (about 5 min) presigned RustFS URL that `object_fetch` mints, plus its download `command` |
| collab bucket | RustFS bucket `kagent-collab`. Keys `objectstores/<ns>/<store>/<object>.tar.gz` |
| `demo_post_review` | Demo-only MCP tool that posts a PR review to the visualizer's review box (log event `collab.review`) |
| visualizer | Our `/ui` app: live graph, queues, KV, loaded objects, message boxes and demo controls |
| live view | The data behind the visualizer, built from telemetry (`internal/liveview`) |
| demo controls | `POST /ui/api/demo/*` buttons that play the webhook handler and the alert sender |

### Tools

`collab_whoami`, `collab_list`, `a2a_send`, `channel_publish`, `kv_get`, `kv_list`, `kv_put`, `kv_delete`, `object_fetch`, `demo_post_review`. Schemas are in [mcp-layer.md](mcp-layer.md).

### Error codes

`invalid_argument`, `unauthenticated`, `permission_denied`, `not_found`, `conflict`, `failed_precondition`, `too_large`, `quota_exceeded`, `internal`, `unavailable` ([mcp-layer.md](mcp-layer.md#error-object)).

### Cluster resources

| Name | What |
| --- | --- |
| `kagent-collab` (ns `kagent`) | Proxy Deployment and Service: 8090 HTTP, 4317 OTLP tap |
| `kagent-controller.kagent:8083` | kagent controller, gRPC (h2c) and HTTP. 8080 is the UI |
| `kagent-front` | nginx trusted-proxy front for the kagent UI and `/ui`. Injects the shared JWT |
| Secret `kagent-collab-identity` | Key `token`: the shared unsigned owner JWT, used by `kagent-front` and the proxy |
| Gateway `kagent-edge` | agentgateway front door for external A2A (:8080) |
| HTTPRoute `collab-writers` | `/agents/kagent/<writer>` → `kagent-collab:8090` |
| HTTPRoute `kagent-a2a` | the rest of `/agents/` → `kagent-controller:8083` |
| RemoteMCPServer `collab` | The proxy's MCP server for agents. `actorJwt.audiences: [kagent-collab, kagent-agent-info]` |
| ModelConfig `collab-haiku`, Harness `collab-claude` | Haiku, Claude harness, low reasoning (pending kc-5yj.12.14) |
| EgressPolicy `collab-rustfs` | Lets sessions reach `rustfs.ate-system.svc:9000` for presigned downloads |
| NetworkPolicy `collab-rustfs-ingress` (ns `ate-system`) | RustFS ingress rule (pending kc-5yj.12.15) |
| Secret `collab-rustfs-credentials` | RustFS credentials for the proxy and the seed Job |
| Job `collab-demo-seed`, ConfigMap `collab-demo-objects` | `make demo-seed` object seeding |
| `collab-collector` (ns `observability`) | OTel Collector DaemonSet, the only OTLP endpoint producers use. Fans out to otel-lgtm and the proxy tap |
| `otel-lgtm` (ns `observability`) | Grafana all-in-one: Tempo, Loki, Prometheus, Grafana |
| kind cluster `kagent-collab-demo` | Laptop cluster. Make targets `demo-up`, `demo-seed`, `demo-reset`, `demo-down`, `demo-forward` |

### Telemetry names

| Name | Kind |
| --- | --- |
| `mcp.tool/<name>` | SERVER span per tool call. Child `identity.resolve` |
| `a2a.enqueue` (PRODUCER), `a2a.deliver` (CONSUMER), `channel.setup`, `channel.publish`, `demo.action/<name>` | spans |
| `collab.session_id`, `collab.agent`, `collab.tool`, `collab.decision`, `collab.mode`, `error.code`, `gen_ai.conversation.id`, `gen_ai.agent.id`, `collab.message_id`, `collab.message_kind`, `collab.target_session_id`, `collab.target_agent`, `collab.root_id`, `collab.depth`, `collab.queue_depth`, `collab.parent_source` | span attributes |
| `collab.policy.decision`, `collab.policy.invalid`, `collab.review`, `collab.kv.change`, `collab.object.fetch`, `collab.message`, `collab.session.created`, `collab.demo.cache.changed` | log events |
| `collab.link=session_previous` | span link attribute |
| `session`, `edge`, `turn`, `kv`, `objects`, `review`, `denial`, `caches`, `policy`, `warning`, `trace`, `resync` | SSE event types on `/ui/api/events` (ids `<epoch>.<seq>`) |
| `a2a.send`, `a2a.queued`, `a2a.delivered`, `a2a.reply`, `a2a.denied`, `channel.instance_created`, `channel.publish`, `channel.delivery`, `channel.setup_failed`, `channel.listener_gone` | live-view events |

### Config keys

| Key | Default | Owner |
| --- | --- | --- |
| `policy.mode.{a2a,channel,kv,object}` | `open` | policy |
| `identity.{issuer, caFile, audience, clockLeeway, cacheTTL, controllerTimeout}` | `https://idp.ate-system.svc`, —, `kagent-collab`, 30s (60s on WSL), 60s, 5s | identity |
| `owner.{mode, tokenFile, user}` | `trusted-proxy`, Secret mount, `admin@kagent.dev` | identity |
| `kagent.controllerAddr` | `kagent-controller.kagent:8083` | identity, a2a |
| `mcp.{tools, callTimeout, maxRequestBytes}` | per phase, 25s, 1 MiB | MCP layer |
| `a2a.queue.retryInterval`, `a2a.queue.warnDepth` | 3s, 20 | a2a |
| `a2a.sendTimeout`, `a2a.createInCallWait`, `a2a.createTimeout` | 75s, 20s, 150s | a2a |
| `a2a.watch.pollInterval`, `a2a.watch.maxConcurrent`, `a2a.watch.maxAge` | 2s, 16, 30m | a2a |
| `a2a.loopGuard.enabled`, `a2a.loopGuard.maxDepth`, `a2a.loopGuard.maxFanoutPerRoot` | true, 8, 64 | a2a |
| `channels.listenerReadyTimeout` | 120s | channels |

### Test tiers

`unit` (no I/O), `contract` (per-component integration, build tag `contract`, `make test-contract`, using fakecontroller, fakejwks, envtest and a RustFS testcontainer), `e2e` (per phase on kind with real Haiku, `make e2e PHASE=n`), `ui-component` (Vitest + MSW, Playwright component tests), `ui-e2e` (Playwright on Chrome). Tests are cited as `<tier>: <component>/<case>`. Make targets: `test`, `test-contract`, `ui-test`, `e2e`, `ui-e2e`, `acceptance`, `ui`. Test agents `echo-a`, `echo-b` ([test-strategy.md](test-strategy.md)).
