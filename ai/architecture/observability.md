# Observability

Names follow the central [glossary](../glossary.md). This file covers what emits telemetry, where it goes, which spans and attributes make a cross-session chain readable as one trace, and how the live view in `/ui` gets its data (from the proxy, not from telemetry). The UI side is in [ui.md](ui.md). Test tiers are named in [test-strategy.md](test-strategy.md).

Source facts are cited from kagent v1.0.1 (`/tmp/ref/kagent`) and Substrate v1.0.0 (`/tmp/ref/substrate`).

## Goals

- Traces and logs from phase 0 (foundations and spikes), with every pod's logs in one place (Loki). Nobody should need `kubectl logs` pod by pod.
- A chain such as session -> session -> automatic reply, including queued retries and channel fan-out, appears as **one trace** in Tempo.
- Traces and central logs are for **debugging and Grafana links**. The visualizer is driven by the proxy's own live event stream, because every send, reply, channel delivery, queue change, turn start and end, KV change, claim check and denial passes through the proxy. Traces are batched and not real time, so they are never the animation source.
- Content capture is off. Message text, including reply text, comes only from the messages the proxy forwards.
- Nothing is retained across a restart.

## Pipeline

```
 agent runtimes (Substrate actors, kagent harness)  --OTLP HTTP-->+
 kagent-controller                                   --OTLP gRPC-->|
 collab proxy (traces, logs, metrics)                --OTLP gRPC-->|    collab-collector     --OTLP-->  otel-lgtm
 agentgateway (traces, AgentgatewayPolicy)          --OTLP gRPC-->|  (otelcol-contrib,                 Tempo / Loki / Prometheus
 Substrate components (actor events)  --stdout or OTLP-->          |   DaemonSet)                       Grafana :3000
 every pod's stdout/stderr (/var/log/pods)    --filelog-->         +
```

There is no telemetry path back into the proxy. The proxy has no OTLP receiver.

### Components

| Piece | What | Where |
| --- | --- | --- |
| `otel-lgtm` | `grafana/otel-lgtm:0.41.2` (pinned; not `latest`). It bundles a collector, Tempo, Loki, Prometheus, Pyroscope and Grafana. Storage is emptyDir, so data is lost on restart, which is accepted. | Deployment and Service `otel-lgtm.observability.svc`. Ports: 3000 Grafana, 4317/4318 OTLP, 3200 Tempo, 9090 Prometheus. Our own manifest also exposes 3100 Loki (the upstream `k8s/lgtm.yaml` Service does not). |
| `collab-collector` | `otel/opentelemetry-collector-contrib`, pinned. It is the only OTLP endpoint that producers are configured with. | DaemonSet in `observability`; the kind cluster has one node. Service `collab-collector.observability.svc:4317` (gRPC) and `:4318` (HTTP). Health on `:13133`. |

We put our own collector in front of otel-lgtm, rather than pointing producers at `otel-lgtm` directly, for two reasons:
1. It tails pod logs (`filelog`), which the bundled collector does not do.
2. It hides the otel-lgtm layout from kagent's config. If otel-lgtm is replaced, nothing else changes.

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
      # runs inside the sandbox: FQDN only (short names don't resolve there), OTLP over HTTP
      traces:  { endpoint: http://collab-collector.observability.svc.cluster.local:4318/v1/traces,  protocol: http/protobuf }
      metrics: { endpoint: http://collab-collector.observability.svc.cluster.local:4318/v1/metrics, protocol: http/protobuf }
      # content capture is left unset (off): no prompt or output text in spans
```

Notes, all from `telemetry.md`:
- An absent signal is disabled. The logs exporter on the runtime is harmless, but kagent's Go and Python logs are single-line JSON on stdout and are not bridged to OTLP. We collect them with `filelog`.
- The endpoint must be a **DNS name**. Substrate v1.0.0 rejects literal IP allowlists (`docs/architecture/runtime-and-lifecycle.md`). The compiler adds the runtime's OTLP endpoint to its egress destinations.
- The runtime endpoints must be the **FQDN** (`<svc>.<ns>.svc.cluster.local`), over OTLP HTTP (`:4318/v1/<signal>`, `http/protobuf`). Measured twice in phase 0: short Service names don't resolve inside the sandbox, and for OTLP the failure is **silent** (no spans, nothing in the egress logs) ([../spikes/README.md](../spikes/README.md)). The same rule applies to every URL a session uses: the RemoteMCPServer URL, the upload claim URL and the RustFS host ([object-store.md](object-store.md)). The controller and the proxy run outside the sandbox, so their short names work.
- `OTEL_PROPAGATORS=tracecontext` is a runtime default. Baggage is not needed, so leave it off.
- Keep SDK sampling parent-based AlwaysOn. The collector does no sampling: at demo volume we keep 100%.
- The controller's own env overrides, if a spike needs them, go in `controller.env`. A runtime's go in `Harness.spec.env`, within Substrate's 32-variable budget.
- The kagent UI pod is not in scope.

What kagent then emits for a kagent harness turn (`telemetry.md` §"Who emits what", row Go ADK; confirmed by the phase-0 trace check). The service name is the Agent name, with resource `kagent.runtime=adk-go`:
- an `otelgrpc`/`otelhttp` SERVER span, parent of:
- `a2a.request` (scope `go/adk/pkg/a2a/server`), with `gen_ai.agent.name` (hyphenated), `gen_ai.agent.id` (`ns/name`), `gen_ai.conversation.id` (= session ID = A2A contextId, also on every span below), `a2a.task.id`, `a2a.task.state`, `kagent.invocation.segment` and `user.id`. With `returnImmediately` it ends when `SendMessage` returns the submitted task (0.4–1.6 s, measured in phase 0), while the turn runs on under it; the turn's end is the runtime's last `TaskStoreService/SettleTask`. It is the parent of:
  - the ADK's `invoke_agent <agent_underscored>` (scope `gcp.vertex.agent`; hyphens in the Agent name become underscores, so `invoke_agent pr_reviewer`), parent of:
    - `generate_content <model>`, with usage, and below it the Anthropic SDK's `anthropic.messages.create` (`gen_ai.operation.name=chat`, the same usage again);
    - `execute_tool <tool>`, with `gen_ai.tool.name` (e.g. `a2a_send`).
- There is no second service: the kagent harness has no native CLI process.
- The Go ADK records tool arguments and results on spans as `gcp.vertex.agent.tool_call_args` and `gcp.vertex.agent.tool_response`, whatever the capture setting (`telemetry.md`; google/adk-go#1634). They would carry claim URLs and KV values into Tempo, so `collab-collector` deletes them (processor `transform/drop_tool_payloads`, [Collector pipelines](#collector-pipelines)).

Measured in phase 0 on the kagent harness (trace continuity, Agent `adk-a`): one trace id, taken from the caller's `traceparent`, holds the controller spans, then the runtime's `a2a.request`, `invoke_agent adk_a`, `generate_content claude-haiku-4-5`, `anthropic.messages.create` and TaskStore calls (service `adk-a`). Usage for a one-line answer: 1,869 input tokens, 34 output, 0 cache and **0 reasoning tokens**. Re-run on the switched config (`echo-b` on `kagent-default` with `collab-haiku`, 2026-11-30): a one-`bash`-call turn is one trace with no orphan root, services `kagent-controller` and `echo-b`, two `generate_content` spans with 1,719 and 1,785 input tokens and 0 reasoning tokens each. Before `transform/drop_tool_payloads` was added, `execute_tool bash` carried `gcp.vertex.agent.tool_call_args` and `tool_response` in Tempo; after, neither is there. Reasoning is off: the ADK Anthropic path sends no thinking option, and kagent v1.0.1 has no ModelConfig field for it ([agents-and-harness.md](agents-and-harness.md)).

**Cost hint.** A trivial kagent-harness turn sends about 1.9k input tokens, with no large harness system prompt. At Haiku rates that is well under a cent per turn. (The Claude harness sent about 22k, mostly its cached system prompt.)

### Substrate

Substrate's `otel.*` values (`charts/substrate/values.yaml`) are left as `kagent install` sets them. Actor container stdout is wrapped as JSON with `labels."ate.actor.name"` etc. on the worker pod's stdout (`docs/guides/observability.md` §Logging), and `filelog` picks it up. The actor lifecycle events (`ate.actor.state_changed`, from ateapi) go to stdout unless OTLP logs are enabled, and are collected either way. kagent names a session's actor `session-<lowercase session id>` (`go/core/internal/substrate/client.go`, `ActorName`), so actor lines can be found per session in Loki. Substrate's own traces are head-sampled at 1%. We don't rely on them.

### The proxy's own telemetry

- Go OTel SDK. Resource: `service.name=kagent-collab`, `service.namespace=kagent`, `service.version`.
- Exports traces, logs (OTLP log records, through an `slog` bridge) and metrics to `collab-collector:4317` (config `telemetry.otlpEndpoint`, OTLP gRPC without TLS). It **also** writes the same logs as JSON to stdout, so `kubectl logs` works when the collector is down.
- Batch span processor delay is 200 ms and the metric export interval is 5 s.
- The live view does **not** read telemetry. Components hand their facts to `internal/liveview` directly, through `liveview.Sink` (see [Live view](#live-view-data-flow)). The spans and logs exist for Grafana.
- The proxy's MCP server (`/mcp`) and A2A front (`/agents/{ns}/{name}`) use `otelhttp`. Its gRPC client to the controller uses `otelgrpc`. Both inject and extract W3C `traceparent`.

### agentgateway

agentgateway fronts external A2A from clients other than the visualizer. Its tracing is configured from phase 0 (owner decision, 2026-11-30) with AgentgatewayPolicy `kagent-edge-tracing` on Gateway `kagent-edge` (`spec.frontend.tracing`, exporting to `collab-collector` by FQDN; YAML in [deployment-spec.md](../deployment-spec.md) 2.5). It starts a trace for a request without `traceparent` and continues an incoming one, and it propagates `traceparent` upstream. Its spans are required in S-OBS-1 and in the phase-0 trace check. The demo controls do not pass through agentgateway (they call the proxy's external entry in-process), so `demo.action/*` is always the root of a button press.

### Central logs for all pods

The `collab-collector` DaemonSet does this:
- It mounts the kind node's `/var/log/pods` read-only (hostPath). kind nodes have the normal kubelet layout.
- `filelog` receiver with `include: [/var/log/pods/*/*/*.log]`. It excludes its own pod, to avoid a loop. `start_at: end` applies on first start.
- The `container` operator parses CRI lines and sets `k8s.namespace.name`, `k8s.pod.name`, `k8s.container.name` and `k8s.pod.uid` from the path.
- A `json_parser` runs when the body starts with `{`, into the record's attributes. Then:
  - `trace_parser` moves `trace_id`/`span_id`/`trace_flags` onto the record's trace context, so kagent, Substrate and proxy lines join their traces (the key names kagent's `go/pkg/logging` and Substrate write; the proxy uses the same);
  - `severity_parser` maps `level` to severity;
  - the processor `transform/lift_ate_labels` lifts the keys of the `labels` map (Substrate's `ate.*`) to attributes and drops the map.
- `k8sattributes` adds labels. It associates by `k8s.pod.uid` only, as kagent's reference collector does (`telemetry.md` §"Reference collector"). A runtime runs inside a Substrate worker pod, so a connection IP would name the worker.
- `resource/service_name` sets `service.name` from the container name when no `service.name` is present.
- Export goes to `otel-lgtm` over OTLP. Loki's native OTLP ingest indexes `service.name`, `k8s.namespace.name`, `k8s.pod.name` and `k8s.container.name` as labels, so `{k8s_namespace_name="kagent"}` works in Grafana.

### Collector pipelines

| Pipeline | Receivers | Processors | Exporters |
| --- | --- | --- | --- |
| `traces` | otlp | memory_limiter, `transform/drop_tool_payloads`, batch (200 ms) | `otlp/otel-lgtm` |
| `metrics` | otlp | memory_limiter, batch | `otlp/otel-lgtm` |
| `logs` | otlp, filelog (container, json, trace and severity parsing) | memory_limiter, `transform/lift_ate_labels`, k8sattributes, `resource/service_name`, batch (200 ms) | `otlp/otel-lgtm` |

`transform/drop_tool_payloads` follows kagent's reference `transform/genai_content` (`examples/observability/collector-values.yaml`), cut down to the keys the Go ADK writes with capture off:

```yaml
transform/drop_tool_payloads:
  error_mode: ignore
  trace_statements:
    - context: span
      statements:
        - delete_matching_keys(span.attributes, "^gcp\\.vertex\\.agent\\.(llm_request|llm_response|tool_call_args|tool_response|data)$")
```

## Span model: one coherent trace

### Principles

- **Parent-child for causation.** Every message is caused by exactly one span: a tool call, a channel publish, a button press, or a task ending (automatic reply). The proxy stores that span's context with the message and makes the delivery its child. The callee's turn is then a child of the delivery through `traceparent` on `SendMessage`. One button press gives one trace, however many sessions and replies follow.
- **Links for association, not causation.** A delivery links to the previous delivery into the same target session (`collab.link=session_previous`), so you can walk a session's history across traces. kagent's own `resume_origin` links are untouched.
- **The queue carries context, not the session.** The queue item holds the `a2a.enqueue` `SpanContext`, so a message that waits 30 s and several retries is still delivered as part of the trace that sent it.
- **Async spans may outlive their parents.** Tempo renders this. No span is held open to "wait" for a reply other than `a2a.watch`, which ends when the callee's task ends. The reply is its own enqueue/deliver pair under `a2a.watch`.

### Spans the proxy adds

Span names and most attributes are fixed in the component files. This table puts them in one place. Owners: [mcp-layer.md](mcp-layer.md) and [identity.md](identity.md) for `mcp.tool/*` and `identity.resolve`, [a2a.md](a2a.md) for `a2a.*`, [channels.md](channels.md) for `channel.*`, [kv-store.md](kv-store.md) and [object-store.md](object-store.md) for KV and object events. This file owns `demo.action/*` and the cross-cutting rules.

| Span | Kind | Parent | Key attributes |
| --- | --- | --- | --- |
| `demo.action/<action>` | SERVER | none (root of a button press) | `collab.demo.action` (`pr`, `incident`, `probe`, `forget-sessions`, `kv-clear`), `collab.demo.repo` or `collab.demo.alert`, `collab.message_id`, `collab.target_agent`, `collab.target_session_id` (when cached) |
| `channel.setup` | INTERNAL (under `demo.action/*`) or SERVER (`POST /agents/{namespace}/{name}` from agentgateway) | `demo.action/*` or an external caller | `collab.channel`, `collab.channel_instance_id`. Children: one `kagent.CreateSession` CLIENT per listener, then the writer's `CreateSession` and `a2a.enqueue` |
| `mcp.tool/<tool>` | SERVER | the caller's `traceparent`, else the session's running turn (see below) | `collab.tool`, `collab.session_id`, `collab.agent`, `collab.decision` (`allow`/`deny`), `collab.mode` (`open`/`enforce`), `error.code` (the shared codes in the [glossary](../glossary.md#error-codes)), **`gen_ai.conversation.id`** (= `collab.session_id`) and **`gen_ai.agent.id`** (`ns/name`), so TraceQL joins proxy and kagent spans on one key; `collab.parent_source` |
| `identity.resolve` | INTERNAL | `mcp.tool/*` | `collab.identity.cache` (`hit`/`miss`), `error.code` on failure |
| `a2a.enqueue` | PRODUCER | `mcp.tool/a2a_send`, `channel.publish`, `channel.setup`, `demo.action/*`, or (automatic reply) the callee turn's `a2a.watch` | `collab.message_id`, `collab.message_kind` (`send`/`reply`/`channel`), `collab.in_reply_to` (replies), `collab.session_id` (sender), `collab.target_agent`, `collab.target_session_id`, `collab.root_id`, `collab.depth`, `collab.queue_depth` (after enqueue) |
| `a2a.deliver` | CONSUMER | the stored `a2a.enqueue` context | the same message attributes. Events `a2a.attempt {outcome: busy, accepted or failed; attempt: n}`. Link `session_previous`. Ends when kagent accepts `SendMessage`, or when the message fails. |
| `a2a.watch` | INTERNAL | `a2a.deliver` | Opens on accept, ends when the task watcher sees the task leave `submitted`/`working`, and emits `collab.turn.ended`. `a2a.task.id`, `a2a.task.state`. |
| `channel.publish` | INTERNAL | `mcp.tool/channel_publish` | `collab.channel`, `collab.channel_instance_id`, `collab.message_id`, listener count. One `a2a.enqueue` child per listener. |
| KV and object spans | INTERNAL | `mcp.tool/kv_*`, `mcp.tool/object_fetch`, `mcp.tool/object_upload` | Span event and log `collab.kv.change` (`collab.store`, `collab.key`, `collab.op`, `collab.version`, `collab.session_id`, `collab.agent`; no value). Logs `collab.object.fetch` and `collab.object.upload` (session, agent, store, object, decision, state). All carry `trace_id`. |

No span or log carries message bodies, reply text, payloads or KV values.

Proxy log events (OTLP log records with `event.name`, emitted inside the relevant span so they carry its trace context). They are for Grafana; the live view gets the same facts in-process:

| `event.name` | Emitted by | Records |
| --- | --- | --- |
| `collab.queue.changed` | a2a, when a session's count or retrying flag changes: in `a2a.enqueue` when a message is held, in `a2a.deliver` after an attempt | queue count and retrying flag per session (`collab.target_session_id`, `collab.target_agent`, `collab.queue_depth`, `collab.retrying`) |
| `collab.queue.deep` | a2a, at WARN, once each time a session's queue grows past `a2a.queue.warnDepth` (20) | `collab.target_session_id`, `collab.target_agent`, `collab.queue_depth`. The live view gets a `warning` with the same code; nothing is dropped |
| `collab.turn.ended` | a2a, at the end of `a2a.watch` | task ID, session, final task state |
| `collab.message.failed` | a2a, in `a2a.deliver` | a queued message kagent refused for a reason other than busy, or no answer within `a2a.sendTimeout`: message ID and kind, target, attempt, `error.code` (`failed_precondition` for a JSON-RPC refusal, `unavailable` for a timeout or an HTTP or transport failure) and the error text |
| `collab.session.created` | a2a, channels | `collab.session_id`, `collab.agent`, `collab.created_by` (`visualizer`, `channel-setup`, `a2a_send`), `collab.parent_session_id`, `collab.depth`, readable name |
| `collab.kv.change` | kv | store, key, op, version |
| `collab.object.fetch`, `collab.object.upload` | objects | claim checks minted; upload seen in the bucket |
| `collab.policy.decision` | policy | subject, verb, object, mode, rule index, allowed |
| `collab.policy.invalid` | policy | an access annotation that can't be parsed |
| `collab.demo.cache.changed` | demo | repo -> session and responder -> session caches |
| `channel.instance_created`, `channel.setup_failed`, `channel.publish` | channels ([channels.md](channels.md) §"Live-view events") | channel instances and failed setups |

Metrics (to Prometheus, for Grafana dashboards only; the live view does not read them): `collab.queue.depth` (gauge: every message held in every inbound queue, no session label), `collab.a2a.deliveries` (counter of delivery attempts by `collab.message_kind` and `outcome`, the `a2a.attempt` values `busy`, `accepted`, `failed`), `collab.policy.denials` (counter by primitive and verb), `collab.mcp.calls` (counter by tool and decision). Token usage comes from kagent's `gen_ai.client.inference.usage.*`.

### Carrying context through the queue

1. `a2a_send` runs inside `mcp.tool/a2a_send`. The forwarder starts `a2a.enqueue` as a child, puts its `SpanContext` in the queue item, and ends the span at once.
2. The delivery loop starts `a2a.deliver` with the stored context as parent (`trace.ContextWithRemoteSpanContext`), adds the `session_previous` link if there is a previous delivery, and calls `SendMessage` (with `returnImmediately`) and `traceparent` injected from `a2a.deliver`.
3. A busy rejection adds an `a2a.attempt` event and leaves the span open. The retry runs about every 3 s ([a2a.md](a2a.md)). On acceptance the span ends, and `a2a.watch` starts as its child. The task watcher polls `GetTask` about every 2 s, so `a2a.watch` and `collab.turn.ended` come up to about 2 s after the real task end.
4. The forwarder records, per target session, the `a2a.deliver` context of the running turn. It clears it at `collab.turn.ended`.
5. When the callee calls a proxy tool, the `mcp.tool/*` span parents on the incoming `traceparent` if there is one (`collab.parent_source=header`). Otherwise it parents on the recorded running turn of the calling session (`session_turn`). If neither exists, it is a new root (`none`), for example a turn started from the kagent UI.
6. When the callee's task ends, the automatic reply's `a2a.enqueue` is a child of the callee turn's `a2a.watch`. The reply, and the caller's next turn, stay in the same trace.

Step 5's fallback makes trace continuity independent of whether the runtime sends `traceparent` on MCP calls. The kagent harness's MCP client is `otelhttp`-wrapped (`go/adk/pkg/mcp/registry.go`), so `parent_source=header` is expected. Keep the fallback; spike S-OBS-2 records which one happens.

Resulting PR trace (one button press, session busy once):

```
demo.action/pr                               (proxy, root)
└ a2a.enqueue  kind=send                       -> pr-reviewer session 3f2a…
  └ a2a.deliver   [event a2a.attempt busy ×2, accepted]
    ├ SendMessage SERVER                       (kagent-controller)
    │ └ a2a.request                            (runtime, service pr-reviewer)
    │   └ invoke_agent pr_reviewer
    │     ├ generate_content claude-haiku-…
    │     │ └ anthropic.messages.create
    │     └ execute_tool object_fetch
    │       └ mcp.tool/object_fetch            (proxy; parent_source=header|session_turn)
    └ a2a.watch  state=TASK_STATE_COMPLETED
      └ a2a.enqueue  kind=reply in_reply_to=<PR request>  -> proxy (the review)
```

Incident trace: `demo.action/incident` -> `channel.setup` -> listener CreateSessions -> `a2a.deliver` (responder) -> `a2a.request` -> `invoke_agent platform_incident_responder` -> `execute_tool channel_publish` -> `mcp.tool/channel_publish` -> `channel.publish` -> three `a2a.enqueue kind=channel` -> `a2a.deliver` -> specialist `a2a.request` and `invoke_agent` (-> `mcp.tool/object_upload` from phase 5, objects) -> `a2a.watch` -> `a2a.enqueue kind=reply` to the responder -> `a2a.deliver` -> responder `a2a.request` (next turn) -> `a2a.watch` -> `a2a.enqueue kind=reply` to the proxy (reply to alert sender).

### Turns that don't pass through the proxy

A human chatting with a session in the kagent UI, or an external A2A client that agentgateway routes straight to the controller, starts a turn the proxy never sees. The demo controls never do this. Such a turn is not shown in the visualizer: it carried no message through the proxy and the task watcher does not watch it. The forwarder sees the session as busy, through kagent's rejections, and the 3 s retry covers it. The turn is still visible in Grafana through kagent's own spans and logs.

## Live view data flow

The live view is a **view model held in the proxy** (`internal/liveview`), fed only by the proxy itself. The browser talks only to its backend, the proxy ([ui.md](ui.md)), and gets a snapshot and then deltas over SSE. It never queries Tempo, Loki or Prometheus.

| Input | Path into the view model | Feeds |
| --- | --- | --- |
| Forwarder and task watcher | `liveview.Sink`, in-process | sessions, edges (send, reply, channel) and their text, queues, turn start (delivery accepted) and end (task watcher), failed messages, reviews (replies to demo PR requests) |
| Channels, KV, objects, policy, demo controls | `liveview.Sink`, in-process | channel instances, KV changes, loaded and uploaded objects, denials, demo caches |
| Proxy state reads | direct function calls | KV values (the `/v1/kv/{ns}/{name}` handler), objects (the `/v1/objects` handler), policy modes, CRD lists for Agents and Channels |
| The proxy's own root spans | in-process | "Recent traces" trace IDs in the System view |

KV values are not in telemetry (kv-store.md), so the view refetches the store on each KV change.

Facts the proxy lacks: only turns it did not start (above), which are not shown. If check S-OBS-7 finds another gap, use logs first, then traces, and name the case here.

The view model is in memory and bounded. It keeps the last 2,000 edges and messages, and all sessions seen since the proxy started. A proxy restart clears it, which is acceptable. Grafana deep links reach anything older.

### Grafana links

The UI opens these as deep links in a new tab:
- trace: `{grafana}/explore?left={"datasource":"tempo","queries":[{"queryType":"traceql","query":"<trace_id>"}]}`
- session logs: Loki `{service_name=~".+"} | json | gen_ai_conversation_id="<session>" or collab_session_id="<session>"`
- session traces: TraceQL `{ span.gen_ai.conversation.id = "<session>" || span.collab.target_session_id = "<session>" }`
- pod logs: `{k8s_namespace_name="<ns>", k8s_pod_name="<pod>"}`

## Phase-0 spike: trace continuity and live-view coverage

Run in phase 0 (foundations) on `kagent-collab-p0` after `kagent install`, otel-lgtm, the collector, agentgateway with its tracing policy, and a proxy skeleton with the minimal external entry, `a2a.enqueue/deliver` and the task watcher. Phase 0 has no demo buttons, so a request through the proxy's external entry plays the demo action. Use the kagent-harness test Agents `echo-a` and `echo-b` (Harness `kagent-default`). Record results in `ai/spikes/observability.md`. The owner moved two parts later (2026-11-30, bead `kc-ef8.2`): the full S-OBS-2 chain runs in phase 1 (A2A) (bead `kc-dtf.6`), and the live S-OBS-7 check at the phase 3 (channels) test gate (bead `kc-fd5.6`).

| ID | Test | Pass criteria |
| --- | --- | --- |
| S-OBS-1 | Export reachability. Controller, runtime (from inside a Substrate actor through egress), proxy and agentgateway each export to `collab-collector`. | Spans from each `service.name` are visible in Tempo within 10 s. The runtime spans include `a2a.request` and `invoke_agent echo_a` (the ADK writes hyphens as underscores), with `gen_ai.conversation.id` equal to the session ID (measured on the kagent harness: every runtime span carries it). agentgateway spans are **required**: a request through `kagent-edge` gives an agentgateway span that parents the controller's spans. |
| S-OBS-2 | Trace continuity across proxy-delivered A2A. **Phase 0 form:** one external-entry request -> echo-a's turn -> its `collab_whoami` call; note whether `mcp.tool/collab_whoami` got `parent_source=header`. **Full form, phase 1 (A2A):** one external-entry request (there is no demo button for the echo agents, so the request plays the demo action, as in phase 0) -> echo-a -> `a2a_send` -> echo-b -> automatic reply -> echo-a -> automatic reply to the proxy; note `parent_source` on `mcp.tool/a2a_send`. Run as `e2e: P1/s-obs-2-chain`; results in `ai/spikes/observability.md`. | All spans (phase 0: the proxy root, delivery, controller, runtime turn and MCP span; phase 1: both sessions and both of echo-a's turns) are in **one** trace ID in Tempo, with no orphan roots, in 5 of 5 runs. |
| S-OBS-3 | Turn-end lag. Compare the task watcher's `collab.turn.ended` with the end of the runtime's turn: its last `TaskStoreService/SettleTask` span (the runtime's `a2a.request` ends early, when `SendMessage` returns; measured in phase 0). | Measured; the watcher's lag is about the 2 s poll interval. |
| S-OBS-6 | Central logs. Loki has controller, proxy, agentgateway, Substrate and actor (worker pod) lines. JSON lines with `trace_id` join their trace in Grafana. | `{k8s_namespace_name="kagent"}` and an actor-label query both return lines. A proxy line links to its trace. |
| S-OBS-7 | Live-view coverage. Phase 0: a written map of every widget in [ui.md](ui.md) §"Widget data sources" to the `liveview.Sink` call that feeds it and the phase that emits it. Phase 3 (channels) test gate: run both scenario scripts and check that the proxy's own events cover every widget (object widgets again in phase 5 (objects)). | Every widget updates from the proxy's events alone. Any gap is named here with its source (logs first, then traces). |

(S-OBS-4, tap latency, and S-OBS-5, content capture, were dropped: there is no tap and content capture is off.)

All five must pass, each in the phase that runs it. If one fails, the spike records where and the owner decides; there is no fallback path.

## Integration tests for this component

Named per [test-strategy.md](test-strategy.md).
- `contract: telemetry/queue-context`. With an in-memory span exporter (`tracetest.SpanRecorder`) and the fake controller: enqueue, two busy attempts, accept. Assert `a2a.deliver` parent = `a2a.enqueue`, two `a2a.attempt busy` events, an outgoing `traceparent` naming `a2a.deliver`, and the `session_previous` link on the second delivery.
- `contract: telemetry/parent-source`. An MCP call with `traceparent` gives `header`. Without it, during a recorded turn, `session_turn`. With neither, `none`, a root span.
- `contract: telemetry/automatic-reply`. When the fake task completes, `a2a.watch` ends with `collab.turn.ended`, and the reply's `a2a.enqueue` is its child, with `collab.in_reply_to` set, in the same trace as the original send.
- `contract: telemetry/channel-fanout`. One `channel.publish` gives N `a2a.enqueue` children, each in the same trace.
- `contract: telemetry/attributes`. Every `mcp.tool/*` span carries `gen_ai.conversation.id` and `gen_ai.agent.id`, every log event carries trace context, and no span or log record contains a message body, reply text, payload or KV value.
- `contract: telemetry/collector`. The collector config test (`otelcol validate`) passes, and a span and a filelog line reach a fake OTLP sink. This runs against an `otelcol-contrib` testcontainer.
- `e2e` (every phase): the acceptance tests assert one trace per button press through the Tempo API (S-OBS-2 as a test).
