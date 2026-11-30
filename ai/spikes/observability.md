# Observability spike results (phase 0, foundations)

Results of the phase-0 observability checks in [architecture/observability.md](../architecture/observability.md#phase-0-spike-trace-continuity-and-live-view-coverage). T14 (`kc-ef8.20`) records S-OBS-1, the phase-0 form of S-OBS-2, S-OBS-3 and S-OBS-6 here when the phase-0 e2e tests run. The full S-OBS-2 chain is `kc-dtf.6` in phase 1 (A2A).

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
