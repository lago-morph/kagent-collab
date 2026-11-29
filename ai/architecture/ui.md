# UI architecture (`/ui` visualizer)

Owner: bead kc-5yj.12.7. [ui-spec.md](../ui-spec.md) owns what the user sees and does. This file owns how the UI is built: components, data sources and contracts, demo-control endpoints, state, reconnects, auth, serving and the build. Where the telemetry comes from is in [observability.md](observability.md).

## Shape

```
Chrome ──same origin──> kagent-collab proxy :8090
  GET  /ui/...                 static SPA (embedded in the proxy binary)
  GET  /ui/api/snapshot        view model, once on load and on resync
  GET  /ui/api/events          SSE deltas
  GET  /ui/api/health          component health and Grafana URL
  POST /ui/api/demo/...        demo controls
  GET/POST /ui/api/kv/..., GET /ui/api/objects/loaded   (aliases of /v1 handlers)
  links out to Grafana for traces and logs (new tab)
```

- The browser talks **only to the proxy**, on one origin. It never queries Tempo, Loki or Prometheus. The proxy's `internal/liveview` builds the view model from telemetry and proxy state (observability.md §"Live view data flow").
- Everything browser-facing is under `/ui/`, because the EC2 ALB routes only `/ui` and `/ui/*` to the proxy ([deployment-spec.md](../deployment-spec.md)). The `/v1/*` paths are for curl and tests. `/ui/api/kv/...` and `/ui/api/objects/loaded` are the same handlers as `/v1/kv/...`, `/v1/admin/kv/.../clear` and `/v1/objects/loaded` ([kv-store.md](kv-store.md), [object-store.md](object-store.md)).
- The proxy package that serves this is `internal/admin`, with the view model in `internal/liveview` ([README.md](README.md)).

## Stack and build

This is kagent's UI stack (`/tmp/ref/kagent/ui/package.json`), cut down:

| Concern | Choice |
| --- | --- |
| Build | Vite 8, TypeScript 6, yarn 4 (`packageManager: yarn@4.9.0`), Node ≥ 24.13, `@vitejs/plugin-react` |
| UI | React 19, antd 6, `@emotion/react`, `lucide-react` |
| Graph | `@xyflow/react` (React Flow 12) |
| Dates | `date-fns` |
| Routing | `react-router-dom` 7 with `basename: '/ui'`. Routes are `/ui/pr`, `/ui/incident` and `/ui/system` (ui-spec), plus `?session=<uuid>` from phase 7 |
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
ui/tests/                 Playwright component tests (mocked backend)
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

- The demo is not secure. `/ui/*` accepts requests **without credentials**. On the laptop the proxy is reached by port-forward. On EC2 the ALB and the login front (TBD, deployment-spec) sit in front.
- The UI sends no credential of its own and stores none. It uses same-origin `fetch` with `credentials: 'same-origin'`, so any cookie a future login front sets is passed through.
- The proxy rejects with `permission_denied` any `/ui/api/*` or `/v1/*` request whose `Authorization` bearer parses as an actor JWT (issuer = Substrate `actorJwtIssuer`). This stops agent sessions, which reach the proxy through the egress gateway with an injected actor JWT, from pressing demo buttons or clearing KV. It is an accident guard, not security.
- The proxy's own calls to kagent on behalf of a demo action use the owner identity ([identity.md](identity.md) §"Owner credentials"). The browser user is not passed on.

## Contracts

TypeScript types in `ui/src/api/types.ts`. The Go structs in `internal/liveview` are the source. A contract test keeps them aligned (see Tests).

### Common types

```ts
type SessionId = string;          // kagent session UUID = A2A contextId
type AgentRef = string;           // "namespace/name"
type TraceId = string;            // 32 hex, "" when unknown
type Time = string;               // RFC 3339 with ms

interface Session {
  id: SessionId; agent: AgentRef; name: string;          // readable name, as in kagent sidebar
  createdBy: 'visualizer' | 'channel-setup' | 'a2a_send' | 'external';  // external = seen only in telemetry
  parentSessionId?: SessionId; depth: number; rootId?: string;
  channelInstanceId?: string;                            // listener or writer of a channel instance
  state: 'starting' | 'working' | 'idle' | 'failed' | 'unknown';  // ui-spec states; see "State rules" below
  stateSource: 'proxy' | 'span' | 'actor';
  queueDepth: number; retrying: boolean;
  createdAt: Time; lastTurnAt?: Time; lastTraceId: TraceId;
}

interface Edge {                    // one message
  id: string;                       // collab.message_id, or "span:<spanId>" for telemetry-only edges
  kind: 'send' | 'reply' | 'channel' | 'external';
  from: { session?: SessionId; agent?: AgentRef; actor?: 'visualizer' };
  to: { session: SessionId; agent: AgentRef };
  channel?: { name: AgentRef; instanceId: string };
  status: 'queued' | 'delivered' | 'failed';
  attempts: number; preview: string;  // first 200 chars
  hasFullText: boolean;               // GET /ui/api/messages/{id} returns the text
  at: Time; deliveredAt?: Time; traceId: TraceId;
}

interface Turn { session: SessionId; taskId: string; state: string; start: Time; end?: Time;
  toolCalls: { tool: string; at: Time; ok: boolean }[]; outputPreview?: string; traceId: TraceId; }

interface KvStoreView { store: AgentRef; revision: number;
  entries: { key: string; value: string; version: number;
    updatedBy: { agent: AgentRef; sessionId: SessionId } | null; updatedAt: Time; traceId: TraceId }[] }

interface LoadedObject { sessionId: SessionId; agent: AgentRef; store: AgentRef; object: string;
  version?: string; state: 'issued' | 'downloaded'; fetchedAt: Time; traceId: TraceId }

interface Review { id: string; repo: 'A' | 'B'; pr: number; sessionId: SessionId; text: string;
  source: 'tool' | 'turn-output'; at: Time; traceId: TraceId }

interface Denial { id: string; subject: { agent: AgentRef; sessionId: SessionId }; verb: string;
  primitive: 'a2a' | 'channel' | 'kv' | 'object'; object: string; resource?: string;
  rule: string; reason: string; at: Time; traceId: TraceId }

interface DemoCaches { repos: Record<'A' | 'B', SessionId | null>;
  responders: Record<AgentRef, SessionId | null> }
```

### `GET /ui/api/snapshot`

```ts
interface Snapshot {
  epoch: string;            // random ID per proxy start; a change means "drop everything"
  seq: number;              // last event seq included in this snapshot
  phase: number;            // proxy config, 0..7; ui-spec decides which panels show per phase
  policy: Record<'a2a' | 'channel' | 'kv' | 'object', 'open' | 'enforce'>;
  catalog: { agents: AgentRef[]; channels: { name: AgentRef; writer: AgentRef; listeners: AgentRef[] }[];
             kvStores: AgentRef[]; objectStores: AgentRef[] };
  scenarios: { pr: { agent: AgentRef; repos: ('A'|'B')[]; kvStore?: AgentRef };
               incident: { alerts: { id: string; label: string; responder: AgentRef }[]; kvStore?: AgentRef } };
  sessions: Session[]; edges: Edge[]; turns: Turn[];   // edges and turns: newest 2,000
  kv: KvStoreView[]; objects: LoadedObject[]; reviews: Review[]; denials: Denial[];
  caches: DemoCaches;
  warnings: { code: string; message: string; at: Time }[];  // e.g. collab.policy.invalid
  rules: { kind: 'Agent' | 'Channel' | 'KVStore' | 'ObjectStore'; name: AgentRef; yaml: string }[]; // System view rules popovers: the access annotation or spec.access as applied
  recentTraces: { traceId: TraceId; root: string; services: string[]; start: Time; durationMs: number; error: boolean }[];
      // System view "Recent traces": newest 50 traces seen by the tap, rebuilt from span roots
  build: { proxy: string; kagent: string };
}
```

`GET /ui/api/sessions/{id}/queue` returns the held messages for the inspector: `{sessionId, items: [{messageId, kind, from, preview, enqueuedAt, attempts, traceId}]}`. It reads the forwarder's queue directly ([a2a.md](a2a.md)).

`GET /ui/api/messages/{id}` returns `{id, text, traceId}`, the full text from the `collab.message` log event. It is held in memory for the newest 2,000 messages, and returns `not_found` after that.

### `GET /ui/api/events` (SSE)

- `Content-Type: text/event-stream`. The server sends `retry: 2000` first, then a comment line `: hb` every 15 s.
- Each event has `id: <epoch>.<seq>`, `event: <type>`, and `data: <JSON>`. `seq` increases by one per event, per epoch.
- Query: `?since=<seq>`. `Last-Event-ID` (set by `EventSource` on reconnect) wins over the query.
- The server keeps the newest 5,000 events. If `since` is older, or the epoch in `Last-Event-ID` is not the current one, the first event is `resync` and the client refetches the snapshot.

| `event` | `data` | Source (observability.md) |
| --- | --- | --- |
| `session` | `Session` (upsert by id) | `collab.session.created`, `collab.queue.changed`, `collab.turn.ended`, `a2a.deliver` accept, tap `invoke_agent`, actor state |
| `edge` | `Edge` (upsert by id; status moves queued to delivered or failed) | `a2a.enqueue`, `a2a.deliver`, `collab.message`, tap `invoke_agent` (bypass turns) |
| `turn` | `Turn` (upsert by session + taskId) | `a2a.watch`, tap `invoke_agent`, tap `execute_tool` |
| `kv` | `KvStoreView` (the whole store, after refetch) | `collab.kv.change`, then the KV snapshot handler |
| `objects` | `LoadedObject[]` (the whole list) | `collab.object.fetch`, then the loaded-objects handler |
| `review` | `Review` | `collab.review` (`demo_post_review`), or `invoke_agent` output as backup |
| `denial` | `Denial` | `collab.policy.decision` with `allowed=false` |
| `caches` | `DemoCaches` | `collab.demo.cache.changed` |
| `policy` | `Snapshot['policy']` | proxy config (changes only on restart, sent for completeness) |
| `warning` | `{code, message, at}` | `collab.policy.invalid`, tap unhealthy |
| `trace` | one `recentTraces` entry (upsert by traceId) | tap and in-process span roots |
| `resync` | `{reason}` | server |

State rules (`Session.state`):
- **starting**: from `collab.session.created` to the first `a2a.deliver` accept. For channel listeners, until `channel.listeners_ready`.
- **working**: from `a2a.deliver` accepted to `collab.turn.ended` (source `proxy`). For turns the proxy did not deliver, it starts when the demo action's request starts, or at Substrate actor `running` once spike S-OBS-3 proves that signal usable (source `actor`). It ends when the `invoke_agent` span arrives (source `span`).
- **idle**: after a turn ends with `TASK_STATE_COMPLETED` or `TASK_STATE_INPUT_REQUIRED`.
- **failed**: after a turn ends with `TASK_STATE_FAILED` or `TASK_STATE_REJECTED`, or when CreateSession failed. The next accepted delivery clears it.
- **unknown**: a session first seen in telemetry that has not been in a turn since.

### `GET /ui/api/health`

```ts
interface Health { epoch: string; ok: boolean; grafanaBaseUrl: string;   // config; laptop http://localhost:3000/grafana, EC2 https://<demo-host>/grafana
  checks: Record<'proxy'|'controller'|'agentgateway'|'collector'|'otelLgtm'|'tap',
                 { ok: boolean; detail?: string; checkedAt: Time }> }
```

The proxy checks every 5 s:
- controller: gRPC health, or `ListSessions{limit:1}` as owner;
- agentgateway: TCP connect to its Service;
- collector: `GET :13133/`;
- otelLgtm: `GET :3000/grafana/api/health` (Grafana is served from the `/grafana/` sub-path, deployment-spec);
- tap: a span received in the last 60 s while sessions are active, or the collector is healthy.

The UI polls this every 10 s. It is not on SSE, because health must work when SSE is broken. Grafana deep links use `grafanaBaseUrl` with the queries in observability.md §"Queries the UI depends on".

### Demo-control endpoints

Each is a `demo.action/<action>` root span. Each returns `202` with `{actionId, traceId, ...}` as soon as the message is accepted by the forwarder, not when the turn ends. Results arrive over SSE.

| Endpoint | Body | What the proxy does | Response |
| --- | --- | --- | --- |
| `POST /ui/api/demo/pr` | `{repo: "A"\|"B"}` | Increments that repo's PR counter. Builds the fictional webhook text (repo, PR number, title from a fixed list). Looks up the repo cache. **No entry:** CreateSession for the PR-reviewer Agent with a readable name `pr-<repo>-<short>`, caches it, emits `caches`, then sends. **Entry:** sends to that session. The send goes through the A2A forwarder as `kind=send` with sender `visualizer`, so the per-session queue applies to rapid clicks. Whether this leg also passes agentgateway is pending kc-5yj.12.12. | `{actionId, traceId, repo, pr, sessionId, created}` |
| `POST /ui/api/demo/incident` | `{alert: "gateway-controller-crashed"\|"external-lb-503"}` | Maps the alert to its responder Agent (`scenarios.incident.alerts`) and fixed alert text. Looks up the responder cache. **No entry:** sends the A2A request with no session to `POST /agents/{ns}/{responder}` through agentgateway. The proxy's `channel.setup` ([channels.md](channels.md)) creates the listener sessions and the channel instance, sends to the writer, and returns the writer's session ID, which is cached. **Entry:** sends to the cached session (queue applies). | `{actionId, traceId, alert, responder, sessionId, created}` |
| `POST /ui/api/kv/{ns}/{name}/clear` | none | The KV admin clear ([kv-store.md](kv-store.md)), the only write path outside agents. It emits `collab.kv.change op=clear`, and then a `kv` event. | `{store, revision}` |
| `POST /ui/api/demo/probe` (phase 4+) | `{probe: "specialist-kv"\|"specialist-a2a"\|"pr-restricted"}` | The ui-spec policy probes. It sends the fixed probe text as `kind=send` from `visualizer` to an existing session: a cached specialist listener session (taken from the newest platform channel instance), or the repo B PR session. That turn should produce the denial. If no suitable session exists yet, it returns `failed_precondition`. What triggers a visible denial is still open: pending kc-5yj.12.13. | `{actionId, traceId, probe, sessionId}` |
| `POST /ui/api/demo/forget-sessions` | `{scenario: "pr"\|"incident"}` | Clears that scenario's demo cache. Sessions are not deleted; kagent's expiry applies. It emits `caches`. The view model's session list is kept, so old sessions stay visible as idle. | `{caches}` |
| `GET /ui/api/kv/{ns}/{name}` | n/a | KV snapshot (alias) | `KvStoreView` |
| `GET /ui/api/objects/loaded` | n/a | loaded-object list (alias) | `LoadedObject[]` |

Error cases:
- unknown repo or alert: `invalid_argument`;
- Agent missing in the cluster: `not_found`;
- controller or agentgateway unreachable: `unavailable`;
- a channel setup failure is returned with the code from channels.md;
- the loop guard does not apply to demo actions (depth 0).

The demo caches live in the proxy, so a reload and a second viewer see the same state ([ui-spec.md](../ui-spec.md)). Cache mutations are serialized under one mutex per scenario. Two first clicks on repo A at the same moment create one session: the second waits for the first's CreateSession.

## Components

| Component | Shows | Reads (selector over store) |
| --- | --- | --- |
| `AppShell` | header (tabs, policy badges, connection pill, Grafana link, theme toggle) and footer (health, phase, build) | `policy`, `phase`, `build`, health poll, `connection` |
| `SystemView` | phase 0+: backend health, the Agent list, recent traces with links, rules popovers | health, `catalog`, `recentTraces`, `rules` |
| `SessionGraph` | `@xyflow/react` canvas: Agent groups with session cards (name, short ID, state, queue count, retrying icon, object boxes), message edges, channel rows/boxes per instance | `sessions`, `edges` (last 10 minutes), `objects` |
| `SessionCard` / `QueueBadge` / `ObjectBoxes` | one session; its queue count and retrying flag; dashed boxes for `issued`, solid for `downloaded` | `Session`, `objects` by session |
| `ActivityStrip` | scrolling message rows with kind filters and pause; click for the full text and a trace link | `edges`, `denials`, kv clears |
| `SessionInspector` (drawer) | a session's UUID, turns and tool calls, held queue items, kagent link, Grafana trace and log links | `turns`, `/ui/api/sessions/{id}/queue` |
| `ReviewBox` | PR reviews (markdown, as in kagent chat) | `reviews` |
| `KvTable` | one per KVStore in the view: key, value, last writer, time; flashes on change | `kv` |
| `DenialCards` | phase 4+ denials, shown in place and in the activity strip | `denials` |
| `CacheRows` | repo -> session and responder -> session | `caches` |
| `DemoControls` / `PolicyProbes` | the scenario buttons and probes. A button is disabled only while its own POST is in flight, or as ui-spec says (unhealthy backend, forget while queues are non-empty) | POSTs above |

Graph layout is deterministic and needs no layout library:
- Agent groups in catalog order. In the incident view there is one row per channel instance: writer, then listeners.
- Sessions stack in their group by `createdAt`.
- Nodes keep their positions when data changes.
- Edges animate for 3 s after `at`.
- Edges older than 10 minutes fade. The feed keeps them.

ui-spec.md decides which panels show in which phase. The UI reads `snapshot.phase`.

## State handling

- One store: a plain reducer over `{epoch, seq, ...Snapshot, connection}`, exposed with `useSyncExternalStore`. Components use memoized selectors, so an `edge` event doesn't re-render `KvPanel`.
- Load sequence:
  1. `GET /ui/api/snapshot`;
  2. apply it;
  3. open `EventSource('/ui/api/events?since=' + seq)`;
  4. apply events in `seq` order.
  An event with `seq <= state.seq` is ignored, which makes the snapshot/stream race safe. A gap (`seq > state.seq + 1`) triggers a resync.
- Upserts are by id. The client keeps the same caps as the server (2,000 edges, turns and messages) and drops the oldest first.
- UI-only state (selected node, open drawer, tab) lives in component state and the URL hash. It is not persisted.
- No optimistic updates. A button press shows a toast with the returned `traceId`. The graph changes only from events.

## Reconnect

| Situation | Behaviour |
| --- | --- |
| SSE drops (network, proxy rolling) | `EventSource` retries after 2 s with `Last-Event-ID`. The banner says "Reconnecting" after 5 s with no event or heartbeat. Missed events are replayed from the server ring. |
| Proxy restarted (new `epoch`) | The server answers with `resync`. The client clears the store and reloads the snapshot. The graph starts again from the proxy's new, empty model, which is accepted ("nothing survives a restart"). |
| Ring overflowed | `resync`, then the snapshot. |
| `/ui/api/snapshot` fails | Retry with backoff of 1, 2, 4, 8 s, capped at 10 s. The banner says "Proxy unreachable". |
| Health shows `tap` down | Warning: "live telemetry delayed". Proxy-side widgets keep working. |
| Tab hidden for a long time | Nothing special. The heartbeat keeps the stream open, and Chrome may throttle timers, which is harmless. |

## Widget data sources

Every ui-spec widget maps to one source. This is the list spike S-OBS-7 checks (observability.md).

| ui-spec widget | Primary source | Notes |
| --- | --- | --- |
| Session graph: nodes, provenance, readable names | `collab.session.created` (proxy) + `invoke_agent` span (sessions not created by the proxy) | |
| Session busy/idle | proxy deliver/watch; actor state or spans for bypass turns | see Busy rules |
| Edges: send, reply, channel delivery, preview, full text, trace ID | `a2a.enqueue`/`a2a.deliver` + `collab.message` | bypass turns appear as `kind=external` edges from `invoke_agent` input |
| Queue count, retrying flag | `collab.queue.changed` | proxy-only by nature |
| KV contents and the clear event | `collab.kv.change` + KV snapshot handler | values never in telemetry |
| Loaded objects | `collab.object.fetch` + loaded-objects handler | `downloaded` only if the object-store spike finds a download signal; baseline is `issued` |
| Review box | `collab.review` from `demo_post_review` | backup: `invoke_agent` output |
| Denials | `collab.policy.decision` with `allowed=false` | |
| Policy badges | proxy config | |
| Repo and responder caches | `collab.demo.cache.changed` | held in the proxy |
| Health and Grafana URL | `/ui/api/health` | polled |

## Tests

These are named per [test-strategy.md](test-strategy.md).
- `unit` (Vitest):
  - reducer: snapshot then events, duplicates, gaps, epoch change, caps;
  - selectors;
  - graph layout determinism;
  - SSE id parsing.
- `ui-component` (Vitest + RTL + MSW):
  - each component with fixture state;
  - `DemoControls` posting the right bodies and showing the error codes.
- `ui-component` (Playwright, Chrome, mocked backend): the built UI is served by `vite preview`, with `page.route('/ui/api/**')` fixtures and a mock SSE handler that streams a recorded event script. It covers:
  - the PR script;
  - the incident script;
  - reconnect with `Last-Event-ID`;
  - resync on a new epoch;
  - the proxy-unreachable banner.
- `contract: ui/types`. A Go test emits sample JSON for every snapshot and event type. A Vitest test parses it with the TS types and runtime guards. Both run in CI, and drift fails.
- `contract: admin/serving`: `/ui` redirect, cache headers, SPA fallback, `/ui/api` never falls back to HTML, actor-JWT rejection.
- `contract: admin/demo-actions`, with the fake controller:
  - first and second PR click: CreateSession once, then a send to the cached session;
  - concurrent first clicks create one session;
  - incident first alert goes to `/agents/...` without a session;
  - forget-sessions;
  - each error code.
- `contract: liveview/sse`:
  - the ring and `since` semantics;
  - `resync` on an old seq and on a wrong epoch;
  - heartbeat;
  - many subscribers;
  - a slow subscriber is dropped and does not block the others.
- `ui-e2e` (Playwright on the live cluster): see test-strategy.md §"Playwright".

Stable selectors: the `data-testid` names are fixed in [ui-spec.md](../ui-spec.md) §9.1, for example `pr-new-pr-a`, `inc-alert-gateway`, `session-card-<uuid>`, `kv-row-<store>-<key>` and `review-item-<repo>-<pr>`. Components must use exactly those.
