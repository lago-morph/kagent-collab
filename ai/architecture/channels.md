# Channels

Package: `internal/channels`. It uses `internal/a2a` (create, enqueue, provenance), `internal/policy` and the `Channel` informer from `internal/reconciler`.

A channel is **pure pub-sub with NATS-core semantics**:
- every listener session of an instance gets every message published while it exists;
- there are no cursors, retention, acknowledgements, replay or `channel_read`;
- a busy listener is not "missing": its per-session queue in [a2a.md](a2a.md) holds the message until its turn ends.

Listeners know nothing about channels. They receive ordinary A2A messages with an envelope, and their system prompts say how to act on them.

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
    State       State              // SETTING_UP | ACTIVE | FAILED | CLOSED
    CreatedAt   time.Time
}
type ListenerSession struct { Agent string; SessionID string; Gone bool }
```

Indexes: instance by ID, and instance by writer session ID.

**One writer per channel, and one channel per writer Agent.** The CRD fixes the first. The second is a rule here: if more than one Ready `Channel` in a namespace names the same writer Agent, setup fails with `failed_precondition` "writer has more than one Channel" (pending kc-5yj.12.23: the reconciler should also set `Ready=False` on such Channels; see [crds.md](crds.md)).

## Writer-driven setup

**Trigger.** The external entry `POST /agents/{ns}/{name}` ([a2a.md](a2a.md#external-entry-post-agentsnamespacename-proxy-port-8090)) receives `SendMessage` with no `contextId`, for an Agent that is `spec.writer` of a Ready `Channel` in that namespace.

**Contract.**
- Input: the A2A message (its text is the request for the writer).
- Output: an A2A Message with `contextId` = the writer session ID and metadata `collab.channel_instance_id`, `collab.message_id`, `collab.queued`.
- Or a JSON-RPC error (see Errors).
- The call returns once the instance is ACTIVE and the request is enqueued for the writer. It does not wait for the writer's turn.

### Setup state machine (one instance)

| From | Event | To | Action |
| --- | --- | --- | --- |
| START | the request is accepted | CREATING_LISTENERS | Snapshot `spec.listeners` and the generation. Check the loop guard: fan-out = listeners + 1 must fit `maxFanoutPerRoot`, else `quota_exceeded`. In parallel, run `CreateSession{agent: listener, request_id: UUIDv5(instance ID, "listener/"+name), name}` for each listener. |
| CREATING_LISTENERS | every create returns `READY` | LISTENERS_READY | Emit `channel.listeners_ready` |
| CREATING_LISTENERS | a create returns a non-READY state | same | Poll `GetSession` every 1 s until READY |
| CREATING_LISTENERS | transient error | same | Retry with the same `request_id`, backoff 2 s |
| CREATING_LISTENERS | permanent error, or `channels.listenerReadyTimeout` (120 s) | FAILED | See failure handling |
| LISTENERS_READY | — | CREATING_WRITER | `CreateSession{agent: writer, request_id: UUIDv5(instance ID, "writer")}`. Same retry and timeout rules. |
| CREATING_WRITER | READY | REGISTERING | Write provenance:<br>- writer: role `writer`, root = writer session, depth 0;<br>- each listener: role `listener`, parent = writer session, root = writer session, depth 1, `CreatedByProxy`.<br>Register the instance (ACTIVE), indexed by the writer session. |
| REGISTERING | — | SENDING | Enqueue the request into the writer session's queue: `kind=send`, from `external`, hop 0 ([a2a.md](a2a.md)). |
| SENDING | enqueued | DONE | Return the writer session ID |
| CREATING_WRITER | permanent error or timeout | FAILED | See failure handling |

The order follows the owner decisions:
1. listener sessions, up and running;
2. the channel instance;
3. the send to the writer;
4. return the writer's session ID.

The writer session is created just before the instance is registered, because the instance is keyed by it. The writer's first turn therefore always finds a live instance for `channel_publish`.

**Failure handling.**
- The instance goes to FAILED and is never registered, so no partial instances exist. All listeners must be up.
- The external caller gets an error naming the failed Agent.
- Sessions already created are **not** deleted. Lifetime and cleanup are out of scope; kagent's normal session expiry applies. They are logged and shown in the live view as orphans.
- A retry by the caller is a new setup with a new instance ID. The `request_id`s derive from the instance ID, so no dedupe ties it to the failed attempt.
- The fan-out reservation is released.

**Session names** (kagent sidebar): `collab: <channel> writer <instance 8>` and `collab: <channel> listener <agent> <instance 8>`.

**Later requests** to the writer carry the writer session ID as `contextId`. With fallback routing they reach the proxy and are enqueued. With ideal routing they go straight to the controller ([a2a.md](a2a.md)). Either way the instance stays as it is.

## `channel_publish` (MCP tool)

Input: `{payload: object}`. Any JSON object, at most 64 KiB serialized. The schema is a demo convention carried in the system prompts, not checked by the proxy. Scenario C uses `{incident_type, incident_id, summary}` ([agents-and-harness.md](agents-and-harness.md)).

Result: `{channel: "ns/name", instance_id, delivered_to, queued}`.
- `delivered_to` is the number of listener sessions the message was enqueued for (live listeners).
- `queued` is how many of those already had a delivery in flight or items waiting.

Step order:
1. Authenticate → caller session C ([identity.md](identity.md)).
2. Validate: the payload is a JSON object (`invalid_argument`), size limit (`too_large`).
3. Find the instance whose writer session is C. None → `failed_precondition` "this session is not the writer of a live channel instance".
4. The instance's `Channel` must still exist. If it was deleted → CLOSED, `failed_precondition` "channel deleted".
5. Policy: `Decide{channel, Channel, ns/name, verb publish}`. The Agent must be `spec.writer` in enforce mode → `permission_denied` ([policy.md](policy.md)).
6. Loop guard: listener deliveries get hop = (C's running-turn hop) + 1. Over `maxDepth` → `quota_exceeded`. Fan-out is not consumed, because no sessions are created.
7. Fan-out:
   - for each listener with `Gone == false`, in spec order, `a2a.Enqueue` one message with `kind=channel`, `From` = writer, `Channel` = ref and instance, and body = compact JSON of the payload;
   - each message gets its own `message_id`;
   - all are enqueued before the tool returns, and no enqueue waits on kagent.
8. Return.

**Envelope** on each listener delivery, as in [a2a.md](a2a.md#caller-envelope):
```
[collab] from agent=<ns>/<writer> session=<writer session> kind=channel channel=<ns>/<channel>

{"incident_type":"kubernetes","incident_id":"INC-1","summary":"..."}
```
A listener that wants to answer calls `a2a_send(agent=<writer>, session_id=<writer session>, ...)`. That send is classified `kind=reply`: it answers this delivery, and it earns no auto-reply back. Channel deliveries themselves never earn auto-replies (pending kc-5yj.12.9). The reply is checked as `send` on `caller-sessions` against the writer Agent's annotation. This holds because the writer session delivered to the listener (pending kc-5yj.12.10).

**Ordering.**
- Per listener, messages arrive in publish order, because each listener session has one FIFO.
- Across listeners there is no ordering.
- Two publishes from the same writer turn keep their order at every listener.

## Listener isolation

- Each listener session belongs to exactly one instance, and is created by that instance's setup. It is never shared or reused, even when the same Agent listens on several Channels: the same specialist type in two channels means two sessions.
- `a2a_send` can still address a listener session by ID (for example the writer following up), subject to policy. It stays a listener of its own instance only.
- No networks of channels: a listener session has no instance of its own, so `channel_publish` from it fails with `failed_precondition`.

## When a listener session fails

| Situation | Effect |
| --- | --- |
| The listener's turn ends `failed`, `canceled` or `input-required` | Nothing changes in the channel. No reply is sent, since channel deliveries earn none. Later publishes are delivered as usual. |
| The listener is busy for a long time | Messages queue in its session queue. There is no cap and no drop. |
| A delivery hits `TaskNotFound` (session deleted or expired) | The forwarder fails that session's queued items. The `undeliverable` notice goes to the writer session ([a2a.md](a2a.md#errors)). Channels marks that listener `Gone`, and later publishes skip it: "a listener that doesn't exist misses it". The live view shows it greyed. |
| Ambiguous controller errors | Retried by the queue with the same message ID, as for any send |
| The proxy restarts | All instances are lost (see below) |

A gone listener is **not** recreated. That keeps instances simple, and the spec lists recovery semantics as a maintainer discussion point. A new setup (a request without a session) builds a fresh instance.

## Lifetime

- **In memory only.** A proxy restart loses every instance, every listener mapping and every queued delivery.
  - The sessions survive in kagent. A later request to the old writer session still reaches the writer.
  - But `channel_publish` then fails with `failed_precondition`, because there is no live instance. The writer's prompt reports that.
  - The external caller recovers by sending without a session, which creates a new instance. `make demo-reset` is the demo recovery.
- No explicit close. Lifetime and cleanup are out of scope; kagent's normal session expiry applies. An instance whose writer session is found gone (on a `TaskNotFound` to the writer) goes to CLOSED.

## Interaction with the Channel CRD

- The reconciler keeps an informer cache. Channels reads `spec` and the `Ready` condition from it, never from the API server on the hot path.
- Setup requires `Ready=True` (`ResolvedRefs=True`: writer and listeners exist).
  - If a Channel names the Agent as writer but is not Ready, setup fails with `failed_precondition` "Channel <name> not Ready: <reason>".
  - It does not fall back to treating the Agent as a plain non-writer. The writer Agent is meant to fan out, and silently skipping the channel would hide the error.
- Spec changes (listeners added or removed) apply to **new** instances only. Existing instances keep their snapshot and record the generation they were built from. The live view flags an instance whose generation is behind.
- A deleted Channel closes its instances on the next `channel_publish`. Messages already queued are still delivered.
- Policy for `publish` is derived from `spec.writer` ([policy.md](policy.md)). Listener rights to reply come from the writer Agent's `collab.kagent.dev/access` annotation.

## Errors

| Condition | Code |
| --- | --- |
| Payload not a JSON object | `invalid_argument` |
| Payload over 64 KiB | `too_large` |
| Caller is not the writer session of a live instance; Channel deleted; listener sessions trying to publish | `failed_precondition` |
| Publish denied by policy | `permission_denied` |
| Depth over the limit | `quota_exceeded` (`max_depth`) |
| Setup: the Channel is not Ready, or the writer has more than one Channel | JSON-RPC `-32603`, `data.collab_code = failed_precondition` |
| Setup: fan-out over the limit | `-32603`, `quota_exceeded` |
| Setup: a listener or writer create fails permanently | `-32603`, `failed_precondition` (Agent not ready or gone), with the Agent name |
| Setup: timeout or controller unavailable | `-32603`, `unavailable` (retryable) |

## Live-view events

These are log events with trace context ([observability.md](observability.md)):
- `channel.instance_created` {instance, channel, writer session, listener sessions};
- `channel.setup_failed` {channel, agent, reason, orphan sessions};
- `channel.publish` {instance, message IDs per listener};
- `channel.listener_gone` {instance, agent, session}.

Spans: `channel.setup` (SERVER), `channel.listeners_ready`, `channel.publish` (INTERNAL), with one `a2a.enqueue` child per listener.

## Integration tests

Same fake controller as [a2a.md](a2a.md#integration-tests), plus a fake `Channel` informer. Each bullet is one `contract:` test.

`channels/setup`
- Happy path, 3 listeners:
  - three listener `CreateSession`s (parallel) complete before the writer's `CreateSession`;
  - the instance is registered before the writer's `SendMessage`;
  - the response `contextId` = the writer session;
  - provenance: listeners have parent = writer and depth 1.
- A listener returns non-READY, then READY on `GetSession`: setup waits, then proceeds.
- A listener create fails permanently: FAILED, no instance, no writer session created, an error naming the Agent, and orphan sessions logged.
- A listener never becomes READY: `unavailable` at 120 s on the fake clock.
- Transient create errors: retried with the same `request_id`.
- Channel not Ready, and a writer with two Channels: `failed_precondition`, and no sessions are created.
- Fan-out over `maxFanoutPerRoot`: `quota_exceeded`, no sessions.
- Two concurrent no-session requests to one writer: two separate instances, with disjoint listener sessions.
- A same-specialist Agent in two Channels: separate sessions per instance.

`channels/publish`
- Writer publishes to 3 listeners:
  - three `kind=channel` messages, each with the envelope line and compact JSON;
  - `delivered_to: 3`;
  - one `a2a.enqueue` per listener under `channel.publish`.
- One listener is busy: `queued: 1`, and its delivery happens after its turn ends. The others are delivered at once.
- Two publishes arrive in order at each listener.
- Payload is an array, or 64 KiB + 1: `invalid_argument` / `too_large`.
- A non-writer session, a listener session, and a session after a proxy restart: `failed_precondition`.
- Enforce mode, caller Agent not the writer: `permission_denied`. Open mode: allowed, but still needs an instance.
- Depth limit: `quota_exceeded`.
- A deleted Channel: `failed_precondition`, instance CLOSED.

`channels/replies`
- A listener `a2a_send` to the writer session is `kind=reply`. No auto-reply follows the writer's next turn back to the listener. Policy: `caller-sessions` holds.
- A listener turn completes without replying: nothing goes to the writer.

`channels/listener-failure`
- A listener session deleted (`TaskNotFound`): the writer gets `undeliverable`, the listener is marked `Gone`, and the next publish gives `delivered_to: 2`.
- A listener turn `failed`: the next publish is still delivered to it.

`channels/crd`
- Listener added after the instance exists: the old instance is unchanged, and a new setup includes the new listener.

End-to-end acceptance (scenario C with real Haiku) is in phase 3 of [test-strategy.md](test-strategy.md).
