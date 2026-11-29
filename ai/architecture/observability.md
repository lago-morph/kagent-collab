# Observability

Owner: bead kc-5yj.12.7. This file covers four things: what emits telemetry, where it goes, which spans and attributes make a cross-session chain readable as one trace, and how the live view in `/ui` gets its data. The UI side of the live view is in [ui.md](ui.md). Test tiers are named in [test-strategy.md](test-strategy.md).

Source facts are cited from kagent v1.0.1 (`/tmp/ref/kagent`) and Substrate v1.0.0 (`/tmp/ref/substrate`).

## Goals

- Traces and logs from phase 0, with every pod's logs in one place (Loki). Nobody should need `kubectl logs` pod by pod.
- A chain such as session -> session -> reply, including async replies, queued retries and channel fan-out, appears as **one trace** in Tempo.
- The live view is built on telemetry that already exists, plus the proxy's own spans and logs. A separate event schema is the fallback, not the plan.
- This is a demo. Content capture is on, message text appears in spans and logs, and nothing is retained across a restart.

## Pipeline

```
 agent runtimes (Substrate actors, Claude harness)  --OTLP gRPC-->+
 kagent-controller                                   --OTLP gRPC-->|
 collab proxy (traces, logs, metrics)                --OTLP gRPC-->|    collab-collector     --OTLP-->  otel-lgtm
 agentgateway (traces, if its tracing works)         --OTLP gRPC-->|  (otelcol-contrib,     |          Tempo / Loki / Prometheus
 Substrate components (actor events)  --stdout or OTLP-->          |   DaemonSet)          |          Grafana :3000
 every pod's stdout/stderr (/var/log/pods)    --filelog-->         +                       +--OTLP--> collab proxy live-view tap
                                                                                                      (traces + selected logs)
```

### Components

| Piece | What | Where |
| --- | --- | --- |
| `otel-lgtm` | `grafana/otel-lgtm:0.41.2` (pinned; not `latest`). It bundles a collector, Tempo, Loki, Prometheus, Pyroscope and Grafana. Storage is emptyDir, so data is lost on restart, which is accepted. | Deployment and Service `otel-lgtm.observability.svc`. Ports: 3000 Grafana, 4317/4318 OTLP, 3200 Tempo, 9090 Prometheus. Our own manifest also exposes 3100 Loki (the upstream `k8s/lgtm.yaml` Service does not). |
| `collab-collector` | `otel/opentelemetry-collector-contrib`, pinned. It is the only OTLP endpoint that producers are configured with. | DaemonSet in `observability`; the kind cluster has one node. Service `collab-collector.observability.svc:4317` (gRPC) and `:4318` (HTTP). Health on `:13133`. |
| Live-view tap | An OTLP gRPC receiver inside the proxy (package `internal/liveview`). It receives a filtered copy of traces and logs. | `kagent-collab.kagent.svc:4317` (the proxy Deployment and Service `kagent-collab` in namespace `kagent`; HTTP is on :8090). |

We put our own collector in front of otel-lgtm, rather than pointing producers at `otel-lgtm` directly. There are three reasons:
1. It tails pod logs (`filelog`), which the bundled collector does not do.
2. It fans out a copy to the live-view tap, so the UI gets spans when they end and does not have to poll Tempo.
3. It hides the otel-lgtm layout from kagent's config. If otel-lgtm is replaced, nothing else changes.

### kagent export config

Set in the kagent Helm values (`helm/kagent/values.yaml`, `config.telemetry` and `config.runtimeDefaults.telemetry`; the semantics are in `docs/architecture/telemetry.md` §"Enabling export"):

```yaml
config:
  telemetry:                      # the controller process
    traces:  { endpoint: http://collab-collector.observability.svc:4317, protocol: grpc }
    metrics: { endpoint: http://collab-collector.observability.svc:4317, protocol: grpc }
    logs:    { endpoint: http://collab-collector.observability.svc:4317, protocol: grpc }
  runtimeDefaults:
    telemetry:                    # every managed agent runtime
      traces:  { endpoint: http://collab-collector.observability.svc:4317, protocol: grpc }
      metrics: { endpoint: http://collab-collector.observability.svc:4317, protocol: grpc }
      captureContent: true        # demo: the turn prompt and output on invoke_agent spans (pending kc-5yj.12.24)
      maxCaptureBytes: 16384
```

Notes, all from `telemetry.md`:
- An absent signal is disabled. The logs exporter on the runtime is harmless, but kagent's Go and Python logs are single-line JSON on stdout and are not bridged to OTLP. We collect them with `filelog`.
- The endpoint must be a **DNS name**. Substrate v1.0.0 rejects literal IP allowlists (`docs/architecture/runtime-and-lifecycle.md`). The compiler adds the runtime's OTLP endpoint to its egress destinations.
- `OTEL_PROPAGATORS=tracecontext` is a runtime default. Baggage is not needed, so leave it off.
- Keep SDK sampling parent-based AlwaysOn. The collector does no sampling: at demo volume we keep 100%.
- `captureContent: true` puts `gen_ai.input.messages` and `gen_ai.output.messages` on the Claude harness's `invoke_agent <agent>` span. This is how the UI gets review text and message text for turns the proxy did not start. The reference collector deletes content (`transform/genai_content` in `examples/observability/collector-values.yaml`), so **we do not copy that processor**.
- The controller's own env overrides, if a spike needs them, go in `controller.env`. A runtime's go in `Harness.spec.env`, within Substrate's 32-variable budget.
- The kagent UI pod is not in scope.

What kagent then emits for a Claude harness turn (`telemetry.md` §"Who emits what", `telemetry-contract.md` §Spans):
- an `otelgrpc`/`otelhttp` SERVER span, parent of:
- `invoke_agent <agent>` (`kagent.invoke_agent.internal`), with `gen_ai.agent.name`, `gen_ai.agent.id` (`ns/name`), `gen_ai.conversation.id` (= session ID = A2A contextId), `a2a.task.id`, `a2a.task.state`, `kagent.invocation.segment`, plus content. It is parent of:
  - `chat <model>`, with usage;
  - `execute_tool <tool>`, with `gen_ai.tool.name` (e.g. `a2a_send`) and `kagent.mcp.server.name`.
- The native Claude Code process exports its own spans under its own `service.name`, with `kagent.genai.producer=runtime`. Its GenAI attributes duplicate the harness's. We do not strip them: we do not count tokens.

Spans are exported when they end. The harness flushes before the quiescent event (`telemetry.md` §"Completion and ownership"), so a turn's spans arrive within about a second of its end. They do not arrive while the turn is running.

### Substrate

Substrate's `otel.*` values (`charts/substrate/values.yaml`) are left as `kagent install` sets them. Actor container stdout is wrapped as JSON with `labels."ate.actor.name"` etc. on the worker pod's stdout (`docs/guides/observability.md` §Logging), and `filelog` picks it up. The actor lifecycle events (`ate.actor.state_changed`, from ateapi) go to stdout unless OTLP logs are enabled, and are collected either way. kagent names a session's actor `session-<lowercase session id>` (`go/core/internal/substrate/client.go`, `ActorName`), so actor state joins to sessions. Substrate's own traces are head-sampled at 1%. We don't rely on them.

### The proxy's own telemetry

- Go OTel SDK. Resource: `service.name=kagent-collab`, `service.namespace=kagent`, `service.version`.
- Exports traces, logs (OTLP log records, through an `slog` bridge) and metrics to `collab-collector:4317`. It **also** writes the same logs as JSON to stdout, so `kubectl logs` works when the collector is down.
- Batch span processor delay is 200 ms and the metric export interval is 5 s. These are tuned for the live view, not for cost.
- The live view does **not** read the proxy's own spans back through the collector. An in-process `SpanProcessor` and `slog` handler hand the same records to `internal/liveview` (see [Live view](#live-view-data-flow)).
- The proxy's MCP server (`/mcp`) and A2A front (`/agents/{ns}/{name}`) use `otelhttp`. Its gRPC client to the controller uses `otelgrpc`. Both inject and extract W3C `traceparent`.

### agentgateway

agentgateway fronts external A2A. Its tracing is configured to export to `collab-collector:4317`, and it must propagate `traceparent`. Spike S-OBS-1 checks both. If it emits nothing, the demo-control span in the proxy (below) is still the root of each button press, because the proxy is the caller.

### Central logs for all pods

The `collab-collector` DaemonSet does this:
- It mounts the kind node's `/var/log/pods` read-only (hostPath). kind nodes have the normal kubelet layout.
- `filelog` receiver with `include: [/var/log/pods/*/*/*.log]`. It excludes its own pod, to avoid a loop. `start_at: end` applies on first start.
- The `container` operator parses CRI lines and sets `k8s.namespace.name`, `k8s.pod.name`, `k8s.container.name` and `k8s.pod.uid` from the path.
- A `json_parser` runs when the body starts with `{`. It then:
  - moves `trace_id`/`span_id`/`trace_flags` onto the record's trace context (`trace_parser`), so kagent, Substrate and proxy lines join their traces;
  - lifts `labels."ate.*"` to attributes;
  - maps `level` to severity.
- `k8sattributes` adds labels. It associates by `k8s.pod.uid` only, as kagent's reference collector does (`telemetry.md` §"Reference collector"). A runtime runs inside a Substrate worker pod, so a connection IP would name the worker.
- `resource/service_name` sets `service.name` from the container name when no `service.name` is present.
- Export goes to `otel-lgtm` over OTLP. Loki's native OTLP ingest indexes `service.name`, `k8s.namespace.name`, `k8s.pod.name` and `k8s.container.name` as labels, so `{k8s_namespace_name="kagent"}` works in Grafana.

### Collector pipelines

| Pipeline | Receivers | Processors | Exporters |
| --- | --- | --- | --- |
| `traces` | otlp | memory_limiter, batch (200 ms) | `otlp/otel-lgtm`, `otlp/liveview` |
| `metrics` | otlp | memory_limiter, batch | `otlp/otel-lgtm` |
| `logs` | otlp, filelog | memory_limiter, container/json parsing, k8sattributes, batch (200 ms) | `otlp/otel-lgtm`; and `otlp/liveview` behind `filter/liveview_logs` |

The `filter/liveview_logs` processor keeps only the records the live view uses:
- Substrate `ate.actor.state_changed` (both the stdout and the OTLP form);
- kagent controller lines about session create and delete, if the spike shows they are useful.

The proxy's own records never go to the tap, because the tap already has them in-process. The `otlp/liveview` exporter has `retry_on_failure` off and a small queue, so a down proxy never blocks the pipeline to `otel-lgtm`.

## Span model: one coherent trace

### Principles

- **Parent-child for causation.** Every message is caused by exactly one span: a tool call, a channel publish, a button press, or a turn ending (auto-reply). The proxy stores that span's context with the message and makes the delivery its child. The callee's turn is then a child of the delivery through `traceparent` on `SendMessage`. One button press gives one trace, however many sessions and replies follow.
- **Links for association, not causation.** A delivery links to the previous turn's delivery in the same target session (`collab.link=session_previous`), so you can walk a session's history across traces. kagent's own `resume_origin` links are untouched.
- **The queue carries context, not the session.** The queue item holds the `a2a.enqueue` `SpanContext`, so a message that waits 30 s and four retries is still delivered as part of the trace that sent it.
- **Async spans may outlive their parents.** Tempo renders this. No span is held open to "wait" for an async reply. The reply is its own enqueue/deliver pair under whatever span caused it.

### Spans the proxy adds

Span names and most attributes are fixed in the component files. This table puts them in one place. Owners: [mcp-layer.md](mcp-layer.md) and [identity.md](identity.md) for `mcp.tool/*` and `identity.resolve`, [a2a.md](a2a.md) for `a2a.*`, [channels.md](channels.md) for `channel.*`, [kv-store.md](kv-store.md) and [object-store.md](object-store.md) for KV and object events. This file owns `demo.action/*` and the cross-cutting rules.

| Span | Kind | Parent | Key attributes |
| --- | --- | --- | --- |
| `demo.action/<action>` | SERVER | none (root of a button press) | `collab.demo.action` (`pr`, `incident`, `forget-sessions`, `kv-clear`), `collab.demo.repo` or `collab.demo.alert`, `collab.target_agent`, `collab.target_session_id` (when cached) |
| `channel.setup` | SERVER (`POST /agents/{namespace}/{name}`) | `demo.action/*` (through agentgateway) or an external caller | `collab.channel`, `collab.channel_instance_id`. Children: one `kagent.CreateSession` CLIENT per listener, `channel.listeners_ready`, `a2a.deliver` to the writer |
| `mcp.tool/<tool>` | SERVER | the caller's `traceparent`, else the session's current turn (see below) | `collab.tool`, `collab.session_id`, `collab.agent`, `collab.decision` (`allow`/`deny`), `collab.mode` (`open`/`enforce`), `error.code` (the shared MCP codes: `invalid_argument`, `unauthenticated`, `permission_denied`, `not_found`, `conflict`, `failed_precondition`, `too_large`, `quota_exceeded`, `internal`, `unavailable`), **`gen_ai.conversation.id`** (= `collab.session_id`) and **`gen_ai.agent.id`** (`ns/name`), so TraceQL joins proxy and kagent spans on one key; `collab.parent_source` |
| `identity.resolve` | INTERNAL | `mcp.tool/*` | cache hit/miss |
| `a2a.enqueue` | PRODUCER | `mcp.tool/a2a_send`, `channel.publish`, `demo.action/*`, or (auto-reply) the callee turn's `a2a.deliver` | `collab.message_id`, `collab.message_kind` (`send`/`reply`/`channel`), `collab.session_id` (sender), `collab.target_agent`, `collab.target_session_id`, `collab.root_id`, `collab.depth`, `collab.queue_depth` (after enqueue), `collab.queue_position`, `collab.reply_to_message_id` (replies), `collab.message_preview` (first 200 chars) |
| `a2a.deliver` | CONSUMER | the stored `a2a.enqueue` context | the same message attributes. Events `a2a.attempt {outcome: busy, accepted or error; attempt: n}`. Link `session_previous`. Ends when kagent accepts `SendMessage`. |
| `a2a.watch` | INTERNAL | `a2a.deliver` | Opens on accept, ends when the task is quiescent. `a2a.task.id`, `a2a.task.state`. |
| `channel.publish` | INTERNAL | `mcp.tool/channel_publish` | `collab.channel`, `collab.channel_instance_id`, listener count. One `a2a.enqueue` child per listener. |
| KV and object spans | INTERNAL | `mcp.tool/kv_*`, `mcp.tool/object_fetch` | Span event and log `collab.kv.change` (`collab.store`, `collab.key`, `collab.op`, `collab.version`, `collab.session_id`, `collab.agent`; no value). Log `collab.object.fetch` (session, agent, store, object, size, sha256, decision, state `issued`). Both carry `trace_id`. |

Proxy log events (OTLP log records with `event.name`, emitted inside the relevant span so they carry its trace context):

| `event.name` | Emitted by | Used by the live view for |
| --- | --- | --- |
| `collab.message` | a2a | full message text (body), keyed by `collab.message_id` |
| `collab.queue.changed` | a2a | queue count and retrying flag per session (`collab.target_session_id`, `collab.queue_depth`, `collab.retrying`) |
| `collab.turn.ended` | a2a, at the end of `a2a.watch` | busy to idle; `outcome` = task state |
| `collab.session.created` | a2a, channels, demo | graph node, provenance: `collab.session_id`, `collab.agent`, `collab.created_by` (`visualizer`, `channel-setup`, `a2a_send`), `collab.parent_session_id`, `collab.depth`, readable name |
| `collab.review` | `demo_post_review` tool | review box: `collab.demo.repo`, `collab.demo.pr`, session, summary in the body (see [Review text](#review-text)) |
| `collab.kv.change` | kv | refetch KV snapshot |
| `collab.object.fetch` | objects | loaded-object boxes |
| `collab.policy.decision` | policy | denials (`allowed=false`), with subject, verb, resource, object, mode, rule index |
| `collab.policy.invalid` | policy | header warning |
| `collab.demo.cache.changed` | demo | repo -> session and responder -> session caches |
| `channel.instance_created`, `channel.setup_failed`, `channel.listener_gone`, `channel.publish` | channels ([channels.md](channels.md) §"Live-view events") | channel rows and instances, failed setup, a listener that dropped out |

Metrics (to Prometheus, for Grafana dashboards only; the live view does not read them): `collab.queue.depth` (gauge, no session label), `collab.a2a.deliveries` (counter by `collab.message_kind`, outcome), `collab.policy.denials` (counter by primitive and verb), `collab.mcp.calls` (counter by tool and decision). Token usage comes from kagent's `gen_ai.client.inference.usage.*`.

### Carrying context through the queue

1. `a2a_send` runs inside `mcp.tool/a2a_send`. The forwarder starts `a2a.enqueue` as a child, puts its `SpanContext` in the queue item, and ends the span at once.
2. The delivery loop starts `a2a.deliver` with the stored context as parent (`trace.ContextWithRemoteSpanContext`), adds the `session_previous` link if there is a previous turn, and calls `SendMessage` with `traceparent` injected from `a2a.deliver`.
3. A busy rejection adds an `a2a.attempt` event and leaves the span open. The retry runs about every 3 s ([a2a.md](a2a.md)). On acceptance the span ends, and `a2a.watch` starts as its child. The watcher polls `GetTask` every 2 s, so `a2a.watch` and `collab.turn.ended` come up to about 2 s after the real turn end.
4. The forwarder records, per target session, the `a2a.deliver` context of the running turn. It clears it on `collab.turn.ended`.
5. When the callee calls a proxy tool, the `mcp.tool/*` span parents on the incoming `traceparent` if there is one (`collab.parent_source=header`). Otherwise it parents on the recorded turn context of the calling session (`session_turn`). If neither exists, it is a new root (`none`). The last case means the turn was not started by the proxy, for example a request that agentgateway routed straight to the controller.
6. When the callee's task is quiescent, the auto-reply's `a2a.enqueue` is a child of the callee turn's `a2a.deliver`. An explicit reply (`a2a_send` from the callee) is a child of the callee's `mcp.tool/a2a_send`. Either way the reply, and the caller's new turn, stay in the same trace.

Step 5's fallback makes trace continuity independent of whether the Claude Code native process sends `traceparent` on MCP calls. kagent passes `TRACEPARENT` into the native process (`go/harness/claude/internal/driver/process.go`), but it does not guarantee the native clients propagate (`telemetry.md`, baggage section). Spike S-OBS-2 finds out which one happens.

Resulting PR trace (one button press, session busy once):

```
demo.action/pr                               (proxy, root)
└ a2a.enqueue  kind=send                       -> pr-reviewer session 3f2a…
  └ a2a.deliver   [event a2a.attempt busy ×2, accepted]
    ├ SendMessage SERVER                       (kagent-controller)
    │ └ invoke_agent pr-reviewer               (runtime; gen_ai.output.messages = review)
    │   ├ chat claude-haiku-…
    │   └ execute_tool object_fetch
    │     └ mcp.tool/object_fetch              (proxy; parent_source=header|session_turn)
    └ a2a.watch  state=TASK_STATE_COMPLETED
```

Incident trace: `demo.action/incident` -> `channel.setup` -> listener CreateSessions -> `a2a.deliver` (responder) -> `invoke_agent` -> `execute_tool channel_publish` -> `mcp.tool/channel_publish` -> `channel.publish` -> three `a2a.enqueue` -> `a2a.deliver` -> specialist `invoke_agent` -> `mcp.tool/a2a_send` -> `a2a.enqueue kind=send` to the responder -> `a2a.deliver` -> responder `invoke_agent` (second turn).

### Gap: requests that bypass the proxy

If agentgateway routes session-bearing A2A straight to the controller (owner-decisions §"Front door"), the proxy sees no enqueue, deliver or watch for that turn. Beads kc-5yj.12.11 and kc-5yj.12.12 track the queueing side. For telemetry:
- The demo controls are the only external callers in the demo, and the proxy is the client for them, so `demo.action/*` is still the root and its `traceparent` goes through agentgateway to the controller. The trace stays whole. Only the proxy's queue and busy signals are missing.
- The live view gets the turn from kagent's `invoke_agent` span (via the tap): session = `gen_ai.conversation.id`, Agent = `gen_ai.agent.id`, state = `a2a.task.state`, text = `gen_ai.input/output.messages`.
- Busy during the turn comes from Substrate actor state (`ate.actor.state=running` for `session-<id>`), if spike S-OBS-3 shows it tracks turns closely enough. Otherwise the session shows busy only from the demo action's own request until the response returns.
- A send rejected as busy on that path returns to the proxy's demo handler as an error. What happens to it is the open question in kc-5yj.12.12. The UI shows it as a rejected request event.

### Review text

The PR reviewer posts its review with the demo tool `demo_post_review{repo, pr, summary}` (defined in [mcp-layer.md](mcp-layer.md)). It runs in `mcp.tool/demo_post_review` and emits the `collab.review` log event, with the summary in the body and the trace context of the calling turn. This works on both paths, because the agent calls the proxy either way.

Backup, if a run never calls the tool: the live view shows the turn's final text from `gen_ai.output.messages` on the `invoke_agent` span (capture on), marked "turn output" rather than "review".

## Live view data flow

The live view is a **view model held in the proxy** (`internal/liveview`). The split between proxy-owned facts (in-process) and kagent/Substrate facts (collector tap) is recommended, pending owner confirmation in kc-5yj.12.24. Browsers get a snapshot and then deltas over SSE ([ui.md](ui.md)). The model is fed by:

| Input | Path into the proxy | Feeds |
| --- | --- | --- |
| Proxy spans and log events | in-process `SpanProcessor` and `slog` handler, the same records that are exported | sessions, edges, queues, turns, KV changes, objects, denials, reviews, caches |
| kagent runtime spans (`invoke_agent`, `execute_tool`) | collector `otlp/liveview` to the tap | turns and tool calls for every session, bypass turns, content |
| kagent controller spans | the same tap | session creation not done by the proxy (if present) |
| Substrate actor state | collector `filter/liveview_logs` to the tap | running/suspended per session |
| Proxy state reads | direct function calls | KV values (the `/v1/kv/{ns}/{name}` handler), loaded objects (the `/v1/objects/loaded` handler), policy modes, CRD lists for Agents and Channels |

Views of state come from the owning component. The model is rebuilt from events only for flows. KV values are not in telemetry (kv-store.md), so the view refetches the store on each `collab.kv.change`.

The view model is in memory and bounded. It keeps the last 2,000 edges and messages, and all sessions seen since the proxy started. A proxy restart clears it, which is acceptable. Grafana deep links reach anything older.

### Queries the UI depends on

The browser never queries Tempo, Loki or Prometheus. It calls the proxy and opens Grafana deep links:
- trace: `{grafana}/explore?left={"datasource":"tempo","queries":[{"queryType":"traceql","query":"<trace_id>"}]}`
- session logs: Loki `{service_name=~".+"} | json | gen_ai_conversation_id="<session>" or collab_session_id="<session>"`
- session traces: TraceQL `{ span.gen_ai.conversation.id = "<session>" || span.collab.target_session_id = "<session>" }`
- pod logs: `{k8s_namespace_name="<ns>", k8s_pod_name="<pod>"}`

Fallback poller (used only if the tap fails spike S-OBS-4). The proxy polls every 2 s from the last seen timestamp:
- Tempo `GET http://otel-lgtm.observability.svc:3200/api/search?q=<TraceQL>&start=<t>&end=<now>&spss=50&limit=200`, with
  - `{ resource.service.name = "kagent-collab" && name =~ "a2a.deliver|a2a.watch|channel.publish|demo.action/.*" }`
  - `{ span.gen_ai.operation.name = "invoke_agent" }`, and `{ span.gen_ai.operation.name = "execute_tool" && span.gen_ai.tool.name =~ "a2a_send|channel_publish|kv_.*|object_fetch" }`.
  It then fetches each new trace with `GET /api/v2/traces/<id>`.
- Loki `GET http://otel-lgtm.observability.svc:3100/loki/api/v1/query_range?query=<LogQL>&start=<ns>&direction=forward&limit=1000`, with
  - `{service_name="kagent-collab"} | event_name=~"collab\\..*"`
  - `{k8s_namespace_name="ate-system"} |= "Actor state changed" | json`.

The fallback feeds the same view model, so the UI contract is the same.

## Phase-0 spike: live view and trace continuity

Run on the laptop kind cluster after `kagent install`, otel-lgtm, the collector and a proxy skeleton with `demo.action/*` and a minimal `a2a.enqueue/deliver`. Use two Claude-harness test Agents (`echo-a`, `echo-b`). `echo-a`'s prompt says: call `a2a_send` to `echo-b`, then reply. Record results in `ai/spikes/observability.md`.

| ID | Test | Pass criteria |
| --- | --- | --- |
| S-OBS-1 | Export reachability. Controller, runtime (from inside a Substrate actor through egress), proxy and agentgateway each export to `collab-collector`. | Spans from each `service.name` are visible in Tempo within 10 s. The runtime spans include `invoke_agent echo-a` with `gen_ai.conversation.id` equal to the session ID. agentgateway spans are optional: record yes or no. |
| S-OBS-2 | Trace continuity across proxy-delivered A2A. One `demo.action` -> echo-a -> `a2a_send` -> echo-b -> reply -> echo-a. Note whether `mcp.tool/a2a_send` got `parent_source=header`. | All spans, both sessions and both of echo-a's turns, are in **one** trace ID in Tempo, with no orphan roots, in at least 4 of 5 runs. With `session_turn` fallback, 5 of 5. |
| S-OBS-3 | Busy and idle signals. Compare `a2a.deliver` accepted, `a2a.watch` end, the `invoke_agent` span start and end, and Substrate `ate.actor.state_changed` for `session-<id>`. | We know which signal marks turn start and turn end for a bypass turn, with its lag measured. Actor state within 2 s of the turn is "usable". |
| S-OBS-4 | Tap latency. Time from a span ending in the runtime to it arriving at the proxy tap, and to it being queryable in Tempo search. | p95 of tap arrival ≤ 3 s. Tempo search ≤ 10 s, needed only for the fallback. |
| S-OBS-5 | Content capture. `captureContent: true` puts the input and output text on `invoke_agent`, within 16 KiB. | The review text of a test turn is readable from the span. |
| S-OBS-6 | Central logs. Loki has controller, proxy, agentgateway, Substrate and actor (worker pod) lines. JSON lines with `trace_id` join their trace in Grafana. | `{k8s_namespace_name="kagent"}` and an actor-label query both return lines. A proxy line links to its trace. |
| S-OBS-7 | Widget coverage. For each widget in [ui.md](ui.md) §"Widget data sources", show its data arriving in the view model. | Every widget has a working source, or a fallback item is filed. |

Overall pass: S-OBS-1, 2, 4, 6 and 7 pass. If S-OBS-4 fails, use the fallback poller. If S-OBS-2 fails even with the `session_turn` fallback, the trace breaks somewhere kagent owns (controller or runtime propagation). Record where, and accept linked traces: every `a2a.deliver` keeps its `trace_id` in the view model, so the UI still groups the chain.

## Fallback: a small proxy event stream

If kagent telemetry can't feed a widget, the proxy is the source of last resort. Concretely: the in-process events above become the **only** input for that widget, and the SSE stream in [ui.md](ui.md) already carries them. No new endpoint is needed. Things only the proxy knows already come from the proxy:
- queue depth and the retrying flag;
- loaded objects (claim checks minted);
- KV changes and values;
- denials;
- channel instances;
- the demo caches.

The parts that depend on kagent telemetry, with their fallbacks if it doesn't deliver:

| Widget part | Telemetry source | If telemetry fails |
| --- | --- | --- |
| Bypass turns (start/end) | `invoke_agent` span | The proxy's demo handler waits for the `SendMessage` response and emits `collab.turn.ended` itself |
| Review text (backup only) | `gen_ai.output.messages` | `demo_post_review` is the primary source; nothing else is needed |
| Busy during bypass turns | Substrate actor state | Unknown until the response returns, shown as "request in flight" |
| Tool calls inside a turn | `execute_tool` spans | Only proxy-side `mcp.tool/*` spans, which cover every collab tool anyway |

## Integration tests for this component

Named per [test-strategy.md](test-strategy.md).
- `contract: telemetry/queue-context`. With an in-memory span exporter (`tracetest.SpanRecorder`) and the fake controller: enqueue, two busy attempts, accept. Assert `a2a.deliver` parent = `a2a.enqueue`, two `a2a.attempt busy` events, an outgoing `traceparent` naming `a2a.deliver`, and the `session_previous` link on the second turn.
- `contract: telemetry/parent-source`. An MCP call with `traceparent` gives `header`. Without it, during a recorded turn, `session_turn`. With neither, `none`, a root span.
- `contract: telemetry/auto-reply`. An auto-reply enqueue is a child of the callee's deliver and has `collab.reply_to_message_id`.
- `contract: telemetry/channel-fanout`. One `channel.publish` gives N `a2a.enqueue` children, each in the same trace.
- `contract: telemetry/attributes`. Every `mcp.tool/*` span carries `gen_ai.conversation.id` and `gen_ai.agent.id`, and every log event carries trace context.
- `contract: liveview/tap`. Send OTLP `ExportTraceServiceRequest` fixtures (recorded from spike runs: an `invoke_agent` span with content, a Substrate state log) to the tap. Assert the view-model deltas. Malformed and unknown spans are ignored without error. A tap with no subscribers drops data.
- `contract: liveview/tap-down`. The collector config test (`otelcol validate`) passes, and with the tap endpoint unreachable, the `otel-lgtm` export still succeeds. This runs against an `otelcol-contrib` testcontainer and a fake OTLP sink.
- `e2e` (every phase): the acceptance tests assert one trace per button press through the Tempo API (S-OBS-2 as a test).
