# A2A forwarder and per-session queue

Package: `internal/a2a`. It uses `internal/kagent` (controller clients), `internal/identity` (`Directory`, `OwnerAuth`) and `internal/policy` (`Engine`). [channels.md](channels.md) delivers through this package. Names follow [../glossary.md](../glossary.md).

The forwarder moves messages between sessions. It holds four things in memory:
- one inbound queue per target session;
- the provenance records used by the loop guard and the live view;
- the task watcher, which sees when a callee's task ends;
- the automatic-reply logic, which delivers the callee's final output to the caller.

It also serves the external A2A entry. This is a controlled demo: there are no recovery paths. If kagent refuses a message for a reason other than "busy", or the proxy restarts, the demo is broken and `make demo-reset` starts it again.

## Responsibilities

- `a2a_send` (MCP tool): validate the target, check policy and the loop guard, create a session if needed (waiting for it), and enqueue the message. The tool returns once the message is enqueued.
- Deliver queued messages to kagent in order, one at a time per session. A busy rejection means retry about every 3 s. During normal operation no message is dropped.
- Watch every task the proxy started until it ends, then deliver an **automatic reply** into the caller's session (or, for an external caller, record it for the visualizer).
- Keep provenance (parent, root, depth) for the loop guard and the live view.
- Serve the external entry `POST /agents/{namespace}/{name}` (`kagent-collab:8090`), used by agentgateway and, in-process, by the demo controls.
- Make every controller call as the owner (the kagent UI identity) and propagate trace context.
- Report every send, reply, delivery, queue change and turn start or end to `liveview.Sink`, in-process ([ui.md](ui.md)).

It does **not** verify callers ([identity.md](identity.md)), decide access ([policy.md](policy.md)), or own channel instances ([channels.md](channels.md)).

## Platform facts this relies on

| Fact | Source (kagent v1.0.1) |
| --- | --- |
| `CreateSession{agent, request_id (1..128), name (≤200, no leading/trailing space or control chars)}`. It is deduplicated per authenticated creator by `request_id`, and returns after the runtime is created. | `proto/kagent/api/v1/sessions.proto:60-71`; `go/core/internal/service/session/interactions.go` (`resolveSend` → `sessions.Create`) |
| A2A JSON-RPC is served at `POST /agents/{ns}/{name}` on the controller HTTP listener, wrapped in `otelhttp`. Every call must carry the header **`A2A-Version: 1.0`**; without it the controller answers `-32009 VERSION_NOT_SUPPORTED` ("requested 0.3"). | `go/core/internal/a2agateway/http.go:19,35`; `go/core/pkg/app/app.go:451`; phase-0 spike |
| Measured on the laptop: `CreateSession` (gRPC h2c on :8083) takes about **95 ms** from the golden snapshot (31–41 ms on the kagent harness), and `SendMessage` with `returnImmediately` about **0.45 s**, returning the task in `TASK_STATE_SUBMITTED`. | phase-0 spike ([../spikes/README.md](../spikes/README.md)) |
| A send with a `contextId` continues that session. The session ID equals the A2A `contextId`. | `interactions.go` `resolveSend`, `messageSession` |
| **Busy signal (measured):** a send while the session runs a task is rejected **at once** with JSON-RPC error **`-32004` "resource conflict"**, reason `UNSUPPORTED_OPERATION`. It happens **before** dispatch, so a retry is safe. kagent v1.0.1 sends `-32004` with other messages too. "input was not accepted; retry after the session becomes available" (reason `KAGENT_SEND_NOT_ACCEPTED`, `retryAfterMs: 100`) means kagent proved the input was not taken: another dispatch held the session for 10 s, or the call into the runtime failed and the unused dispatch was revoked. It depends on timing, so it is part of the busy signal too (owner, 2026-12-04). "Session cannot accept work during a lifecycle operation" and "Agent has no successful revision" are not: the proxy can't tell a session that will come back from a failed or deleted one by the message, and the second needs the Agent fixed. The busy signal is code `-32004` **with** one of the two messages (`kagent.ErrBusy`). | `go/core/internal/database/session_tasks.go:49-60`; `interactions.go` `reserveDispatch`, `resolveSend`, `ErrSendNotAccepted`; `a2agateway/interactions.go` `finishSend`; phase-0 spike |
| A retry with the **same message ID** is safe: an already-accepted message returns the existing task and is not run twice. | `session_tasks.go:39-47`; `interactions.go` `PrepareSend` |
| `configuration.returnImmediately` makes the gateway return the task without waiting for the turn. | `go/core/internal/a2agateway/interactions.go:73` |
| `GetTask` reads the task from the store. It does **not** wake or dial the actor, so polling is cheap. Measured: the state goes `TASK_STATE_SUBMITTED` → a terminal state. On a completed kagent-harness task **`status.message` is empty**, and the answer is in `artifacts[]`: a text-only turn gives **1 artifact of 1 text part**; a turn that ran one tool gave **3 artifacts**: [text + `data` (tool call)], [`data` (tool result)], [text]. | `interactions.go:86-100` (`GetTask` → `store.GetSessionTask`); phase-0 spike ([../spikes/README.md](../spikes/README.md)) |
| The callee's output is in the task's `status.message.parts[]` and `artifacts[].parts[]`. kagent's own MCP `taskReply` reads the status message first, then every artifact, and concatenates the text into one string; the proxy reads the parts in the same order but does not join them (see [How replies work](#how-replies-work)). A completed kagent-harness task has only artifacts; a failed one usually only a status message. | `go/core/internal/mcp/server.go:274-293` (`taskReply`); phase-0 spike |
| **One artifact per runtime event.** The kagent harness executor writes each ADK event as its own artifact (`adka2a.OutputArtifactPerEvent`), so text before a tool call, the tool call and the tool result are separate artifacts. Tool calls and results are `data` parts in kagent's `function_call` / `function_response` shape. Text parts are whole, with `stream` true or false; we set `stream: false` so the task store is written once per turn, not once per chunk (kagent #3328). (The Claude harness, not used, splits every reply into dozens of text parts, and that can't be turned off: spike row "Why replies arrive fragmented".) | `go/adk/pkg/a2a/executor.go:120`; `go/adk/pkg/a2a/consts.go:12`, `converter.go:74-102`; phase-0 spikes ([../spikes/README.md](../spikes/README.md)) |
| The task has ended when it is terminal (`completed`, `failed`, `canceled`, `rejected`) or `input-required` / `auth-required` (kagent quiesces the session). The kagent harness's built-in `ask_user` would end a turn in `input-required` with a question nobody answers, so it is disabled cluster-wide (`config.runtimeDefaults.builtinTools.disableAskUser: true`, [../deployment-spec.md](../deployment-spec.md) §2.3). | `a2agateway/interactions.go:323-329`; `docs/architecture/human-in-the-loop.md` |

## How replies work

**Decision: automatic replies, the natural A2A semantics.** A receiver never calls `a2a_send` to answer. Its turn output is the reply.

1. Every send the proxy makes sets `configuration.returnImmediately: true` and the header `A2A-Version: 1.0`. The response is the `Task`, in `TASK_STATE_SUBMITTED` (about 0.45 s, measured).
2. The **task watcher** calls A2A `GetTask{id, historyLength: 1}` as the owner every `a2a.watch.pollInterval` (2 s), until the task has ended. This reads kagent's store only and never wakes the callee.
3. When the task has ended, the proxy builds the reply's parts: its own caller envelope part first, then the task's result parts **verbatim** (`kagent.ResultParts`, in the order of core's `taskReply`): the parts of `status.message` (`ROLE_AGENT`), if any, then every part of every artifact, in order, with the same content, and no concatenation, trimming or other change. On the kagent harness a completed task has an empty `status.message`, so the reply is its artifact parts. If there are no parts at all, the reply carries only the envelope part. The client keeps each `data` part's content as the JSON it received (`json.RawMessage`), so a tool call's numbers and keys go out unchanged. "Every part" includes non-text parts: on both harnesses a turn that used a tool returns tool-call and tool-result `data` parts (measured in phase 0). They are forwarded verbatim and **unsanitized**, even when they contain claim URLs or KV values (owner decision, 2026-11-29), with one change of part type on delivery (see [Reply delivery form](#reply-delivery-form)).
4. It enqueues the reply into the **caller's** session queue as `kind=reply`, with `in_reply_to` = the `message_id` of the message the task answered. If the caller is busy, the reply waits in its queue like any other message.

Rules:
- **The proxy never alters the callee's output** (owner rule, confirmed 2026-11-29: never alter results from LLM calls). The envelope part in front is the only addition. A reply of N parts is delivered as N+1 parts: the envelope, then the N with the same content, in the same order. The only exception is the part type of `data` parts on delivery ([Reply delivery form](#reply-delivery-form)).
- Only `kind=send` and `kind=channel` messages earn a reply. A reply never earns a reply, so conversations can't bounce back and forth.
- A channel delivery's reply goes to the writer session, with `in_reply_to` = the publish's `message_id` ([channels.md](channels.md)).
- If the caller is **external** (a demo control or an agentgateway client), there is no caller session. The reply is recorded in the proxy and reported to the live view, and that is what the visualizer shows. In scenario A, the PR review in the reviews box is `pr-reviewer`'s automatic reply.
- A caller that sent to several agents matches each reply by `in_reply_to`. `a2a_send` returns the `message_id` it will see there.
- A specialist that doesn't handle a message replies "not processing this message". It is delivered like any reply, and the responder's prompt ignores it. The proxy has no special case for it ([agents-and-harness.md](agents-and-harness.md)).

### Reply delivery form

Owner decision 2026-12-05 (beads `kc-dtf.20`, `kc-dtf.22`). The caller's kagent runtime turns a `data` part that carries kagent's part-type metadata (`kagent.dev/a2a/part-type`, v1.0.1 `go/api/a2a/metadata.go` `PartTypeMetadataKey`) into a GenAI `FunctionCall` or `FunctionResponse` in the caller's own user message (`go/adk/pkg/a2a/converter.go` `a2aPartConverter`, `convertDataPartToGenAI`), and drops a `data` part without it. A callee's tool-call and tool-result parts delivered as they are would make the caller's turn fail with "no function call event found for function responses ids" (seen on every `echo-relay` reply turn by T8). So when the proxy delivers a `kind=reply` message into the caller's session (`Outgoing`):

- each `data` part goes out as a `text` part whose text is the part's `data` JSON **exactly as kagent returned it**: the bytes of the part's `data` value in the `GetTask` response, which the kagent client keeps as `json.RawMessage`. For a kagent tool call that is `{"id":…,"name":…,"args":{…}}`, for a tool result `{"id":…,"name":…,"response":{…}}`, so the caller's model can tell a call from a result by the text alone;
- the part keeps its metadata (kagent's part-type key, `function_call` or `function_response`), media type and filename. Only the A2A part type changes, from `data` to `text`; the runtime reads a text part as text whatever its metadata;
- text parts, file parts and the envelope part go out unchanged.

This applies to delivery only. The proxy's own record of the reply (`MessageRecord.Parts`, `GET /ui/api/messages/{id}`), an external caller's recorded reply and `OnExternalReply`, and the live view keep the original `data` parts. An external-entry send's `data` parts are forwarded as `data` parts, unchanged.

### Reply parts and display

Consumers that need one string, for display or for assertions (the visualizer, tests), may join the text parts locally, in order and with no separator. That string is for display only: it never replaces or changes the message the proxy stored or delivered. [ui.md](ui.md) and [test-strategy.md](test-strategy.md) refer to this section.

Push notifications are not used: `kagent install` can't set `push.allowHttp` and `push.allowPrivateNetworks`, which the proxy's cluster-internal URL would need. Push is the right core path; the spec lists inbound queues among the core changes.

## Contracts

### `a2a_send` (MCP tool)

Input:

| Field | Type | Rules |
| --- | --- | --- |
| `agent` | string | Required. `ns/name`, or a bare `name` meaning the caller's namespace. |
| `session_id` | string | Optional. A canonical UUID. If present, it continues that session. |
| `message` | string | Required, non-empty, at most 64 KiB UTF-8 |

Result: `{message_id, session_id, created, queued, queue_position?}`.

| Field | Meaning |
| --- | --- |
| `message_id` | The UUIDv4 the proxy picked. It is the A2A message ID on every attempt, and the `in_reply_to` of the reply. |
| `session_id` | The target session, always present |
| `created` | A new session was created for this send |
| `queued` | Other items, or a delivery in flight, are ahead of this message |
| `queue_position` | 1-based position when `queued` |

`a2a_send` never waits for delivery or for the callee's turn. The reply arrives later as a new message, which wakes the caller.

Step order. Any failure stops the call and nothing is sent.
1. Authenticate the caller → `Principal` C ([identity.md](identity.md)).
2. Validate the arguments (`invalid_argument`, `too_large`).
3. Resolve the target Agent from the proxy's informer. Unknown → `not_found`.
4. If `session_id` is given: `Directory.LookupSession(agent, session_id)`. Not found, or belonging to another Agent → `not_found`. One code on purpose, so session IDs of other Agents can't be probed.
5. Policy: `send` on the target Agent, the same check with or without `session_id`. Denied → `permission_denied` ([policy.md](policy.md)).
6. Loop guard (see [Loop guard](#loop-guard)): the depth check → `quota_exceeded`.
7. Without `session_id`:
   1. Reserve the fan-out under the root (`LoopGuard.ReserveFanout`) → `quota_exceeded`.
   2. `CreateSession{agent, request_id = message_id, name}` (see [Session names](#session-names)). It normally returns in about 95 ms (measured); the call waits up to `a2a.createTimeout` (20 s, inside the 25 s MCP call budget). Timeout or error → `unavailable`, or `not_found` / `failed_precondition` if the Agent is gone or not ready. The fan-out reservation is released.
   3. Record provenance: the caller's own record first if the proxy has never seen it (below), then the callee's (role `callee`, parent the caller, the caller's root, the caller's depth + 1).
   4. Enqueue.

   With `session_id`: record the caller (and the target session, if the proxy first sees it), then enqueue.
8. Return.

The **create order** is fixed by the owner decisions: `CreateSession`, then provenance (parent, root, depth), then the first `SendMessage`. Provenance is written before the message is enqueued, so the callee's first turn always finds its own record.

A caller session the proxy has never seen (a human chatting with it in the kagent UI) gets its own provenance record before its message is enqueued: a root at depth 0, not created by the proxy. The automatic reply then lands on a session the live view knows.

`Forwarder.Send(ctx, principal, SendRequest)` in `send.go` runs these steps; ctx carries the `mcp.tool/a2a_send` span, which gets `collab.message_id`, `collab.target_agent` and `collab.target_session_id` (and `collab.decision`, `collab.mode` from the policy check), and `a2a.enqueue` is its child. Its errors carry their proxy code (`SendError`, or `QuotaError` for the loop guard), which the MCP layer turns into the error object.

### External entry `POST /agents/{namespace}/{name}` (proxy, port 8090)

The same JSON-RPC body the controller accepts at the same path. Only the A2A `SendMessage` method is supported. agentgateway's HTTPRoute `collab-writers` sends writer-Agent traffic here by path, with no rewrite ([deployment-spec.md](../deployment-spec.md)). The demo controls call the same handler in-process ([ui.md](ui.md)), so every button press passes through the forwarder.

| Request | What the proxy does |
| --- | --- |
| No `contextId`, and the Agent is the writer of a Ready `Channel` | Channel setup in [channels.md](channels.md). Returns the writer session ID. |
| No `contextId`, any other Agent | `CreateSession` (wait up to `a2a.createTimeout`), then provenance (root, depth 0, no parent), then enqueue. Returns the new session ID. |
| `contextId` present | `LookupSession(agent, contextId)`, then enqueue into that session's queue, which queues if busy. |
| `SendStreamingMessage`, `GetTask` or any other method | JSON-RPC error `-32004 UnsupportedOperation`, "use the controller at /agents on kagent-controller:8083" |

- The response is an A2A **Message** (`role: agent`), never a Task. Fields: `contextId` = the session ID; one text part `accepted` (sent at once) or `queued` (waiting behind a delivery or turn in progress); metadata `collab.message_id`, `collab.queued`, `collab.queue_position` (0 when sent at once, else the 1-based place in the queue, as `Enqueue` returns it), `collab.channel_instance_id` (setup only). There is no `taskId`: the message may still wait in the queue, so its task may not exist yet. The task shows up later in the proxy's records (the `turn` event and `GET /ui/api/snapshot` turns, matched by `messageId`).
- **Request body.** A request of exactly one plain text part (text only, with no filename, media type or metadata) becomes the message body: the caller envelope line, a blank line, then that text, as one text part. Any other shape (several parts, a data or file part, a text part with metadata) is forwarded with its parts unchanged after the proxy's own envelope part, which is then a text part of its own, as on a reply; `data` parts keep the JSON the request carried. Nothing in the request is joined, trimmed or dropped. The request's own `messageId` and message metadata are not forwarded: the proxy picks the `message_id`, and the outgoing metadata is the envelope's.
- **In-process call.** The demo controls call `Entry.Submit(ctx, SubmitRequest{Namespace, Agent, SessionID, Name, Body | Parts})`, which the HTTP handler calls too, so a button press runs the same code. `Name` is the readable name of a created session (empty is `<agent>-<short_id>`; the demo controls pass `pr-<repo>-<first 8 of the actionId>`, because the session UUID doesn't exist before `CreateSession`). It returns `SubmitResult{SessionID, MessageID, Created, Queued, Position, TraceID}` (the trace of the span in `ctx`, the `demo.action/*` span for a button) once the message is enqueued, or an `*EntryError` whose `Code` is the proxy error code. The HTTP handler's SERVER span stays the root of an agentgateway request's proxy spans, and its trace goes to the live view's recent traces, as in phase 0 (foundations).
- History: phase 0 (foundations) built a minimal form (plans/phase-0.md T10) that sent straight to kagent with no queue, passed a busy session's `-32004` back to the caller and answered with the `taskId` kagent created. Phase 1 (A2A) replaced it with the form above.
- The caller keeps the `contextId` and sends later requests with it.
- The external caller has no session, so the automatic reply stays in the proxy: it is recorded against the `message_id` (the send's `MessageRecord.ReplyID` names the reply's own record) and reported to the live view as its text and a delivered `reply` edge to the visualizer. Nothing is sent to any session. `Forwarder.OnExternalReply` hands each such reply (`ExternalReply`: the reply `Message` with the callee's parts verbatim, the task state, the trace ID) to the demo controls, which turn `pr-reviewer`'s replies into reviews ([ui.md](ui.md)). The visualizer shows it (the review box, or the "reply to alert sender" row).
- No policy check runs. The external caller is the UI user, not a session principal ([policy.md](policy.md)).
- The sender is recorded as `agent=external session=-`.

**Routing** (front door, owner decisions):
- agentgateway routes writer-Agent traffic to the proxy **by path** (`/agents/kagent/<writer>`). That is the plan, not a fallback: agentgateway route matches are path, method, headers and query only, and its CEL `request.body` exists only for policies and transformations, so it can't route on whether the A2A message names a session (phase-0 spike).
- Session requests take the `contextId` row above, so a busy session queues instead of being rejected.
- A turn the proxy did not start (a human in the kagent UI chat) is not seen by the forwarder. The forwarder only sees the session as busy, through the busy signal (`-32004` "resource conflict"), and the 3 s retry covers it.

### Internal enqueue (used by channels and by the external entry)

```go
type Message struct {
    ID          uuid.UUID     // A2A message ID, stable across retries; the message_id for send and reply
    Kind        Kind          // send | reply | channel
    From        Endpoint      // sender Agent and session; External for the entry
    To          Endpoint      // target Agent and session
    Body        string        // send, channel: text after the envelope line
    Parts       []*a2a.Part   // kind=reply: the callee's parts; an external-entry send that is not one plain text part: the request's parts (Body empty). Verbatim, after the envelope part; a reply delivers its data parts as text (Reply delivery form)
    InReplyTo   uuid.UUID     // kind=reply: the message this answers (the publish ID for channel replies)
    TaskID      string        // kind=reply: the callee's task
    ReplyTo     Endpoint      // where the reply goes: the sender, or the channel writer; none on a reply
    Channel     *ChannelRef   // kind=channel: Channel ns/name, instance ID and the publish's message_id
    Hop         int           // see Loop guard
    Root        string        // root session ID
    TraceParent trace.SpanContext // the a2a.enqueue span context
}
func (f *Forwarder) Enqueue(ctx context.Context, m Message) (position int, err error)
```

`Enqueue` checks `Message.Validate`, starts `a2a.enqueue` and stores its span context in `TraceParent`, records the message and its `queued` edge, and returns the position (see [Per-session inbound queue](#per-session-inbound-queue)). The caller records the target session's provenance first. Every attempt sends `Outgoing(m)`; the queue is in `queue.go` and `deliver.go`, the forwarder in `forwarder.go`.

Built in phase 1 (A2A) in `internal/a2a`: `message.go` (`Message`, `Endpoint`, `External`, `ChannelRef`, `Message.Validate`, `Message.MessageID`, `NewReply`), `envelope.go` (`Envelope`, `EnvelopeMetadata`, `Outgoing`, the A2A message every attempt sends, with a reply's data parts as text by `DeliveredPart`; `RecordedParts`, the parts the record keeps), `provenance.go` and `loopguard.go`. A channel delivery has its own `ID`, and its `message_id` (the envelope's `message=`, its reply's `in_reply_to`) is `Channel.PublishID` ([channels.md](channels.md)). `NewReply` builds the automatic reply to a `send` or `channel` message from the callee's `kagent.ResultParts`, keeping the parts as they are; for an external-entry send its `To` is `External`, and the reply is recorded instead of enqueued. The task watcher (`watcher.go`) calls it at the end of every turn the forwarder started (`reply.go`): a session caller gets the reply through `Enqueue`, inside the callee's `a2a.watch`; an external caller's reply is recorded and handed to the `Forwarder.OnExternalReply` hooks. The forwarder is also `mcp.TurnContexts` (`Forwarder.RunningTurn`), and `metrics.go` holds `collab.queue.depth` and `collab.a2a.deliveries`.

The forwarder keeps every message it has handled (body included) in memory, newest 2,000. That record is the only source of message text for the visualizer ([ui.md](ui.md)).

## Caller envelope

The proxy prefixes every message it delivers with one line. On `send` and `channel`, the first text part is that line, then a blank line, then the body:

```
[collab] from agent=<ns>/<name> session=<uuid> kind=<send|reply|channel> message=<message_id>[ channel=<ns>/<name>][ in_reply_to=<message_id> task=<task_id>]

<body>
```

- `agent` and `session` name the sender. On a reply, that is the callee. For the external entry they are `agent=external session=-`.
- `message=` is this message's `message_id`.
- `channel=` appears only on `kind=channel`. The body is then the payload as compact JSON on one line.
- `in_reply_to=` and `task=` appear only on `kind=reply`.
- On a `reply`, and on an external-entry `send` whose request was not exactly one plain text part ([External entry](#external-entry-post-agentsnamespacename-proxy-port-8090)), the envelope line is a text part of its own, followed by the callee's or the request's parts, unchanged ([How replies work](#how-replies-work)), except that a reply delivers its `data` parts as `text` parts ([Reply delivery form](#reply-delivery-form)).
- The envelope is plain text in the A2A message's first text part. The same fields also go in the A2A message `metadata`, with the line's values, for the optional kagent UI extension: `collab.agent` (agent=), `collab.session_id` (session=), `collab.message_kind` (kind=), `collab.message_id` (message=), `collab.channel` (channel=), `collab.in_reply_to` (in_reply_to=) and `collab.task_id` (task=).
- The proxy never alters model-written content. A `send` or `channel` body, and every reply part, is forwarded exactly as written, even if it already starts with a `[collab]` line. The proxy only adds its own envelope part in front. Spoofed envelope lines are a known, accepted gap (not a secure demo).

## Message kinds

| Kind | Produced by | Earns an automatic reply? |
| --- | --- | --- |
| `send` | `a2a_send`; the external entry | yes |
| `reply` | the task watcher, when a callee's task ends | never |
| `channel` | `channel_publish` fan-out | yes, to the writer session |

## Per-session inbound queue

One FIFO per target session ID, created on first use. Items from all senders share it (sends, replies, channel deliveries), and the session never sees it.

- **Ordering.** Strict FIFO per target session. Only one item is in flight per session. There is no ordering across sessions.
- **No cap.** Items are never dropped for depth or age. Above `a2a.queue.warnDepth` (20) the forwarder logs a warning (`collab.queue.deep`, at WARN) and the live view gets a `warning` with the same code naming the session. It warns once each time the queue grows past the limit.
- **Visible state.** Each change of a session's count or retrying flag is reported to the live view (`Session.queueDepth`, `Session.retrying`) and logged as `collab.queue.changed` ([observability.md](observability.md)). The count is every held message, the head being delivered or retried included. Every message also gets an `edge`, upserted from `queued` (with `attempts` rising on each busy refusal) to `delivered` or `failed`.
- **Position.** `Enqueue` returns 0 when the message goes out at once (nothing held and no turn running), else its 1-based place among the messages waiting behind the delivery or turn in progress. That is `queue_position`, and `queued` is position > 0.
- **Turn end.** The task watcher calls `Forwarder.TurnEnded(session, deliverSpanContext)` when the task an accepted delivery started has ended. It clears the running turn and, in `WAIT_TURN`, sends the next item at once. A stale turn (another delivery's span context) changes nothing.
- **Timers.** The retry timer and the watcher's poll run on the forwarder's `Clock` (a fake in tests); the per-attempt `a2a.sendTimeout` is a context deadline in real time.

### Queue state machine (per target session)

States: `IDLE`, `DELIVERING`, `WAIT_RETRY`, `WAIT_TURN`.

| From | Event | To | Action |
| --- | --- | --- | --- |
| IDLE | item enqueued | DELIVERING | start `a2a.deliver`, attempt 1 |
| DELIVERING | accepted (Task returned) | WAIT_TURN | Pop the head. Start the task watch. Record the running turn (message, root, hop, deliver span). |
| DELIVERING | busy: JSON-RPC error `-32004` "resource conflict" or "input was not accepted; …" (the busy signal, the only retry signal) | WAIT_RETRY | Span event `a2a.attempt busy`. Timer `a2a.queue.retryInterval` (3 s), measured from the end of the attempt. |
| DELIVERING | any other error (including `-32004` with any other message, and `-32009`, a missing `A2A-Version` header) or attempt timeout (`a2a.sendTimeout`, 15 s) | IDLE or DELIVERING | The item is a **failed message**: log `collab.message.failed` with the error (`error.code` `failed_precondition` for a JSON-RPC refusal, `unavailable` for a timeout or an HTTP or transport failure), end `a2a.deliver` with the error, report a failed edge, no reply. Continue with the next item. The demo is broken at this point. |
| WAIT_RETRY | timer fires | DELIVERING | next attempt on the same head, same message ID |
| WAIT_TURN | task ended, queue non-empty | DELIVERING | attempt the next item at once |
| WAIT_TURN | task ended, queue empty | IDLE | clear the running turn |
| WAIT_TURN | item enqueued | WAIT_TURN | wait for the task to end |

- Turns the proxy did not start (a kagent UI chat) have no watch. They show up only as busy rejections, and the 3 s retry covers them.
- The busy rejection comes back at once (measured), so the retry interval is the whole wait.

### Item states

`QUEUED` → `DELIVERING` → `ACCEPTED` → `DONE` (task ended, reply enqueued or, for a reply, nothing). `DELIVERING` can go to `FAILED` (logged; no notice).

## Provenance records

In memory, keyed by session ID. Created for sessions the proxy creates, for sessions it first sees as a delivery target, and for an `a2a_send` caller it has never seen (a root).

```go
type SessionRecord struct {
    SessionID, Agent      string // Agent as ns/name
    Name                  string // readable name (see Session names)
    CreatedByProxy        bool
    Parent                string // caller session ID; "" for the external entry or unknown
    Root                  string // root session ID (itself for a root)
    Depth                 int    // Parent's depth + 1; 0 for a root
    Role                  string // callee | external | writer | listener
    ChannelInstance       string // for writer and listener roles
    CreatedAt             time.Time
}
type RootRecord struct { Root string; SessionsCreated int } // the root itself is not counted
```

`Provenance.Record` writes a record (once per session) and reports it to the live view through `liveview.Sink` ([ui.md](ui.md)); a proxy-created session is also logged as `collab.session.created`. The forwarder's `Records` also keep each session's running turn (`Turn`: the message that started it, its root and hop, and its `a2a.deliver` span context), which the loop guard and `mcp.TurnContexts` read.

## Loop guard

It exists only to cap spend. All values come from config, read once when the proxy starts; a change is an edit of `deploy/manifests/collab/config/config.yaml` plus `make demo-up`, which rewrites the ConfigMap and so restarts the proxy (plans/phase-1.md, owner decision 2). There is no hot reload. The kind cluster runs `maxDepth: 4` and `maxFanoutPerRoot: 8` as its only config, because the demo and the e2e tests share it ([deployment-spec.md](../deployment-spec.md) §2.8).

| Key | Default | Meaning |
| --- | --- | --- |
| `a2a.loopGuard.enabled` | `true` | the single off switch |
| `a2a.loopGuard.maxDepth` | 8 | maximum hop of a message chain |
| `a2a.loopGuard.maxFanoutPerRoot` | 64 | maximum sessions the proxy creates under one root (callees plus channel listeners) |

- **Hop.**
  - A message sent during session C's turn has hop = (hop of the message that started C's running turn) + 1.
  - If C has no running turn tracked by the proxy (a UI chat), the base is 0 and C becomes the root.
  - External-entry messages have hop 0. Their target session is the root.
  - Replies are not checked, so a reply is always delivered. They carry the hop of the message they answer.
- **Root** is inherited the same way.
- **Fan-out** counts at `CreateSession` time (`LoopGuard.ReserveFanout`, before the create; channel setup reserves all its sessions at once). A failed create releases its count. With `enabled: false` the count still runs, but nothing is refused.
- **Refusal.** `quota_exceeded` with `details: {limit: "max_depth" | "max_fanout_per_root", value, root_id}`. The live view shows it as a refused edge (`status: refused` with `loopGuard: {limit, value, max, rootId}`, [ui.md](ui.md)): nothing is created, enqueued or sent. There are no hourly or global caps.

## Session names

`CreateSession.name` makes proxy-created sessions readable in the kagent sidebar:
- callee: `collab: <caller-agent> → <agent> <first 8 chars of message_id>`, with Agent names without their namespace (`collab: echo-a → echo-b 1a2b3c4d`);
- external: `<agent>-<first 8 chars of message_id>`, as built in phase 0 (foundations) (message IDs are random UUIDv4, so the first 8 are fine here; this is not the session's `short_id`); the demo controls pass their own readable name (`pr-<repo>-<first 8 of the actionId>` for PR sessions, [ui.md](ui.md));
- channels: see [channels.md](channels.md).

Names are not unique in kagent and never used as keys.

## Owner identity on calls

Every controller call (`CreateSession`, `ListSessions`, A2A `SendMessage`, `GetTask`) goes through `identity.OwnerAuth`, which adds the trusted-proxy bearer. The A2A client also adds `A2A-Version: 1.0` to every A2A call. So every proxy-created session's creator is the same identity the kagent UI uses (`sub: admin@kagent.dev` in the shared trusted-proxy JWT; there is no insecure mode), and these sessions show in the UI and can be opened from it. The actor's own JWT is never forwarded on these calls ([identity.md](identity.md)).

## Trace-context propagation

Span names and attributes follow [observability.md](observability.md). Traces are for debugging in Grafana; the visualizer does not animate from them.
- `a2a.enqueue` (PRODUCER) is a child of the `mcp.tool/a2a_send` span, the `channel.publish` span, the `channel.setup` span, the `demo.action/*` span, or, for a reply, the callee's `a2a.watch`. The queue item stores its `SpanContext`.
- `a2a.deliver` (CONSUMER) is a child of that stored context. It carries `a2a.attempt` events and a `session_previous` link, and ends on acceptance.
- `a2a.watch` (INTERNAL) is a child of `a2a.deliver`. It ends when the task ends and emits `collab.turn.ended`.
- Each `SendMessage` injects W3C `traceparent` from `a2a.deliver`. The controller's `otelhttp` handler continues the trace into the runtime's `a2a.request`, the parent of the ADK's `invoke_agent <agent_underscored>` (measured in phase 0).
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
| `CreateSession`: Agent gone or not ready | `not_found` / `failed_precondition` | — |
| `CreateSession`: unavailable, or no answer within `a2a.createTimeout` | `unavailable` | — |
| `SendMessage`: `-32004` "resource conflict" or "input was not accepted; …" (busy) | — | retry every 3 s |
| `SendMessage`: any other error (any other `-32004` message included) or timeout | — | failed message: logged, failed edge, no reply |
| `GetTask` error during a watch | — | keep polling; the watch has no age limit |

External entry: `invalid_argument` → `-32602`, `not_found` → `-32001`, `failed_precondition`, `unavailable` and `internal` → `-32603`, all with `data.collab_code`; a method other than `SendMessage` → `-32004` with `invalid_argument`. A busy session is never an error: the message queues. HTTP status is always 200, as JSON-RPC requires.

Everything here is in memory. A proxy restart loses queues, watches, provenance and recorded replies; `make demo-reset` starts again.

## Config keys

`a2a.loopGuard.enabled`, `a2a.loopGuard.maxDepth`, `a2a.loopGuard.maxFanoutPerRoot`, `a2a.queue.retryInterval` (3s), `a2a.queue.warnDepth` (20), `a2a.sendTimeout` (15s), `a2a.createTimeout` (20s), `a2a.watch.pollInterval` (2s).

## Integration tests

Run against a **fake controller**: an `httptest` A2A JSON-RPC server at `/agents/{ns}/{name}` plus an in-process gRPC `SessionService`. Each test scripts its responses (busy, accepted, task states, final output, errors) and records requests, headers and timing. Use a fake clock for retry and poll timers, the real policy engine with fixture annotations, an in-memory span recorder, and a recording `liveview.Sink`. Each bullet is one `contract:` test.

`a2a/send`
- New session, happy path. `CreateSession` happens before provenance, which happens before `SendMessage` (assert the call order and that provenance exists when `SendMessage` arrives). The result has `created: true` and a `session_id`. The `request_id` equals `message_id`, and `returnImmediately` is true.
- Existing session of that Agent: enqueue, no `CreateSession`.
- `session_id` of another Agent, and an unknown `session_id`: both `not_found`. No controller send.
- Bare `name` resolves to the caller's namespace. Bad UUID, empty message, 64 KiB + 1: `invalid_argument` / `too_large`.
- `CreateSession` slower than `a2a.createTimeout`: the tool returns `unavailable`, nothing is enqueued, and the fan-out count is released.
- Policy enforce: a caller listed in the target's annotation may send with and without `session_id`; an unlisted caller gets `permission_denied` for both; open mode allows both.

`a2a/queue`
- Busy twice (`-32004` "resource conflict", `UNSUPPORTED_OPERATION`), then accepted: three attempts, 3 s apart on the fake clock, the same message ID each time.
- Every A2A request the fake receives carries `A2A-Version: 1.0`; the fake answers `-32009` without it, as the real controller does.
- Three messages from two senders to one busy session are delivered in enqueue order, one attempt in flight at a time. `queue_position` is 1, 2, 3.
- The task ends (watch sees `completed`) while items wait: the next item is attempted at once, not after 3 s.
- A turn the proxy did not start (the fake returns busy with no watch): retried every 3 s until accepted.
- A non-busy refusal (`InvalidParams`): that item is a failed message (`collab.message.failed`, failed edge to the sink, no reply), and the next item proceeds.
- 25 items: no drop, and a warning at 21.

`a2a/reply`
- A `send` whose callee completes (the fake goes `TASK_STATE_SUBMITTED` → `TASK_STATE_COMPLETED` with an empty `status.message`): the caller gets one `kind=reply` whose parts are the envelope part followed by the fake's artifact parts, in the same order and number (none joined, trimmed or filtered): text parts byte for byte, each `data` part as a `text` part whose text is the `data` JSON byte for byte, with the same metadata ([Reply delivery form](#reply-delivery-form)); `in_reply_to` = the send's `message_id`, and `task=` the task ID. The proxy's record of the reply holds the fake's parts byte for byte, `data` parts still `data`, and the visualizer's text is the text parts only. Run it for three artifact shapes, because the verbatim rule must hold for any shape:
  - one artifact of one text part (a kagent-harness text-only turn);
  - three artifacts in the kagent-harness tool-call shape: [text + `data` `function_call`], [`data` `function_response`], [text];
  - one artifact whose answer is split across several text parts (the Claude-harness shape).
- A completed task with no artifact parts and a `ROLE_AGENT` `status.message`: the reply carries the `status.message` parts, verbatim, after the envelope part.
- A caller that sends to three Agents gets three replies, each with the right `in_reply_to`.
- The callee ends `failed`: the reply carries whatever parts the task has, verbatim, or only the envelope part.
- A reply never earns a reply: after the caller's reply-triggered turn ends, nothing goes back to the callee. Total messages: two.
- The caller is busy when the reply is ready: the reply waits in the caller's queue and is delivered after its turn.
- An external-entry send: the reply is recorded in the proxy and reported to the sink against the `message_id`, with the task's `data` parts as `data` parts; nothing is sent to any session.

`a2a/loop-guard`
- A chain A→B→C… stops at `maxDepth` + 1 with `quota_exceeded`, `details.limit = max_depth`.
- Creates under one root stop at `maxFanoutPerRoot`. Sends to existing sessions don't count.
- `enabled: false`: neither limit applies.
- A reply at the depth limit is still delivered.

`a2a/external`
- No `contextId`, non-writer Agent: one session created. The response Message has `contextId` = the session ID.
- With `contextId`: queued behind a busy session. The response has `collab.queued: true`.
- `contextId` of another Agent → `-32001`. A streaming method → `-32004`.
- A session busy with a turn the proxy did not start (kagent answers busy): the response is `accepted`, and the queue retries until kagent accepts.
- A request of one plain text part becomes the body; any other shape is forwarded part for part, byte for byte, after the envelope part.
- An external send earns a recorded automatic reply (envelope part, then the task's parts verbatim), handed to `OnExternalReply`; nothing is sent to any session.
- `Entry.Submit` in-process: the caller's readable name on `CreateSession`, the result's trace is the span in `ctx`, a second submit to the running session is queued.
- No `contextId`, writer Agent: handed to channel setup (see [channels.md](channels.md) tests).

`a2a/owner`
- Every controller request carries `OwnerAuth` (the fake asserts the trusted-proxy bearer) and never the actor JWT.

`a2a/trace` (shared with `telemetry/queue-context` in observability.md)
- The outgoing `SendMessage` has a `traceparent` whose span is `a2a.deliver`, whose parent is `a2a.enqueue`, whose parent is `mcp.tool/a2a_send`.
- The reply's `a2a.enqueue` is a child of the callee's `a2a.watch`. All of it is one trace ID.

`a2a/envelope`
- The first line matches the documented grammar for all three kinds, with `channel=`, `in_reply_to=` and `task=` only where specified. A `send` body or reply part that starts with `[collab]` is forwarded unchanged, after the proxy's own envelope part. A reply's `data` part goes out as a `text` part holding its `data` JSON byte for byte (spaces and number forms too) with its metadata, while the callee's part and the recorded parts stay `data`; an external-entry send's `data` part goes out as a `data` part. The metadata `collab.*` matches the line.

End-to-end acceptance for these contracts (real Haiku) is in phase 1 (A2A) of [test-strategy.md](test-strategy.md).
