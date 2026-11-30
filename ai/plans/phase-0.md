# Phase 0 (foundations): implementation plan

Bead: `kc-ef8.1` under epic `kc-ef8`. Status: **draft for the owner's review** (human gate `kc-ef8.2`). Nothing in this plan is built until the owner gives the go-ahead.

Sources, in order of authority: [owner-decisions.md](../owner-decisions.md), [glossary.md](../glossary.md), [spec.md](../spec.md) §5, [ui-spec.md](../ui-spec.md), [deployment-spec.md](../deployment-spec.md), [architecture/](../architecture/README.md) (especially [test-strategy.md](../architecture/test-strategy.md)) and [spikes/README.md](../spikes/README.md). Names follow the glossary; this plan added two names to it (the per-phase cluster `kagent-collab-p<n>`, and the test-only `echo-one-audience` with RemoteMCPServer `collab-one-audience`).

## 1. Goal

Phase 0 (foundations) turns the spike results into a real, rebuildable base for every later phase:

- the **collab proxy skeleton** with **identity**: it verifies the session's actor JWT, resolves the session to its Agent with `ResolveAgentIdentity`, and acts as the owner identity on its own controller calls (`CreateSession`, `ListSessions`, A2A `SendMessage` and `GetTask`);
- the MCP endpoint `/mcp` with the two core tools, `collab_whoami` and `collab_list`;
- the **observability stack**: `otel-lgtm` and `collab-collector`, with traces and central pod logs from day one, and the proxy's own spans and log events;
- a **minimal `/ui`**: the shell and the System view, fed by the proxy's live view;
- the **laptop deployment**: one command builds the fresh kind cluster `kagent-collab-p0` from nothing, using only files in this repo.

### What "done" means

From spec §5, phase 0 ends when:

1. a session calls `collab_whoami` and sees its own Agent and session;
2. the trace shows in Grafana;
3. `/ui` loads.

Concretely, all of this is true on a cluster built by `make demo-up demo-seed PHASE=0` with nothing applied by hand:

- `make test test-contract ui-test acceptance PHASE=0` is green (test gate `kc-ef8.3`);
- every acceptance check in section 6, including the ones carried over in `kc-ef8.6`, has passed and is recorded;
- a subtitled demo video is stored under `ai/demos/phase-0/` (`kc-ef8.4`);
- the owner has accepted the phase (`kc-ef8.5`).

### What phase 0 does not build

No `a2a_send`, inbound queue, automatic replies, envelope or loop guard (phase 1 (A2A)); no CRDs, KV, channels or objects (phases 2, 3 and 5); no policy enforcement (phases 4 and 6); no demo buttons (phase 1 onward); no EC2 (phase 7 (polish)). Where a phase-0 check needs a piece of a later phase, section 9 asks the owner how far to go.

## 2. Layout, languages and tools

### Repo layout

This follows the package layout in [architecture/README.md](../architecture/README.md#go-package-layout) and the file layout in [deployment-spec.md](../deployment-spec.md#1-names-and-layout). Only what phase 0 needs is created; later phases add packages in the same places.

```
go.mod, go.sum                  module kagent-collab/proxy (architecture/README.md)
Makefile                        test, test-contract, ui, ui-test, proxy-image, e2e, ui-e2e, acceptance, demo-*
Dockerfile                      multi-stage: UI build (Node), proxy build (Go), small runtime image
.gitignore                      bin/, ui/node_modules, ui/dist, internal/admin/uidist/*, test/e2e/out/
cmd/collab-proxy/               main: config, manager, HTTP server on :8090
internal/config/                proxy config file and defaults (glossary "Config keys")
internal/authn/                 actor-JWT verifier ported from kagent go/core/internal/substrate/actor_jwt.go @ 558e3d7
internal/identity/              Resolver, Directory, OwnerAuth, caches, readiness inputs
internal/kagent/                controller clients: gRPC h2c (SessionService, AgentIdentityService) and A2A JSON-RPC
internal/kagent/apiv1/          copy of kagent v1.0.1's generated Go package go/api/gen/kagent/api/v1 (header names the source)
internal/reconciler/            controller-runtime manager; phase 0 watches Agents only; Cache
internal/policy/                phase 0: the Engine interface and open mode only
internal/mcp/                   MCP server (go-sdk v1.8.0, stateless), core tools
internal/a2a/                   phase 0: minimal external entry and task watcher (section 9, question 4)
internal/telemetry/             OTel setup, span and log helpers, slog bridge
internal/liveview/              view model, Sink, SSE ring
internal/admin/                 /ui static (embed), /ui/api handlers
internal/admin/uidist/          go:embed target, filled by `make ui`
internal/testkit/               fakecontroller, fakejwks, spanrecorder
ui/                             Vite + React 19 + antd 6 visualizer
ui/tests/                       Playwright component tests (mocked backend)
deploy/kind/                    kind-config.yaml, kagent-cli.yaml, kagent-values.yaml (+ insecure overlay, see question 9)
deploy/manifests/observability/ otel-lgtm, collab-collector
deploy/manifests/edge/          Gateway kagent-edge, HTTPRoutes collab-writers and kagent-a2a
deploy/manifests/collab/        proxy, kagent-front, RBAC, ConfigMap, RemoteMCPServer, RustFS Service/NetworkPolicy/EgressPolicy
deploy/manifests/demo/          ModelConfig collab-haiku (Agents arrive in phase 1 (A2A))
deploy/crds/kagent/             kagent v1.0.1 Agent, ModelConfig, RemoteMCPServer CRDs, for envtest only
hack/mint-demo-jwt.sh           writes Secret kagent-collab-identity
hack/tool.sh                    runs Go, Node and Playwright in pinned containers (question 1)
test/e2e/e2ekit/                proxy, kagent, Tempo and Loki clients; Eventually
test/e2e/phase0/                phase 0 acceptance tests
test/e2e/manifests/             echo-a, echo-b, echo-one-audience, collab-one-audience, prompts
test/ui-e2e/                    Playwright against the live cluster
```

### Choices and why

| Area | Choice | Why |
| --- | --- | --- |
| Proxy language | Go, same version line as kagent v1.0.1 (`go 1.27.3`) | The architecture picks Go: the verifier is a port of kagent's Go code, and the gRPC types, go-sdk MCP and a2a-go are the libraries kagent itself uses, so wire shapes match. |
| MCP | `github.com/modelcontextprotocol/go-sdk` v1.8.0, stateless streamable HTTP | Same library and mode as kagent's own `/mcp` (mcp-layer.md). |
| Controller gRPC | Generated code copied from kagent v1.0.1 `go/api/gen/kagent/api/v1`, plain gRPC over h2c to `kagent-controller.kagent:8083` | kagent's Go module has no Go-module tag for v1.0.1 and carries a `replace` for Substrate, so importing it would pull a large, fragile dependency tree. A copy with a header naming the source keeps the shapes identical, and the fakecontroller is built from the same copy, so a mismatch fails at compile time (`contract: testkit/fakecontroller-fidelity`). Question 15. |
| A2A client | `github.com/a2aproject/a2a-go/v2` v2.7.0 types, JSON-RPC over HTTP, header `A2A-Version: 1.0` on every call | The version kagent v1.0.1 uses; the header is required (spike: `-32009` without it). |
| Kubernetes | controller-runtime v0.25.2 (kagent's version), informer on `agents.api.kagent.dev` | The architecture's reconciler; phase 0 needs only the Agent informer (for `collab_list`, the System view's Agent list and readiness). |
| Telemetry | OTel Go SDK, OTLP gRPC to `collab-collector.observability.svc:4317`; JSON logs on stdout too | observability.md. |
| UI | Vite 8, TypeScript 6, React 19, antd 6, Emotion, lucide-react, yarn 4.9.0, Node ≥ 24.13; theme copied from kagent `ui/src/theme/theme.ts` | Owner decision: kagent's own UI stack. `@xyflow/react` is not needed until phase 1 (A2A). |
| UI serving | Built into the proxy binary with `go:embed`, served at `/ui/` | ui.md: the proxy is the visualizer backend; one Service, one origin. |
| Deployment | GNU Make plus small bash scripts in `hack/`, plain YAML manifests applied with `kubectl apply`, kagent through the released `kagent install` CLI, agentgateway through its Helm charts | deployment-spec.md. No kustomize is needed on the laptop; the EC2 overlay comes in phase 7 (polish). |
| Toolchain on the host | Go, Node 24 with yarn, and Playwright run in pinned containers through `hack/tool.sh` (proposal) | The host has no Go, Node 22 instead of 24, and no yarn; the host rules forbid installing tools ai-sandbox provides, and these are not ours to add. Question 1. |
| Proxy image | Multi-stage `docker build` (no buildx, no host Go), tagged `kagent-collab:<git-sha>` | deployment-spec 2.8. How it reaches the node is question 3. |

### The one-command rebuild

`make demo-up demo-seed PHASE=0` builds `kagent-collab-p0` from nothing and leaves it ready for `make acceptance PHASE=0`. Everything it applies is in the repo; nothing is applied by hand. The Makefile derives the names from `PHASE`:

- `CLUSTER ?= kagent-collab-p$(PHASE)`, context `kind-$(CLUSTER)`, `KUBECONFIG_FILE ?= $(HOME)/.kube/$(CLUSTER).yaml`;
- every `kubectl`, `helm` and `kagent` command passes the context or kubeconfig explicitly, as the host's kind skill requires.

So phase 1 (A2A) runs `make demo-up demo-seed PHASE=1`, then `make acceptance PHASE=0` on the new cluster, then `make demo-down PHASE=0`. In phase 0, `demo-seed` has nothing to seed (KV seeds arrive in phase 2 (KV), objects in phase 5 (objects)), so it exits cleanly.

`make demo-up` order (deployment-spec 2.10, adjusted per questions 3 and 11):

1. preflight checks (deployment-spec 2.1, plus the toolchain check from question 1);
2. `kind create cluster --name $(CLUSTER) --image $(KIND_NODE_IMAGE) --config deploy/kind/kind-config.yaml` (skipped if it exists);
3. namespace `observability`, `otel-lgtm`, `collab-collector`;
4. `kagent install` with the key read into the environment of that one process, never printed;
5. Gateway API CRDs v1.6.3, agentgateway v1.7.0, Gateway `kagent-edge`, HTTPRoutes;
6. RustFS wiring (question 11);
7. owner JWT Secret if missing, `kagent-front`, proxy RBAC, ConfigMap, image build and load, Deployment, Service, RemoteMCPServer `collab`;
8. ModelConfig `collab-haiku` and the test Agents `echo-a`, `echo-b`;
9. wait for every Deployment to be Available, every Agent `Ready=True`, and the proxy's `/readyz`.

## 3. Task list

Fifteen build tasks, each sized for one agent session. Every task depends on the go-ahead gate `kc-ef8.2`, and the test gate `kc-ef8.3` depends on every task. Bead IDs are in section 4.

```
gate kc-ef8.2
 ├─ T1 scaffold and toolchain
 │   ├─ T2 actor-JWT verifier port
 │   ├─ T3 test fakes and kagent API copy
 │   │   ├─ T4 proxy skeleton (config, telemetry, server, readiness)
 │   │   │   ├─ T7 Agent cache and open-mode policy
 │   │   │   └─ T9 live view and /ui/api (also needs T7)
 │   │   └─ T5 kagent controller clients
 │   │       └─ T6 identity (also needs T2, T4)
 │   │           ├─ T8 MCP layer, collab_whoami, collab_list (also needs T7)
 │   │           └─ T10 minimal external entry and task watcher (also needs T9)
 │   ├─ T11 minimal /ui System view (also needs T9)
 │   └─ T12 deployment A: cluster, observability, kagent, edge, kagent-front
 │       └─ T13 deployment B: proxy and test Agents on the cluster (also needs T8, T10, T11)
 │           ├─ T14 e2e kit and phase 0 acceptance tests
 │           └─ T15 ui-e2e for phase 0
 └─ kc-ef8.6 checklist (after T14, T15) ─> kc-ef8.3 test gate ─> kc-ef8.4 video ─> kc-ef8.5 owner review
```

Every task also keeps the docs true: if what it builds contradicts an `ai/` doc, it fixes the doc in the same PR (owner decisions still win).

### T1. Repo scaffold and containerised toolchain

- **Contract.** `go.mod` (module `kagent-collab/proxy`), a `cmd/collab-proxy` that builds and serves `/healthz` only, `.gitignore`, the `Makefile` with the test and build targets (`test`, `test-contract`, `ui`, `ui-test`, `proxy-image`) and the `demo-preflight` target, the `Dockerfile` (UI stage, Go stage, runtime stage), and `hack/tool.sh`, which runs `go`, `yarn` and Playwright in pinned images (`golang:1.27.x`, `node:24.x` with corepack and yarn 4.9.0, `mcr.microsoft.com/playwright:<version>`), mounting the repo and, for contract tests, the Docker socket so testcontainers work. The Make targets call `hack/tool.sh`. If the owner prefers host tools (question 1), `hack/tool.sh` calls them directly instead.
- **Tests.** `unit`: one trivial Go test and one Vitest test run green through `make test`. `make proxy-image` builds. `make demo-preflight` passes on the host and fails with a clear message when, for example, the key file is missing (checked by renaming a dummy path through a variable, never by touching the real key).
- **Files.** `go.mod`, `go.sum`, `Makefile`, `Dockerfile`, `.gitignore`, `hack/tool.sh`, `hack/preflight.sh`, `cmd/collab-proxy/main.go`, `ui/package.json`, `ui/.yarnrc.yml`.

### T2. Actor-JWT verifier port (`internal/authn`)

- **Contract.** identity.md "Verifier": copy `Verify`, `SessionID`, `NewActorJWTVerifier` and `validateIssuerURL` from kagent `go/core/internal/substrate/actor_jwt.go` at `558e3d7`, with only two changes: the audience comes from `identity.audience` (`kagent-collab`) and the leeway from `identity.clockLeeway`. Header handling before `Verify`: exactly one `Authorization`, scheme `Bearer`, non-empty, at most 131072 bytes. Fixed error text; the token is never logged.
- **Tests.** `unit: identity/verify-*` as listed in identity.md (ES256/RS256 pass; HS256 and `none` fail; `kid`, `alg`, `use` cases; time claims and ±leeway; issuer and audience cases including `kagent-runtime`; `sub` and actorName shapes; discovery failures; JWKS rotation within 1 min), plus kagent's own `actor_jwt_test.go` vectors, and the header-handling cases.
- **Files.** `internal/authn/verifier.go`, `internal/authn/verifier_test.go`, `internal/authn/header.go`, `internal/authn/header_test.go`.

### T3. Shared test fakes and the kagent API copy (`internal/testkit`)

- **Contract.** Copy kagent v1.0.1's generated package into `internal/kagent/apiv1/` (all files of `go/api/gen/kagent/api/v1`, header naming the source and commit). Build the shared fakes from test-strategy.md, phase-0 subset:
  - `fakecontroller`: one h2c listener serving gRPC `SessionService` (`CreateSession`, `GetSession`, `ListSessions{all_creators, agent}` with paging), `AgentIdentityService/ResolveAgentIdentity`, and the A2A JSON-RPC endpoint `/agents/{ns}/{name}` (`SendMessage`, `GetTask`) with the `A2A-Version: 1.0` check (`-32009` without it), the busy error (`-32004`, `UNSUPPORTED_OPERATION`), scripted task states and final output (one text part, as on the kagent harness; also the artifacts-with-tool-parts shape), owner-auth checks for `trusted-proxy` and `insecure`, `Unavailable` and slow responses. It records every request with `authorization`, `x-user-id`, `traceparent` and `a2a-version`. Strict: an unscripted call fails the test.
  - `fakejwks`: OIDC discovery and JWKS over `httptest` with TLS, test-signed keys, and a minting helper.
  - `spanrecorder`: `tracetest.SpanRecorder` plus an in-memory log exporter, with assertion helpers.
- **Tests.** `contract: testkit/fakecontroller-fidelity` (compile-time: the fake implements the copied server interfaces; a smoke test drives each scripted behaviour). The fakes' own behaviour is exercised by T5 and T6.
- **Files.** `internal/kagent/apiv1/*.go`, `internal/testkit/fakecontroller/*.go`, `internal/testkit/fakejwks/*.go`, `internal/testkit/spanrecorder/*.go`.

### T4. Proxy skeleton: config, telemetry, server and readiness

- **Contract.**
  - `internal/config`: loads `/etc/collab/config.yaml` with the glossary keys and defaults that phase 0 uses (`identity.*`, `owner.*`, `kagent.controllerAddr`, `mcp.{tools, callTimeout, maxRequestBytes}`, `policy.mode.*`, `a2a.watch.pollInterval`, `a2a.createTimeout`, plus `phase`, `grafanaBaseUrl` and the telemetry endpoint). Unknown keys are an error.
  - `internal/telemetry`: resource `service.name=kagent-collab`, `service.namespace=kagent`, `service.version`; OTLP gRPC traces, logs (slog bridge) and metrics; JSON logs to stdout as well; batch delay 200 ms, metric interval 5 s; helpers for spans and `event.name` log records.
  - `cmd/collab-proxy`: one HTTP server on `:8090` with `/healthz` (liveness) and `/readyz`, which turns true once, after the registered readiness inputs (JWKS loaded, owner probe, informers synced) all report done; later outages don't flip it (identity.md "Readiness").
- **Tests.** `unit`: config defaults, overrides and unknown-key errors. `contract: telemetry/attributes` (skeleton part: resource attributes, every log record carries trace context, and a scan that no record contains a configured secret value). `/readyz` stays 503 until every input reports, then 200.
- **Files.** `internal/config/*.go`, `internal/telemetry/*.go`, `cmd/collab-proxy/main.go`, `internal/readiness/` (or inside `cmd/`; small).

### T5. kagent controller clients (`internal/kagent`)

- **Contract.**
  - gRPC over h2c to `kagent.controllerAddr`, `otelgrpc`-instrumented: `CreateSession{agent, request_id, name}`, `ListSessions{all_creators, agent, page}`, `ResolveAgentIdentity` (empty request, `authorization: Bearer <actor token>` metadata, deadline `identity.controllerTimeout`). Owner credentials come from an `OwnerAuth` the caller passes in; the actor token is used only for `ResolveAgentIdentity`.
  - A2A JSON-RPC over HTTP, `otelhttp`-instrumented: `SendMessage` with `returnImmediately` and `GetTask`, always with `A2A-Version: 1.0` and the injected `traceparent`. The busy error is returned as a typed `ErrBusy`; other errors keep their JSON-RPC code. Task results keep every part, in order, unchanged (never alter LLM output).
- **Tests.** `contract: kagent/*` against the fakecontroller: each call's request shape and headers; owner auth in both modes; `ErrBusy` mapping; `-32009` when the header is missing (the client never omits it); timeouts; parts preserved byte for byte (artifacts with text, `function_call` and `function_response` data parts).
- **Files.** `internal/kagent/grpc.go`, `internal/kagent/a2a.go`, `internal/kagent/errors.go`, tests beside them.

### T6. Identity (`internal/identity`)

- **Contract.** identity.md in full for phase 0: `Resolver.Resolve` (verify locally, then `ResolveAgentIdentity` with the same token, consistency checks, `Principal` with live labels), the resolution cache keyed by `(session_id, actorUID)` with TTL min(`identity.cacheTTL`, token `exp`) and single-flight, no negative caching; `Directory.LookupSession` (the owner lookup shim, paging, 10 s positive cache); `OwnerAuth` for `trusted-proxy` (Secret file `owner.tokenFile`, re-read on change, refusing `kubernetes.io` claims or `system:serviceaccount:` subjects; `PrincipalID()` equal to kagent's) and `insecure` (`X-User-Id`); readiness inputs (first JWKS load, one owner `ListSessions{limit: 1}`; a mismatch logs "owner.mode does not match controller auth mode" and stays not ready); the error mapping table; span `identity.resolve` with `collab.identity.cache`.
- **Tests.** `contract: identity/resolve-*`, `identity/lookup-*`, `identity/owner-*` as listed in identity.md, including the 50-parallel single-flight case and the scan that the token never appears in logs, spans or error bodies.
- **Files.** `internal/identity/{resolver,directory,owner,cache,errors}.go`, tests beside them.

### T7. Agent cache and open-mode policy

- **Contract.** `internal/reconciler`: a controller-runtime manager in the proxy (no leader election), an informer on `agents.api.kagent.dev/v1alpha3` (metadata, labels, UID, annotations and `spec.template.inline.description`), `Cache.GetAgentMeta` and `Cache.ListAll("Agent")`, and the "informers synced" readiness input. No collab CRDs yet (phase 2 (KV) onward). `internal/policy`: the `Engine` interface from policy.md with open mode only: `Decide` allows and records `collab.policy.decision`, `Verbs` returns every verb for the kind. The annotation parser and enforce mode come in phase 4 (enforcement for A2A, KV and channels). RBAC needed: get, list and watch on `agents`.
- **Tests.** `contract: crds/agent-cache` with envtest and kagent's Agent CRD copied into `deploy/crds/kagent/`: an Agent create, label change and delete are visible through `GetAgentMeta` within 2 s; `ListAll` order is stable. `unit: policy/open-mode`: open mode allows with no rules and reports every verb.
- **Files.** `internal/reconciler/*.go`, `internal/policy/{engine,open}.go`, `deploy/crds/kagent/*.yaml`, tests.

### T8. MCP layer with `collab_whoami` and `collab_list`

- **Contract.** mcp-layer.md for the `core` group: `POST /mcp` only (405 for `GET` and `DELETE`), stateless go-sdk handler, every request authenticated through `identity.Resolver` (401 `unauthenticated`, 503 `unavailable`), 1 MiB body limit (413), 25 s call deadline, typed error object, `mcp.tools` filtering (`[core]` in phase 0), panic recovery to `internal`. `collab_whoami` returns `session_id`, `agent{namespace, name, uid, labels}`, `short_id` and `modes` (no `writer_of` until phase 3 (channels)). `collab_list` returns Agents (other than the caller) with `description` and, in open mode, verb `send`; `kind` other than `Agent` is accepted but returns nothing until its CRD exists, and `kind: Foo` is `invalid_argument`. Span `mcp.tool/<name>` with `collab.session_id`, `collab.agent`, `collab.tool`, `gen_ai.conversation.id`, `gen_ai.agent.id`, `collab.parent_source` (`header`, `session_turn` or `none`) and `error.code`.
- **Tests.** `contract: mcp/*` transport cases (no auth → 401 and no component call; identity unavailable → 503; 405s; no `Mcp-Session-Id` issued, a made-up one is ignored; 1 MiB + 1 → 413; re-initialize per call works; proxy restart between calls), the tool-list case for `[core]`, golden `inputSchema` JSON, per-tool happy path and error mapping, the 25 s deadline and panic cases, `collab_whoami` principal and `short_id`, `collab_list` open mode and bad kind. `contract: telemetry/parent-source`.
- **Files.** `internal/mcp/{server,auth,errors,tools_core}.go`, `internal/mcp/testdata/*.json`, tests.

### T9. Live view and the `/ui/api` backend

- **Contract.** `internal/liveview`: the view model, `Sink`, the SSE ring (epoch per start, `seq`, newest 5,000 events, `since` and `Last-Event-ID`, `resync`, `retry: 2000`, `: hb` every 15 s, slow subscribers dropped), caps of 2,000 edges, turns and messages. `internal/admin`: `GET /ui` → 308, assets with immutable caching, SPA fallback with `no-cache`, `/ui/api/*` never falls back to HTML, one error body shape; `GET /ui/api/snapshot` with `epoch`, `seq`, `phase`, `policy`, `catalog.agents` (from the Agent cache), `sessions`, `edges`, `turns`, `recentTraces` (the proxy's root spans), `build`, and empty lists for what later phases fill; `GET /ui/api/events`; `GET /ui/api/health` with the five checks every 5 s (controller via owner `ListSessions{limit: 1}`, agentgateway TCP connect to `kagent-edge.kagent.svc:8080`, collector `GET :13133/`, otel-lgtm `GET :3000/grafana/api/health`) and `grafanaBaseUrl`; `GET /ui/api/messages/{id}`; the actor-JWT accident guard on `/ui/api/*` and `/v1/*`.
- **Tests.** `unit`: live-view reducers and the SSE ring. `contract: liveview/sse`, `contract: liveview/messages`, `contract: admin/serving`, `contract: ui/types` (Go emits sample JSON for the snapshot and every event type; T11's Vitest test parses it).
- **Files.** `internal/liveview/*.go`, `internal/admin/{serve,api,health,guard}.go`, `internal/admin/uidist/.keep`, `test/fixtures/ui-types/*.json`, tests.

### T10. Minimal external entry and task watcher

This is the smallest A2A path the phase-0 checks need (section 9, question 4). Phase 1 (A2A) grows it into the full forwarder with the inbound queue, envelope, provenance, loop guard and automatic replies.

- **Contract.** `POST /agents/{ns}/{name}` on the proxy (A2A JSON-RPC `SendMessage` body):
  - without a `contextId`: `CreateSession` as the owner (waits up to `a2a.createTimeout`, `unavailable` on timeout) with a readable name (`<agent>-<short_id>`), emits `collab.session.created`, then `SendMessage` with `returnImmediately`, and returns the session ID and task ID;
  - with a `contextId`: checks the session belongs to the Agent (`LookupSession`), then `SendMessage`. In phase 0 a busy session returns the busy error to the caller unchanged; there is no queue yet;
  - a task watcher polls `GetTask` every `a2a.watch.pollInterval` (2 s) until the task leaves `submitted`/`working`, then emits `collab.turn.ended` and keeps the task's final parts verbatim in the message record;
  - spans: a SERVER root span for the request, `a2a.enqueue` and `a2a.deliver` (the delivery carries `traceparent` to the controller), and `a2a.watch`; the root span's trace ID goes into `recentTraces`;
  - live-view events `session`, `edge` and `turn` through the `Sink`, with the external caller shown as `actor: visualizer`.
- **Tests.** `contract: a2a/external-entry-*` with the fakecontroller: sessionless request creates once then sends, with owner auth, `A2A-Version` and `traceparent`; a session-bearing request checks ownership (`not_found` for another Agent's session); `CreateSession` slower than 20 s → `unavailable`; the watcher ends on each terminal state and on `input-required`; reply parts recorded unchanged. `contract: telemetry/queue-context` (phase-0 part: `a2a.deliver` parented on `a2a.enqueue`, outgoing `traceparent` names `a2a.deliver`). `contract: telemetry/automatic-reply` is phase 1.
- **Files.** `internal/a2a/{entry,watcher,records}.go`, tests.

### T11. Minimal `/ui`: shell and System view

- **Contract.** ui-spec §2.1, §2.4 and §6 (phase 0 row), ui.md: the app at base `/ui/` with `react-router-dom` `basename: '/ui'`; theme copied from kagent v1.0.1 with a source header; `AppShell` (only the System tab in phase 0, no policy badges because no primitive exists yet, connection pill, Grafana link, theme toggle, footer with the four health items, phase and build); `SystemView` (backends with health, the kagent Agent list with links to the kagent UI, collab objects (empty in phase 0, with the ui-spec empty state), recent traces with Grafana links built from `grafanaBaseUrl`); the store reducer with `useSyncExternalStore`, snapshot-then-SSE loading, gap and epoch handling; the empty, reconnecting, offline and telemetry-delayed states; the `data-testid`s of ui-spec §9.1 that exist in phase 0. `make ui` copies `ui/dist` into `internal/admin/uidist`.
- **Tests.** `unit` (Vitest): reducer (snapshot then events, duplicates, gaps, epoch change, caps), SSE id parsing, Grafana link building. `ui-component` (Vitest + RTL + MSW): `SystemView` and `AppShell` with fixtures. `ui-component` (Playwright, mocked backend through `vite preview`): System view loads, empty states, offline banner, reconnect with `Last-Event-ID`, resync on a new epoch, dark and light screenshots. `contract: ui/types` (Vitest half).
- **Files.** `ui/package.json`, `ui/vite.config.ts`, `ui/index.html`, `ui/src/{main.tsx,App.tsx}`, `ui/src/api/{types.ts,client.ts}`, `ui/src/store/*`, `ui/src/components/{AppShell,SystemView}/*`, `ui/src/theme/theme.ts`, `ui/tests/*`, `ui/playwright.config.ts`.

### T12. Deployment A: cluster, observability, kagent, edge and front

- **Contract.** `make demo-up` steps 1 to 5 and the `kagent-front` part of step 7, plus `make demo-down`, for `CLUSTER=kagent-collab-p$(PHASE)`:
  - `deploy/kind/kind-config.yaml` (copy of kagent's, source header); `KIND_NODE_IMAGE` pin checked against `ai-sandbox-kind-image`;
  - `deploy/manifests/observability/`: namespace, `otel-lgtm` (`grafana/otel-lgtm:0.41.2`, Grafana sub-path env, 2 GiB / 1 CPU limits, Service with 3000, 4317, 4318, 3200, 3100, 9090), `collab-collector` (`otel/opentelemetry-collector-contrib:0.141.0` as measured, ConfigMap with the full pipelines of observability.md: `health_check` on 13133, `memory_limiter`, `transform/drop_tool_payloads`, batch 200 ms, `filelog` with the `container` operator, `json_parser`, `trace_parser`, `k8sattributes` by pod UID, `resource/service_name`; ServiceAccount, ClusterRole and binding; DaemonSet with hostPath `/var/log/pods` read-only; Service 4317, 4318, 13133);
  - `deploy/kind/kagent-cli.yaml`, `deploy/kind/kagent-values.yaml` (trusted-proxy, telemetry to `collab-collector`, `disableAskUser: true`), and the `kagent install` step that reads `~/.secrets/claude-api-key` into one process's environment, never printing it, with `set +x`;
  - how `bin/kagent` v1.0.1 is obtained (question 2);
  - Gateway API v1.6.3 CRDs, agentgateway v1.7.0 charts, `deploy/manifests/edge/` (Gateway `kagent-edge`, HTTPRoutes `collab-writers` and `kagent-a2a` as in deployment-spec 2.5);
  - `hack/mint-demo-jwt.sh` (only if the Secret is missing) and `deploy/manifests/collab/kagent-front.yaml` (nginx pinned by digest, envsubst template, `/healthz`);
  - `make demo-down PHASE=<n>` deletes only `kagent-collab-p<n>` and its kubeconfig file.
  - Doc alignment in the same PR: deployment-spec.md and test-strategy.md switch from `kagent-collab-demo` to `kagent-collab-p<n>` and the derived context and kubeconfig; deployment-spec 2.8's "the `kagent` namespace has no NetworkPolicies of its own" gains "except `substrate-kagent-default`, which kagent's WorkerPool creates and which selects only worker pods".
- **Tests.** `contract: telemetry/collector` (otelcol-contrib testcontainer: `otelcol validate` passes, a span and a recorded CRI filelog line reach a fake OTLP sink, and the tool-payload attributes are deleted). Deploy smoke checks run at the end of these steps on `kagent-collab-p0`: node Ready, kubeadm accepted the feature gates, `kagent-default` Harness exists, Gateway `kagent-edge` Programmed and its Service named `kagent-edge`, the collector's health endpoint answers, Grafana answers under `/grafana/`, and the kagent UI through `kagent-front` lists Agents (a `curl` with no token gets none). `make demo-down PHASE=0` then `make demo-up PHASE=0` rebuilds cleanly (record the time).
- **Files.** `Makefile` (demo targets), `hack/demo-up.sh` and friends, `deploy/kind/*`, `deploy/manifests/observability/*`, `deploy/manifests/edge/*`, `deploy/manifests/collab/kagent-front.yaml`, `hack/mint-demo-jwt.sh`, `ai/deployment-spec.md`, `ai/architecture/test-strategy.md`.

### T13. Deployment B: the proxy and the test Agents on the cluster

- **Contract.** `make demo-up` steps 6 to 9 and `make demo-forward`, `demo-status`, `demo-reset`, `demo-seed`:
  - RustFS wiring (question 11): Secret copy to `collab-rustfs-credentials` without printing it, Service `collab-rustfs` (80 → 9000), NetworkPolicy `collab-rustfs-ingress` admitting `app=atenet-egress` and pods labelled `collab.kagent.dev/rustfs-client: "true"` in `kagent`, EgressPolicy `collab-rustfs`;
  - proxy: ClusterRole and binding (phase 0 needs only Agents get/list/watch and events create/patch; the collab CRD rules arrive with the CRDs), ConfigMap `kagent-collab` (`phase: 0`, `mcp.tools: [core]`, owner mode, identity issuer and CA file), Deployment `kagent-collab` (1 replica, `Recreate`, labels, Secret mounts, the `substrate-servicedns` ClusterTrustBundle projection copied from the controller Deployment, probes, resources), Service `kagent-collab`, RemoteMCPServer `collab`;
  - image: `make proxy-image` then load it into the node (question 3), tag `<git-sha>`;
  - demo and test objects: `deploy/manifests/demo/modelconfig.yaml` (`collab-haiku`, `stream: false`), `test/e2e/manifests/` `echo-a` and `echo-b` on Harness `kagent-default` with ModelConfig `collab-haiku` and tools `[collab_whoami, collab_list]` from RemoteMCPServer `collab`, phase-0 prompts as ConfigMap keys (phase 1 (A2A) switches to its own keys);
  - the wait step: Deployments Available, Agents `Ready=True` (golden snapshot built), proxy `/readyz` 200. It does **not** wait for RemoteMCPServer tool discovery: with `actorJwt` set, kagent reports `Accepted=True/DiscoveryDisabled` and never lists tools (seen in the spike export; source `remotemcpserver/reconciler.go`);
  - `demo-forward`: the systemd user template from deployment-spec 2.11, parameterised by cluster (question 13); `demo-status`; `demo-reset` (phase 0: nothing to clear yet, prints so); `demo-seed` (phase 0: nothing to seed, exits 0).
  - Doc alignment: agents-and-harness.md's "RemoteMCPServer `collab` is `Ready` and `status.discoveredTools` includes every tool" becomes "`Accepted=True`, reason `DiscoveryDisabled`".
- **Tests.** `kubectl apply --dry-run=server` of every manifest on the cluster; deploy smoke checks: Agents `Ready=True`, proxy `/readyz` 200 (which already proves the JWKS load through the ClusterTrustBundle and the owner probe in trusted-proxy mode), RemoteMCPServer `Accepted=True`; a `kagent-collab:8090/healthz` request from a pod labelled `collab.kagent.dev/rustfs-client` and a plain request to `collab-rustfs.ate-system.svc.cluster.local:80` from that pod (admitted), and the same from an unlabelled pod (refused).
- **Files.** `deploy/manifests/collab/*`, `deploy/manifests/demo/*`, `test/e2e/manifests/*`, `Makefile`, `hack/*`, `ai/architecture/agents-and-harness.md`.

### T14. e2e kit and phase 0 acceptance tests

- **Contract.** `test/e2e/e2ekit`: proxy client (`/ui/api/*`, SSE, external entry), kagent client as the owner, Tempo and Loki query clients, `Eventually`, failure capture to `test/e2e/out/<test>/`. `make e2e PHASE=0` checks its preconditions first (context, `/ui/api/health` all ok, key file present, `snapshot.phase ≥ PHASE`) and runs serially. `make acceptance PHASE=0` runs `e2e` then `ui-e2e`. The tests and the spikes they record are in section 6. Results go into `ai/spikes/observability.md` (S-OBS-1, 2, 3, 6 and the paper part of 7) and `ai/spikes/README.md` (the re-run checks).
- **Tests.** The e2e tests themselves: `P0/spikes-recorded`, `P0/proxy-ready`, `P0/whoami`, `P0/identity-one-audience`, `P0/create-then-send`, `P0/telemetry`, `P0/turn-end-lag`, `P0/edge-routing`, `P0/fake-fidelity` (section 6). Model-driven assertions retry once (marked `flaky-model`); proxy-side ones never retry.
- **Files.** `test/e2e/e2ekit/*.go`, `test/e2e/phase0/*_test.go`, `test/e2e/manifests/{echo-one-audience,collab-one-audience}.yaml`, `Makefile`, `ai/spikes/observability.md`, `ai/spikes/README.md`, `ai/architecture/test-strategy.md` (adds the new test IDs).

### T15. ui-e2e for phase 0

- **Contract.** `test/ui-e2e/` Playwright (Chrome project only, run through `hack/tool.sh` with host networking to reach the port-forwards): `ui-e2e: P0/system-view` (System view loads; the four `footer-health-*` read "ok"; the Agent list contains `echo-a` and `echo-b`; at least one recent trace has a Grafana link that resolves); `ui-e2e: P0/kagent-sidebar` (a session the proxy creates through its external entry shows in the kagent UI's sidebar, through `kagent-front`, with its readable name: the trusted-proxy check of identity.md). Fails on any browser console error. Traces and video kept on failure.
- **Tests.** The two ui-e2e tests above.
- **Files.** `test/ui-e2e/playwright.config.ts`, `test/ui-e2e/phase0/*.spec.ts`, `Makefile`.

## 4. Task beads

| Task | Bead | Depends on (besides `kc-ef8.2`) |
| --- | --- | --- |
| T1 scaffold and toolchain | `kc-ef8.7` | — |
| T2 actor-JWT verifier port | `kc-ef8.8` | T1 |
| T3 test fakes and kagent API copy | `kc-ef8.9` | T1 |
| T4 proxy skeleton | `kc-ef8.10` | T3 |
| T5 kagent controller clients | `kc-ef8.11` | T3 |
| T6 identity | `kc-ef8.12` | T2, T4, T5 |
| T7 Agent cache and open-mode policy | `kc-ef8.13` | T4 |
| T8 MCP layer and core tools | `kc-ef8.14` | T6, T7 |
| T9 live view and `/ui/api` | `kc-ef8.15` | T4, T7 |
| T10 minimal external entry and task watcher | `kc-ef8.16` | T5, T6, T9 |
| T11 minimal `/ui` System view | `kc-ef8.17` | T1, T9 |
| T12 deployment A | `kc-ef8.18` | T1 |
| T13 deployment B | `kc-ef8.19` | T8, T10, T11, T12 |
| T14 e2e kit and phase 0 acceptance | `kc-ef8.20` | T13 |
| T15 ui-e2e for phase 0 | `kc-ef8.21` | T13 |

`kc-ef8.6` (the carried-over checklist) depends on T14 and T15; `kc-ef8.3` (test gate) depends on every task and on `kc-ef8.6`.

## 5. Test tiers in this phase

| Tier | Command | Phase 0 content |
| --- | --- | --- |
| `unit` | `make test` | verifier, config, policy open mode, live-view reducers and SSE ring, UI reducer and selectors |
| `contract` | `make test-contract` | testkit, kagent clients, identity, crds/agent-cache (envtest), mcp, telemetry, liveview, admin, ui/types, a2a external entry, collector (testcontainer) |
| `ui-component` | `make ui-test` | System view and shell with MSW and with Playwright route mocks |
| `e2e` | `make e2e PHASE=0` | section 6, real Haiku on `kagent-collab-p0` |
| `ui-e2e` | `make ui-e2e PHASE=0` | `P0/system-view`, `P0/kagent-sidebar` |

The test gate `kc-ef8.3` runs `make test test-contract ui-test acceptance PHASE=0` on a cluster just built by `make demo-up demo-seed PHASE=0`, and records commands, counts and results.

## 6. Acceptance checks and where they live

From test-strategy.md (phase 0 list), identity.md (e2e), observability.md (S-OBS spikes), deployment-spec.md §4, and `kc-ef8.6`.

| Check | What passes | Task |
| --- | --- | --- |
| `e2e: P0/spikes-recorded` | Every phase-0 spike in owner-decisions has a recorded result under `ai/spikes/` (a list in the test maps each spike to its file and row). | T14 |
| `e2e: P0/proxy-ready` (`kc-ef8.6`) | `/readyz` 200; the owner-mode probe passed in `trusted-proxy` mode. | T14 |
| `e2e: P0/whoami` (`kc-ef8.6`, and "`ResolveAgentIdentity` with a session's forwarded token, called by the proxy itself") | `echo-a`, asked through the proxy's external entry to call `collab_whoami`, gets its own namespace, name, UID and session ID, read from the `mcp.tool/collab_whoami` span attributes and the proxy's records, not from the model's text. That call can only succeed if the proxy forwarded the session's token to `ResolveAgentIdentity`. | T14 (needs T8, T10) |
| `e2e: P0/identity-one-audience` | `echo-one-audience` (RemoteMCPServer `collab-one-audience`, `aud: [kagent-collab]` only) gets `unauthenticated`; the proxy's span shows the controller refused the token. | T14 |
| `e2e: P0/create-then-send` (`kc-ef8.6`) | The proxy creates a session, then sends to it; the session is visible to the owner in kagent `ListSessions`, with its readable name; the task reaches a terminal state. | T14 (needs T10) |
| `e2e: P0/telemetry`: S-OBS-1 | Spans from `kagent-collab`, `kagent-controller` and the runtime (`a2a.request`, `invoke_agent echo_a`, with `gen_ai.conversation.id` = the session ID) in Tempo within 10 s. agentgateway: recorded yes or no (question 10). | T14 |
| `e2e: P0/telemetry`: one trace (`kc-ef8.6`, S-OBS-2 in its phase-0 form) | One external-entry request gives one trace: proxy root → `a2a.deliver` → controller → runtime turn → `execute_tool collab_whoami` → `mcp.tool/collab_whoami`, no orphan root, 5 of 5 runs; `collab.parent_source` recorded. The full S-OBS-2 chain (`a2a_send` and an automatic reply) is phase 1 (question 5). | T14 |
| `e2e: P0/telemetry`: S-OBS-6 | Loki has lines from `kagent`, `ate-system`, `agentgateway-system`, the proxy and an actor (worker pod); a proxy JSON line links to its trace. | T14 |
| `e2e: P0/turn-end-lag` (`kc-ef8.6`, S-OBS-3) | The watcher's `collab.turn.ended` comes about one poll interval (≤ 2 s plus slack) after the end of the runtime's `a2a.request` span; the numbers are recorded. | T14 (needs T10) |
| S-OBS-7 (`kc-ef8.6`) | Phase 0: a written check that maps every widget in ui.md "Widget data sources" to the `Sink` call and the phase that emits it, in `ai/spikes/observability.md`. The live check, with both scenarios, runs at the phase 3 (channels) gate (question 6). | T14 |
| `e2e: P0/edge-routing` (deployment-spec §4) | Through `kagent-edge`, `/agents/kagent/pr-reviewer` reaches the proxy (its own `not_found` error shape, since the Agent arrives in phase 1) and `/agents/kagent/echo-a` reaches the controller. | T14 |
| `e2e: P0/fake-fidelity` (`kc-ef8.6`) | The fakecontroller's scripted calls (create, list, resolve, send, get task, busy) succeed with the same shapes against the real controller. | T14 |
| `ui-e2e: P0/system-view` (`kc-ef8.6`) | As in T15. | T15 |
| `ui-e2e: P0/kagent-sidebar` (deployment-spec §4 trusted-proxy check) | A proxy-created session is in the kagent UI sidebar for the UI user. | T15 |
| Node image and feature gates (deployment-spec §4) | `make demo-up` succeeds on the ai-sandbox image; recorded. | T12 |
| Harness built-ins and reasoning (deployment-spec §4) | Already passed on the switched config (spikes/README.md); re-checked in `P0/whoami`'s trace: `generate_content` reports 0 reasoning tokens and the model request offers no `ask_user`. | T14 |
| gVisor on WSL2 | Implied by every e2e turn on `kagent-collab-p0`. | T14 |
| RustFS paths (deployment-spec §4) | Network path smoke checks in T13; the full presign and upload checks run in phase 5 (objects). | T13 |
| Capacity (deployment-spec §3.3) | Phase 0 records the idle node memory of `kagent-collab-p0` and the memory during the e2e run; the full both-scenario measurement waits (question 7). | T14 |

`kc-ef8.6` stays open as the checklist for its items above and is closed when T14 and T15 have recorded them.

## 7. Deployment gaps found in the spike export

The export of `kagent-collab-dev` (`/home/claude/scratch/kagent-collab-dev-export/`) was compared with deployment-spec.md. Objects applied by hand (they carry `kubectl.kubernetes.io/last-applied-configuration`) were: `collab-collector` (ConfigMap, DaemonSet, Service), `otel-lgtm` (Deployment, Service), Gateway `kagent-edge`, HTTPRoutes `collab-writers` and `kagent-a2a`, Service `collab-rustfs`, NetworkPolicy `collab-rustfs-ingress`, ModelConfig `collab-haiku`, and the spike-only objects. Every piece the demo needs is already named in deployment-spec.md; these are the differences, each turned into a plan item:

| # | Gap | Plan item |
| --- | --- | --- |
| G1 | `otel-lgtm` had no Grafana sub-path settings (`GF_SERVER_SERVE_FROM_SUB_PATH`, `GF_SERVER_ROOT_URL`) and no CPU limit. The UI's Grafana links and the `/grafana/api/health` check need the sub-path. | T12 |
| G2 | `collab-collector` ran a cut-down spike config: no `health_check` extension on 13133 (the Service and `/ui/api/health` need it), no `memory_limiter`, no `json_parser`/`trace_parser` (log-to-trace links), no `k8sattributes` and no ClusterRole for it, batch 2 s instead of 200 ms, and it excluded the whole `observability` namespace instead of its own pod. Its ServiceAccount and the namespace were created by hand and not exported. Image `0.141.0` is the measured pin. | T12 |
| G3 | `collab-rustfs-ingress` admitted every pod in `kagent`; deployment-spec narrows it to pods labelled `collab.kagent.dev/rustfs-client: "true"` plus `atenet-egress`. The proxy Deployment and the seed Job carry that label. | T13 |
| G4 | No EgressPolicy file was in the export, although `echo-b` referenced `collab-rustfs`. Its spec comes from agents-and-harness.md. | T13 |
| G5 | `collab-writers` routed only `/agents/kagent/platform-incident-responder`, to the spike's echo server. The repo version routes all three writer paths to `kagent-collab:8090`. | T12 |
| G6 | agentgateway tracing was never configured (deployment-spec 2.5 asks for export to `collab-collector` and `traceparent` propagation). | T12, question 10 |
| G7 | `kagent-front` did not exist: the spike injected the token from Playwright. It is new work. | T12 |
| G8 | The RemoteMCPServer status with `actorJwt` is `Accepted=True/DiscoveryDisabled` with no discovered tools. agents-and-harness.md expects `Ready` and `discoveredTools`; the wait step must not wait for them. | T13 (and doc fix) |
| G9 | `echo-a` and `echo-b` pointed at the spike's `spike-collab` server, and `echo-b` at the spike's `spike-sink` EgressPolicy. The repo versions use RemoteMCPServer `collab`, no spike egress, and phase-keyed prompts. | T13 |
| G10 | Namespace `kagent` does have one NetworkPolicy, `substrate-kagent-default`, created by kagent's WorkerPool; it selects only worker pods, so the proxy is unaffected. deployment-spec 2.8 says the namespace has none. | T12 (doc fix) |
| G11 | The atelet in the spike ran without `--localhost-registry-replacement`, and nothing needed it, because no actor image comes from a local registry. That makes `deploy/kind/atelet-kind.yaml` and probably the `kind-registry` container unnecessary. | question 3 |
| G12 | Host prerequisites: there is no kagent CLI and no `/home/claude/src/kagent` checkout (`KAGENT_SRC`) on the host, no Go, Node is 22 (kagent's UI stack wants ≥ 24.13), and there is no yarn. | T1, T12, questions 1 and 2 |

Checked and **not** a gap: the kagent Helm values in the export match `kagent-values.yaml` in deployment-spec 2.3. The other keys (`grpcReflection`, Substrate endpoints, client certificates, `substrateWorkerPool`) are set by the `kagent install` CLI itself (`go/core/pkg/install/plan.go`). ModelConfig `collab-haiku` matches. No credential from the export was copied into the repo.

Not carried over (spike-only): Agents `adk-a`, `adk-stream`, `adk-nostream`, `echo-c`; Harness `collab-claude`; ModelConfig `spike-haiku-nostream`; RemoteMCPServer `spike-collab`; Deployments, Services and ConfigMaps `spike-echo`, `spike-sink`, `spike-presign`, `spike-presign2`, `spike-url`. `default-model-config`, the other Harnesses and everything Helm-managed come from `kagent install`.

## 8. Risks

- **Toolchain in containers.** Contract tests start testcontainers from inside the Go container, which needs the Docker socket mounted and `TESTCONTAINERS_HOST_OVERRIDE`; e2e and ui-e2e containers need host networking to reach the port-forwards on 127.0.0.1. If this is fiddly, it eats T1's session. Question 1 offers host tools instead.
- **Copied kagent API code drifts** only if kagent is upgraded; the copy names its commit, and `P0/fake-fidelity` checks the real controller.
- **Trust for the IdP.** The proxy needs the `servicedns.podcert.ate.dev/identity` ClusterTrustBundle projection to verify `https://idp.ate-system.svc`; the spike used `-k`. If the projection does not mount as the controller's does, `/readyz` never turns true. T13 copies it verbatim from the controller Deployment.
- **Haiku variance.** `P0/whoami` depends on the model calling one tool. The prompt names the tool exactly, the assertion reads the proxy's span, and the test retries once.
- **Sandbox DNS.** Every URL a session uses must be a FQDN (spikes). The RemoteMCPServer URL is already one; any new URL in later phases must be too.
- **Memory on the host.** `kagent-collab-p0` idles at about 6 GiB. Running it beside another large kind cluster can squeeze the host; deployment-spec 2.12 has the cap.
- **Substrate #2208.** Never recreate an actor under the same name; the tests use fresh sessions and never delete and recreate test Agents mid-run (`echo-one-audience` is created once per run and deleted at the end).
- **Phase 1 overlap.** T10 builds part of phase 1's forwarder early. Keeping it small (no queue, no replies) limits the rework; phase 1's plan extends it rather than replacing it.

## 9. Open questions for the owner

1. **Toolchain on the host.** The host has no Go, has Node 22 (kagent's UI stack needs Node 24.13 or later), and has no yarn. The plan runs Go 1.27, Node 24 with yarn 4.9.0, and Playwright in pinned Docker images through `hack/tool.sh`, mounting the Docker socket so contract tests can start testcontainers. Is that acceptable, or would you rather add Go 1.27 and Node 24 to the host through ai-sandbox?
2. **Where the kagent CLI v1.0.1 comes from.** deployment-spec installs it into the repo's `bin/` with the `get-kagent` script from a kagent checkout at `/home/claude/src/kagent`, which doesn't exist on the host. The plan instead has the Makefile download the released v1.0.1 binary into `bin/` (gitignored) and check its checksum, and drops the `KAGENT_SRC` prerequisite. Is that acceptable, or should ai-sandbox provide the kagent CLI?
3. **How the proxy image reaches the kind node.** deployment-spec starts a shared `kind-registry` container on `localhost:5001`, configures containerd on the node, and adds an atelet registry replacement. The spike never needed the replacement, because no actor image is local; only the proxy pod's image is ours. The plan proposes `kind load docker-image kagent-collab:<git-sha> --name kagent-collab-p<n>` instead, and drops the registry container, the containerd registry steps and `atelet-kind.yaml`. Keep the registry as written, or switch to `kind load`?
4. **How much A2A phase 0 builds.** Three phase-0 checks (create-then-send through the proxy, the one-trace check, and the turn-end lag S-OBS-3) need the proxy to create a session, send to it and watch the task. The plan builds a minimal external entry `POST /agents/{ns}/{name}` and task watcher in phase 0 (task T10), with no queue, envelope, provenance, loop guard or automatic replies; phase 1 (A2A) extends it. Is that the right line, or should those checks move to phase 1?
5. **Trace continuity check S-OBS-2 in phase 0.** Its full form (a demo action → `echo-a` → `a2a_send` → `echo-b` → automatic reply → `echo-a` → reply to the proxy, all one trace) needs `a2a_send` and automatic replies from phase 1 (A2A). The plan runs a reduced form in phase 0 (an external-entry request → `echo-a`'s turn → its `collab_whoami` call, all one trace, and which way the MCP span found its parent) and moves the full chain into phase 1 as `P1/one-trace-per-click`. Agreed?
6. **Live-view coverage check S-OBS-7.** It runs both scenario scripts and checks that the proxy's own events feed every visualizer widget, but the scenarios arrive in phases 1 to 3. The plan does a written mapping (widget → proxy event → phase) in phase 0 and runs the live check at the phase 3 (channels) test gate. Agreed?
7. **When to measure capacity for the EC2 instance.** deployment-spec §3.3 measures peak memory while both full scenarios run, which is only possible from phase 5 (objects). Phase 0 records idle memory and memory during its e2e run on `kagent-collab-p0`. Should the full measurement be a task in phase 5 (objects) or in phase 7 (polish)?
8. **The "demo action" in phase-0 checks.** `P0/telemetry` asks for "one trace for a demo action" and `P0/system-view` for "a recent trace", but phase 0 has no demo buttons. The plan counts a request through the proxy's external entry, whose root span is listed in "Recent traces", as the demo action for phase 0. Agreed?
9. **The insecure fallback.** trusted-proxy has passed for the kagent UI, A2A sends and gRPC `CreateSession`. Should phase 0 still build the fallback (`deploy/kind/kagent-values-insecure.yaml`, `make demo-up AUTH_MODE=insecure`, and the proxy's `owner.mode: insecure` with its contract tests), or leave it out unless trusted-proxy fails?
10. **agentgateway tracing.** The spike never configured agentgateway to export traces, and S-OBS-1 lists agentgateway spans as optional. Should phase 0 spend time finding agentgateway v1.7.0's tracing settings, or record "not configured" and move on, since the demo buttons never pass through agentgateway?
11. **RustFS wiring in phase 0.** Nothing in phase 0's code uses RustFS, but deployment-spec puts the Secret copy, Service `collab-rustfs`, NetworkPolicy `collab-rustfs-ingress` and EgressPolicy `collab-rustfs` in every `make demo-up`. The plan applies them from phase 0 with a network smoke check, so the rebuild procedure is complete early. Apply them now, or only from phase 5 (objects)?
12. **The old cluster name `kagent-collab-demo`.** The docs used it before the one-cluster-per-phase rule. This plan replaces it with `kagent-collab-p<n>` everywhere (glossary updated). Is there still a use for a separately named demo cluster, for example for phase 7 (polish), or should the name be retired?
13. **Port-forwards with several clusters.** The port-forward units use fixed localhost ports (8082, 8090, 3000), so only one phase cluster can be forwarded at a time. The plan points the units at the newest `kagent-collab-p<n>` when `make demo-forward PHASE=<n>` runs. Is that acceptable during the short overlap before the previous cluster is deleted?
14. **Test Agents' phase-0 tools.** `echo-a` and `echo-b` will list only `collab_whoami` and `collab_list` in phase 0 (the core group the proxy serves), and gain `a2a_send` in phase 1 (A2A) with their phase-1 prompts. Agreed?
15. **kagent API types.** The plan copies kagent v1.0.1's generated Go package (`go/api/gen/kagent/api/v1`) into `internal/kagent/apiv1/`, rather than importing kagent's Go module, which has no Go-module tag for v1.0.1 and needs a `replace` for Substrate. Acceptable?
