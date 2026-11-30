# Architecture: kagent collaboration primitives prototype

This directory describes how the prototype is built. [../spec.md](../spec.md) says what the demo does, [../ui-spec.md](../ui-spec.md) covers the visualizer and demo controls, and [../deployment-spec.md](../deployment-spec.md) covers the laptop and EC2 setup. [../owner-decisions.md](../owner-decisions.md) is the source of truth when anything disagrees; read it first. All names (objects, tools, config keys, telemetry, cluster resources, phases) are defined in the one glossary, [../glossary.md](../glossary.md).

## Overview

One new process, the **collab proxy** (Deployment and Service `kagent-collab` in namespace `kagent`, port 8090), sits beside an unmodified kagent v1.0.1 install. It does four things:

- serves the collab MCP tools to agent sessions (`/mcp`);
- fronts A2A requests to channel-writer Agents (`/agents/{ns}/{name}`, the external entry);
- forwards session-to-session A2A through a per-session inbound queue, and delivers each callee's final output back to the caller as an automatic reply;
- serves the visualizer and is its backend (`/ui`, `/ui/api`).

The proxy adds three CRDs (`Channel`, `KVStore`, `ObjectStore`) and one annotation on kagent's `Agent` (`collab.kagent.dev/access`). All state is in memory except objects, which live in RustFS. Nothing needs to survive a restart. This is a controlled demo: there are no fallback states or recovery paths, and if something breaks, the demo breaks.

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
            kagent UI :8080          /ui (proxy) <-------------------------+
                 |                   demo controls call the external entry in-process
                 |                            agentgateway Gateway kagent-edge :8080  (other A2A clients)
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
   +-----------+-------------+     |      |        provenance, loop guard, task      |
               |                   |      |        watcher, replies, external entry) |
               | dial actor        |      +--> channels (instances, setup)          |
               v                   |      +--> kv (in memory)                        |
   +-------------------------+     |      +--> objects (claim check) ----+           |
   | agent session actors    |     |  reconciler (informers, status) <-+-- k8s API  |
   | (kagent harness, Haiku) |     |  liveview (view model fed in-process, SSE)     |
   +-----------+-------------+     |  admin (/ui static, /ui/api, /v1 admin)        |
               |                   +----------------------+-------------------------+
               | all TCP egress                           | presign, HeadObject
               v                                          v
   Substrate egress gateway --- actor JWT ---> /mcp   RustFS via Service collab-rustfs.ate-system:80
               |                                          ^
               +------- presigned GET (busybox wget) -----+

   Telemetry (debugging and Grafana links only): controller, agents, agentgateway, proxy
   --OTLP--> collab-collector (DaemonSet, observability ns, also tails pod logs)
   --> otel-lgtm (Tempo, Loki, Prometheus, Grafana). The visualizer does not read it.
```

## Request paths

**1. An agent calls a collab tool** ([mcp-layer.md](mcp-layer.md)):

1. The session runtime calls MCP `POST http://kagent-collab.kagent.svc.cluster.local:8090/mcp` with a placeholder `Authorization` header.
2. The egress gateway swaps in an actor JWT with `aud: [kagent-collab, kagent-agent-info]`.
3. The proxy verifies the JWT locally (the ported `actor_jwt.go`). It then calls `ResolveAgentIdentity` with that same token, which gives session, Agent and labels ([identity.md](identity.md)).
4. The owning component reads the target object from the informer cache and asks policy ([policy.md](policy.md)). On allow, it acts.
5. The result goes back as one JSON content block. The call is bounded to 25 s.

**2. Session-to-session A2A** ([a2a.md](a2a.md)):

1. `a2a_send{agent, session_id?, message}` → identity, then policy (`send` on the target Agent, the same for new and existing sessions), then the loop guard.
2. Without `session_id`: `CreateSession` as the owner (the tool waits for it, up to 20 s), then record provenance, then enqueue. With it: check that the session belongs to `agent` (owner lookup shim), then enqueue.
3. The tool returns `{message_id, session_id, ...}`. The queue delivers via A2A `SendMessage` (`returnImmediately`) to the controller, with the caller envelope as the first line. If kagent rejects the send because the session is busy, the queue retries about every 3 s.
4. The task watcher polls `GetTask` every 2 s (it reads kagent's store and never wakes the callee). When the callee's task ends, the proxy enqueues the callee's final output into the caller session as `kind=reply` with `in_reply_to=<message_id>`, which wakes it. Receivers never `a2a_send` back, and a reply never earns a reply.

**3. External request to a channel writer, no session** ([channels.md](channels.md)):

1. A visualizer button calls the external entry in-process (an outside A2A client would come through `kagent-edge`, whose HTTPRoute `collab-writers` routes `/agents/kagent/<writer>` to the same entry).
2. The proxy creates one session per listener Agent, then the channel instance, sends the request to a new writer session, and returns the writer's session ID. All or nothing.
3. Later requests name that session and go through the same entry, so the inbound queue applies. The writer's automatic reply comes back to the proxy, which shows it in the visualizer.

**4. `channel_publish`**: the writer session publishes a JSON payload and gets a `message_id`. The proxy wraps it in the envelope (`kind=channel`) and enqueues it to every listener session of that instance. Each listener's final output comes back to the writer session as an automatic reply with `in_reply_to` = the publish's `message_id`.

**5. KV**: `kv_*` → policy `read`/`write` on the KVStore → the in-memory store keyed by store UID ([kv-store.md](kv-store.md)).

**6. Claim check**: `object_fetch` → policy `read` on the ObjectStore → the proxy presigns a RustFS GET (about 5 min) and returns `{url, ..., command}`; the session runs the busybox `command`, which downloads through egress (EgressPolicy `collab-rustfs`) into its data directory. `object_upload` → policy `write` → a single-use claim URL on the proxy and a `command` that packs the session's upload directory, base64-encodes it and posts it there with `wget --post-file`; the proxy decodes it and writes it into RustFS ([object-store.md](object-store.md)).

**7. Visualizer**: the browser loads `/ui/`, then `GET /ui/api/snapshot` and SSE `/ui/api/events`. The proxy is the visualizer backend ([ui.md](ui.md) explains why). The live view is fed in-process by the proxy's own record of everything that passes through it: sends, replies, channel deliveries, queue changes, turn start and end, KV changes, claim checks and denials. Traces and logs are not an animation source; the UI only links to them in Grafana ([observability.md](observability.md)). The demo buttons are `POST /ui/api/demo/*`, and each one sends a real message.

## Proxy endpoints

| Path | Who calls it | Owner file |
| --- | --- | --- |
| `POST /mcp` | agent sessions (actor JWT) | [mcp-layer.md](mcp-layer.md) |
| `POST /agents/{namespace}/{name}` | agentgateway (external A2A to writer Agents; session-bearing requests too). The demo controls call the same handler in-process | [a2a.md](a2a.md), [channels.md](channels.md) |
| `GET /ui/`, `/ui/*` | browser (SPA, `index.html` fallback) | [ui.md](ui.md) |
| `GET /ui/api/snapshot`, `GET /ui/api/events` (SSE), `GET /ui/api/health` | visualizer | [ui.md](ui.md) |
| `GET /ui/api/sessions/{id}/queue`, `GET /ui/api/messages/{id}` | visualizer inspector | [ui.md](ui.md) |
| `POST /ui/api/demo/pr` `{repo}`, `/ui/api/demo/incident` `{alert}`, `/ui/api/demo/probe` `{probe}` (optional), `/ui/api/demo/forget-sessions` `{scenario: pr\|incident}` | demo buttons | [ui.md](ui.md) |
| `POST /ui/api/kv/{ns}/{name}/clear` = `POST /v1/admin/kv/{ns}/{name}/clear` | "Clear KV store" button; curl | [kv-store.md](kv-store.md) |
| `GET /ui/api/kv/{ns}/{name}` = `GET /v1/kv/{ns}/{name}` | visualizer; curl | [kv-store.md](kv-store.md) |
| `GET /ui/api/objects` = `GET /v1/objects` | visualizer; curl (fetched and uploaded objects) | [object-store.md](object-store.md) |
| `POST /v1/claims/{token}` | agent sessions uploading with an upload claim check (base64 body; the token authorizes, no actor JWT) | [object-store.md](object-store.md#object_upload) |
| `GET /healthz`, `GET /readyz` | kubelet | [identity.md](identity.md#readiness), [crds.md](crds.md) |

Requests to `/ui/api/*` or `/v1/*` that carry an actor JWT are refused, as an accident guard against agents pressing demo buttons ([ui.md](ui.md)).

## Go package layout

Module `kagent-collab/proxy` (Go, controller-runtime, go-sdk MCP v1.8.0 as kagent uses):

```
cmd/collab-proxy/        main: config, manager, HTTP server :8090
api/v1alpha1/            Channel, KVStore, ObjectStore Go types (crds.md); generated CRDs -> deploy/crds/
internal/config/         proxy config file (modes, limits, owner, identity, a2a.*)
internal/readiness/      the /readyz gate: inputs register, report done once, readiness never flips back
internal/authn/          verifier ported from kagent go/core/internal/substrate/actor_jwt.go
internal/identity/       Resolver, Directory (ResolveAgentIdentity, LookupSession), OwnerAuth, caches
internal/policy/         pure engine: annotation parser, matcher, Decide, Verbs
internal/reconciler/     informers (collab CRDs + Agents), status, Drop/sweep, Cache
internal/kagent/         controller clients: gRPC (h2c :8083) and A2A JSON-RPC, with OwnerAuth
internal/mcp/            MCP server, tool schemas, name resolution, error mapping
internal/a2a/            Forwarder, inbound queue, provenance, loop guard, task watcher, automatic replies, external entry
internal/channels/       channel instances (Registry), setup, Publisher
internal/kv/             in-memory KV, versions/CAS, admin clear
internal/objects/        RustFS client, presign GET, upload tokens and streaming PUT, fetched/uploaded-object tracking
internal/telemetry/      OTel setup, span/log helpers, slog bridge
internal/liveview/       view model fed in-process (Sink), SSE
internal/admin/          /ui static (embed.FS), /ui/api and /v1 handlers, demo controls
ui/                      Vite + React 19 + antd 6 visualizer (ui.md)
internal/testkit/        fakecontroller, fakejwks, spanrecorder (contract tests)
test/e2e/phaseN/         per-phase e2e acceptance tests; test/e2e/e2ekit helpers; test/e2e/manifests (echo-a, echo-b)
test/ui-e2e/             Playwright on Chrome against the cluster
ui/tests/                UI component tests
deploy/                  CRDs, RBAC, proxy manifests (deployment-spec.md)
```

Dependency direction: `mcp` → {`identity`, `policy`, `a2a`, `channels`, `kv`, `objects`}. `a2a`, `channels`, `kv` and `objects` → {`policy`, `reconciler.Cache`, `kagent`, `telemetry`, `liveview.Sink`}. `policy` → `identity` types only. `identity` → `authn`, `kagent`. Nothing imports `mcp` or `admin`.

## Components

| Component | File | Package(s) | Phase |
| --- | --- | --- | --- |
| Proxy MCP layer | [mcp-layer.md](mcp-layer.md) | `internal/mcp` | 0 |
| Identity | [identity.md](identity.md) | `internal/authn`, `internal/identity` | 0 |
| Policy | [policy.md](policy.md) | `internal/policy` | 0 (open); 4 (enforcement for A2A, KV and channels) and 6 (enforcement for object stores) |
| CRDs and reconciler | [crds.md](crds.md) | `api/v1alpha1`, `internal/reconciler` | 2 (KV), 3 (channels), 5 (objects) |
| A2A forwarder and queue | [a2a.md](a2a.md) | `internal/a2a`, `internal/kagent` | 1 (A2A) |
| Channels | [channels.md](channels.md) | `internal/channels` | 3 (channels) |
| KV store | [kv-store.md](kv-store.md) | `internal/kv` | 2 (KV) |
| Object store / claim check | [object-store.md](object-store.md) | `internal/objects` | 5 (objects) |
| Agents and harness | [agents-and-harness.md](agents-and-harness.md) | manifests, prompts | 1 (A2A) onward |
| Observability | [observability.md](observability.md) | `internal/telemetry`, collector config | 0 (foundations) |
| UI architecture | [ui.md](ui.md) | `ui/`, `internal/liveview`, `internal/admin` | 0 (foundations, minimal), growing per phase |
| Test strategy | [test-strategy.md](test-strategy.md) | `test/` | all |

## Glossary

The glossary moved to [../glossary.md](../glossary.md), the single glossary for the whole repo. Add a new name there before using it.
