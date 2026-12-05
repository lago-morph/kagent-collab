# Phase 1 (A2A): implementation plan

Bead: `kc-dtf.1` under epic `kc-dtf`. Status: **questions answered**. The owner answered all eight questions of section 9 "yes" on 2026-12-04 (human gate `kc-dtf.2`, answers in its notes); the rest of the plan already follows them. The build waits for the owner's explicit go-ahead.

Sources, in order of authority: [owner-decisions.md](../owner-decisions.md), [glossary.md](../glossary.md), [spec.md](../spec.md) §5, [ui-spec.md](../ui-spec.md), [deployment-spec.md](../deployment-spec.md), [architecture/a2a.md](../architecture/a2a.md) (the main contract), [architecture/mcp-layer.md](../architecture/mcp-layer.md), [architecture/ui.md](../architecture/ui.md), [architecture/observability.md](../architecture/observability.md), [architecture/agents-and-harness.md](../architecture/agents-and-harness.md), [architecture/test-strategy.md](../architecture/test-strategy.md), and the phase 0 (foundations) plan and code. Names follow the glossary. This plan adds one name to it, the test Agent `echo-relay` (question 3).

## 1. Goal

Phase 1 (A2A) turns phase 0's minimal external entry into the full A2A forwarder of [a2a.md](../architecture/a2a.md) and puts scenario A (PR review) on screen, without objects or KV:

- the MCP tool **`a2a_send`**, asynchronous: it returns a `message_id` once the message is enqueued, waiting only for `CreateSession` when there is no `session_id`;
- **automatic replies**: when a callee's task ends, the task watcher delivers the callee's result parts, verbatim and unsanitized, into the caller's session as `kind=reply`, or records it for an external caller;
- the **per-session inbound queue**: strict FIFO, one delivery in flight, a busy session retried about every 3 s, the next item sent as soon as the watcher sees the turn end, nothing dropped;
- the **caller envelope** on every delivered message;
- **provenance records** and the **loop guard** (max depth, max fan-out per root, one off switch);
- the **PR review** demo: Agent `pr-reviewer`, the demo controls `POST /ui/api/demo/pr` and `forget-sessions`, the repo → session cache, and the visualizer's PR review tab (cache rows, session cards with queue counts, the reviews box, the activity strip and the inspector).

### What "done" means

From spec §5, phase 1 ends with scenario A without objects or KV: the repo → session cache fills, rapid clicks queue and drain in order, and "reviewed the PR" replies scroll by.

Concretely, on a cluster built by `make demo-up demo-seed PHASE=1` with nothing applied by hand:

- `make test test-contract ui-test acceptance PHASE=1` is green (test gate `kc-dtf.3`); `acceptance PHASE=1` reruns the phase 0 (foundations) e2e and ui-e2e tests too;
- every check in section 6 has passed and is recorded, including the full S-OBS-2 trace chain (`kc-dtf.6`);
- a subtitled demo video is stored under `ai/demos/phase-1/` (`kc-dtf.4`);
- the owner has accepted the phase (`kc-dtf.5`).

### What phase 1 does not build

- No KV, `KVStore` or tips: phase 2 (KV).
- No `Channel`, channel setup, `channel_publish` or incident view: phase 3 (channels). The external entry's "writer of a Ready Channel" row is not built yet; every sessionless request creates one session.
- No policy enforcement: phase 4 (enforcement for A2A, KV and channels). `a2a_send` asks the policy engine for `send`, which allows everything in open mode.
- No objects: phase 5 (objects).
- No graph canvas (`@xyflow/react`): the PR view's session panel is cards (question 6). The graph arrives with the incident view in phase 3 (channels).
- No policy probes or other optional items: phase 7 (polish).

## 2. Starting point

Phase 0 (foundations) left these pieces, which phase 1 grows rather than replaces (plan risk "Phase 1 overlap"):

| Package | Phase 0 has | Phase 1 adds |
| --- | --- | --- |
| `internal/a2a` | `Entry` (external entry: create or look up the session, send at once, no queue), `watch` (task watcher), `Records` (message and session records, running-turn contexts), the span and attribute names | the forwarder: message model, envelope, queue, provenance, loop guard, automatic replies, `Send` for `a2a_send`; the entry becomes a caller of `Enqueue` |
| `internal/kagent` | gRPC and A2A clients; `ErrBusy` matches on code `-32004` alone | busy matched on the "resource conflict" signal only (`kc-dtf.7`, question 1) |
| `internal/mcp` | transport, auth, `core` tools, `collab.parent_source` from `header` or `none` | the `a2a` tool group with `a2a_send`; `session_turn` parenting through `mcp.TurnContexts` |
| `internal/config` | `a2a.watch.pollInterval`, `a2a.createTimeout`; `ToolsForPhase` already adds `a2a` from phase 1 | `a2a.queue.retryInterval`, `a2a.queue.warnDepth`, `a2a.sendTimeout`, `a2a.loopGuard.*` |
| `internal/liveview` | view model, ring, SSE, `Session.createdBy` values, `Edge`, `Turn` | queue depth and retrying on sessions, failed edges, `review` and `caches` events, `scenarios.pr` and `caches` in the snapshot |
| `internal/admin` | `/ui`, snapshot, events, health, messages | `POST /ui/api/demo/pr`, `POST /ui/api/demo/forget-sessions`, `GET /ui/api/sessions/{id}/queue` |
| `ui/` | shell, System view, store | PR review tab and its components |
| deployment | `config.yaml` hardcodes `phase: 0`; `step_agents` applies `echo-a`, `echo-b` | the phase comes from `PHASE`; `pr-reviewer` and `echo-relay`; phase-keyed prompts; image preload (question 5) |

## 3. Design notes

These settle points the architecture leaves open or where two docs differ. Each is small; the task that builds it also fixes the doc in the same PR.

- **Busy signal** (`kc-dtf.7`, question 1). kagent v1.0.1 returns `-32004` for a busy session ("resource conflict") and also for a session mid-lifecycle, input that was not accepted, and an Agent with no successful revision. Only the first clears by itself. `kagent.ErrBusy` will match `-32004` **and** the message "resource conflict"; every other `-32004` is an ordinary error, so the queue treats it as a failed message (logged `collab.message.failed`, failed edge, no reply), as owner-decisions says for "a message kagent refuses for another reason". The glossary's "busy signal" row already names "resource conflict"; a2a.md's queue table gets the same wording.
- **Loop-guard config** (question 2). a2a.md says the loop-guard values "hot-reload". Building a config watcher is resilience machinery the demo doesn't need. The proxy reads them at start; a change is a ConfigMap edit plus `kubectl rollout restart`, which also clears the in-memory state, as `make demo-reset` already does. The cluster runs the lowered e2e values (max depth 4, fan-out 8 per root, from test-strategy "Spend cap") as its only config, because the demo cluster and the e2e cluster are the same cluster; neither scenario comes near them (scenario A: depth 1, one session per repo; scenario C: depth 1, three listeners).
- **Test Agent `echo-relay`** (question 3). The `P1/loop-guard` e2e test needs a chain deeper than 4, and `echo-a` → `echo-b` is only one hop. `echo-relay` is told: the body is `{"relay": n}`; if n > 0, call `a2a_send(agent: echo-relay, message: {"relay": n-1})` once and answer `sent`; if n = 0 answer `done`. A request with `{"relay": 6}` through the external entry gives hops 1, 2, 3, 4 and a refusal at hop 5, asserted from the proxy's records. It is test-only, like `echo-one-audience`.
- **Test Agent prompts stay supersets.** A later phase's cluster reruns the earlier phases' e2e tests, so `echo-a`'s phase 1 prompt keeps the phase 0 rule ("when asked to call a tool, call exactly that tool once and answer with its result") and adds the phase 1 rules ("when asked to send to `echo-b`, call `a2a_send` once and end the turn; when a `kind=reply` message arrives, answer in one line and make no tool calls"). `echo-b` answers with one line and never calls `a2a_send`. Both get `a2a_send` in their `tools`. Prompts stay in `test/e2e/manifests/prompts/<agent>.p<n>.md`; the Agent manifests pick the key for the phase.
- **Phase in the proxy config.** `deploy/manifests/collab/config/config.yaml` stops hardcoding `phase: 0`: `step_proxy` renders it from `PHASE`, so `mcp.tools` follows (`[core, a2a]` from phase 1). `step_agents` applies `pr-reviewer` from phase 1 and waits for it in `step_wait`.
- **Session names.** a2a.md, ui.md and ui-spec give three different examples. The approved phase 0 code names external-entry sessions `<agent>-<short_id>`, and ui.md names PR sessions `pr-<repo>-<short_id>`. Phase 1 keeps both and the callee form from a2a.md (`collab: <caller-agent> → <agent> <first 8 of message_id>`), and fixes the examples in a2a.md and ui-spec. (Both names use the first 8 characters of the message_id or actionId, which are random UUIDv4s; they are not the session's `short_id`, which since 2026-12-05 is the last 8 hex characters of the session UUID, `kc-dtf.21`.)
- **Stale "insecure mode" text.** a2a.md "Owner identity on calls" still says `admin@kagent.dev` "in insecure mode"; there is no insecure mode (phase 0 decision 9). Fixed in this plan's PR.
- **PR view without a graph** (question 6). ui-spec §2.2 draws the PR view as panels: controls, cache rows, a sessions panel of cards, reviews, activity. ui.md lists `SessionGraph` (`@xyflow/react`) for both views, but only the incident view needs edges between agents. Phase 1 builds `SessionCard`, `QueueBadge`, `CacheRows`, `ReviewBox`, `ActivityStrip`, `SessionInspector` and `DemoControls`, and lays the cards out in fixed lanes per ui-spec §4.1. `SessionGraph` comes with the incident view in phase 3 (channels). Reply edges to the visualizer are activity rows and reviews in phase 1.
- **Trace-continuity check** (`kc-dtf.6`, question 7). Folded into T9 (the e2e task) as `P1/s-obs-2-chain`; `kc-dtf.6` is closed pointing at T9 once the plan is approved.

## 4. Task list

Ten build tasks plus `kc-dtf.7`, each sized for one agent session. Every task depends on the go-ahead gate `kc-dtf.2`; the test gate `kc-dtf.3` depends on every task and on `kc-dtf.8` (the fresh cluster `kagent-collab-p1`, already running). Bead IDs are in section 5.

```
gate kc-dtf.2
 ├─ kc-dtf.7 busy signal narrowed to "resource conflict"
 ├─ T1 forwarder core: message model, envelope, provenance, loop guard, config keys
 │   └─ T2 per-session inbound queue and delivery (also needs kc-dtf.7)
 │       └─ T3 task watcher and automatic replies, mcp.TurnContexts
 │           ├─ T4 external entry on the forwarder
 │           │   └─ T6 demo controls, caches and reviews (also needs T5)
 │           │       └─ T7 PR review view in /ui
 │           └─ T5 a2a_send MCP tool
 ├─ T8 deployment for phase 1 (also needs T5, T6, T7)
 │   ├─ T9 e2e phase 1 acceptance, S-OBS-2 chain, spend
 │   └─ T10 ui-e2e phase 1
 └─ kc-dtf.8 fresh cluster ─> kc-dtf.3 test gate ─> kc-dtf.4 video ─> kc-dtf.5 owner review
```

Every task keeps the docs true: if what it builds contradicts an `ai/` doc, it fixes the doc in the same PR (owner decisions still win).

### kc-dtf.7. Busy signal narrowed to "resource conflict"

- **Contract.** `internal/kagent`: an A2A `*RPCError` matches `ErrBusy` only when the code is `-32004` **and** its message is "resource conflict" (the measured busy rejection, reason `UNSUPPORTED_OPERATION`). The other `-32004` messages kagent v1.0.1 sends ("lifecycle operation", "input was not accepted", "Agent has no successful revision") are plain errors with their code kept. a2a.md's queue table and the glossary's "busy signal" row say the same.
- **Tests.** `contract: kagent/busy`: the fakecontroller's busy rejection is `ErrBusy`; each of the three other `-32004` messages is not; `-32009` is not.
- **Files.** `internal/kagent/a2a.go`, `internal/kagent/errors.go`, `internal/kagent/a2a_contract_test.go`, `internal/testkit/fakecontroller` (the three extra `-32004` responses), `ai/architecture/a2a.md`.

### T1. Forwarder core: message model, envelope, provenance, loop guard

- **Contract.**
  - `internal/config`: the keys `a2a.queue.retryInterval` (3s), `a2a.queue.warnDepth` (20), `a2a.sendTimeout` (15s), `a2a.loopGuard.enabled` (true), `a2a.loopGuard.maxDepth` (8), `a2a.loopGuard.maxFanoutPerRoot` (64), read once at start (question 2).
  - `internal/a2a`: the `Message` struct of a2a.md "Internal enqueue" (`ID`, `Kind`, `From`, `To`, `Body`, `Parts`, `InReplyTo`, `TaskID`, `ReplyTo`, `Channel`, `Hop`, `Root`, `TraceParent`), with `Kind` = `send | reply | channel`; the caller-envelope builder (grammar of a2a.md "Caller envelope"; `agent=external session=-` for the entry; `channel=` only on `channel`; `in_reply_to=` and `task=` only on `reply`; the same fields in A2A message `metadata` under `collab.*`); the outgoing A2A message builder (`send` and `channel`: one text part = envelope line, blank line, body; `reply`: the envelope as its own text part, then the callee's parts unchanged, `data` parts as `json.RawMessage`).
  - Provenance: `SessionRecord` (session, Agent, created by proxy, parent, root, depth, role) and `RootRecord` (sessions created), written before the first send; reported to `liveview.Sink`.
  - Loop guard: hop and root inheritance from the sender's running turn (base 0 and the sender becomes root when no turn is tracked), the depth check (`max_depth`) and the fan-out count at `CreateSession` time (`max_fanout_per_root`), released on a failed create; `quota_exceeded` with `details: {limit, value, root_id}`; nothing applies with `enabled: false`; replies are never checked and carry the hop of the message they answer.
- **Tests.** `unit`: config defaults and overrides for the new keys. `contract: a2a/envelope` (grammar for all three kinds; a body or reply part starting with `[collab]` forwarded unchanged after the proxy's own part; metadata matches the line). `contract: a2a/loop-guard` (a chain stops at `maxDepth` + 1; creates under one root stop at `maxFanoutPerRoot` and sends to existing sessions don't count; `enabled: false` lets both through; a reply at the depth limit is still built). Reply part building is checked byte for byte for the three artifact shapes of a2a.md (text only; kagent-harness tool-call shape; split text) and the `status.message` case.
- **Files.** `internal/config/config.go`, `internal/a2a/{message,envelope,provenance,loopguard}.go`, tests beside them, `test/fixtures/ui-types/*` only if the session JSON changes.

### T2. Per-session inbound queue and delivery

- **Contract.** a2a.md "Per-session inbound queue" in full: one FIFO per target session, created on first use, shared by all senders; states `IDLE`, `DELIVERING`, `WAIT_RETRY`, `WAIT_TURN` as in its table; one attempt in flight; `SendMessage` as the owner with `returnImmediately`, `A2A-Version: 1.0`, the same message ID on every attempt, and timeout `a2a.sendTimeout`; busy (`ErrBusy`, after `kc-dtf.7`) → retry after `a2a.queue.retryInterval` measured from the end of the attempt; any other error or a timeout → failed message (`collab.message.failed`, a failed edge, no reply), then the next item; accepted → pop, record the running turn (message, root, hop, deliver span context) and start the task watch; on turn end, the next item at once. No cap; a warning log and a live-view flag above `a2a.queue.warnDepth`. `Forwarder.Enqueue(ctx, Message) (position int, err error)`. Telemetry: `a2a.enqueue` (PRODUCER) and `a2a.deliver` (CONSUMER) as in a2a.md "Trace-context propagation", span event `a2a.attempt` with `outcome` and `attempt`, the `session_previous` link, `collab.queue.changed` logs. Live view: `Session.queueDepth` and `retrying`, `edge` upserts (`queued` → `delivered` or `failed`, `attempts`), `turn` start. `GET /ui/api/sessions/{id}/queue` reads the queue (`{sessionId, items: [{messageId, kind, from, preview, enqueuedAt, attempts, traceId}]}`). The message record keeps every handled message, newest 2,000.
- **Tests.** `contract: a2a/queue` (all seven cases of a2a.md: busy twice then accepted, three attempts 3 s apart on the fake clock with the same message ID; `A2A-Version` on every request and `-32009` without it; three messages from two senders delivered in order with `queue_position` 1, 2, 3; turn end sends the next at once; a turn the proxy did not start retried until accepted; a non-busy refusal is a failed message and the next proceeds; 25 items, no drop, warning at 21). `contract: telemetry/queue-context` (full form: two busy attempts, the `session_previous` link on the second delivery). `contract: a2a/owner` (every controller request carries the owner bearer, never an actor JWT). `contract: liveview/queue` (the queue endpoint and the session's `queueDepth`).
- **Files.** `internal/a2a/{queue,deliver,forwarder}.go`, `internal/a2a/records.go`, `internal/admin/api.go` (queue endpoint), `internal/liveview/{types,view}.go`, tests.

### T3. Task watcher and automatic replies

- **Contract.** The phase 0 watcher becomes the forwarder's: started on every accepted delivery, polling `GetTask{id, historyLength: 1}` as the owner every `a2a.watch.pollInterval` until the task leaves `submitted`/`working` (no age limit; a `GetTask` error keeps polling); then `collab.turn.ended`, the `turn` end event, the session state (`idle` for `completed` and `input-required`, `failed` for `failed`, `canceled`, `rejected`) and the queue's turn-end signal. For a `send` or `channel` message it builds the automatic reply (T1's builder: envelope part, then `kagent.ResultParts` verbatim, or the envelope alone if there are none) and, for a session caller, enqueues it into the caller's queue as `kind=reply` with `in_reply_to` and `task`; for an external caller it records the reply against the `message_id` and reports it to the sink. A `reply` earns nothing. The reply's `a2a.enqueue` is a child of the callee's `a2a.watch`. `mcp.TurnContexts`: the forwarder exposes each session's running-turn deliver context, so an MCP call without `traceparent` parents on it (`collab.parent_source=session_turn`).
- **Tests.** `contract: a2a/reply` (all eight cases of a2a.md: the three artifact shapes byte for byte; the `status.message` case; three sends → three replies with the right `in_reply_to`; a `failed` callee; no reply to a reply, two messages in total; a busy caller gets the reply after its turn; an external send's reply recorded and reported, nothing sent to a session). `contract: telemetry/automatic-reply`. `contract: telemetry/parent-source` (the `session_turn` case now passes through the real forwarder). `contract: liveview/messages` (a reply's text in `GET /ui/api/messages/{id}` is its text parts joined for display; the stored parts are unchanged).
- **Files.** `internal/a2a/{watcher,reply,metrics,forwarder}.go` (the forwarder is `mcp.TurnContexts` through `Forwarder.RunningTurn`), `cmd/collab-proxy/main.go` (wire it into `mcp.Deps.Turns`), tests.

### T4. External entry on the forwarder

- **Contract.** a2a.md "External entry" for phase 1: no `contextId` → `CreateSession` (wait up to `a2a.createTimeout`), provenance (root, depth 0, role `external`), enqueue; `contextId` → `LookupSession` (another Agent's session → `-32001`), then enqueue, which queues if busy. The response is an A2A **Message** (`role: agent`) with `contextId`, one text part `accepted` or `queued`, and metadata `collab.message_id`, `collab.queued`, `collab.queue_position` (no `taskId` any more: the task may not exist yet). `SendStreamingMessage`, `GetTask` and other methods → `-32004` "use the controller at /agents on kagent-controller:8083". Error mapping `-32602`, `-32001`, `-32603` with `data.collab_code`, HTTP 200. No policy check; sender `agent=external session=-`. The entry exposes an in-process call used by the demo controls (T6), so a button press runs the same code. The phase 0 e2e tests that read the entry's response (`P0/create-then-send`, `P0/whoami`, `P0/turn-end-lag`) are updated in this task to the Message shape, so phase 0 acceptance still passes.
- **Tests.** `contract: a2a/external` (sessionless request creates one session and returns its ID; `contextId` behind a busy session gives `collab.queued: true`; another Agent's `contextId` → `-32001`; a streaming method → `-32004`); the phase 0 `a2a/external-entry-*` contract tests updated to the queued form.
- **Files.** `internal/a2a/entry.go`, `internal/a2a/entry_contract_test.go`, `test/e2e/phase0/*` (response shape only), `ai/architecture/a2a.md` (the phase 0 note becomes history).

### T5. `a2a_send` MCP tool

- **Contract.** mcp-layer.md "a2a_send" and a2a.md "`a2a_send` (MCP tool)": the `a2a` tool group (listed when `mcp.tools` has `a2a`), input `{agent, session_id?, message}` with the golden `inputSchema`, result `{message_id, session_id, created, queued, queue_position?}`. `Forwarder.Send(ctx, principal, SendRequest)` runs the step order exactly: validate (`invalid_argument`, `too_large` over 64 KiB); resolve the target from the Agent cache (`not_found`); with `session_id`, `LookupSession` (unknown or another Agent's → `not_found`); policy `send` on the target (`permission_denied`; open in phase 1); loop guard (`quota_exceeded`); without `session_id`, `CreateSession{agent, request_id = message_id, name}` with the callee name form, then provenance, then enqueue; with `session_id`, enqueue. `CreateSession` slower than `a2a.createTimeout` → `unavailable`, nothing enqueued, fan-out released. Span `mcp.tool/a2a_send` with the mcp-layer attributes plus `collab.message_id`, `collab.target_agent`, `collab.target_session_id`; `a2a.enqueue` is its child. `collab_list` already shows verb `send` in open mode.
- **Tests.** `contract: a2a/send` (all six cases of a2a.md, with the call order `CreateSession` → provenance → `SendMessage` asserted; the policy case runs in open mode now and in enforce mode in phase 4). `contract: mcp/*` for the new tool: tool list with `[core, a2a]`, golden schema, per-tool happy path and error mapping, `message_id` and `session_id` always in the result. `contract: telemetry/queue-context` (parent chain `mcp.tool/a2a_send` → `a2a.enqueue` → `a2a.deliver`, outgoing `traceparent` names `a2a.deliver`).
- **Files.** `internal/mcp/tools_a2a.go`, `internal/mcp/testdata/a2a_send.input_schema.json`, `internal/a2a/send.go`, tests.

### T6. Demo controls, caches and reviews

- **Contract.** ui.md "Demo-control endpoints", PR part:
  - `POST /ui/api/demo/pr {repo: "A"|"B"}`: the per-repo PR counter (`#101…` for A, `#201…` for B), title and author from a fixed list in the proxy, the body as one line of JSON `{"repo","pr","title","author"}`; the repo cache under one mutex per scenario (two concurrent first clicks create one session); a miss creates the session through T4's in-process entry with the readable name `pr-<repo>-<short_id>`, caches it and emits `caches`; a hit enqueues into the cached session. It remembers `{repo, pr}` under the `message_id`. Root span `demo.action/pr`; its trace ID goes to `recentTraces`. Response `202 {actionId, traceId, messageId, repo, pr, sessionId, created}` as soon as the message is enqueued.
  - `POST /ui/api/demo/forget-sessions {scenario: "pr"}`: clears the repo cache, emits `caches`; sessions stay in the view model. (`incident` is accepted and is a no-op until phase 3 (channels).)
  - Reviews: when an automatic reply to a remembered PR request arrives at the proxy, emit `review` `{id, repo, pr, sessionId, text, at, traceId}` with the text parts joined for display only.
  - Snapshot: `scenarios.pr = {agent: "kagent/pr-reviewer", repos: ["A", "B"]}`, `caches`, `reviews`; `policy.a2a` shown from phase 1.
  - Errors: unknown repo `invalid_argument`; `pr-reviewer` missing `not_found`; controller down or `CreateSession` past 20 s `unavailable`. The loop guard doesn't apply (hop 0).
  - `make demo-reset` calls `forget-sessions` for `pr` from phase 1 (KV clears join in phase 2 (KV)).
- **Tests.** `contract: admin/demo-actions` (PR part: first and second click, `CreateSession` once then a send to the cached session, both through the entry code; concurrent first clicks create one session; the fake task completes and the reply becomes a `review` with the right repo and PR; `CreateSession` past 20 s → `unavailable`; forget-sessions; each error code). `contract: ui/types` regenerated: `event-review.json`, `event-caches.json`, the snapshot with `scenarios`, `caches` and `reviews`, the queue endpoint.
- **Files.** `internal/admin/{demo,demo_pr}.go`, `internal/liveview/{types,view}.go`, `internal/admin/uitypes_contract_test.go`, `test/fixtures/ui-types/*`, `hack/demo-reset.sh` (or its Makefile target).

### T7. PR review view in `/ui`

- **Contract.** ui-spec §2.2, §3.1 (minus "Clear KV store", phase 2), §4.1–§4.3, §4.6, §6 phase 1 row, §7, and ui.md components: the **PR review** tab (`/ui/pr`, shown from phase 1); `DemoControls` (`pr-new-pr-a`, `pr-new-pr-b`, `pr-forget-sessions`, disabled while any PR session has a non-empty queue, with the tooltip; a toast with the returned trace ID, "queued n" for a busy target); `CacheRows` (`pr-cache-row-a|b`, short ID or "(none yet)"); the sessions panel: `agent-group-pr-reviewer` with `SessionCard`s (`session-card-<uuid>`, `session-state`, `session-queue-count`, `session-handling`, the creator label, fixed lanes, fade-in) and `QueueBadge` with the retrying dot; forgotten sessions fade and collapse under "earlier sessions (n)"; `ReviewBox` (`review-list`, `review-item-<repo>-<pr>`, markdown, auto-scroll with "Jump to latest"); `ActivityStrip` (`activity-list`, `activity-row` with `data-kind` and `data-trace-id`, filters `All` and `A2A` in phase 1, pause, row click shows the full text from `GET /ui/api/messages/{id}`, failed rows and loop-guard rows styled per ui-spec §5); `SessionInspector` (`session-inspector`, UUID, Agent, creator, parent and depth, state, held queue items from `GET /ui/api/sessions/{id}/queue`, turns, `inspector-open-kagent`, `inspector-trace-link`, `inspector-logs-link`); policy badge `policy-badge-a2a` "open". The store reducer handles `review` and `caches`, and the selectors stay memoized. Visual language from ui-spec §5; no new colours.
- **Tests.** `unit` (Vitest): reducer for `review`, `caches`, session queue fields; selectors (handling and queued PRs per session, reviews by repo); lane layout determinism. `ui-component` (Vitest + RTL + MSW): each new component with fixtures, `DemoControls` posting the right bodies and showing each error code. `ui-component` (Playwright, mocked backend): the PR script recorded from the fixtures (cache fills, queue count up and down, three reviews in order, forget), dark and light screenshots. `contract: ui/types` (Vitest half) for the new fixtures.
- **Files.** `ui/src/components/{PrView,DemoControls,CacheRows,SessionCard,QueueBadge,ReviewBox,ActivityStrip,SessionInspector}/*`, `ui/src/store/*`, `ui/src/api/{types,client}.ts`, `ui/src/App.tsx`, `ui/tests/*`.

### T8. Deployment for phase 1

- **Contract.**
  - `step_proxy` renders `phase` from `PHASE` into the proxy ConfigMap, with the loop-guard values of question 2; `demo-smoke` checks that `/ui/api/snapshot` reports the same phase.
  - `deploy/manifests/demo/pr-reviewer.yaml`: Agent `pr-reviewer` (label `collab.kagent.dev/role: reviewer`) on Harness `kagent-default` with ModelConfig `collab-haiku`. agents-and-harness.md gives its full list as `collab_whoami`, `kv_get`, `kv_list`, `kv_put`, `object_fetch`; it never sends. Phase 1 lists only `collab_whoami`, because the proxy doesn't serve the KV and object tools yet; phases 2 (KV) and 5 (objects) add theirs. The prompt is `demo/prompts/pr-reviewer.p1.md` in ConfigMap `kagent/collab-prompts` (agents-and-harness.md): parse the PR JSON, "Do not load anything. Your review is one line: `Reviewed PR #<pr> in repo <repo>.`", and end the turn with that review. `step_agents` applies it from phase 1 and `step_wait` waits for it `Ready=True`.
  - `test/e2e/manifests/echo.yaml`: `echo-a` and `echo-b` with `a2a_send` added and the phase 1 prompts (section 3, "Test Agent prompts stay supersets"); `test/e2e/manifests/echo-relay.yaml` with its prompt, applied from phase 1.
  - HTTPRoute `collab-writers` already sends `/agents/kagent/pr-reviewer` to the proxy (phase 0 `P0/edge-routing`); no change.
  - Image preload (`kc-ef8.22`, question 5): `demo-up` pulls the third-party images once on the host, pinned by digest (otel-lgtm, the collector, nginx for `kagent-front`, agentgateway), and puts them on the node with `kind load docker-image`, so a rebuild depends on the network only the first time. kagent's own images stay with `kagent install`. Record the rebuild time before and after.
  - `demo-smoke`: the Agent tool lists per phase (`echo-a`, `echo-b`: `[collab_whoami, collab_list, a2a_send]` from phase 1; `pr-reviewer` present and Ready).
  - deployment-spec 2.9 and 2.10 updated to match.
- **Tests.** `kubectl apply --dry-run=server` of every manifest; `make demo-down PHASE=1 && make demo-up demo-seed PHASE=1` rebuilds cleanly with nothing by hand (record the time); `make demo-smoke` green; prompt lints from agents-and-harness.md "Tests" (every tool a prompt names is in that Agent's `tools`; no demo prompt tells the agent to answer with `a2a_send`; `pr-reviewer.p1.md` contains the one-line review rule).
- **Files.** `hack/demo-up.sh`, `hack/demo-smoke.sh`, `hack/demo-reset.sh`, `deploy/manifests/collab/config/config.yaml`, `deploy/manifests/demo/pr-reviewer.yaml`, `demo/prompts/pr-reviewer.p1.md`, `test/e2e/manifests/{echo.yaml,echo-relay.yaml}`, `test/e2e/manifests/prompts/{echo-a,echo-b,echo-relay}.p1.md`, `ai/deployment-spec.md`, `ai/architecture/agents-and-harness.md`.

### T9. e2e phase 1 acceptance

- **Contract.** `test/e2e/phase1/` with the e2ekit, serial, real Haiku, the tests of section 6 (test-strategy.md "Phase 1 (A2A)" plus `P1/s-obs-2-chain` from `kc-dtf.6`). Each test starts with `forget-sessions` for `pr` and uses fresh PR numbers. Model-driven assertions retry once (`flaky-model`); proxy-side ones never retry. Results go to `ai/spikes/observability.md` (the full S-OBS-2 row, with `collab.parent_source` on `mcp.tool/a2a_send`) and `ai/spikes/README.md`. **Spend:** sum `gen_ai.usage.input_tokens` and `output_tokens` from the `generate_content` spans of the run in Tempo and record the token totals and the Haiku cost of `make acceptance PHASE=1` (test-strategy "Spend cap" asks for this measurement in phase 1).
- **Tests.** The e2e tests themselves (section 6).
- **Files.** `test/e2e/phase1/*_test.go`, `test/e2e/e2ekit/*` (demo-control and queue clients), `ai/spikes/observability.md`, `ai/spikes/README.md`, `ai/architecture/test-strategy.md` (the measured spend).

### T10. ui-e2e phase 1

- **Contract.** `test/ui-e2e/phase1/` Playwright (Chrome only, through `hack/tool.sh`): ui-spec §9.2 flows 2, 3 and 4 as `ui-e2e: P1/pr-view` (basic: cache row fills, one card reaches idle, `review-item-a-101`, a second click reuses the card and gives `review-item-a-102`; queueing: three fast clicks, `session-queue-count` rises above 0 and returns to 0, three reviews in PR order from one session; two repos and forget: A and B give two cards, `pr-forget-sessions` then A gives a third). Every test fails on a browser console error and checks that each `data-trace-id` it touched resolves in Grafana once per run. Serial, one retry, traces and video kept on failure.
- **Tests.** The ui-e2e tests above.
- **Files.** `test/ui-e2e/phase1/*.spec.ts`, `test/ui-e2e/lib/*`.

## 5. Task beads

Created as children of `kc-dtf` when this plan was written. Each depends on `kc-dtf.2`; `kc-dtf.3` depends on all of them and on `kc-dtf.8`.

| Task | Bead | Depends on (besides `kc-dtf.2`) |
| --- | --- | --- |
| busy signal | `kc-dtf.7` | — |
| T1 forwarder core | `kc-dtf.9` | — |
| T2 inbound queue | `kc-dtf.10` | T1, `kc-dtf.7` |
| T3 watcher and automatic replies | `kc-dtf.11` | T2 |
| T4 external entry | `kc-dtf.12` | T3 |
| T5 `a2a_send` | `kc-dtf.13` | T3 |
| T6 demo controls, caches, reviews | `kc-dtf.14` | T4, T5 |
| T7 PR review view | `kc-dtf.15` | T6 |
| T8 deployment for phase 1 | `kc-dtf.16` | T5, T6, T7 |
| T9 e2e phase 1 | `kc-dtf.17` | T8 |
| T10 ui-e2e phase 1 | `kc-dtf.18` | T8 |

`kc-dtf.6` (full S-OBS-2) is folded into T9 (question 7) and closed when the plan is approved. `kc-dtf.8` (fresh cluster `kagent-collab-p1` and phase 0 acceptance on it) runs now, before any build task, as CLAUDE.md requires. `kc-ef8.22` (image preload) is folded into T8 (question 5) and closed when the plan is approved; that also lets the phase 0 epic `kc-ef8` close.

## 6. Acceptance checks and where they live

From test-strategy.md (phase 1 list), observability.md (S-OBS-2), ui-spec §9.2, and agents-and-harness.md "Tests".

| Check | What passes | Task |
| --- | --- | --- |
| `e2e: P1/async-send` | `echo-a`'s `a2a_send` returns before `echo-b`'s turn starts: the `mcp.tool/a2a_send` span ends before `echo-b`'s `invoke_agent echo_b` starts. | T9 |
| `e2e: P1/automatic-reply` | When `echo-b`'s task ends, a `kind=reply` edge goes into `echo-a`'s session with `in_reply_to` = the `message_id` `a2a_send` returned, and `echo-a` gets a second turn. | T9 |
| `e2e: P1/no-reply-to-reply` | `echo-a`'s reply-handling turn earns nothing: `echo-b` receives exactly one message. | T9 |
| `e2e: P1/fan-out-replies` | `echo-a`, told to send to `echo-b` twice in two new sessions, gets exactly two replies, each with its own send's `in_reply_to`. | T9 |
| `e2e: P1/envelope` | Every delivered message's text starts with the caller envelope (grammar of the glossary), with `in_reply_to` and `task` on replies, read from `GET /ui/api/messages/{id}`. | T9 |
| `e2e: P1/create-waits` | `a2a_send` without `session_id` returns only after `CreateSession`, always with a `session_id`. | T9 |
| `e2e: P1/queue-order` | Three sends to one busy session: three deliveries in send order, ≥ 1 busy retry, none dropped, each next delivery made as soon as the watcher sees the previous turn end. | T9 |
| `e2e: P1/loop-guard` | `echo-relay` with `{"relay": 6}`: hops 1 to 4 delivered, the send at hop 5 refused with `quota_exceeded`, `details.limit = max_depth`, shown as a loop-guard edge in the snapshot. The off switch is covered by `contract: a2a/loop-guard` (question 2). | T9 |
| `e2e: P1/pr-first-and-cached` | `demo/pr A` twice: one session for A, cached; two reviews, the automatic replies to the two PR requests (#101 and #102 on a fresh proxy), each with the `in_reply_to` of its request. | T9 |
| `e2e: P1/pr-rapid-clicks` | Three fast clicks on A: one session, queue count ≥ 1, three reviews in PR order. | T9 |
| `e2e: P1/pr-two-repos` | A and B get separate sessions. | T9 |
| `e2e: P1/one-trace-per-click` | Each click's trace (from its `traceId`) holds its delivery, the callee's turn and the automatic reply. | T9 |
| `e2e: P1/s-obs-2-chain` (`kc-dtf.6`) | One external-entry request → `echo-a` → `a2a_send` → `echo-b` → automatic reply → `echo-a` → automatic reply to the proxy: every span, both sessions and both `echo-a` turns in one trace ID in Tempo, no orphan roots, 5 of 5 runs; `collab.parent_source` on `mcp.tool/a2a_send` recorded. | T9 |
| Spend | Token totals and Haiku cost of `make acceptance PHASE=1`, recorded. | T9 |
| `ui-e2e: P1/pr-view` | ui-spec §9.2 flows 2, 3 and 4, as in T10. | T10 |
| Phase 0 acceptance on `kagent-collab-p1` | `make acceptance PHASE=0` passes on the new cluster before any build task (`kc-dtf.8`), and again inside `make acceptance PHASE=1` at the test gate. | `kc-dtf.8`, T9 |
| Prompt and manifest checks | agents-and-harness.md "Tests" for `pr-reviewer`, `echo-a`, `echo-b`, `echo-relay`: dry-run, `Ready=True`, tool lints. | T8 |

## 7. Test tiers in this phase

| Tier | Command | Phase 1 content |
| --- | --- | --- |
| `unit` | `make test` | config keys, envelope and part building, loop-guard arithmetic, UI reducer, selectors, lane layout |
| `contract` | `make test-contract` | `kagent/busy`, `a2a/{send,queue,reply,loop-guard,external,owner,envelope}`, `telemetry/{queue-context,automatic-reply,parent-source}`, `mcp/*` with `a2a_send`, `admin/demo-actions`, `liveview/{queue,messages}`, `ui/types` |
| `ui-component` | `make ui-test` | PR view components with MSW; the PR script with Playwright route mocks |
| `e2e` | `make e2e PHASE=1` | section 6, real Haiku on `kagent-collab-p1` |
| `ui-e2e` | `make ui-e2e PHASE=1` | `P1/pr-view` |

The test gate `kc-dtf.3` runs `make test test-contract ui-test acceptance PHASE=1` on a cluster just built by `make demo-up demo-seed PHASE=1`, and records commands, counts and results.

## 8. Risks

- **Haiku and `a2a_send`.** The echo tests depend on the model calling `a2a_send` once with the right arguments. The prompts name the tool and the exact target; assertions read the proxy's records; model-driven tests retry once. Plan for prompt tuning in T9's first run (test-strategy says so for every phase).
- **`echo-relay` chains.** A relay of 6 makes five sessions and, with replies, about ten turns. Cheap on Haiku, but a misbehaving prompt could loop; the loop guard at depth 4 and fan-out 8 bounds it.
- **Reply turns cost a turn.** Every automatic reply wakes the caller for one more turn. In scenario A the caller is the proxy, so this costs nothing; in the echo tests it doubles the turns. Accepted: it is the A2A semantics the owner chose.
- **Response shape change in the external entry.** Phase 0's entry returned `taskId`; the phase 1 entry returns a Message without one. T4 updates the phase 0 e2e tests in the same PR, or phase 0 acceptance breaks on `kagent-collab-p1`.
- **Watcher load.** One `GetTask` every 2 s per running task; scenario A has at most two. Measured as cheap in phase 0 (it reads the store and never wakes the actor).
- **Image preload** may not cover every slow image (kagent's own images come from `kagent install`). T8 records the rebuild time; if kagent images are the slow part, that goes to the owner.
- **Proxy restart loses everything** (queues, watches, caches). By design; `make demo-reset` and the e2e isolation step handle it.

## 9. Owner decisions (2026-12-04, `kc-dtf.2`)

The owner accepted every recommendation ("All yes"). Numbers match the draft's questions.

1. **Busy detection (`kc-dtf.7`).** Treat `-32004` as busy only when the message is "resource conflict"; the other `-32004` cases (session mid-lifecycle, input not accepted, Agent with no successful revision) become failed messages: logged, failed edge, no retry. *Recommended: yes.*
2. **Loop-guard config.** Read at proxy start (no hot reload; change = ConfigMap edit plus restart), and run the lowered e2e values (depth 4, fan-out 8 per root) as the cluster's only config, since the demo and the tests share the cluster. The off switch is tested in contract tests only. *Recommended: yes.*
3. **New test Agent `echo-relay`** for the loop-guard e2e test (a self-relay of n hops). Test-only, like `echo-one-audience`. *Recommended: yes.*
4. **Spend measurement.** Record tokens and cost of `make acceptance PHASE=1` from the `generate_content` spans (no billing API). *Recommended: yes.*
5. **Image preload (`kc-ef8.22`).** Fold into T8: pull third-party images once on the host, pinned by digest, and `kind load` them, then close `kc-ef8.22` and the phase 0 epic. *Recommended: yes.*
6. **PR view without the graph canvas.** Session cards in fixed lanes in phase 1; `@xyflow/react` `SessionGraph` arrives with the incident view in phase 3 (channels). *Recommended: yes.*
7. **Fold `kc-dtf.6` (full S-OBS-2) into T9** and close it pointing there. *Recommended: yes.*
8. **Demo video content** (`kc-dtf.4`): System view → PR tab; A once (new session, review); A three times fast (queue count rises and drains, three reviews in order); B (second session); Forget sessions then A (third session); one inspector and one Grafana trace link; then the `echo-a` → `echo-b` chain with its reply shown in the activity strip. About 2 minutes. *Recommended: yes.*

**Addendum 1a (2026-12-04).** While building `kc-dtf.7` the agent found that kagent marks "input was not accepted; retry after the session becomes available" (reason `KAGENT_SEND_NOT_ACCEPTED`) as retryable: it comes from another dispatch holding the session for 10 s, or from a failed runtime call whose dispatch was revoked, both timing-dependent. The owner decided it is part of the busy signal and is retried every 3 s like "resource conflict". "Session cannot accept work during a lifecycle operation" and "Agent has no successful revision" stay failed messages.
