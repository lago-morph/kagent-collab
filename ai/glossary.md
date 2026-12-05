# Glossary: kagent collaboration primitives demo

This is the one glossary for the repo. Every spec, architecture file, manifest, test and piece of code uses these names exactly. If you need a new name, add it here first, then use it. Where this file and [owner-decisions.md](owner-decisions.md) disagree, the decisions win, and this file gets fixed.

The demo is a controlled demo, not a production system. There are no fallback states and no recovery paths: if something breaks, the demo breaks.

## Phases

Phases are cumulative. When a doc mentions a phase, it also says what the phase is.

| Phase | Name | Adds |
| --- | --- | --- |
| 0 | foundations and spikes | proxy skeleton, identity, otel-lgtm, minimal `/ui`, laptop deployment, the phase-0 spikes |
| 1 | A2A | `a2a_send`, automatic replies, the per-session queue, the caller envelope, the loop guard; scenario A without objects or KV |
| 2 | KV | `KVStore`; PR tips in KV |
| 3 | channels | `Channel`, channel setup, `channel_publish`; scenario C with the incident registry |
| 4 | enforcement for A2A, KV and channels | policy mode `enforce` for `a2a`, `channel`, `kv` |
| 5 | objects | `ObjectStore`, `object_fetch`, `object_upload`; PR context loading; incident reports |
| 6 | enforcement for object stores | policy mode `enforce` for `object` |
| 7 | polish | the EC2 demo for others, and the optional items |

Phases 4 and 6 are always fully built and tested. Only showing a denial on screen is optional.

## Objects and fields

| Term | Meaning |
| --- | --- |
| `collab.kagent.dev/v1alpha1` | API group and version of the collab CRDs. Categories `kagent` and `collab` |
| `api.kagent.dev/v1alpha3` | kagent's API group: `Agent`, `ModelConfig`, `Harness`, `RemoteMCPServer`, `EgressPolicy` |
| `Channel` (`chan`) | CRD: a static definition of pub-sub with one `spec.writer` and 1..16 `spec.listeners` (same-namespace Agent names). No `spec.access` |
| `KVStore` (`kvs`) | CRD: a shared key-value store. `spec.description`, `spec.access` |
| `ObjectStore` (`ostore`) | CRD: a set of objects in RustFS, seeded by `make demo-seed` or uploaded with `object_upload`. `spec.description`, `spec.access` |
| `spec.access` | List of RBAC-shaped rules `{verbs, subjects}` on KVStore and ObjectStore. Verbs `read`, `write` |
| `collab.kagent.dev/access` | Annotation on kagent's `Agent`: YAML rules listing which Agents this Agent **accepts A2A messages from**. One verb, `send`. It covers both opening a new session and sending to an existing one |
| `send` | The only verb in the Agent annotation: the subject may `a2a_send` to this Agent, with or without `session_id`. Automatic replies and channel deliveries are not checked against it |
| `read`, `write` | Verbs on KVStore and ObjectStore. ObjectStore: `read` = `object_fetch`, `write` = `object_upload` |
| `publish` | Implied Channel verb, held only by `spec.writer` |
| subject | `{kind: Agent, name, namespace?}` or `{kind: Agent, selector}` (a selector matches only in the object's namespace) |
| `collab.kagent.dev/role` | Agent label used by the demo: `reviewer`, `responder`, `specialist` |
| `Ready` | Condition. True/`StorageReady`; False/`StorageError` (ObjectStore, RustFS) or `WriterConflict` (two Channels share a writer) |
| `ResolvedRefs` | Channel condition. False/`AgentNotFound`. Doesn't affect Ready |
| `InvalidAccessAnnotation` | Warning Event reason on an Agent whose annotation can't be parsed |
| policy mode | Per primitive (`a2a`, `channel`, `kv`, `object`): `open` (rules ignored) or `enforce`. Config `policy.mode.<primitive>`. No audit mode |

## Identity

| Term | Meaning |
| --- | --- |
| session | One kagent conversation, run in its own Substrate actor. Session ID = A2A `contextId` |
| actor JWT | Substrate-minted token injected by the egress gateway. `sub` = `actor/<atespace>/session-<uuid>` |
| `kagent-collab`, `kagent-agent-info` | The two audiences on the proxy's RemoteMCPServer `actorJwt`: the proxy verifies the first, kagent's `ResolveAgentIdentity` the second |
| Principal | The resolved caller: session ID, actor UID, Agent `{namespace, name, uid, labels}`, runtime revision |
| owner identity | The user the proxy acts as on controller calls, the same as the kagent UI's. The proxy sends the shared trusted-proxy JWT from Secret `kagent-collab-identity` (`iss: kagent-collab-demo`, `sub: admin@kagent.dev`). There is no insecure mode |
| owner lookup shim | `ListSessions{all_creators, agent}` matched on session ID. The only shim |
| `short_id` | Last 8 hex characters of a session UUID (random in UUIDv7; the first 8 are a timestamp that sessions created close together share). Shown wherever the visualizer shows a session's short ID, and the KV key prefix in scenario A |

## A2A and channels

| Term | Meaning |
| --- | --- |
| collab proxy | The one new process (Deployment and Service `kagent-collab`, namespace `kagent`). It serves the MCP tools, forwards A2A, sends automatic replies, hosts channel instances and stores, and is the visualizer backend |
| caller envelope | First line of every message the proxy delivers: `[collab] from agent=<ns>/<name> session=<uuid> kind=<send\|reply\|channel> message=<message_id>`, plus ` channel=<ns>/<name>` on channel deliveries and ` in_reply_to=<message_id> task=<task_id>` on replies. External senders appear as `agent=external session=-`. The same fields go in the A2A message metadata with the line's values: `collab.agent`, `collab.session_id`, `collab.message_kind`, `collab.message_id`, `collab.channel`, `collab.in_reply_to`, `collab.task_id` |
| message kind | `send` (an `a2a_send`, or a request through the external entry), `reply` (an automatic reply) or `channel` (a channel delivery) |
| `message_id` | The ID the proxy gives every message. `a2a_send` and `channel_publish` return it; a reply names it in `in_reply_to`, so a caller that sent to several agents can match each reply |
| automatic reply | When the callee's task for a `send` or `channel` message ends, the proxy delivers the callee's final output to the caller as a `kind=reply` message, through the caller's queue. The reply carries all of the task's artifact parts verbatim and unsanitized, including tool-call and tool-result data parts (same parts, same order, same content, never joined, trimmed or filtered), or the `status.message` parts, also verbatim, if the artifacts have none; the only addition is the proxy's caller envelope part in front ([architecture/a2a.md](architecture/a2a.md#how-replies-work)). On delivery into the caller's session each data part goes out as a text part holding its data JSON exactly as received, so kagent doesn't take it for the caller's own tool call; the proxy's record and the visualizer keep the data parts (owner, 2026-12-05, [architecture/a2a.md](architecture/a2a.md#reply-delivery-form)). Receivers never `a2a_send` back; their turn output is the reply. A reply never earns a reply. If the caller is external (the visualizer), the reply comes back to the proxy and the visualizer shows it |
| `in_reply_to` | Envelope field on a reply: the `message_id` it answers. For a channel delivery that is the publish's `message_id` |
| task watcher | The proxy's poll of kagent's `GetTask` (about every 2 s) for each task it started, until the task leaves `submitted`/`working`. It reads kagent's store and never wakes the callee. It also tells the queue that the session's turn ended |
| inbound queue | Per-session FIFO in the proxy, in memory, one delivery in flight. A busy session is retried about every 3 s, in order, and the next message goes as soon as the task watcher sees the turn end. During normal operation no message is ever dropped |
| failed message | A queued message that kagent refused for a reason other than busy. It is logged (`collab.message.failed`) and shown as a failed edge; the demo is broken at that point. There is no notice to the sender and no automatic reply |
| provenance record | Per proxy-created session: parent, root, depth, creator session. Written before the first send |
| root | The first session of a chain. The loop guard counts per root |
| hop | A message's position in a chain: the hop of the message that started the sending session's running turn, plus one. External-entry messages have hop 0 |
| loop guard | Spend limits: `a2a.loopGuard.maxDepth` (default 8), `a2a.loopGuard.maxFanoutPerRoot` (default 64), off with `a2a.loopGuard.enabled: false`. The kind cluster runs 4 and 8 as its only config (phase 1 (A2A) owner decision 2). Read once at proxy start, no hot reload |
| refused edge | The live view's record of an `a2a_send` the loop guard stopped: an `edge` with status `refused` and `loopGuard: {limit, value, max, rootId}`. Never queued or sent. The visualizer shows it as the loop-guard warning-pill row ([architecture/ui.md](architecture/ui.md)) |
| external entry | The proxy's A2A endpoint `POST /agents/{ns}/{name}`. agentgateway routes writer-Agent traffic to it by path (it can't route on the A2A body); the demo controls call the same code in-process. For external requests the proxy itself is the caller that receives the automatic reply |
| channel instance | A runtime, in-proxy pub-sub group: one writer session plus one listener session per listener Agent. Not a Kubernetes object |
| channel setup | What the proxy does for a sessionless request to a writer Agent: create the listener sessions, create the instance, send to a new writer session, return its session ID. All or nothing |
| writer session, listener session | Sessions in a channel instance. A listener session belongs to exactly one instance |

## Objects and demo

| Term | Meaning |
| --- | --- |
| claim check | A short-lived (about 5 min) URL minted by the proxy, plus a ready-to-run busybox `command`. A **download claim check** (`object_fetch`) is a presigned RustFS GET. An **upload claim check** (`object_upload`) is a single-use token URL on the proxy, `POST /v1/claims/{token}`, which the session posts the base64-encoded tarball to with `wget --post-file` (`Content-Type: application/base64`); the proxy decodes it, checks its size and writes it into RustFS |
| collab bucket | RustFS bucket `kagent-collab`. Keys `objectstores/<ns>/<store>/<object>.tar.gz` |
| loaded object | An object a session fetched with `object_fetch` (state `issued`) |
| uploaded object | An object a session uploaded with `object_upload`: state `issued` when the claim check is minted, `uploaded` once the proxy has written it to RustFS |
| upload directory | `/data/workspace/upload/<store>/<object>/`: what the session writes before it runs the upload `command` |
| visualizer | Our `/ui` app: live graph, queues, KV, loaded and uploaded objects, message boxes and demo controls |
| visualizer backend | The collab proxy itself (`/ui/api/*`). There is no separate backend service ([architecture/ui.md](architecture/ui.md)) |
| live view | The data behind the visualizer, held in the proxy (`internal/liveview`) and fed by the proxy's own record of everything that passes through it |
| review | In scenario A, the `pr-reviewer` session's automatic reply to a PR request. The reviews box shows these replies |
| demo controls | `POST /ui/api/demo/*` buttons that play the webhook handler and the alert sender. Every button sends a real message, and the automatic reply comes back to the proxy |
| demo caches | repo → session (scenario A) and responder → session (scenario C), held in the proxy |
| policy probes | Optional buttons that ask an agent to try something it is not allowed to do, so a denial shows on screen |

## Demo cast

| Name | What |
| --- | --- |
| scenario A | PR review. Agent `pr-reviewer`; fictional repos `A` and `B`; KVStore `pr-tips`; ObjectStore `pr-context` |
| scenario C | Incident response. Writer Agents `platform-incident-responder` and `edge-incident-responder`; specialists `kubernetes-specialist`, `infrastructure-specialist`, `security-specialist`; KVStore `incident-registry`; ObjectStore `incident-reports` |
| `platform-incidents` | Channel: writer `platform-incident-responder`, listeners `kubernetes-specialist`, `infrastructure-specialist`, `security-specialist` |
| `edge-incidents` | Channel: writer `edge-incident-responder`, listeners `infrastructure-specialist`, `security-specialist` |
| `pr-context` objects | `repo-a-snapshot`, `repo-a-architecture`, `repo-b-snapshot`, `repo-b-architecture`, `coding-standards` (seeded) |
| `incident-reports` objects | `<incident_id>-<specialty>`, for example `inc-0001-kubernetes`, uploaded by specialists. `write` for role `specialist`, `read` for role `responder` |
| `echo-a`, `echo-b` | Test Agents used by spikes and contract-level e2e tests |
| `echo-relay` | Phase-1 e2e test only (`P1/loop-guard`): an Agent that, given `{"relay": n}` with n > 0, calls `a2a_send` to itself with `{"relay": n-1}`, so a chain grows one hop per turn until the loop guard refuses it ([plans/phase-1.md](plans/phase-1.md)). Approved by the owner on 2026-12-04 (`kc-dtf.2`, question 3) |
| `echo-one-audience`, RemoteMCPServer `collab-one-audience` | Phase-0 e2e test only: an Agent whose MCP server points at the proxy with `actorJwt.audiences: [kagent-collab]` alone, so `ResolveAgentIdentity` must refuse its token and the proxy must answer `unauthenticated` ([architecture/identity.md](architecture/identity.md#integration-tests)). Applied by the test and deleted after it |

## Tools

Collab tools: `collab_whoami`, `collab_list`, `a2a_send`, `channel_publish`, `kv_get`, `kv_list`, `kv_put`, `kv_delete`, `object_fetch`, `object_upload`. Schemas are in [architecture/mcp-layer.md](architecture/mcp-layer.md). There is no `a2a_get_task`, `a2a_wait`, `a2a_cancel`, `a2a_list_sessions`, `channel_read` or `demo_post_review`: replies arrive as messages, and the PR review is the reviewer's automatic reply.

The kagent harness also gives every session its own built-in tools, which are not ours and are not filtered by `tools[]`: `bash` (runs `bash -c` in `/data/workspace`; default timeout 60 s, `timeout_seconds` up to 600; output capped at 64 KiB), `read_file`, `write_file`, `edit_file`, `list_files` and `grep_file`. Its built-in `ask_user` is turned off cluster-wide with `config.runtimeDefaults.builtinTools.disableAskUser: true`, because a call would park the task in `input-required` with nobody to answer.

## Error codes

`invalid_argument`, `unauthenticated`, `permission_denied`, `not_found`, `conflict`, `failed_precondition`, `too_large`, `quota_exceeded`, `internal`, `unavailable` ([architecture/mcp-layer.md](architecture/mcp-layer.md#error-object)).

## Cluster resources

| Name | What |
| --- | --- |
| `kagent-collab` (ns `kagent`) | Proxy Deployment and Service: 8090 HTTP. No OTLP receiver |
| `kagent-controller.kagent:8083` | kagent controller, gRPC (h2c) and HTTP. 8080 is the UI |
| `kagent-front` | nginx trusted-proxy front for the kagent UI (`kagent-ui:8080`). Injects the shared JWT. Not a login. `/ui` is served by the proxy itself, not through the front |
| Secret `kagent-collab-identity` | Key `token`: the shared unsigned owner JWT, used by `kagent-front` and the proxy |
| Gateway `kagent-edge` | agentgateway front door for external A2A (:8080) |
| AgentgatewayPolicy `kagent-edge-tracing` | Turns on agentgateway's tracing for Gateway `kagent-edge` (`spec.frontend.tracing`), exporting OTLP to `collab-collector` by FQDN. From phase 0; its spans are required in the phase-0 trace check |
| HTTPRoute `collab-writers` | `/agents/kagent/<writer>` → `kagent-collab:8090` |
| HTTPRoute `kagent-a2a` | the rest of `/agents/` → `kagent-controller:8083` |
| RemoteMCPServer `collab` | The proxy's MCP server for agents. `actorJwt.audiences: [kagent-collab, kagent-agent-info]` |
| ModelConfig `collab-haiku` | Anthropic `claude-haiku-4-5`, `stream: false`. Reasoning is off: the kagent harness sends no thinking option to Anthropic, and kagent v1.0.1 has no setting for it |
| Harness `kagent-default` | kagent's own kagent harness (Go ADK runtime, image `golang-adk`), rendered by `kagent install`. Every demo Agent uses it; we create no Harness of our own |
| Service `collab-rustfs` (ns `ate-system`) | Our own Service in front of RustFS: port 80 → targetPort 9000, selector `app=rustfs`. The proxy presigns against `http://collab-rustfs.ate-system.svc.cluster.local` with no port, because the egress gateway strips the port from `Host` (SigV4 then fails with 403) and short names don't resolve in the sandbox |
| EgressPolicy `collab-rustfs` | Origin `http://collab-rustfs.ate-system.svc.cluster.local`: lets sessions reach RustFS for download claim checks. Used by `pr-reviewer` and the responders (phase 5, objects); uploads go to the proxy, so the specialists don't need it |
| NetworkPolicy `collab-rustfs-ingress` (ns `ate-system`) | Lets the egress gateway (`atenet-egress` pods) and namespace `kagent` (the proxy and the seed Job) reach RustFS on 9000. Confirmed necessary in the phase-0 spikes; applied from phase 5 (objects), like Service `collab-rustfs`, EgressPolicy `collab-rustfs` and Secret `collab-rustfs-credentials` |
| `A2A-Version: 1.0` | HTTP header the proxy sends on every A2A call to the controller. Without it the controller answers `-32009 VERSION_NOT_SUPPORTED` |
| busy signal | JSON-RPC error `-32004` with the message "resource conflict" (reason `UNSUPPORTED_OPERATION`, returned at once when the target session is running a task) or "input was not accepted; retry after the session becomes available" (reason `KAGENT_SEND_NOT_ACCEPTED`: another dispatch held the session, or the runtime call failed before the input was taken). The queue's only retry signal. Code and message must both match: the other `-32004` messages (a session mid-lifecycle, an Agent with no successful revision) are ordinary errors |
| Secret `collab-rustfs-credentials` | RustFS credentials for the proxy and the seed Job |
| Job `collab-demo-seed`, ConfigMap `collab-demo-objects` | `make demo-seed` object seeding |
| ConfigMap `collab-prompts`, ConfigMap `collab-test-prompts` (ns `kagent`) | The Agents' system prompts: demo prompts from `demo/prompts/<agent>.p<n>.md`, test prompts from `test/e2e/manifests/prompts/<agent>.p<n>.md`. Written by `make demo-up` step `agents`, which points each Agent at its newest prompt for `PHASE` ([deployment-spec.md](deployment-spec.md) §2.9) |
| image preload | `make demo-up` step `images`: the third-party images in `deploy/kind/preload-images.txt`, pinned by digest, pulled into the host's Docker once and put on the kind node, so a rebuild needs the network for them only the first time. kagent's own images stay with `kagent install` ([deployment-spec.md](deployment-spec.md) §2.10; phase 1 (A2A) owner decision 5) |
| `collab-collector` (ns `observability`) | OTel Collector DaemonSet, the only OTLP endpoint producers use. Tails pod logs and exports to otel-lgtm. Its processor `transform/drop_tool_payloads` deletes the tool arguments and results the Go ADK records on spans; `transform/lift_ate_labels` lifts Substrate's `labels."ate.*"` on pod-log lines to attributes. Config in `deploy/manifests/observability/collector/config.yaml` |
| `otel-lgtm` (ns `observability`) | Grafana all-in-one: Tempo, Loki, Prometheus, Grafana |
| kind cluster `kagent-collab-p<n>` | The laptop cluster for phase n, for example `kagent-collab-p0` for phase 0 (foundations). Each phase builds a new one from scratch with `make demo-up demo-seed PHASE=<n>`, reruns the earlier phases' e2e tests on it, and then deletes the previous phase's cluster (`make demo-down PHASE=<n-1>`). Context `kind-kagent-collab-p<n>`, kubeconfig `~/.kube/kagent-collab-p<n>.yaml`. kind 0.33.0, node image `$(ai-sandbox-kind-image)` (Kubernetes 1.37.0). The phase-0 spikes used `kagent-collab-dev`; the old name `kagent-collab-demo` is retired ([plans/phase-0.md](plans/phase-0.md) §9). Make targets `demo-up`, `demo-seed`, `demo-reset`, `demo-down`, `demo-forward`, `demo-status`, `demo-smoke`, `bin/kagent` |

## Telemetry names

The visualizer is driven by the proxy's own live event stream, because every send, reply, channel delivery, queue change, KV change, claim check and denial passes through the proxy. Traces are not real time, so they are never the animation source. Traces and central logs are for debugging, and the UI links to Grafana. Only where the proxy lacks a fact may the live view use logs, then traces; the phase-0 widget map found no such widget needed (turns the proxy did not start are not shown), and the live check at the phase 3 (channels) test gate confirms it. Content capture is off; message text always comes from the messages the proxy forwards.

| Name | Kind |
| --- | --- |
| `mcp.tool/<name>` | SERVER span per tool call. Child `identity.resolve` |
| `a2a.enqueue` (PRODUCER), `a2a.deliver` (CONSUMER), `a2a.watch`, `channel.setup`, `channel.publish`, `demo.action/<name>` | spans |
| `collab.session_id`, `collab.agent`, `collab.tool`, `collab.decision`, `collab.mode`, `error.code`, `gen_ai.conversation.id`, `gen_ai.agent.id`, `collab.message_id`, `collab.message_kind`, `collab.in_reply_to`, `collab.target_session_id`, `collab.target_agent`, `collab.root_id`, `collab.depth`, `collab.queue_depth`, `collab.parent_source`, `collab.identity.cache` (`hit`/`miss`, on `identity.resolve`), `collab.demo.action` (`pr`, `incident`, `probe`, `forget-sessions`, `kv-clear`), `collab.demo.repo`, `collab.demo.alert` (on `demo.action/*`) | span attributes |
| `a2a.attempt` (with `outcome` = `busy`, `accepted` or `failed`, and `attempt` = n) | span event on `a2a.deliver` |
| `a2a.task.id`, `a2a.task.state` | span attributes on `a2a.watch` (the same names as kagent's runtime `a2a.request` span) |
| `collab.created_by`, `collab.parent_session_id`, `collab.session_name` (the readable name) | log attributes of `collab.session.created` |
| `collab.demo.action`, `collab.demo.repo`, `collab.target_session_id` | log attributes of `collab.demo.cache.changed` (a forget has only the action) |
| `collab.message_id`, `collab.queued`, `collab.queue_position` | metadata on the external entry's response Message |
| `collab.target_session_id`, `collab.target_agent`, `collab.queue_depth`, `collab.retrying` | log attributes of `collab.queue.changed` (`collab.queue.deep` has the first three) |
| `collab.agent`, `collab.session_id`, `collab.message_kind`, `collab.message_id`, `collab.channel`, `collab.in_reply_to`, `collab.task_id` | metadata on every message the proxy delivers: the caller envelope's fields, with the line's values |
| `collab.policy.decision`, `collab.policy.invalid`, `collab.kv.change`, `collab.object.fetch`, `collab.object.upload`, `collab.message.failed`, `collab.queue.changed`, `collab.queue.deep` (WARN: a queue past `a2a.queue.warnDepth`; also the live-view warning code), `collab.turn.ended`, `collab.session.created`, `collab.demo.cache.changed` | log events (no message text) |
| `channel.instance_created`, `channel.setup_failed`, `channel.publish` | channel log events |
| `collab.link=session_previous` | span link attribute |
| `a2a.request`, `invoke_agent <agent_underscored>`, `generate_content <model>`, `anthropic.messages.create`, `execute_tool <tool>` | kagent-harness runtime spans (service = Agent name). `a2a.request` carries `gen_ai.agent.id`, `a2a.task.id`, `a2a.task.state`, `kagent.invocation.segment`; the ADK writes the agent name with hyphens as underscores (`invoke_agent pr_reviewer`). Not ours: listed because tests and the trace tree name them |
| `gcp.vertex.agent.tool_call_args`, `gcp.vertex.agent.tool_response` | Span attributes the Go ADK records with tool arguments and results whatever the capture setting (google/adk-go#1634); `collab-collector` deletes them (`transform/drop_tool_payloads`) before export |
| `session`, `edge`, `turn`, `kv`, `objects`, `review`, `denial`, `caches`, `policy`, `warning`, `trace`, `resync` | SSE event types on `/ui/api/events` (ids `<epoch>.<seq>`) |
| `collab.queue.depth` (gauge), `collab.a2a.deliveries`, `collab.policy.denials`, `collab.mcp.calls` (counters) | proxy metrics, for Grafana dashboards only ([architecture/observability.md](architecture/observability.md)) |

## Config keys

| Key | Default | Owner |
| --- | --- | --- |
| `policy.mode.{a2a,channel,kv,object}` | `open` | policy |
| `identity.{issuer, caFile, audience, clockLeeway, cacheTTL, controllerTimeout}` | `https://idp.ate-system.svc`, —, `kagent-collab`, 30s (60s on WSL), 60s, 5s | identity |
| `owner.tokenFile` | Secret mount `/etc/collab/identity/token` | identity |
| `kagent.controllerAddr` | `kagent-controller.kagent:8083` | identity, a2a |
| `mcp.{tools, callTimeout, maxRequestBytes}` | per phase, 25s, 1 MiB | MCP layer |
| `a2a.queue.retryInterval`, `a2a.queue.warnDepth` | 3s, 20 | a2a |
| `a2a.sendTimeout`, `a2a.createTimeout` | 15s, 20s | a2a, channels |
| `a2a.watch.pollInterval` | 2s | a2a |
| `a2a.loopGuard.enabled`, `a2a.loopGuard.maxDepth`, `a2a.loopGuard.maxFanoutPerRoot` | true, 8, 64 | a2a |
| `config.runtimeDefaults.builtinTools.disableAskUser` (kagent Helm value) | `true` in `deploy/kind/kagent-values.yaml` (kagent's default is `false`) | deployment |
| `limits.objects.presignSeconds`, `limits.objects.maxBytes` | 300, 16 MiB | object store |
| `phase` | 0 (the deployment sets the phase being shown, 0..7) | proxy (snapshot `phase`; the `mcp.tools` default) |
| `grafanaBaseUrl` | `http://localhost:3000/grafana` (EC2: `https://<demo-host>/grafana`) | admin (`/ui/api/health`) |
| `telemetry.otlpEndpoint` | `collab-collector.observability.svc:4317` (OTLP gRPC, plaintext) | telemetry |

The `mcp.tools` default follows `phase`: `[core]` in phase 0 (foundations), plus `a2a` from phase 1 (A2A), `kv` from phase 2 (KV), `channel` from phase 3 (channels) and `object` from phase 5 (objects). The proxy reads the file `/etc/collab/config.yaml` (ConfigMap `kagent-collab`); a key it doesn't know is a startup error.

## Test tiers

`unit` (no I/O), `contract` (per-component integration, build tag `contract`, `make test-contract`, using fakecontroller, fakejwks, envtest and a RustFS testcontainer), `e2e` (per phase on kind with real Haiku, `make e2e PHASE=n`), `ui-component` (Vitest + MSW, Playwright component tests), `ui-e2e` (Playwright on Chrome). Tests are cited as `<tier>: <component>/<case>`. Make targets: `test`, `test-contract`, `ui-test`, `e2e`, `ui-e2e`, `acceptance`, `ui` ([architecture/test-strategy.md](architecture/test-strategy.md)).
