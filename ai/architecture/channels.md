# Channels

Package: `internal/channels`. It uses `internal/a2a` (create, enqueue, provenance), `internal/policy` and the `Channel` informer from `internal/reconciler`. Names follow [../glossary.md](../glossary.md). Channels arrive in phase 3 (channels).

A channel is **pure pub-sub with NATS-core semantics**:
- every listener session of an instance gets every message published while it exists;
- there are no cursors, retention, acknowledgements, replay or `channel_read`;
- a busy listener is not "missing": its per-session queue in [a2a.md](a2a.md) holds the message until its turn ends.

Listeners know nothing about channels. They receive ordinary A2A messages with an envelope, and their system prompts say how to act on them. A listener's turn output is automatically replied to the writer session ([a2a.md](a2a.md#how-replies-work)).

## Object model

| Thing | Where it lives | Notes |
| --- | --- | --- |
| `Channel` CRD (`collab.kagent.dev/v1alpha1`) | Kubernetes, static | `spec.description`, `spec.writer {name}`, `spec.listeners [{name}]` (1..16, unique). Same-namespace references only. Status: `Ready`, `ResolvedRefs`, `observedGeneration` ([crds.md](crds.md)). |
| **Channel instance** | proxy memory only | created by writer-driven setup; one writer session plus one session per listener. Not a Kubernetes object, so it is not in CRD status. The live view shows it. |

```go
type Instance struct {
    ID          uuid.UUID
    Channel     types.NamespacedName
    Generation  int64              // Channel generation at setup
    Writer      string             // writer session ID (the key for channel_publish)
    Listeners   []ListenerSession  // in spec.listeners order
    State       State              // SETTING_UP | ACTIVE | FAILED
    CreatedAt   time.Time
}
type ListenerSession struct { Agent string; SessionID string }
```

Indexes: instance by ID, and instance by writer session ID.

**One writer per channel, and one channel per writer Agent.** The CRD fixes the first. The second is a rule here: if more than one `Channel` in a namespace names the same writer Agent, the reconciler sets `Ready=False`/`WriterConflict` on them ([crds.md](crds.md)) and setup fails with `failed_precondition` "writer has more than one Channel".

## Writer-driven setup

**Trigger.** The external entry `POST /agents/{ns}/{name}` ([a2a.md](a2a.md#external-entry-post-agentsnamespacename-proxy-port-8090)) receives `SendMessage` with no `contextId`, for an Agent that is `spec.writer` of a Ready `Channel` in that namespace.

**Contract.**
- Input: the A2A message (its text is the request for the writer).
- Output: an A2A Message with `contextId` = the writer session ID and metadata `collab.channel_instance_id`, `collab.message_id`, `collab.queued`.
- Or a JSON-RPC error (see Errors).
- The call returns once the instance is ACTIVE and the request is enqueued for the writer. It does not wait for the writer's turn.

### Setup state machine (one instance)

Setup is all or nothing.

| From | Event | To | Action |
| --- | --- | --- | --- |
| START | the request is accepted | CREATING_LISTENERS | Snapshot `spec.listeners` and the generation. Check the loop guard: fan-out = listeners + 1 must fit `maxFanoutPerRoot`, else `quota_exceeded`. In parallel, run `CreateSession{agent: listener, request_id: UUIDv5(instance ID, "listener/"+name), name}` for each listener, each bounded by `a2a.createTimeout` (20 s). |
| CREATING_LISTENERS | every create returns | CREATING_WRITER | `CreateSession{agent: writer, request_id: UUIDv5(instance ID, "writer")}`, same bound. |
| CREATING_LISTENERS | any create fails or times out | FAILED | See below |
| CREATING_WRITER | returns | REGISTERING | Write provenance:<br>- writer: role `writer`, root = writer session, depth 0;<br>- each listener: role `listener`, parent = writer session, root = writer session, depth 1, `CreatedByProxy`.<br>Register the instance (ACTIVE), indexed by the writer session. |
| CREATING_WRITER | fails or times out | FAILED | See below |
| REGISTERING | — | SENDING | Enqueue the request into the writer session's queue: `kind=send`, from `external`, hop 0 ([a2a.md](a2a.md)). The writer's output is the automatic reply to the external caller. |
| SENDING | enqueued | DONE | Return the writer session ID |

The order follows the owner decisions:
1. listener sessions, up and running;
2. the channel instance;
3. the send to the writer;
4. return the writer's session ID.

The writer session is created just before the instance is registered, because the instance is keyed by it. The writer's first turn therefore always finds a live instance for `channel_publish`.

**Failure.** The instance goes to FAILED and is never registered, so no partial instance exists. The external caller gets an error naming the failed Agent, and `channel.setup_failed` is logged. Sessions already created are left to kagent's normal expiry. In the demo this means something is broken; `make demo-reset` starts again.

**Session names** (kagent sidebar): `collab: <channel> writer <instance 8>` and `collab: <channel> listener <agent> <instance 8>`.

**Later requests** to the writer carry the writer session ID as `contextId`. They reach the proxy's external entry (the demo controls call it in-process; agentgateway routes writer traffic to it) and are enqueued. The instance stays as it is.

## `channel_publish` (MCP tool)

Input: `{payload: object}`. Any JSON object, at most 64 KiB serialized. The schema is a demo convention carried in the system prompts, not checked by the proxy. Scenario C uses `{incident_type, incident_id, summary}` ([agents-and-harness.md](agents-and-harness.md)).

Result: `{message_id, channel: "ns/name", instance_id, delivered_to, queued}`.
- `message_id` identifies the publish. Every listener's reply carries it as `in_reply_to`, so the writer can match replies to the help request.
- `delivered_to` is the number of listener sessions the message was enqueued for.
- `queued` is how many of those already had a delivery in flight or items waiting.

Step order:
1. Authenticate → caller session C ([identity.md](identity.md)).
2. Validate: the payload is a JSON object (`invalid_argument`), size limit (`too_large`).
3. Find the instance whose writer session is C. None → `failed_precondition` "this session is not the writer of a live channel instance".
4. Policy: `Decide{channel, Channel, ns/name, verb publish}`. The Agent must be `spec.writer` in enforce mode → `permission_denied` ([policy.md](policy.md)).
5. Loop guard: listener deliveries get hop = (C's running-turn hop) + 1. Over `maxDepth` → `quota_exceeded`. Fan-out is not consumed, because no sessions are created.
6. Fan-out:
   - for each listener, in spec order, `a2a.Enqueue` one message with `kind=channel`, `From` = writer, `ReplyTo` = writer session, `Channel` = ref and instance, and body = compact JSON of the payload;
   - each delivery gets its own A2A message ID; its reply's `in_reply_to` is the publish `message_id`;
   - all are enqueued before the tool returns, and no enqueue waits on kagent.
7. Return.

**Envelope** on each listener delivery, as in [a2a.md](a2a.md#caller-envelope):
```
[collab] from agent=<ns>/<writer> session=<writer session> kind=channel message=<publish message_id> channel=<ns>/<channel>

{"incident_type":"kubernetes","incident_id":"inc-0001","summary":"..."}
```
The listener answers simply by ending its turn: the task watcher picks up its final output and the proxy enqueues it into the writer session as `kind=reply` with `in_reply_to=<publish message_id>`. A listener never calls `a2a_send` to answer, and the reply is not policy-checked. A listener whose prompt says the incident type is not its own replies "not processing this message"; it is delivered like any reply, and the writer's prompt ignores it. A reply never earns a reply, so the writer's next turn sends nothing back.

**Ordering.**
- Per listener, messages arrive in publish order, because each listener session has one FIFO.
- Across listeners there is no ordering.
- Two publishes from the same writer turn keep their order at every listener.

## Listener isolation

- Each listener session belongs to exactly one instance, and is created by that instance's setup. It is never shared or reused, even when the same Agent listens on several Channels: the same specialist type in two channels means two sessions.
- `a2a_send` can still address a listener session by ID, subject to the listener Agent's annotation. It stays a listener of its own instance only.
- No networks of channels: a listener session has no instance of its own, so `channel_publish` from it fails with `failed_precondition`.

## Lifetime

- **In memory only.** A proxy restart loses every instance and listener mapping; `make demo-reset` starts again.
- No explicit close. Cleanup is out of scope; kagent's normal session expiry applies.
- A busy listener is not "missing": messages wait in its session queue, with no cap and no drop.

## Interaction with the Channel CRD

- The reconciler keeps an informer cache. Channels reads `spec` and the `Ready` condition from it, never from the API server on the hot path.
- Setup requires `Ready=True` (`ResolvedRefs=True`: writer and listeners exist).
  - If a Channel names the Agent as writer but is not Ready, setup fails with `failed_precondition` "Channel <name> not Ready: <reason>".
  - It does not fall back to treating the Agent as a plain non-writer. The writer Agent is meant to fan out, and silently skipping the channel would hide the error.
- Spec changes (listeners added or removed) apply to **new** instances only. Existing instances keep their snapshot and record the generation they were built from. The live view flags an instance whose generation is behind.
- Deleting a Channel during a run is not supported.
- Policy for `publish` is derived from `spec.writer` ([policy.md](policy.md)). Listener replies are automatic and not checked.

## Errors

| Condition | Code |
| --- | --- |
| Payload not a JSON object | `invalid_argument` |
| Payload over 64 KiB | `too_large` |
| Caller is not the writer session of a live instance; listener sessions trying to publish | `failed_precondition` |
| Publish denied by policy | `permission_denied` |
| Depth over the limit | `quota_exceeded` (`max_depth`) |
| Setup: the Channel is not Ready, or the writer has more than one Channel | JSON-RPC `-32603`, `data.collab_code = failed_precondition` |
| Setup: fan-out over the limit | `-32603`, `quota_exceeded` |
| Setup: a listener or writer create fails | `-32603`, `failed_precondition` (Agent not ready or gone) or `unavailable` (timeout), with the Agent name |

## Live-view events

Each step is reported to the live view in-process (`liveview.Sink`), and also logged with trace context for Grafana ([observability.md](observability.md)):
- `channel.instance_created` {instance, channel, writer session, listener sessions};
- `channel.setup_failed` {channel, agent, reason};
- `channel.publish` {instance, publish message ID, delivery message IDs per listener}.

Spans: `channel.setup` (SERVER for the external entry, INTERNAL when a demo control calls it in-process), `channel.publish` (INTERNAL), with one `a2a.enqueue` child per listener.

## Integration tests

Same fake controller as [a2a.md](a2a.md#integration-tests), plus a fake `Channel` informer. Each bullet is one `contract:` test.

`channels/setup`
- Happy path, 3 listeners:
  - three listener `CreateSession`s (parallel) complete before the writer's `CreateSession`;
  - the instance is registered before the writer's `SendMessage`;
  - the response `contextId` = the writer session;
  - provenance: listeners have parent = writer and depth 1.
- A listener create fails: FAILED, no instance, no writer session created, an error naming the Agent.
- A listener create slower than `a2a.createTimeout`: `unavailable`, no instance.
- Channel not Ready, and a writer with two Channels: `failed_precondition`, and no sessions are created.
- Fan-out over `maxFanoutPerRoot`: `quota_exceeded`, no sessions.
- Two concurrent no-session requests to one writer: two separate instances, with disjoint listener sessions.
- A same-specialist Agent in two Channels: separate sessions per instance.

`channels/publish`
- Writer publishes to 3 listeners:
  - three `kind=channel` messages, each with the envelope line (including `message=<publish message_id>`) and compact JSON;
  - the result has `message_id` and `delivered_to: 3`;
  - one `a2a.enqueue` per listener under `channel.publish`.
- One listener is busy: `queued: 1`, and its delivery happens after its turn ends. The others are delivered at once.
- Two publishes arrive in order at each listener.
- Payload is an array, or 64 KiB + 1: `invalid_argument` / `too_large`.
- A non-writer session and a listener session: `failed_precondition`.
- Enforce mode, caller Agent not the writer: `permission_denied`. Open mode: allowed, but still needs an instance.
- Depth limit: `quota_exceeded`.

`channels/replies`
- Each listener's task ends: the writer gets one `kind=reply` per listener, each with `in_reply_to` = the publish `message_id`.
- A listener that replies "not processing this message": delivered as a normal reply; no special case.
- The writer's reply-triggered turn ends: nothing goes back to the listeners.
- The writer's own output for the external request goes back to the external caller (recorded by the proxy), not to any listener.

`channels/crd`
- Listener added after the instance exists: the old instance is unchanged, and a new setup includes the new listener.

End-to-end acceptance (scenario C with real Haiku) is in phase 3 (channels) of [test-strategy.md](test-strategy.md).
