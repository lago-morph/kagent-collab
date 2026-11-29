# A2A forwarder and per-session queue

Package: `internal/a2a`. It uses `internal/kagent` (controller clients), `internal/identity` (`Directory`, `OwnerAuth`) and `internal/policy` (`Engine`). [channels.md](channels.md) delivers through this package.

The forwarder moves messages between sessions. It holds four things in memory:
- one inbound queue per target session;
- the provenance records used by the loop guard and by policy;
- a watcher that sees when a callee's turn ends;
- the auto-reply logic that wakes the caller.

It also serves the external A2A entry that agentgateway routes to the proxy.

Nothing here survives a proxy restart (see [Restart](#restart)).

## Responsibilities

- `a2a_send` (MCP tool): validate the target, check policy and the loop guard, create a session if needed, and enqueue the message. The tool returns at once.
- Deliver queued messages to kagent in order, one at a time per session. A busy rejection means retry about every 3 s. No message is ever dropped silently.
- Watch every task the proxy started until it is quiescent. Then deliver an **auto-reply** into the caller's session.
- Keep provenance (parent, root, depth, who delivered to whom). Answer `Relations.IsCallerSession` for [policy.md](policy.md).
- Serve the external entry `POST /agents/{namespace}/{name}` on the proxy (`kagent-collab:8090`). It covers no-session requests, session requests, and the channel-writer setup in [channels.md](channels.md).
- Make every controller call as the owner (the kagent UI identity) and propagate trace context.

It does **not** verify callers ([identity.md](identity.md)), decide access ([policy.md](policy.md)), or own channel instances ([channels.md](channels.md)).

## Platform facts this relies on

| Fact | Source (kagent v1.0.1) |
| --- | --- |
| `CreateSession{agent, request_id (1..128), name (≤200, no leading/trailing space or control chars)}`. It is deduplicated per authenticated creator by `request_id`, and returns after the runtime is created. | `proto/kagent/api/v1/sessions.proto:60-71`; `go/core/internal/service/session/interactions.go` (`resolveSend` → `sessions.Create`); T4 consensus |
| A2A JSON-RPC is served at `POST /agents/{ns}/{name}` on the controller HTTP listener, wrapped in `otelhttp`. The A2A gRPC service is on the same gRPC server, wrapped in `otelgrpc`. | `go/core/internal/a2agateway/http.go:19,35`; `go/core/pkg/app/app.go:451`; `go/core/internal/grpcserver/server.go:117,164` |
| A send with a `contextId` continues that session. The session ID equals the A2A `contextId`. | `interactions.go` `resolveSend`, `messageSession` |
| Busy, case 1: a task is `SUBMITTED` or `WORKING`, a checkpoint is `CREATING`, or the session is not `READY` with operation `NONE`. This gives `ErrConflict` ("resource conflict"), mapped to A2A `UnsupportedOperation`. It returns immediately. | `go/core/internal/database/session_tasks.go:49-60` (`ReserveSessionDispatch`); `interactions.go` `interactionStoreError` |
| Busy, case 2: the runtime is not settled (`ErrDispatchBusy`). kagent itself retries every 100 ms for up to **10 s**, then returns `UnsupportedOperation` with `ErrorInfo.reason = KAGENT_SEND_NOT_ACCEPTED`, `retryAfterMs = 100`. | `interactions.go` `reserveDispatch`, `ErrSendNotAccepted` |
| Busy, case 3: the session is mid-lifecycle at routing time. This returns `UnsupportedOperation` "Session cannot accept work during a lifecycle operation". | `interactions.go` `resolveSend` |
| All three busy cases happen **before** dispatch, so a retry is safe. Any retry with the **same message ID** is also safe: an opening message already accepted returns the existing task (`ErrMessageAccepted` → `acceptedTask`) and is not run twice. | `session_tasks.go:39-47`; `interactions.go` `PrepareSend` |
| kagent's own CLI retries only on `KAGENT_SEND_NOT_ACCEPTED`, and never restarts after an ambiguous error | `go/core/cli/internal/commands/session/invoke.go` `retryUnacceptedSend` |
| `configuration.returnImmediately` makes the gateway return the task without waiting for the turn. | `go/core/internal/a2agateway/interactions.go:73` |
| `GetTask` reads the task from the store. It does **not** wake or dial the actor, so polling a quiesced session is cheap. | `interactions.go:86-100` (`GetTask` → `store.GetSessionTask`) |
| Push notifications exist (a durable per-send `pushNotificationConfig`, signed by an optional JWT), but `push.allowHttp` and `push.allowPrivateNetworks` default to `false`. `kagent install` has no `--set`. | `go/core/internal/service/session/push_notifications.go`; `helm/kagent/values.yaml:181-183`; `go/core/cli/internal/commands/install.go:274-279` |
| Reply text extraction: status message parts, then artifacts, then the last agent message in history | `go/core/internal/mcp/server.go:274-293` (`taskReply`) |
| Quiescent means terminal (`completed`, `failed`, `canceled`, `rejected`) or `input-required` / `auth-required`. | `a2agateway/interactions.go:323-329` |

## How the proxy learns that a callee finished

**Decision: proxy-side task polling (the TaskWatcher). Push config is not used in the prototype.**

- Every send the proxy makes sets `configuration.returnImmediately: true`. The response is the `Task`, normally `submitted` or `working`.
- The watcher then calls A2A `GetTask{id, historyLength: 1}` as the owner every `a2a.watch.pollInterval` (2 s), until the task is quiescent.
  - This reads the store only and never resumes the actor.
  - Concurrency is bounded by `a2a.watch.maxConcurrent` (16). Extra watches wait their turn.
- Why not push:
  - Push needs `push.allowHttp=true` and `push.allowPrivateNetworks=true`, so the proxy's cluster-internal HTTP URL would be accepted. The stock `kagent install` can't set them; it would need a `helm upgrade` afterwards.
  - Push is the right core path: durable, and no polling. The spec lists it among the core changes.
  - Switching later only replaces the watcher's input; nothing else changes.
- If `returnImmediately` turns out not to be honoured by the Claude harness runtime (phase-0 spike "CreateSession then SendMessage"), the send runs on a detached goroutine instead and the response is treated as the watch result. The timeout is `a2a.sendTimeout`.
- **What it sends back:** see [Auto-reply](#auto-reply).

## Contracts

### `a2a_send` (MCP tool)

Input:

| Field | Type | Rules |
| --- | --- | --- |
| `agent` | string | Required. `ns/name`, or a bare `name` meaning the caller's namespace. |
| `session_id` | string | Optional. A canonical UUID. If present, it continues that session. |
| `message` | string | Required, non-empty, at most 64 KiB UTF-8 |

Result: `{message_id, session_id?, created, queued, queue_position?}`.

| Field | Meaning |
| --- | --- |
| `message_id` | The UUIDv4 the proxy picked. It is the A2A message ID on every attempt. |
| `session_id` | The target session. Omitted only when `created` is true and `CreateSession` was still running after `a2a.createInCallWait` (see the state machine). |
| `created` | A new session was (or is being) created for this send |
| `queued` | The message is waiting: either other items or a delivery in flight were ahead of it, or its create is still pending |
| `queue_position` | 1-based position when `queued` |

`a2a_send` never waits for delivery or for the callee's turn. The caller learns the outcome only from the auto-reply, which wakes it.

Step order. Any failure stops the call and nothing is sent.
1. Authenticate the caller → `Principal` C ([identity.md](identity.md)).
2. Validate the arguments (`invalid_argument`, `too_large`).
3. Resolve the target Agent from the proxy's informer. Unknown → `not_found`.
4. If `session_id` is given: `Directory.LookupSession(agent, session_id)`. Not found, or belonging to another Agent → `not_found`. One code on purpose, so session IDs of other Agents can't be probed.
5. Classify the message kind (see [Message kinds](#message-kinds)): `reply` or `send`.
6. Policy:
   - new session: `create-session`;
   - existing session: `send` on `caller-sessions` if `Relations.IsCallerSession(T, C)`, else `send` on `other-sessions`.
   - Denied → `permission_denied` ([policy.md](policy.md)).
7. Loop guard (see [Loop guard](#loop-guard)) → `quota_exceeded`.
8. Without `session_id`:
   1. `CreateSession{agent, request_id = message_id, name}` (see [Session names](#session-names)).
   2. Record provenance.
   3. Enqueue.

   With `session_id`: enqueue only.
9. Return.

The **create order** is fixed by the owner decisions:
1. `CreateSession`;
2. provenance (parent, root, depth);
3. the first `SendMessage`.

Provenance is written before the message is enqueued. So the callee's first turn, and any `a2a_send` it makes, always finds its own record.

### External entry `POST /agents/{namespace}/{name}` (proxy, port 8090)

The same JSON-RPC body the controller accepts at the same path. Only the A2A `SendMessage` method is supported. The agentgateway HTTPRoute `collab-writers` sends this path to `kagent-collab:8090` with no rewrite ([deployment-spec.md](../deployment-spec.md)).

| Request | What the proxy does |
| --- | --- |
| No `contextId`, and the Agent is the writer of a Ready `Channel` | Channel setup in [channels.md](channels.md). Returns the writer session ID. |
| No `contextId`, any other Agent | `CreateSession` (wait up to `a2a.createTimeout`), then provenance (root, depth 0, no parent), then enqueue. Returns the new session ID. |
| `contextId` present | `LookupSession(agent, contextId)`. Then enqueue into that session's queue: the passthrough, and it queues if busy. |
| `SendStreamingMessage`, `GetTask` or any other method | JSON-RPC error `-32004 UnsupportedOperation`, "use the controller at /agents on kagent-controller:8083" |

- The response is an A2A **Message** (`role: agent`), never a Task. Fields:
  - `contextId` = the session ID;
  - one text part `accepted` or `queued`;
  - metadata `collab.message_id`, `collab.queued`, `collab.queue_position`, `collab.channel_instance_id` (setup only).
- The caller keeps the `contextId` and sends later requests with it.
- There is no auto-reply to an external caller: it has no session. The visualizer sees the results through the live view ([observability.md](observability.md)).
- No policy check runs. The external caller is the UI user, not a session principal ([policy.md](policy.md)).
- The external sender of a message is recorded as `from agent=external session=-`.

**Routing and fallback** (front door, owner decisions):
- **Ideal (phase-0 spike).** agentgateway routes writer-Agent requests on whether `params.message.contextId` is present:
  - without it, to the proxy (setup);
  - with it, straight to `kagent-controller:8083`.
- **Fallback.** All writer-Agent traffic goes to the proxy. Session requests take the `contextId` row above. That is not a raw passthrough: they go through the queue, so a busy session queues instead of being rejected.
- **Demo controls.** The visualizer's buttons always send through this entry, for every Agent and with or without a session, so the per-session queue applies and the visualizer sees every message (pending kc-5yj.12.11, kc-5yj.12.12).
- **Telemetry gap.** A request that bypasses the proxy (ideal routing, or a human in the kagent UI) is not queued and not seen by the forwarder. Its turn is visible only through kagent's `invoke_agent` spans ([observability.md](observability.md), "bypass turns"). The forwarder still sees the session as busy, through `UnsupportedOperation` rejections.

### `Relations` (for policy)

```go
type Relations interface {
    // True if target T delivered a message (send, reply or channel) to caller C,
    // or the proxy created T for C.
    IsCallerSession(ctx context.Context, target, caller string) bool
}
```

The answer comes from the provenance store. Sessions the proxy has never seen (for example ones created in the kagent UI) are never caller sessions (pending kc-5yj.12.10).

### Internal enqueue (used by channels and by the external entry)

```go
type Message struct {
    ID          uuid.UUID     // A2A message ID, stable across retries
    Kind        Kind          // send | reply | channel
    From        Endpoint      // sender Agent and session; External for the entry
    To          Endpoint      // target Agent and session
    Body        string        // text after the envelope line
    ReplyTo     uuid.UUID     // for kind=reply
    Channel     *ChannelRef   // for kind=channel: Channel ns/name and instance ID
    Hop         int           // see Loop guard
    Root        string        // root session ID
    TraceParent trace.SpanContext // the a2a.enqueue span context
}
func (f *Forwarder) Enqueue(ctx context.Context, m Message) (position int, err error)
```

## Caller envelope

The proxy prefixes every message it delivers with one line, then a blank line, then the body:

```
[collab] from agent=<ns>/<name> session=<uuid> kind=<send|reply|channel>[ channel=<ns>/<name>][ status=<status>]

<body>
```

- `agent` and `session` name the sender. For the external entry they are `agent=external session=-`.
- `channel=` appears only on `kind=channel`. The body is then the payload as compact JSON on one line.
- `status=` appears only on `kind=reply`. Its values are `completed`, `failed`, `canceled`, `rejected`, `input-required`, `auth-required` or `undeliverable`.
- To answer, the receiver calls `a2a_send(agent=<agent>, session_id=<session>, message=...)`. The system prompts say so ([agents-and-harness.md](agents-and-harness.md)).
- The envelope is plain text in the A2A message's first text part. The same fields also go in the A2A message `metadata` under `collab.*`, for the live view and the optional kagent UI extension.
- The proxy strips a leading `[collab]` line from the body before adding its own. This is cosmetic only; it is not a security control.

## Message kinds

| Kind | Produced by | Earns an auto-reply? |
| --- | --- | --- |
| `send` | `a2a_send` that is not a reply; the external entry | yes, if the sender is a session |
| `reply` | an auto-reply; or an `a2a_send` from X to T while T has an **unanswered delivery** to X | never |
| `channel` | `channel_publish` fan-out | never |

- **Unanswered delivery.** A message M from T to X, of kind `send` or `channel`, that kagent accepted into X and that X has not answered yet. X's first `a2a_send` to T answers the oldest such M: that send becomes `kind=reply`, with `ReplyTo = M`.
- **Suppression.** If the callee answered M explicitly during its turn, no auto-reply is sent for M.
- Together these stop ping-pong (pending kc-5yj.12.9).
- A specialist that answers a channel delivery sends a `reply`. The responder's turn that follows earns no reply back.

## Auto-reply

When the watcher sees that the task for a `kind=send` message M (from session C to session X) is quiescent, and M was not answered explicitly, the proxy enqueues into C:
- `kind=reply`, `ReplyTo = M`, `status` = the task state (`completed`, `failed`, `canceled`, `rejected`, `input-required` or `auth-required`);
- body: the text extracted the way `taskReply` does it, or `(no text)`. For `input-required` or `auth-required` the body also says: "the callee is waiting for its human owner in the kagent UI".

This new A2A message wakes C. Callers never poll.

If M can never be delivered (see [Errors](#errors)), C gets `kind=reply status=undeliverable` with the reason as the body. This is how "never drop a message" holds for permanent failures: the loss is reported, never silent.

## Per-session inbound queue

One FIFO per target session ID, created on first use. Items from all senders share it, and the session never sees it.

- **Ordering.** Strict FIFO per target session. Only one item is in flight per session (head-of-line). There is no ordering across sessions.
- **No cap.** Items are never dropped for depth or age. Above `a2a.queue.warnDepth` (20) the forwarder logs a warning and the live view flags the session.
- **Visible state.** Each change emits `collab.queue.changed` ([observability.md](observability.md)).

### Queue state machine (per target session)

States: `IDLE`, `DELIVERING`, `WAIT_RETRY`, `WAIT_TURN`.

| From | Event | To | Action |
| --- | --- | --- | --- |
| IDLE | item enqueued | DELIVERING | start `a2a.deliver`, attempt 1 |
| DELIVERING | accepted (Task returned) | WAIT_TURN | pop the head. Item → ACCEPTED. Start the watch. Record the running turn (message, root, hop, deliver span). |
| DELIVERING | busy (`UnsupportedOperation`, any of the three cases) | WAIT_RETRY | span event `a2a.attempt busy`. Timer `a2a.queue.retryInterval` (3 s), measured from the end of the attempt. |
| DELIVERING | ambiguous (`InternalError`, transport error, attempt timeout `a2a.sendTimeout` 75 s) | WAIT_RETRY | Same message ID, so the retry is safe. Backoff 3 s, 6 s, ... capped at 30 s. |
| DELIVERING | permanent (see Errors) | IDLE or DELIVERING | Item → FAILED. Send the `undeliverable` notice to the sender if it is a session. Continue with the next item. |
| DELIVERING | session gone (`TaskNotFound` / not found) | IDLE | Fail **all** items with `undeliverable` "session no longer exists". Delete the queue. |
| WAIT_RETRY | timer fires, or turn-ended for this session | DELIVERING | next attempt on the same head |
| WAIT_TURN | turn ended (watch quiescent), queue non-empty | DELIVERING | attempt the next item at once ("deliver in order when the turn ends") |
| WAIT_TURN | turn ended, queue empty | IDLE | clear the running turn |
| WAIT_TURN | item enqueued | WAIT_TURN | nothing yet. A 3 s safety timer re-checks in case the watch misses the end. |
| WAIT_TURN | safety timer, queue non-empty | DELIVERING | attempt. If still busy → WAIT_RETRY. |

- Turns the proxy did not start (UI chat, ideal-routing bypass) have no watch. They show up only as busy rejections, and the 3 s retry covers them.
- One attempt can take up to 10 s, because of kagent's internal wait in `reserveDispatch`. The retry interval starts after the attempt returns.

### Item states

`PENDING_CREATE` (waiting for its `CreateSession`) → `QUEUED` → `DELIVERING` → `ACCEPTED` → `DONE` (watch quiescent, auto-reply enqueued or suppressed). Any state can go to `FAILED` (permanent error; notice sent).

### `a2a_send` create path state machine

| From | Event | To | Action |
| --- | --- | --- | --- |
| START | checks passed | CREATING | `CreateSession{request_id = message_id}` on a detached context, bounded by `a2a.createTimeout` (150 s) |
| CREATING | returns READY within `a2a.createInCallWait` (20 s) | ENQUEUED | Provenance, then enqueue. The tool returns `session_id`, `created: true`. |
| CREATING | still running at 20 s | CREATING_BG | The tool returns `created: true, queued: true`, with no `session_id`. The RemoteMCPServer tool timeout is 30 s by default. |
| CREATING_BG | returns READY | ENQUEUED | Provenance, then enqueue. The caller learns the `session_id` from the auto-reply envelope. |
| CREATING / CREATING_BG | transient error (`Unavailable`, `DeadlineExceeded`) before 150 s | same | Retry with the **same** `request_id` (kagent dedupes it), backoff 2 s |
| CREATING (in call) | permanent error | — | The tool returns the mapped error, for example `not_found` for an Agent deleted meanwhile |
| CREATING_BG | permanent error or 150 s | FAILED | `undeliverable` notice to the caller session. Loop-guard reservation released. |

The create is never cancelled mid-flight. A cancelled create can leave an "uncertain prior creation" in Substrate; T4 consensus, `workflow.go`.

## Provenance records

In memory, keyed by session ID. Created only for sessions the proxy creates, or for sessions it first sees as a delivery target.

```go
type SessionRecord struct {
    SessionID, Agent      string // Agent as ns/name
    CreatedByProxy        bool
    Parent                string // caller session ID; "" for the external entry or unknown
    Root                  string // root session ID (itself for a root)
    Depth                 int    // Parent's depth + 1; 0 for a root
    Role                  string // callee | external | writer | listener
    ChannelInstance       string // for writer and listener roles
    CreatedAt             time.Time
}
type Delivery struct { // one per accepted message, for IsCallerSession and replies
    MessageID uuid.UUID; Kind Kind; From, To string; Root string; Hop int
    TaskID string; Answered bool; AcceptedAt, FinishedAt time.Time; Status string
}
type RootRecord struct { Root string; SessionsCreated int }
```

- `IsCallerSession(T, C)` is true if a `Delivery{From: T, To: C}` exists, or `SessionRecord(T).Parent == C` with `CreatedByProxy`.
- The live view reads these records ([observability.md](observability.md), [ui.md](ui.md)).

## Loop guard

It exists only to cap spend. All values come from config and hot-reload.

| Key | Default | Meaning |
| --- | --- | --- |
| `a2a.loopGuard.enabled` | `true` | the single off switch |
| `a2a.loopGuard.maxDepth` | 8 | maximum hop count of a message chain |
| `a2a.loopGuard.maxFanoutPerRoot` | 64 | maximum sessions the proxy creates under one root (callees plus channel listeners) |

- **Hop.**
  - A message sent during session C's turn has hop = (hop of the message that started C's running turn) + 1.
  - If C has no running turn tracked by the proxy (a UI chat, a bypass turn), the base is 0 and C becomes the root.
  - External-entry messages have hop 0. Their target session is the root.
  - Auto-replies and the undeliverable notices are exempt from the check, so a reply is always delivered. They still carry hop + 1, so the caller's next send is checked.
- **Root** is inherited the same way.
- **Fan-out** counts at `CreateSession` time. A failed create releases its count.
- **Refusal.** `quota_exceeded` with `details: {limit: "max_depth" | "max_fanout_per_root", value, root_id}`. The live view shows it (`a2a.denied`). There are no hourly or global caps.

## Session names

`CreateSession.name` makes proxy-created sessions readable in the kagent sidebar:
- callee: `collab: <caller-agent> → <agent> <first 8 chars of message_id>`;
- external: `collab: <agent> <first 8>`;
- channels: see [channels.md](channels.md).

Names are not unique in kagent and never used as keys.

## Owner identity on calls

Every controller call (`CreateSession`, `ListSessions`, A2A `SendMessage`, `GetTask`) goes through `identity.OwnerAuth`, which adds `X-User-Id` (insecure) or the trusted-proxy bearer. So every proxy-created session's creator is the same identity the kagent UI uses (`admin@kagent.dev` in insecure mode), and these sessions show in the UI and can be opened from it. The actor's own JWT is never forwarded on these calls ([identity.md](identity.md)).

## Trace-context propagation

Span names and attributes follow [observability.md](observability.md).
- `a2a.enqueue` (PRODUCER) is a child of the `mcp.tool/a2a_send` span, the `channel.publish` span, the external-entry SERVER span, or, for an auto-reply, the callee turn's `a2a.deliver`. The queue item stores its `SpanContext`.
- `a2a.deliver` (CONSUMER) is a child of that stored context. It carries `a2a.attempt` events and a `session_previous` link, and ends on acceptance.
- `a2a.watch` (INTERNAL) is a child of `a2a.deliver`. It ends at quiescence and emits `collab.turn.ended`.
- Each `SendMessage` injects W3C `traceparent` from `a2a.deliver` into the HTTP headers. The controller's `otelhttp` handler continues the trace, and its `otelgrpc` client to the runtime carries it into `invoke_agent`.
- `CreateSession` and `ListSessions` go over gRPC with `otelgrpc` client propagation.
- For an MCP call that arrives without `traceparent`, the tool span parents on the running turn's `a2a.deliver` context (`collab.parent_source=session_turn`).

## Errors

Tool errors use the shared codes in [mcp-layer.md](mcp-layer.md#error-object).

| Condition | `a2a_send` result | During delivery (queued item) |
| --- | --- | --- |
| Bad `agent`, `session_id` or empty `message` | `invalid_argument` | — |
| Message over 64 KiB | `too_large` | — |
| Unknown Agent; session not found or of another Agent | `not_found` | — |
| Policy deny | `permission_denied` | — (checked once, at send) |
| Loop guard | `quota_exceeded` + `details.limit` | — |
| `CreateSession`: `NotFound` / `FailedPrecondition` (Agent gone or not ready) | `not_found` / `failed_precondition` | `undeliverable` notice |
| `CreateSession`: `Unavailable` / deadline after retries | `unavailable` (retryable) | `undeliverable` after 150 s |
| `CreateSession` or `SendMessage`: `Unauthenticated` / `PermissionDenied` (owner misconfigured) | `unavailable`, retryable: false, logged "owner.mode mismatch" | `undeliverable`. The queue keeps retrying other items. |
| `SendMessage`: `UnsupportedOperation` (-32004), including `KAGENT_SEND_NOT_ACCEPTED`, "resource conflict", "lifecycle operation" | — | busy: retry every 3 s |
| `SendMessage`: `TaskNotFound` (-32001) (session deleted or expired) | — | session gone: all items `undeliverable` |
| `SendMessage`: `InvalidParams` / `InvalidRequest` (for example "message ID was already used with a different request", context mismatch) | — | permanent: `undeliverable`, logged as a proxy bug |
| `SendMessage`: `InternalError`, transport error, timeout | — | ambiguous: retry with the same message ID, backoff to 30 s |
| `GetTask` errors during a watch | — | Transient: keep polling. `TaskNotFound`: auto-reply `status=failed` "task disappeared". Watch age over `a2a.watch.maxAge` (30 min): auto-reply `status=failed` "no result after 30 min", watch stopped. |

External entry: `invalid_argument` → `-32602`, `not_found` → `-32001`, `failed_precondition` and `unavailable` → `-32603`, with `data.collab_code`. HTTP status is always 200, as JSON-RPC requires.

## Restart

Everything here is in memory: queues, provenance, watches, channel instances.
- After a restart, queued items are lost. Running turns finish in kagent, but no auto-reply follows.
- Sessions survive in kagent and can still be addressed by `session_id`. Their past relations are gone, so in phase 4 enforce mode a reply to a pre-restart caller is denied until a new delivery happens.
- This is accepted (owner decision: nothing survives a restart). `make demo-reset` is the recovery.
- The spec lists real inbound queues among the core changes.

## Config keys

`a2a.loopGuard.enabled`, `a2a.loopGuard.maxDepth`, `a2a.loopGuard.maxFanoutPerRoot`, `a2a.queue.retryInterval` (3s), `a2a.queue.warnDepth` (20), `a2a.sendTimeout` (75s), `a2a.createInCallWait` (20s), `a2a.createTimeout` (150s), `a2a.watch.pollInterval` (2s), `a2a.watch.maxConcurrent` (16), `a2a.watch.maxAge` (30m).

## Integration tests

Run against a **fake controller**: an `httptest` A2A JSON-RPC server at `/agents/{ns}/{name}` plus an in-process gRPC `SessionService`. Each test scripts its responses (busy, accepted, task states, errors) and records requests, headers and timing. Use a fake clock for retry and poll timers, the real policy engine with fixture annotations, and an in-memory span recorder. Each bullet is one `contract:` test.

`a2a/send`
- New session, happy path. `CreateSession` happens before provenance, which happens before `SendMessage` (assert the call order and that provenance exists when `SendMessage` arrives). The result has `created: true` and a `session_id`. The `request_id` equals `message_id`, and `returnImmediately` is true.
- Existing session of that Agent: enqueue, no `CreateSession`.
- `session_id` of another Agent, and an unknown `session_id`: both `not_found`. No controller send.
- Bare `name` resolves to the caller's namespace. Bad UUID, empty message, 64 KiB + 1: `invalid_argument` / `too_large`.
- Policy enforce:
  - create denied → `permission_denied`;
  - send to a caller session allowed;
  - send to a non-caller session denied;
  - open mode allows both.
- `CreateSession` takes 25 s: the tool returns at 20 s without `session_id`, `queued: true`. The send follows creation. The auto-reply envelope carries the new session ID.
- `CreateSession` fails transiently twice, then succeeds: three calls, the same `request_id`, one session.
- Background create fails permanently: the caller gets `kind=reply status=undeliverable`, and the fan-out count is released.

`a2a/queue`
- Busy twice (`KAGENT_SEND_NOT_ACCEPTED`, then "resource conflict"), then accepted: three attempts, 3 s apart on the fake clock, the same message ID each time.
- Three messages from two senders to one busy session are delivered in enqueue order, with one attempt in flight at a time. `queue_position` is 1, 2, 3.
- Turn ends (the watch sees `completed`) while items wait: the next item is attempted at once, not after 3 s.
- A turn the proxy did not start (the fake returns busy with no watch): retried every 3 s until accepted.
- Ambiguous `InternalError`, then the retry returns the already-accepted task: exactly one task in the fake, and the item is ACCEPTED.
- `TaskNotFound` with three queued items: all three senders get `undeliverable`, and the queue is removed.
- `InvalidRequest`: that item fails with a notice, and the next item proceeds.
- 25 items: no drop, and a warning at 21.

`a2a/reply`
- A `send` whose callee completes: the caller gets `kind=reply status=completed` with the `taskReply` text and `ReplyTo` = M.
- The callee task ends `failed`, `input-required`, `canceled`: a reply with the matching status and body.
- The callee answers explicitly with `a2a_send` during its turn: that message is `kind=reply`, and no auto-reply follows (exactly one message reaches the caller).
- A ping-pong attempt: A sends to B, B replies explicitly, and A's next turn ends. Nothing goes back to B. Total messages: two.
- An external-entry send: no auto-reply anywhere.
- A watch on a task that never finishes: at 30 min, `status=failed`, and the watch stops.

`a2a/loop-guard`
- A chain A→B→C… stops at `maxDepth` + 1 with `quota_exceeded`, `details.limit = max_depth`.
- Creates under one root stop at `maxFanoutPerRoot`. Sends to existing sessions don't count.
- `enabled: false`: neither limit applies. A hot reload of `maxDepth` takes effect on the next send.
- An auto-reply at the depth limit is still delivered. The caller's next send is refused.

`a2a/relations`
- `IsCallerSession` holds after a delivery from T to C, and after the proxy creates T for C. It is false for an unrelated session, and false after a restart (fresh store).

`a2a/external`
- No `contextId`, non-writer Agent: one session created. The response Message has `contextId` = the session ID.
- With `contextId`: queued behind a busy session. The response has `collab.queued: true`.
- `contextId` of another Agent → `-32001`. A streaming method → `-32004`.
- No `contextId`, writer Agent: handed to channel setup (see [channels.md](channels.md) tests).

`a2a/owner`
- Every controller request carries `OwnerAuth` (fake asserts `X-User-Id` in insecure mode, the bearer in trusted-proxy mode) and never the actor JWT.
- An `Unauthenticated` reply: `unavailable`, and "owner.mode mismatch" in the log.

`a2a/trace` (shared with `telemetry/queue-context` in observability.md)
- The outgoing `SendMessage` has a `traceparent` whose span is `a2a.deliver`, whose parent is `a2a.enqueue`, whose parent is `mcp.tool/a2a_send`.
- The auto-reply's `a2a.enqueue` is a child of the callee's `a2a.deliver`. All of it is one trace ID.

`a2a/envelope`
- The first line matches the documented grammar for all three kinds, with `channel=` and `status=` only where specified. A body starting with `[collab]` is stripped of that line. The metadata `collab.*` matches the line.

End-to-end acceptance for these contracts (real Haiku) is in phase 1 of [test-strategy.md](test-strategy.md).
