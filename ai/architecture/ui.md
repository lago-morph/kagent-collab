# UI architecture (`/ui` visualizer)

Names follow the central [glossary](../glossary.md). [ui-spec.md](../ui-spec.md) owns what the user sees and does. This file owns how the UI is built: the backend decision, components, data sources and contracts, demo-control endpoints, state, reconnects, serving and the build. Telemetry (for debugging and Grafana links only) is in [observability.md](observability.md).

## Decision: the backend is the proxy

The browser's backend is **the collab proxy itself** (`/ui/api/*` on `kagent-collab:8090`). There is no separate visualizer backend service.

Why, in short (simplest wins):
- Every fact the page shows already passes through the proxy: sends, automatic replies, channel deliveries, queue changes, turn start and end, demo caches, KV values, claim checks and denials.
- Every demo button has to enter the proxy's forwarder anyway, so it sends a real message, and its automatic reply comes back to the proxy.
- The EC2 ALB routes only `/ui` and `/ui/*` to one Service.
- A separate backend would add a Deployment, a second API between it and the proxy, and a second copy of state, and gain nothing.

## Shape

```
Chrome ──same origin──> kagent-collab proxy :8090
  GET  /ui/...                 static SPA (embedded in the proxy binary)
  GET  /ui/api/snapshot        view model, once on load and on resync
  GET  /ui/api/events          SSE deltas (the proxy's own live event stream)
  GET  /ui/api/health          component health and Grafana URL
  POST /ui/api/demo/...        demo controls
  GET/POST /ui/api/kv/..., GET /ui/api/objects   (aliases of /v1 handlers)
  links out to Grafana for traces and logs (new tab)
```

- The browser talks **only to its backend, the proxy**, on one origin. It never queries Tempo, Loki or Prometheus.
- The visualizer is driven by the **proxy's own live event stream**. The view model lives in `internal/liveview`. Components (forwarder, task watcher, channels, KV, objects, policy, demo controls) call `liveview.Sink` in-process as things happen, and the SSE stream carries those events. The same facts are also logged and spanned for Grafana, but the live view never reads them back from telemetry. Traces are batched and not real time, so they never drive the animation ([observability.md](observability.md#live-view-data-flow)).
- Message text, including reply text, comes only from the messages the proxy forwards. A reply carries the parts the task watcher read from kagent's `GetTask`, verbatim, and the proxy's record keeps its tool-call and tool-result data parts as data parts (only the copy delivered into a caller's session has them as text, [a2a.md](a2a.md#reply-delivery-form)); the visualizer joins their text locally for display only ([a2a.md](a2a.md#reply-parts-and-display)). Content capture is off.
- Everything browser-facing is under `/ui/`, because the EC2 ALB routes only `/ui` and `/ui/*` to the proxy ([deployment-spec.md](../deployment-spec.md)). The `/v1/*` paths are for curl and tests. `/ui/api/kv/...` and `/ui/api/objects` are the same handlers as `/v1/kv/...`, `/v1/admin/kv/.../clear` and `/v1/objects` ([kv-store.md](kv-store.md), [object-store.md](object-store.md)).
- The proxy package that serves this is `internal/admin`, with the view model in `internal/liveview` ([README.md](README.md)).

## Stack and build

This is kagent's UI stack (`/tmp/ref/kagent/ui/package.json`), cut down:

| Concern | Choice |
| --- | --- |
| Build | Vite 8, TypeScript 6, yarn 4 (`packageManager: yarn@4.9.0`), Node ≥ 24.13, `@vitejs/plugin-react` |
| UI | React 19, antd 6, `@emotion/react`, `lucide-react` |
| Graph | `@xyflow/react` (React Flow 12) |
| Dates | `date-fns` |
| Markdown | `react-markdown`, `remark-gfm`, `remark-breaks` (kagent's chat renderer, no raw-HTML plugin), for review text |
| Routing | `react-router-dom` 7 with `basename: '/ui'`. Routes are `/ui/pr`, `/ui/incident` and `/ui/system` (ui-spec), plus `?session=<uuid>` (optional, ui-spec §10) |
| Theme | `ui/src/theme/theme.ts` is copied from kagent `ui/src/theme/theme.ts` (v1.0.1), with a header naming the source. It is used through antd `ConfigProvider` and an Emotion `ThemeProvider` |
| Tests | Vitest + `@testing-library/react` + `msw` (as kagent), Playwright (Chrome only) |

Not used: SWR, chart libraries, Connect-RPC.

Layout in the repo (code layout owned by [README.md](README.md)):

```
ui/                       package.json, vite.config.ts (base: '/ui/'), index.html
ui/src/api/               types.ts (the contracts below), client.ts (fetch + EventSource)
ui/src/store/             store.ts (reducer + useSyncExternalStore), selectors.ts
ui/src/components/        one folder per component below
ui/src/theme/theme.ts
ui/tests/                 component/ (Vitest + RTL + MSW), playwright/ (Playwright, mocked backend), shared fixtures
internal/admin/uidist/    go:embed target, filled by `make ui`
```

- `make ui` runs `yarn install --immutable && yarn build`, then copies `ui/dist` to `internal/admin/uidist`.
- The proxy embeds it with `//go:embed all:uidist`.
- `make proxy-image` depends on `make ui`.
- For dev, `yarn dev` runs Vite with `server.proxy` sending `/ui/api` to `http://localhost:8090`, a port-forward to the proxy.

## Serving at `/ui`

- `GET /ui` returns 308 to `/ui/`.
- `GET /ui/assets/*` serves hashed files with `Cache-Control: public, max-age=31536000, immutable`.
- Any other `GET /ui/*` that is not `/ui/api/*` returns `index.html` with `Cache-Control: no-cache` (SPA fallback).
- `/ui/api/*` returns JSON (`application/json; charset=utf-8`), except `/ui/api/events`.
- Errors use one body shape for every endpoint: `{"error":{"code":"<shared code>","message":"..."}}`. The codes are the shared MCP set (`invalid_argument` 400, `not_found` 404, `conflict` 409, `failed_precondition` 412, `unavailable` 503, `internal` 500, `permission_denied` 403, `unauthenticated` 401).
- Each request gets an `otelhttp` span. Demo actions open `demo.action/<action>` (observability.md).

## Auth to the proxy

- The demo is not secure. `/ui/*` accepts requests **without credentials**. On the laptop the proxy is reached by port-forward. On EC2 the ALB is public with no login of any kind; access can be restricted later if wanted ([deployment-spec.md](../deployment-spec.md)).
- The UI sends no credential of its own and stores none. It uses same-origin `fetch` with `credentials: 'same-origin'`.
- The proxy rejects with `permission_denied` any `/ui/api/*` or `/v1/*` request (except `POST /v1/claims/{token}`, the upload claim check, which carries no bearer) whose `Authorization` bearer parses as an actor JWT (issuer = Substrate `actorJwtIssuer`). This stops agent sessions, which reach the proxy through the egress gateway with an injected actor JWT, from pressing demo buttons or clearing KV. It is an accident guard, not security.
- The proxy's own calls to kagent on behalf of a demo action use the owner identity ([identity.md](identity.md) §"Owner credentials"). The browser user is not passed on.

## Contracts

TypeScript types in `ui/src/api/types.ts`. The Go structs in `internal/liveview` are the source. A contract test keeps them aligned (see Tests).

### Common types

```ts
type SessionId = string;          // kagent session UUID = A2A contextId
type AgentRef = string;           // "namespace/name"
type MessageId = string;          // collab message_id
type TraceId = string;            // 32 hex, "" when unknown
type Time = string;               // RFC 3339 with ms

interface Session {
  id: SessionId; agent: AgentRef; name: string;          // readable name, as in kagent sidebar
  createdBy: 'visualizer' | 'channel-setup' | 'a2a_send';
  parentSessionId?: SessionId; depth: number; rootId?: string;
  channelInstanceId?: string;                            // listener or writer of a channel instance
  state: 'starting' | 'working' | 'idle' | 'failed';     // ui-spec states; see "State rules" below
  queueDepth: number; retrying: boolean;   // messages held for it, the head being delivered or retried included; retrying: the head was refused busy and is not yet accepted
  createdAt: Time; lastTurnAt?: Time; lastTraceId: TraceId;
}

interface Edge {                    // one message that passed through the proxy's forwarder
  id: MessageId;
  kind: 'send' | 'reply' | 'channel';
  from: { session?: SessionId; agent?: AgentRef; actor?: 'visualizer' };  // actor set for external-entry messages
  to: { session?: SessionId; agent?: AgentRef; actor?: 'visualizer' };    // actor set for a reply to an external caller; no session on a refused send that would have created one
  inReplyTo?: MessageId; taskId?: string;                // replies only
  channel?: { name: AgentRef; instanceId: string };
  status: 'queued' | 'delivered' | 'failed' | 'refused'; // refused: the loop guard stopped an a2a_send; never queued or sent
  loopGuard?: { limit: 'max_depth' | 'max_fanout_per_root'; value: number; max: number; rootId: SessionId };  // refused only
  attempts: number; preview: string;  // first 200 chars of the body, from the forwarder's record
  at: Time; deliveredAt?: Time; traceId: TraceId;
}

interface Turn { session: SessionId; taskId: string; messageId: MessageId;  // the message that started it
  state: string; start: Time; end?: Time; traceId: TraceId; }   // from delivery accept and the task watcher

interface KvStoreView { store: AgentRef; revision: number;
  entries: { key: string; value: string; version: number;
    updatedBy: { agent: AgentRef; sessionId: SessionId } | null; updatedAt: Time; traceId: TraceId }[] }

interface ObjectEntry { sessionId: SessionId; agent: AgentRef; store: AgentRef; object: string;
  direction: 'fetch' | 'upload';
  state: 'issued' | 'uploaded';       // 'uploaded' only for direction 'upload'
  sha256?: string; bytes?: number; issuedAt: Time; traceId: TraceId }

interface Review { id: MessageId;     // the reply's message_id
  repo: 'A' | 'B'; pr: number;        // from the PR request the reply answers (in_reply_to)
  sessionId: SessionId; text: string; at: Time; traceId: TraceId }

interface Denial { id: string; subject: { agent: AgentRef; sessionId: SessionId }; verb: string;
  primitive: 'a2a' | 'channel' | 'kv' | 'object'; object: string;
  rule: string; reason: string; at: Time; traceId: TraceId }

interface DemoCaches { repos: Record<'A' | 'B', SessionId | null>;
  responders: Record<AgentRef, SessionId | null> }
```

A **refused edge** is an `a2a_send` the loop guard stopped: one `edge` with `status: 'refused'` and `loopGuard` set (`value` is the hop, or the sessions created under the root, the send would have reached; `max` the configured limit). It is never queued, sent or upserted again, and its full text is in `GET /ui/api/messages/{id}`. The visualizer shows it as the loop-guard warning-pill row of ui-spec §4.2, for example "Loop guard: depth 9 > max 8, not sent" from `max_depth`, `value` 9 and `max` 8.

A **review** is `pr-reviewer`'s automatic reply to a PR request from the visualizer. The proxy keeps, per demo PR request, the repo and PR number under its `message_id`; when a reply arrives with that `in_reply_to`, it emits a `review` keyed by repo and PR. Replies to alerts arrive the same way and show as edges and activity rows "reply to alert sender".

### `GET /ui/api/snapshot`

```ts
interface Snapshot {
  epoch: string;            // random ID per proxy start; a change means "drop everything"
  seq: number;              // last event seq included in this snapshot
  phase: number;            // proxy config, 0..7; ui-spec decides which panels show per phase
  policy: Record<'a2a' | 'channel' | 'kv' | 'object', 'open' | 'enforce'>;
  catalog: { agents: AgentRef[]; channels: { name: AgentRef; writer: AgentRef; listeners: AgentRef[] }[];
             kvStores: AgentRef[]; objectStores: AgentRef[] };
  scenarios: { pr: { agent: AgentRef; repos: ('A'|'B')[]; kvStore?: AgentRef; objectStore?: AgentRef };
               incident: { alerts: { id: string; label: string; responder: AgentRef }[];
                           kvStore?: AgentRef; objectStore?: AgentRef } };
  sessions: Session[]; edges: Edge[]; turns: Turn[];   // edges and turns: newest 2,000
  kv: KvStoreView[]; objects: ObjectEntry[]; reviews: Review[]; denials: Denial[];
  caches: DemoCaches;
  warnings: { code: string; message: string; at: Time }[];  // e.g. collab.policy.invalid
  rules: { kind: 'Agent' | 'Channel' | 'KVStore' | 'ObjectStore'; name: AgentRef; yaml: string }[]; // System view rules popovers: the access annotation or spec.access as applied
  recentTraces: { traceId: TraceId; root: string; start: Time; error: boolean }[];
      // System view "Recent traces": the newest 50 trace IDs of the proxy's own root spans (demo actions, external-entry requests)
  build: { proxy: string; kagent: string };
}
```

`GET /ui/api/sessions/{id}/queue` returns the held messages for the inspector: `{sessionId, items: [{messageId, kind, from, preview, enqueuedAt, attempts, traceId}]}` (`liveview.Queue`; `from` is an `Endpoint`). Items are head first; the head being retried after a busy refusal has `attempts` > 0. A session the proxy knows with nothing held gives `items: []`; an unknown session is `not_found`. It reads the forwarder's queue directly ([a2a.md](a2a.md)).

`GET /ui/api/messages/{id}` returns `{id, text, traceId}`: the full message text from the forwarder's own in-memory record, kept for the newest 2,000 messages, and `not_found` after that. For every message `text` starts with its caller envelope line and a blank line. For a reply, the rest is the text parts the task watcher read from `GetTask`, joined in order with no separator for display only (data parts are skipped); the stored message keeps its parts unchanged ([a2a.md](a2a.md#reply-parts-and-display)). Message text never comes from traces or logs.

### `GET /ui/api/events` (SSE)

- `Content-Type: text/event-stream`. The server sends `retry: 2000` first, then a comment line `: hb` every 15 s.
- Each event has `id: <epoch>.<seq>`, `event: <type>`, and `data: <JSON>`. `seq` increases by one per event, per epoch.
- Query: `?since=<seq>`. `Last-Event-ID` (set by `EventSource` on reconnect) wins over the query.
- The server keeps the newest 5,000 events. If `since` is older, or the epoch in `Last-Event-ID` is not the current one, the first event is `resync` and the client refetches the snapshot.
- Without `since` or `Last-Event-ID` the stream starts with the next event.
- `resync` carries no `id`, and the server ends the response right after it. `reason` is `epoch` (another proxy start), `expired` (the seq left the ring) or `invalid` (a malformed id, or a seq ahead of the server). The client closes its `EventSource`, reloads the snapshot and opens a new stream with the snapshot's `seq`; otherwise the browser would reconnect with the same stale `Last-Event-ID` and get `resync` again.
- A subscriber that falls 256 events behind is dropped: its response ends, and `EventSource` reconnects with `Last-Event-ID` and replays from the ring. Other subscribers are never blocked.
- Lists in the snapshot are oldest first and are `[]`, never `null`, when empty. In `caches`, `null` means no session is cached.

Every event comes from the proxy's own components, in-process:

| `event` | `data` | Emitted by |
| --- | --- | --- |
| `session` | `Session` (upsert by id) | session created (forwarder, channel setup, demo controls), queue changed, delivery accepted, task watcher turn end |
| `edge` | `Edge` (upsert by id; status moves queued to delivered or failed; a loop-guard refusal is one `refused` edge) | forwarder: enqueue (send, reply, channel), deliver, failed message, loop-guard refusal (`a2a_send`) |
| `turn` | `Turn` (upsert by session + taskId) | forwarder (delivery accepted = start), task watcher (task end) |
| `kv` | `KvStoreView` (the whole store) | KV change, then the KV snapshot handler |
| `objects` | `ObjectEntry[]` (the whole list) | claim check minted (fetch or upload), upload seen in the bucket |
| `review` | `Review` | an automatic reply from `pr-reviewer` to a demo PR request |
| `denial` | `Denial` | policy decision with `allowed=false` |
| `caches` | `DemoCaches` | demo cache change |
| `policy` | `Snapshot['policy']` | proxy config (changes only on restart, sent for completeness) |
| `warning` | `{code, message, at}` | invalid access annotation (`collab.policy.invalid`); a session queue past `a2a.queue.warnDepth` (`collab.queue.deep`) |
| `trace` | one `recentTraces` entry | a proxy root span starting |
| `resync` | `{reason}` | server |

State rules (`Session.state`), all proxy facts:
- **starting**: from session creation until the first delivery is accepted. For channel listeners, until channel setup completes.
- **working**: from a delivery accepted by kagent until the task watcher sees the task leave `submitted`/`working`.
- **idle**: the task ended `completed` or `input-required`.
- **failed**: the task ended `failed`, `canceled` or `rejected`. The next accepted delivery clears it.

The queue sends the next held message as soon as the task watcher sees the turn end; a busy rejection is retried about every 3 s ([a2a.md](a2a.md)).

Turns the proxy did not start (a human chatting with a session in the kagent UI) are not shown. The proxy sees them only as busy rejections.

### `GET /ui/api/health`

```ts
interface Health { epoch: string; ok: boolean; grafanaBaseUrl: string;   // config; laptop http://localhost:3000/grafana, EC2 https://<demo-host>/grafana
  checks: Record<'proxy'|'controller'|'agentgateway'|'collector'|'otelLgtm',
                 { ok: boolean; detail?: string; checkedAt: Time }> }
```

The proxy checks every 5 s:
- controller: gRPC health, or `ListSessions{limit:1}` as owner;
- agentgateway: TCP connect to its Service;
- collector: `GET :13133/`;
- otelLgtm: `GET :3000/grafana/api/health` (Grafana is served from the `/grafana/` sub-path, deployment-spec).

The UI polls this every 10 s. It is not on SSE, because health must work when SSE is broken. Grafana deep links use `grafanaBaseUrl` with the queries in observability.md §"Grafana links". The collector and otel-lgtm only affect trace and log links; the live view keeps working without them.

### Demo-control endpoints

Every button sends a real message. The demo controls call the proxy's external entry code in-process ([a2a.md](a2a.md)), the same code agentgateway reaches at `POST /agents/{ns}/{name}`. They do not go through agentgateway. So session creation, channel setup and the per-session queue all happen in the proxy. The proxy is the caller of these messages, so the callee's automatic reply comes back to the proxy and the visualizer shows it.

Each is a `demo.action/<action>` root span (SERVER, a new root rather than a child of the request's `otelhttp` span), and its trace goes to `recentTraces`. Each button that sends a message returns `202` with `{actionId, traceId, messageId, ...}` as soon as the forwarder has accepted the message into its queue, not when the turn ends. Results, including the reply, arrive over SSE. Request and response types are in `ui/src/api/types.ts` (`DemoPrRequest`, `DemoPrResponse`, `ForgetSessionsRequest`, `ForgetSessionsResponse`), with fixtures `demo-pr.json` and `demo-forget-sessions.json`.

| Endpoint | Body | What the proxy does | Response |
| --- | --- | --- | --- |
| `POST /ui/api/demo/pr` | `{repo: "A"\|"B"}` | Takes that repo's next PR number (`#101…` for A, `#201…` for B; a failed click doesn't use one up). Builds the fictional webhook text, one line of JSON `{"repo","pr","title","author"}`, with title and author from a fixed list. Looks up the repo cache. **No entry:** the external entry creates a `pr-reviewer` session with the readable name `pr-<repo>-<first 8 of the actionId>` and enqueues the message; then the session is cached and `caches` is emitted. **Entry:** the message is enqueued for that session, so rapid clicks queue. It remembers `{repo, pr}` under the `message_id`, so the reply becomes a `review`. | `202 {actionId, traceId, messageId, repo, pr, sessionId, created, queued, queuePosition}`: `queuePosition` 0 means sent at once, else the 1-based place in the session's queue (the toast's "queued n") |
| `POST /ui/api/demo/incident` | `{alert: "gateway-controller-crashed"\|"external-lb-503"}` | Maps the alert to its responder Agent (`scenarios.incident.alerts`) and fixed alert text. Looks up the responder cache. **No entry:** the external entry runs channel setup ([channels.md](channels.md)): it creates the listener sessions and the channel instance, sends to a new writer session and returns its session ID, which is cached. **Entry:** enqueued for the cached session. The responder's reply comes back as "reply to alert sender". | `{actionId, traceId, messageId, alert, responder, sessionId, created}` |
| `POST /ui/api/kv/{ns}/{name}/clear` | none | The KV admin clear ([kv-store.md](kv-store.md)), the only write path outside agents. It emits a `kv` event. | `{store, revision}` |
| `POST /ui/api/demo/probe` (optional; see ui-spec §10) | `{probe: "specialist-kv"\|"specialist-a2a"\|"pr-restricted"\|"responder-upload"}` | Sends the fixed probe text from `visualizer` to an existing session through the external entry: a cached specialist listener session (taken from the newest platform channel instance), the cached responder session, or the repo B PR session. That agent's turn then attempts the forbidden call, which produces the denial, and its reply comes back to the proxy. If no suitable session exists yet, it returns `failed_precondition`. | `{actionId, traceId, messageId, probe, sessionId}` |
| `POST /ui/api/demo/forget-sessions` | `{scenario: "pr"\|"incident"}` | Clears that scenario's demo cache. Sessions are not deleted; kagent's expiry applies. It emits `caches`. The view model's session list is kept, so old sessions stay visible as idle. Until phase 3 (channels) `incident` is accepted and changes nothing. Nothing is sent, so it answers at once. | `200 {caches}` |
| `GET /ui/api/kv/{ns}/{name}` | n/a | KV snapshot (alias) | `KvStoreView` |
| `GET /ui/api/objects` | n/a | object list (alias of `GET /v1/objects`): loaded and uploaded objects | `ObjectEntry[]` |

Error cases:
- unknown repo, alert or probe: `invalid_argument`;
- Agent missing in the cluster: `not_found`;
- controller unreachable, or `CreateSession` not done within `a2a.createTimeout` (20 s): `unavailable`;
- a channel setup failure is returned with the code from channels.md;
- the loop guard does not apply to demo actions (hop 0).

The demo caches live in the proxy, so a reload and a second viewer see the same state ([ui-spec.md](../ui-spec.md)). Cache mutations are serialized under one mutex per scenario. A PR click holds scenario A's mutex from taking the PR number until the cache is updated, so two first clicks on repo A at the same moment create one session (the second waits for the first's `CreateSession`), and PR numbers reach the queue in order.

## Components

| Component | Shows | Reads (selector over store) |
| --- | --- | --- |
| `AppShell` | header (tabs, policy badges, connection pill, Grafana link, theme toggle) and footer (health, phase, build) | `policy`, `phase`, `build`, health poll, `connection` |
| `SystemView` | from phase 0 (foundations and spikes): backend health, the Agent list, recent traces with links, rules popovers | health, `catalog`, `recentTraces`, `rules` |
| `SessionGraph` | From phase 3 (channels), with the incident view; the PR view has no canvas and lays its session cards out in fixed lanes (plans/phase-1.md §3, owner decision 6). `@xyflow/react` canvas: Agent groups with session cards (name, short ID, state, queue count, retrying icon, object boxes), message edges, channel rows/boxes per instance | `sessions`, `edges` (last 10 minutes), `objects` |
| `SessionCard` / `QueueBadge` / `ObjectBoxes` | one session; its queue count and retrying flag; object boxes: loaded (`fetch`, dashed "claim check issued") and uploaded (`upload`, dashed when `issued`, solid when `uploaded`) | `Session`, `objects` by session |
| `ReportList` | the incident view's "Incident reports" panel: objects uploaded to `incident-reports`, newest first | `objects` where `direction = 'upload'` and store = `scenarios.incident.objectStore` |
| `ActivityStrip` | scrolling message rows (send, reply, channel) with kind filters and pause; click for the full text and a trace link | `edges`, `denials`, `objects`, kv clears |
| `SessionInspector` (drawer) | a session's UUID, turns, held queue items, kagent link, Grafana trace and log links | `turns`, `/ui/api/sessions/{id}/queue` |
| `ReviewBox` | PR reviews (markdown, as in kagent chat): `pr-reviewer`'s replies to PR requests | `reviews` |
| `KvTable` | one per KVStore in the view: key, value, last writer, time; flashes on change | `kv` |
| `DenialCards` | denials from phase 4 (enforcement for A2A, KV and channels) onward, shown in place and in the activity strip | `denials` |
| `PrView` | from phase 1 (A2A): controls, cache rows, the `pr-reviewer` group of `SessionCard`s in fixed lanes (forgotten sessions faded under "earlier sessions (n)"), `ReviewBox`, `ActivityStrip`, `SessionInspector` | `scenarios.pr`, `caches`, `sessions`, `edges`, `turns`, `reviews` |
| `CacheRows` | repo -> session and responder -> session | `caches` |
| `DemoControls` / `PolicyProbes` | the scenario buttons, and the optional probes. A button is disabled only while its own POST is in flight, or as ui-spec says (unhealthy backend, forget while queues are non-empty) | POSTs above |

Graph layout is deterministic and needs no layout library:
- Agent groups in catalog order. In the incident view there is one row per channel instance: writer, then listeners.
- Sessions stack in their group by `createdAt`.
- Nodes keep their positions when data changes.
- Edges animate for 3 s after `at`.
- Edges older than 10 minutes fade. The feed keeps them.
- A reply to the visualizer is drawn to the controls panel (PR review) or the responder cache row (incident).

ui-spec.md decides which panels show in which phase. The UI reads `snapshot.phase`.

Links to the kagent UI (System view Agents, later the inspector) need no config: on EC2 the ALB serves the kagent UI at `/` on the same host as `/ui`, so the base is the page's origin; on the laptop, a page on `localhost:8090` (the `collab` port-forward) links to `localhost:8082` (the `ui` port-forward, deployment-spec 2.11). `ui/src/api/links.ts` (`kagentUiBase`) holds the rule. The footer health items link to Loki pod-log queries by namespace and pod-name prefix (`kagent-collab-`, `kagent-controller-`, `kagent-edge-`, and the `observability` namespace for telemetry).

## State handling

- One store: a plain reducer over `{epoch, seq, ...Snapshot, connection}`, exposed with `useSyncExternalStore`. Components use memoized selectors, so an `edge` event doesn't re-render `KvTable`.
- Load sequence:
  1. `GET /ui/api/snapshot`;
  2. apply it;
  3. open `EventSource('/ui/api/events?since=' + seq)`;
  4. apply events in `seq` order.
  An event with `seq <= state.seq` is ignored, which makes the snapshot/stream race safe. A gap (`seq > state.seq + 1`) triggers a resync.
- Upserts are by id. The client keeps the same caps as the server (2,000 edges, turns and messages) and drops the oldest first.
- UI-only state (selected node, open drawer, tab) lives in component state and the URL hash. It is not persisted.
- Forgotten sessions ("Forget sessions") are UI-only state in the store, `forgotten`: a `caches` event adds the sessions it dropped from the cache; a snapshot counts every PR-scenario session that is neither cached nor `starting`. The PR view shows them faded under "earlier sessions (n)".
- PR view derivations (selectors): a PR request is a `send` edge from `visualizer` to a `pr-reviewer` session, its repo and PR read from the body JSON in `preview`. It is `queued` while the edge is queued, `handling` once delivered, and done once a reply edge names it in `inReplyTo`, its turn has ended, or it failed.
- No optimistic updates. A button press shows a toast with the returned `traceId`. The graph changes only from events.

## Reconnect

| Situation | Behaviour |
| --- | --- |
| SSE drops | `EventSource` retries after 2 s with `Last-Event-ID`. The banner says "Reconnecting" after 5 s with no event or heartbeat. Missed events are replayed from the server ring. |
| New `epoch` (proxy restarted) or ring overflowed | The server answers with `resync`. The client clears the store and reloads the snapshot. |
| `/ui/api/snapshot` fails | Retry every 2 s. The banner says "Proxy unreachable". |

## Widget data sources

Every ui-spec widget is fed by the proxy's own events. Check S-OBS-7 (observability.md) confirms this for each widget: a written map in phase 0, then a live run on both scenarios at the phase 3 (channels) test gate.

| ui-spec widget | Source (proxy) |
| --- | --- |
| Session graph: nodes, provenance, readable names | session creation in the forwarder, channel setup and demo controls |
| Session state (starting, working, idle, failed) | delivery accepted; task watcher |
| Edges: send, reply, channel delivery, preview, full text, trace ID | forwarder records |
| Queue count, retrying flag | forwarder |
| KV contents and the clear event | KV store |
| Loaded and uploaded objects, incident reports | claim-check records; `uploaded` once the proxy sees the key in the bucket |
| Review box | `pr-reviewer`'s automatic replies to demo PR requests |
| Denials | policy decisions |
| Policy badges | proxy config |
| Repo and responder caches | demo controls |
| Turns in the inspector | delivery accepted; task watcher |
| Recent traces | the proxy's own root spans |
| Health and Grafana URL | `/ui/api/health`, polled |

No widget needs logs or traces. Turns the proxy did not start are not shown. The written S-OBS-7 map, which names the `liveview.Sink` call, the component and the first phase for each widget, is in [spikes/observability.md](../spikes/observability.md#s-obs-7-live-view-coverage-the-written-map).

## Tests

These are named per [test-strategy.md](test-strategy.md).
- `unit` (Vitest):
  - reducer: snapshot then events, duplicates, gaps, epoch change, caps;
  - selectors;
  - graph layout determinism;
  - SSE id parsing.
- `ui-component` (Vitest + RTL + MSW):
  - each component with fixture state, including reply edges matched by `inReplyTo`, `ObjectBoxes` in both directions and `ReportList`;
  - `DemoControls` posting the right bodies and showing the error codes.
- `ui-component` (Playwright, Chrome, mocked backend): the built UI is served by `vite preview`, with `page.route('/ui/api/**')` fixtures and a mock SSE handler that streams a recorded event script. It covers:
  - the PR script;
  - the incident script, with replies (including "not processing this message") and uploaded reports;
  - reconnect with `Last-Event-ID`;
  - resync on a new epoch;
  - the proxy-unreachable banner.
- `contract: ui/types`. A Go test (`internal/admin/uitypes_contract_test.go`) emits sample JSON for the snapshot (full and empty), every event type (`event-<type>.json`, as `{id, event, data}`), health, a message and an error body into `test/fixtures/ui-types/`, and fails if the committed files differ (regenerate with `-args -update-ui-fixtures`). A Vitest test parses them with the TS types and runtime guards. Both run in CI, and drift fails.
- `contract: admin/serving`: `/ui` redirect, cache headers, SPA fallback, `/ui/api` never falls back to HTML, actor-JWT rejection.
- `contract: admin/demo-actions`, with the fake controller:
  - first and second PR click: `CreateSession` once, then a send to the cached session, both through the external entry code;
  - concurrent first clicks create one session;
  - the fake task completes: the reply's text (from `GetTask`) becomes a `review` with the right repo and PR;
  - incident first alert runs channel setup; the responder's reply becomes a "reply to alert sender" edge;
  - `CreateSession` past 20 s: `unavailable`;
  - forget-sessions;
  - each error code.
- `contract: liveview/sse`:
  - the ring and `since` semantics;
  - `resync` on an old seq and on a wrong epoch;
  - heartbeat;
  - many subscribers;
  - a slow subscriber is dropped and does not block the others.
- `contract: liveview/messages`: `GET /ui/api/messages/{id}` returns the forwarder's text, and for a reply the text the fake `GetTask` returned.
- `ui-e2e` (Playwright on the live cluster): see test-strategy.md §"Playwright".

Stable selectors: the `data-testid` names are fixed in [ui-spec.md](../ui-spec.md) §9.1, for example `pr-new-pr-a`, `inc-alert-gateway`, `session-card-<uuid>`, `kv-row-<store>-<key>` and `review-item-<repo>-<pr>`. Components must use exactly those.
