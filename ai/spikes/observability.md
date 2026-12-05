# Observability spike results (phase 0 (foundations) and the phase 1 (A2A) S-OBS-2 chain)

Results of the phase-0 observability checks in [architecture/observability.md](../architecture/observability.md#phase-0-spike-trace-continuity-and-live-view-coverage). T14 (`kc-ef8.20`) recorded S-OBS-1, the phase-0 form of S-OBS-2, S-OBS-3 and S-OBS-6 below, from the phase-0 e2e tests. The full S-OBS-2 chain (`kc-dtf.6`, folded into `kc-dtf.17`) ran in phase 1 (A2A); its results are in its own section below.

All of these run as `make e2e PHASE=0` (`TestP0/telemetry`, `TestP0/turn-end-lag`, `test/e2e/phase0/`) on `kagent-collab-p0` with real Haiku; the numbers below are from the first of the two clean full runs on 2026-11-30 (both passed; bead `kc-ef8.20` has both). Every request is an external-entry request to `echo-a` asking for `collab_whoami` (the phase-0 demo action, owner decision 8), or, for agentgateway, an A2A request through `kagent-edge`.

**A finding that applies to every trace below: unexported parents.** Some spans have a parent span id that is not in the trace: the runtime's gRPC server span for `SendMessage`, the controller's `TaskStoreService/*` server spans, and the proxy's `mcp.tool/collab_whoami`. In each case the parent is a span of a Substrate network hop between the sandbox and the cluster (the actor's egress and router), which propagates `traceparent` with its own span but exports almost none (Substrate head-samples its own traces at 1%, observability.md "Substrate"). These spans are in the right trace (same trace id), and they are not roots. So "no orphan root" is checked as: exactly one span without a parent, the proxy's root; and each hop is checked by containment in time (the runtime's `a2a.request` starts inside the controller's `SendMessage`, `mcp.tool/collab_whoami` runs inside `execute_tool collab_whoami`).

## S-OBS-1: export reachability

**Pass.** All four producers export to `collab-collector` and reach Tempo within 10 s.

| Producer | Evidence |
| --- | --- |
| `kagent-collab` (the proxy) | root `POST /agents/kagent/echo-a`, `kagent.api.v1.SessionService/CreateSession`, `a2a.enqueue`, `a2a.deliver`, `a2a.watch`, `mcp.tool/collab_whoami`, `identity.resolve` |
| `kagent-controller` | `POST /agents/`, `lf.a2a.v1.A2AService/SendMessage`, `SessionService/CreateSession`, `TaskStoreService/*` |
| the runtime (service `echo-a`, from inside the Substrate actor through egress) | `a2a.request` and `invoke_agent echo_a`, each with `gen_ai.conversation.id` = the session ID (checked on every runtime span except the gRPC/HTTP client and server spans, which carry no gen_ai attributes), `generate_content claude-haiku-4-5`, `anthropic.messages.create`, `execute_tool collab_whoami` |
| `agentgateway` (required, owner decision 10) | `POST /agents/*` and `POST kagent-controller.kagent.svc.cluster.local:8083` for a request through `kagent-edge` (trace `eab24324a6bb280e41b0c53885925fdc`) |

Time from the end of the turn (the task watcher's record) until Tempo had the whole trace: 1.2–2.1 s for the external-entry traces (5 runs), 3.7 s for the edge trace (3.4 s in the second run) (from the moment `GetTask` first showed the task terminal). The proxy and collector batch every 200 ms; the rest is the runtime's batch interval.

## S-OBS-2 (phase-0 form): one trace per external-entry request

**Pass, 5 of 5 runs.** Each external-entry request gives one trace: the proxy's root `POST /agents/kagent/echo-a` → `a2a.enqueue` → `a2a.deliver` → (the kagent client's `HTTP POST`) → controller `POST /agents/` → `lf.a2a.v1.A2AService/SendMessage` → runtime `a2a.request` → `invoke_agent echo_a` → `execute_tool collab_whoami` → proxy `mcp.tool/collab_whoami` (→ `identity.resolve`), then `a2a.watch` under `a2a.deliver`. One root in every run. **`collab.parent_source` = `header`** on `mcp.tool/collab_whoami` in every run: the kagent harness sends `traceparent` on MCP calls, so the `session_turn` fallback was not needed.

| Run | Trace | Spans | Unexported parents |
| --- | --- | --- | --- |
| 1 | `9aee60855495da3d3d7bc35c8a2ac7b6` | 39 | 5 |
| 2 | `5257776504d6780cdf664bfcd4738ab2` | 42 | 8 |
| 3 | `c3bdbf4c35f6395d45510533d3b5e6e2` | 46 | 11 |
| 4 | `616c13d75210597783dbe5a918b982db` | 47 | 11 |
| 5 | `216ab5ff7f0909e0e80c920b22a9bee8` | 47 | 11 |

The second full run gave the same: 5 of 5, one root each, `parent_source=header` (first trace `bbc5c2cc2e9dd28e5dabc6876a3bebf3`).

**Through agentgateway:** an A2A `SendMessage` to `echo-a` through `kagent-edge` with a caller `traceparent` gives one trace (`eab24324a6bb280e41b0c53885925fdc`, 25 spans, services `agentgateway`, `kagent-controller`, `echo-a`): agentgateway's `POST /agents/*` is the child of the caller's span, its `POST kagent-controller…:8083` is the parent of the controller's `POST /agents/`, and the runtime's turn (`a2a.request`, `invoke_agent echo_a`) runs inside the controller's `SendMessage`. No proxy span: `echo-a` is not a writer, so the edge sends it straight to the controller.

The full chain (`a2a_send` and automatic replies) is `kc-dtf.6`, phase 1 (A2A): see the next section.

## S-OBS-2 (full form, phase 1 (A2A)): the `a2a_send` and automatic-reply chain

**Pass, 5 of 5 runs, in every run made** (bead `kc-dtf.17`, which `kc-dtf.6` was folded into; 2026-12-05 on `kagent-collab-p1`). Run as `e2e: P1/s-obs-2-chain` (`TestP1/s-obs-2-chain`, `test/e2e/phase1/sobs2_test.go`). Each run is one external-entry request to `echo-a` ("Send the text "ping-…" to echo-b."; there is no demo button for the echo agents, so the request plays the demo action) → `echo-a`'s turn → `execute_tool a2a_send` → the proxy's `mcp.tool/a2a_send` (`CreateSession` for a new `echo-b` session, then `a2a.enqueue`) → `a2a.deliver` → `echo-b`'s turn → `a2a.watch` → the automatic reply's `a2a.enqueue` (a child of `echo-b`'s `a2a.watch`) → `a2a.deliver` → `echo-a`'s second turn; and `echo-a`'s first turn's own automatic reply to the proxy (the external caller), recorded at the end of its `a2a.watch`.

What each run checks:
- every proxy record of the chain (four edges: external send, `a2a_send`, reply into `echo-a`, reply to the proxy; three turns) carries the same trace ID;
- in Tempo that trace has **exactly one root**, the proxy's `POST /agents/kagent/echo-a`;
- it holds both sessions: two runtime turns of `echo-a` (`a2a.request` and `invoke_agent echo_a`, `gen_ai.conversation.id` = its session) and one of `echo-b`;
- three `a2a.enqueue` (two `send`, one `reply`), three `a2a.deliver`, three `a2a.watch`, each with a task state;
- `mcp.tool/a2a_send` runs inside `echo-a`'s `execute_tool a2a_send`.

**`collab.parent_source` on `mcp.tool/a2a_send` = `header` in every run** (10 of 10 over the two series below): the kagent harness sends `traceparent` on MCP calls, so the `session_turn` fallback was never needed. `mcp.tool/a2a_send` has an unexported parent (the actor's egress hop, as for `collab_whoami` in phase 0); it is in the trace and not a root.

Both of `echo-a`'s turns ended `TASK_STATE_COMPLETED` in every run. `echo-b` calls no tool, so the reply into `echo-a` carries text only; a reply from a tool-using callee fails the caller's reply turn (see "Test agents" in [test-strategy.md](../architecture/test-strategy.md)), which this chain doesn't hit.

Series in the `make acceptance PHASE=1` run (all `parent_source=header`, one root each):

| Run | Trace | Spans | Unexported parents |
| --- | --- | --- | --- |
| 1 | `dc0c3ae83f5c80aeb2172c79d804d684` | 106 | 27 |
| 2 | `441ef82d0d43ee1930293530904b33a4` | 96 | 20 |
| 3 | `cc118a963418c4374d0561a71764bea7` | 99 | 20 |
| 4 | `51929c82e83b411ce78a07a4eeef55fe` | 108 | 27 |
| 5 | `dca60618bc94146909c8eeb43f27ec72` | 109 | 27 |

The unexported parents are the same kinds as in phase 0: the runtimes' gRPC `SendMessage` server spans (3), `mcp.tool/a2a_send` (1), and the controller's `TaskStoreService/*` server spans. An earlier separate run of the test (first trace `9ebf0426d981a17b4981f9916c1aed18`, 97–107 spans) gave the same result.

## S-OBS-3: turn-end lag

**Pass.** Measured on the 5 runs of S-OBS-2. **The runtime's `a2a.request` span does not span the whole segment** (as observability.md assumed): with `returnImmediately` it ends when `SendMessage` returns the submitted task, after 0.5–1.2 s, while the turn runs on. The turn's real end is the runtime's last `TaskStoreService/SettleTask` (the task store marks the task terminal), so the lag is measured from there to the end of `a2a.watch`, where the proxy logs `collab.turn.ended`.

| Measure | 5 runs (ms) |
| --- | --- |
| `collab.turn.ended` after the runtime's `SettleTask` ends | 793, 796, 896, 1,117, 1,301 (second run: 413, 1,102, 1,210, 1,376, 1,664) |
| after `invoke_agent echo_a` ends | 1,423–1,870 |
| after `a2a.request` ends (not the turn end) | 4,563–5,079 |

The lag after `SettleTask` stays inside one 2 s `GetTask` poll, as designed. The test asserts 0 to 3.5 s (one poll plus slack).

## S-OBS-6: central logs

**Pass.** Loki (through `collab-collector`'s `filelog`) returns lines for `{k8s_namespace_name="kagent"}`, `"ate-system"` and `"agentgateway-system"` (418 lines in the last hour for agentgateway-system; the first two hit the query limit of 1,000). The actor: `{k8s_namespace_name="kagent"} | ate_actor_name="session-<session id>"` returns the Substrate worker pod's lines for that session (140 lines from `kagent-default-679c58c6cb-2p5d6`). The proxy: its JSON line `collab.session.created` for the session carries `trace_id` = the request's trace (`216ab5ff7f0909e0e80c920b22a9bee8`), which Loki indexes as structured metadata and which is in Tempo, so the line links to its trace in Grafana.

## S-OBS-7: live-view coverage, the written map

Phase 0 part (owner decision 6, [plans/phase-0.md](../plans/phase-0.md) §9): every widget in [ui.md](../architecture/ui.md#widget-data-sources) "Widget data sources", mapped to the `liveview.Sink` call that feeds it, the component that makes the call, and the phase that first emits it. Written with T9 (`kc-ef8.15`), which built `internal/liveview` and the `Sink`. The live check, running both scenario scripts and watching every widget update from the proxy's events alone, is `kc-fd5.6` at the phase 3 (channels) test gate; the object widgets are checked again in phase 5 (objects).

**Verdict (written map): no widget needs logs or traces.** Every widget is fed by a `Sink` call from a proxy component, by a snapshot field the proxy reads from its own state, or by `GET /ui/api/health`. Turns the proxy did not start are not shown (observability.md "Turns that don't pass through the proxy").

`Sink` is in `internal/liveview/view.go`; each call emits the SSE event of the same name (glossary "Telemetry names"), except `Message`, which only stores text for `GET /ui/api/messages/{id}`.

| ui-spec widget | `Sink` call (fields) | SSE event | Called by | First emitted |
| --- | --- | --- | --- | --- |
| Session graph: nodes, provenance, readable names | `Session` (`id`, `agent`, `name`, `createdBy`, `parentSessionId`, `depth`, `rootId`, `channelInstanceId`, `createdAt`) | `session` | external entry on session creation (`createdBy: visualizer`); forwarder for `a2a_send` (`a2a_send`); channel setup (`channel-setup`); demo controls through the external entry | phase 0 (T10, external entry); `a2a_send` and demo PR in phase 1 (A2A); channel setup and the incident alerts in phase 3 (channels) |
| Session state (starting, working, idle, failed) | `Session` (`state`, `lastTurnAt`, `lastTraceId`) | `session` | external entry and forwarder (created = starting, delivery accepted = working); task watcher (turn end = idle or failed) | phase 0 (T10) |
| Edges: send, reply, channel delivery, preview, trace ID | `Edge` (`kind`, `from`, `to`, `inReplyTo`, `taskId`, `channel`, `status`, `attempts`, `preview`, `at`, `deliveredAt`, `traceId`) | `edge` | forwarder: enqueue (queued), deliver (delivered), failed message (failed) | `send` in phase 0 (T10, `from.actor: visualizer`); `reply` in phase 1 (A2A); `channel` in phase 3 (channels) |
| Edges: full text (click) | `Message` (`id`, `text`, `traceId`; for a reply, `DisplayText` of the `GetTask` parts) | none (`GET /ui/api/messages/{id}`) | forwarder on enqueue; task watcher for a reply | phase 0 (T10) |
| Queue count, retrying flag | `Session` (`queueDepth`, `retrying`) | `session` | inbound queue (enqueue, busy retry, delivery) | phase 1 (A2A); phase 0 has no queue, so these stay 0 and false |
| Held queue items (inspector) | none: `GET /ui/api/sessions/{id}/queue` reads the queue directly | n/a | forwarder | phase 1 (A2A) |
| KV contents and the clear event | `KV` (the whole `KvStoreView`) | `kv` | KV store after every change; KV admin clear | phase 2 (KV) |
| Loaded and uploaded objects, incident reports | `Objects` (the whole list) | `objects` | object store: claim check minted (fetch, upload `issued`); upload written to the bucket (`uploaded`) | phase 5 (objects) |
| Review box | `Review` (`repo`, `pr`, `sessionId`, `text`, `at`, `traceId`) | `review` | demo controls, when a reply's `in_reply_to` names a demo PR request | phase 1 (A2A) |
| Denials | `Denial` | `denial` | policy engine, `Decide` with `allowed=false` | phase 4 (enforcement for A2A, KV and channels); objects in phase 6 (enforcement for object stores) |
| Policy badges | `Policy` | `policy` | `admin.Register` once at start, from `policy.mode.*` | phase 0 (T9); the badges show from phase 1 (A2A) (ui-spec §6) |
| Repo and responder caches | `Caches` | `caches` | demo controls (cache set, forget-sessions) | phase 1 (A2A) for repos; phase 3 (channels) for responders |
| Turns in the inspector | `Turn` (`session`, `taskId`, `messageId`, `state`, `start`, `end`, `traceId`) | `turn` | forwarder (delivery accepted = start); task watcher (task end) | phase 0 (T10) |
| Recent traces (System view) | `Trace` (`traceId`, `root`, `start`, `error`) | `trace` | external entry's SERVER root span (decision 8); `demo.action/*` root spans | phase 0 (T10); demo actions from phase 1 (A2A) |
| Warnings (invalid access annotation) | `Warning` | `warning` | annotation parser (`collab.policy.invalid`) | phase 4 (enforcement for A2A, KV and channels) |
| Agent list, collab objects (System view) | none: snapshot `catalog`, read from the reconciler's cache on each `GET /ui/api/snapshot` | n/a | `internal/admin` | Agents in phase 0 (T9); KVStores phase 2, Channels phase 3, ObjectStores phase 5 |
| Rules popovers | none: snapshot `rules` | n/a | `internal/admin` from the reconciler's cache | phase 4 (enforcement for A2A, KV and channels) |
| Health and Grafana URL | none: `GET /ui/api/health`, polled by the UI every 10 s; the proxy checks every 5 s | n/a | `admin.Health` | phase 0 (T9) |

Activity strip rows are the `edge`, `denial`, `objects` and `kv` events above; it has no source of its own.
