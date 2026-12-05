# Owner decisions for spec v0.3 (2026-11-28/29)

The source of truth for the v0.3 rewrite. Where these differ from `ai/spec.md` v0.2 or from the review files in `ai/reviews/`, **these win**. The review files are background for verified platform facts only. Bead history: `kc-5yj.12`, `kc-5yj.13`; the later owner answers of 2026-11-29 are in the comments on `kc-5yj.12.8` and are folded in below.

Implementers read this file first. Every name follows [glossary.md](glossary.md), the one glossary for the repo; a new name is added there first.

## Purpose and framing

- The prototype is an executable demo of an **abstraction and object model**: does it fit kagent, and does it work in real scenarios?
- The kagent maintainers already support doing this (two community meetings). Don't sell the idea.
- Not secure, not production, and nothing needs to survive a restart. It is for the owner's review on the laptop first, then for others on a throwaway EC2 instance.
- It is a **controlled demo**: no resilience machinery. No fallback states, background completion, undeliverable notices or recovery paths for crashes or deletes. If something breaks, the demo breaks, and that is fine.
- §0 keeps a short bullet list of the **core changes** adoption would need, to show they are small:
  - Enforcement would sit at the **egress gateway**, which calls back into the controller. That means a small controller change and no separate enforcement point.
  - The owner-only session lookup becomes "owner or allowed by policy".
  - A controller-set caller identity passed to the runtime.
  - Inbound A2A queues for sessions.
  - A configurable golden-image startup timeout. It is hard-coded at 30 s when kagent calls Substrate; it should be configurable, with a health endpoint, through Substrate.
- Drop all of these: the per-agent-memory comparison, the "kagent gaps" quotes, EP-1270, feedback forms, success metrics and selling machinery.
- **Discussion points for maintainers.** The spec lists these as open questions the demo exists to provoke:
  - What are the right semantics for a channel?
  - Inbound queue semantics per session (does an agent declare queue support and length?).
  - Session-level access, and "Teams": grouping agents, sessions, channels and stores, with a mix of per-request and long-lived sessions.
  - Discovery of shared sessions.
  - Networks of channels, where a listener is also a writer.
  - Separate permissions for opening a new session versus sending to an existing one.

## Object model

API group `collab.kagent.dev/v1alpha1`. kagent naming convention: plain PascalCase nouns, `categories=kagent` (plus `collab`), short names where they help.

| Object | Kind | Lifecycle | Access |
| --- | --- | --- | --- |
| Agent A2A grants | **Annotation** `collab.kagent.dev/access` on kagent's `Agent`, YAML, RBAC-shaped | with the Agent | One list: which Agents this Agent accepts A2A messages from, verb `send`, covering both a new session and an existing one. No `agent-sessions` scope: sharing belongs to Teams. |
| Channel | CRD `Channel` | The CRD is a static definition. Channel **instances** are dynamic, live inside the proxy, and are not Kubernetes objects. | The CRD names one **writer** Agent and 1..n **listener** Agents. That is the access model; there is no `spec.access`. |
| KV store | CRD `KVStore` | static (`kubectl apply`) | `spec.access` rules with verbs `read` and `write`; subjects are Agents, by name or label selector |
| Object store | CRD `ObjectStore` | static; initial objects are seeded with `make demo-seed`, and agents can upload with `object_upload` | `spec.access` with `read` (fetch) and `write` (upload) |

- **Rule:** anything that would naturally be a field on an existing kagent CRD goes in an annotation on it. It can't be validated at admission, and that is accepted.
- **Never** create a new CRD just because kagent's CRDs can't take new fields. So there is no AgentAccessPolicy.
- Agents namespace their own keys inside a store, for example with prefixes.
- Policy modes per primitive are **open | enforce**. No audit mode.
- Label-selector subjects are allowed for any verb; the read-only restriction was cut.
- One line each, replacing cut machinery:
  - "Not a secure demo: enforcement is advisory against a compromised session; core fixes this."
  - Known limitation: Substrate egress caches actor JWTs by actor name (agent-substrate/substrate#2208). Never recreate an actor under the same name.

## Identity and platform facts (verified in source)

- **Controller ports.** The controller is `kagent-controller.kagent:8083` for both gRPC and HTTP. 8080 is the UI.
- **Session identity.** The proxy ports kagent's actor-JWT verifier (`go/core/internal/substrate/actor_jwt.go`). It resolves session → Agent (namespace, name, UID, labels) with kagent's `AgentIdentityService/ResolveAgentIdentity`. For that, the RemoteMCPServer `actorJwt.audiences` are `[kagent-collab, kagent-agent-info]`.
- **Owner lookup.** `SessionService.ListSessions{all_creators, agent}`, matched on session ID. This is the only shim.
- **MCP** is stateless, like core `/mcp`.
- **Auth mode.**
  - `trusted-proxy` everywhere, laptop included. It passed in the phase-0 spikes.
  - No `insecure` fallback (owner, 2026-11-30, bead `kc-ef8.2`): not built at all.
  - EC2 has **no login front at all**: the demo is public, in a disposable, short-lived account.
- **Owner identity.** The proxy creates sessions as the **same identity the kagent UI uses** (`sub: admin@kagent.dev` in the shared trusted-proxy JWT). Everyone shares one identity; prefixes avoid name clashes. No tenants.
- **Session lifecycle.**
  - kagent quiesces sessions after every turn.
  - New sessions start from the Agent's golden snapshot, which is fast. Don't add slow-create states.
  - A send to a session with a running task is rejected immediately.
  - The session ID equals the A2A `contextId`.
- **Tools.** Agent tools sit under `spec.template.inline.tools`.
- **Harness and model** (switched 2026-11-29, bead `kc-5yj.14`, after the harness swap analysis `kc-1jk.31`). Every demo agent uses the **kagent harness** (kagent's own Harness `kagent-default`, the Go ADK runtime) with **Haiku** through the ModelConfig `collab-haiku` (`stream: false`), so the model stays configurable. **Reasoning is off and not configurable** in kagent v1.0.1: the kagent harness sends no thinking option to Anthropic. No Claude or Codex harness agents; the Claude harness remains an option, but the demo doesn't use it.
  - `ask_user` is disabled cluster-wide (`config.runtimeDefaults.builtinTools.disableAskUser: true`), because nobody answers it.
  - The kagent harness's `bash` tool has a 60 s default timeout per call.
  - The `tools[]` allowlist on each Agent really limits the collab tools the model sees (on the Claude harness it didn't).
- **API key.** `~/.secrets/claude-api-key` on the sandbox; the owner adds it before implementation. It is capped at about $40, so a leak is low risk.

## A2A between sessions

- **Replies include everything, verbatim, unsanitized** (owner, 2026-11-29). The automatic reply carries every part of the callee's result as kagent returned it, including tool-call and tool-result data parts (which may contain claim URLs or KV values). No filtering or sanitizing. (The part type of those data parts changes on delivery: see the 2026-12-05 decision below.)
- **Never alter results from LLM calls.** The proxy forwards model-written content (send bodies, channel payloads, reply parts) verbatim: the same parts, order and content. The only addition is its own envelope part in front. Display layers may concatenate text for display only.
- **Tool calls and tool results in a reply are delivered as text** (owner, 2026-12-05, beads `kc-dtf.20` and `kc-dtf.22`, question 1, option 1). The one exception to the rule above, and only to the A2A part type. When the proxy delivers an automatic reply into the caller's session, each `data` part (on the kagent harness, a tool call `function_call` or tool result `function_response`) goes out as a `text` part whose text is the part's `data` JSON exactly as kagent returned it, byte for byte. The part's metadata (kagent's part-type key), media type and filename are kept; text parts and the envelope part are unchanged. Reason: the caller's kagent runtime (v1.0.1 `go/adk/pkg/a2a/converter.go`) reads typed data parts in a user message as the caller's own function calls and responses, and the turn fails with "no function call event found for function responses ids". The proxy's own record of the reply and the visualizer keep the original data parts.

- **Addressing uses kagent semantics, not SPIFFE:**
  - `agent` (namespace/name) is always required.
  - `session_id` is optional. Without it a new session is created; with it, the message continues that session, after checking the session belongs to `agent`.
  - Use kagent's names (`session_id`, not `context_id`).
  - Do not model anything on core's `invoke_agent` tool; it only works on some harnesses.
  - Move to Substrate SPIFFE IDs only when real actor-to-actor transport exists.
- **Asynchronous, with automatic replies** (the natural A2A semantics).
  - `a2a_send` returns immediately, with a `message_id`. Without `session_id` it waits for `CreateSession` and errors on timeout; there is no slow-create or background path.
  - The proxy sends with `returnImmediately`, then polls kagent's `GetTask` for the callee's task about every 2 s. That reads kagent's store and never wakes the callee.
  - When the task ends, the proxy delivers the callee's final output as a **new A2A message into the caller's session** (through the caller's queue if it is busy), which wakes it. Callers don't poll.
  - The reply envelope carries `in_reply_to=<message_id>` (plus the task ID, callee Agent and session), so a caller that fanned out can match each reply.
  - Receivers do **not** reply with `a2a_send`; their turn output is the reply. Prompts never tell receivers to `a2a_send` back.
  - Loop rule: automatic replies only for original sends and channel deliveries, never for a reply.
  - External callers (the visualizer through the proxy's external entry) get their reply back at the proxy, and that reply is what the visualizer shows.
- **Create order.**
  1. `CreateSession` first.
  2. Record provenance (parent and depth for the loop guard).
  3. Send the first message.
- **Per-session inbound queue**, inside the proxy and in memory only.
  - When kagent rejects a send because the session is busy, hold the message.
  - Retry about every 3 s, delivering in order when the turn ends.
  - Never drop a message during normal operation. A message kagent refuses for another reason is logged; there is no undeliverable notice.
  - The session doesn't see the queue.
  - The spec notes that core needs real inbound queues.
- **Caller envelope.** Every forwarded message starts with a line naming the sender Agent and session, the kind (`send`, `reply`, `channel`) and the `message_id`; replies add `in_reply_to`.
- **Dropped:**
  - `a2a_wait`, `a2a_cancel`, `session_key`
  - the shared `agent-sessions` scope
  - `a2a_list_sessions`, `a2a_get_task`
  - durable send jobs
- **Loop guard only for spend.** Max depth and fan-out per root, with high configurable defaults (fine as they are) and one off switch. No hourly or global caps.

## Channels: pure pub-sub (NATS core semantics)

- No cursors, retention, consumption, at-least-once delivery, `after`/`from`, `channel_read` or `notify`.
- Every listener sees every message, and a listener that doesn't exist misses it. A busy listener is not "missing": the per-session queue holds the message.
- **Setup is driven by the writer.** A request to a writer Agent that arrives with no session goes to the proxy, which:
  1. creates one session per listener Agent and waits until they are up (setup is all or nothing);
  2. creates the channel instance;
  3. sends the request to the writer;
  4. returns the writer's session ID to the external caller.

  The caller keeps that ID and sends later requests to it.
- **Listeners know nothing about channels**; only their system prompt tells them how to behave.
- **Publishing.** `channel_publish(payload)` takes JSON in a demo schema of our own and returns a `message_id`. The proxy wraps it in its envelope and sends it to every listener session as an A2A message, queueing per session. When a listener's task ends, its output is automatically replied to the writer session with `in_reply_to` = the publish's `message_id`.
- **One writer per channel.**
  - Listener sessions belong to exactly one channel instance and are never shared.
  - No networks of channels.
- **Lifetime and cleanup:** out of scope; kagent's normal session expiry applies.

## Objects: claim check on RustFS

- Substrate's bundled RustFS is at `rustfs.ate-system.svc:9000`, already installed by `kagent install`. We use our own bucket.
- The proxy's own MCP tool `object_fetch`:
  1. verifies the egress JWT;
  2. resolves the session and Agent via kagent;
  3. checks the `ObjectStore` access rules;
  4. returns a **short-lived (~5 min) presigned URL**.
- The agent downloads with a client in its harness image and expands the object into its persistent data directory.
- **`object_upload` exists.** Same flow with policy verb `write`: the proxy returns a short-lived upload claim URL on the proxy and a command that packs a directory and posts it there; the proxy streams it into RustFS. Example: specialists upload incident-report objects that others (the responders) can read. Initial objects are still seeded with `make demo-seed`.
- No off-the-shelf S3 MCP server.
- Phase 0 measured: presigned GET from RustFS works (tampered and expired URLs are rejected). The harness image (`golang-adk`; the Claude harness image is the same here) has no PUT-capable client, so uploads base64-encode the tarball (busybox `wget --post-file` truncates binary at the first NUL byte) and post it to a short-lived claim URL on the proxy. The proxy decodes it, records its size and the sha256 it computes, and writes it into RustFS.
- Because the proxy mints every claim check, it knows which objects each session has fetched and uploaded.

## Scenarios

### A. PR review (leads the demo)

- There are no real repositories, no webhooks and no real reviews. Two **fictional repos, A and B**, exist only in the visualizer.
- **One PR-reviewer Agent.**
  - The visualizer plays the webhook handler. It keeps a cache of repo → session.
  - The first request for a repo is sent without a session, so a new session is created and its ID cached.
  - Later requests go to that session, and rapid clicks queue (per-session queue).
- **Each session:**
  1. reads the request;
  2. consults a routing table in its system prompt: which context objects this repo needs;
  3. checks whether they are already loaded;
  4. if not, fetches them by claim check into its data directory, for example a repo snapshot, coding standards, or an architecture analysis of the whole repo;
  5. produces a made-up review.
- **Before objects exist (early phases),** the reviewer does no context loading and just reports that it has reviewed the PR.
- **Results.** Each review is the reviewer's automatic reply to the PR request. It comes back to the proxy (the caller), which shows it in a scrolling message box in the visualizer. There is no demo-only review tool.
- **KV.**
  - ONE KV store that the PR-reviewer Agent can read and write.
  - Each session writes tips and status under a key prefix taken from a short unique ID: `short_id`, the last 8 hex characters of its session UUID. (Owner decision 2026-12-05, beads `kc-dtf.21` and `kc-dtf.22`: kagent session IDs are UUIDv7, whose first 48 bits are a millisecond timestamp, so the first 8 hex characters are shared by sessions created within about a minute of each other. The last 8 are random.)
  - The demo pre-populates plausible tips, and the visualizer shows them.
- **The visualizer shows:**
  - the repo → session cache filling;
  - which session handles each request;
  - a queue count per session;
  - boxes for the objects loaded in each session's data directory;
  - KV contents;
  - the review messages.

### C. Incident response

- **Two writer Agents** (incident responders), for example `platform-incident-responder` and `edge-incident-responder`.
  - Each has its own `Channel` with its own specialist listener Agents: Kubernetes, infrastructure, security. The split is up to us, and the same specialist type in both channels means separate sessions.
  - Alerts are sent by the visualizer's buttons, which play the alert sender. The alert sender chooses the responder type and keeps one session per responder.
- **Responder flow:**
  1. triage;
  2. either handle it alone, or publish a JSON help request with `incident_type`, `incident_id` and `summary`;
  3. specialists act only on the types in their prompt. Their turn output is automatically replied to the responder session: mock text that sounds right for the specialty, plus (phase 5) the name of the incident report they uploaded. A specialist that doesn't handle a message just replies "not processing this message"; it is delivered like any other reply, and the responder's prompt ignores it. No special proxy logic.
- **Shared KV incident registry.** Read-write for the two responders only; specialists have no access.
- **Access.** Each responder's Agent annotation accepts messages from its specialist Agents. The PR reviewer accepts whatever sends it PR requests (today only the external entry, which isn't checked).
- **Incident reports** (phase 5): ObjectStore `incident-reports`, written by specialists, read by responders.
- **Demo script:**
  1. Button "Gateway API controller crashed": the platform responder registers an active incident and fans out.
  2. Button "503s on the external load balancer": the edge responder checks KV, finds the gateway-controller incident, and marks the alert as dependent ("noted, not triaged").
  3. Button "Clear KV store". This uses a demo-only proxy admin endpoint; it is the only write path outside the agents.
  4. "503s" again: the edge responder registers its own incident and fans out.
- **The visualizer shows** every message to and from the responders, channel deliveries, queues and KV contents.
- **Out of scope:** a final consolidated report, RAG and real breakage.

## Front door and routing

- **agentgateway** (the product: a Gateway API controller with A2A routing) fronts all external A2A.
  - Requests for channel-writer Agents go to the collab proxy.
  - All writer-agent traffic is path-routed to the proxy, which queues session requests. agentgateway can't route on the A2A body (phase 0: route matches are path, method, headers and query only), so path routing is the plan.
  - The visualizer's buttons call the proxy's external entry directly, so every button press is a real message through the proxy.

## Observability

- **Traces and logs from day one**, with logs collected centrally so nobody reads pods one by one.
- **Stack:** Grafana `otel-lgtm` all-in-one, installed in the kind cluster.
- A session → session → reply chain, including async replies and channel deliveries, must show up as one coherent trace. kagent propagates trace context well; the proxy adds its own spans and links.
- **The live view is driven by the proxy's own record of what passes through it.** Every send, reply, channel delivery, queue change, KV change, object claim check and denial goes through the proxy, so the proxy emits a live event stream to the UI backend. Traces are not real time (batching, no latency guarantee), so they are **not** the animation source.
- Traces and central logs remain essential for debugging, and the UI links to Grafana traces.
- A check confirms the proxy's events cover every widget (written map in phase 0, live run at the phase 3 (channels) test gate). Only where the proxy lacks a fact, consider logs, then traces.
- **No content capture.** Everything the dashboard shows as a message is a real message through the proxy, and its text comes from that message, never from traces or logs. Every dashboard button sends a real message.
- The architecture document defines exactly what emits what, which collector and store are used, and which events the UI depends on.

## UI

- **Our visualizer** shows the live graph, queues, KV contents, loaded objects and message boxes. It also has the **demo controls**: the per-scenario buttons above and the reset/clear actions.
- **Stack:** kagent's own UI stack (Vite, React 19, antd 6, Emotion, lucide), with kagent's `theme.ts` tokens copied, plus `@xyflow/react` for the graph.
- It is served by the proxy at `/ui` and ships minimally from phase 1, growing each phase. The architecture decides whether the browser's backend is the proxy or a separate service; it chose the proxy itself (`architecture/ui.md`).
- Chrome only. No colour-blind accommodation.
- **Optional** (grouped in spec.md §8): the kagent UI extension (caller cards in the kagent chat), policy probe buttons that show a denial on screen, and the 2-minute recorded version. Phases 4 and 6 (enforcement) are implemented and tested either way; only showing a denial is optional.
- Proxy-created sessions get readable names in the kagent sidebar.
- Keep a 2-minute **screen recording** of a good run as the live-demo backup (optional); who makes it is decided later.

## Testing

- **Unit tests.**
- **Per-component integration tests for every contract:** happy paths, every error condition and edge cases, with dependencies stubbed or run in test containers.
- **Per-phase end-to-end acceptance tests** with the real Haiku model. They assert outcomes (events, KV values, sessions created, denials), not wording.
- **Playwright:**
  - end-to-end tests that drive the UIs, including the demo buttons;
  - UI component tests with mocked backends.
- **Cut:** chaos tests, soaks, a stub LLM, tenant setup and extra test tiers.

## Deployment

- **Laptop (dev):** WSL2 ai-sandbox host.
  - kind v0.33.0 (the owner installs it through ai-sandbox; use the `kind` skill) with the ai-sandbox node image: `kind create cluster --image "$(ai-sandbox-kind-image)"` (Kubernetes 1.37.0). The owner has run kagent on 1.37.0. `fs.inotify.max_user_instances` is already 512.
  - kagent's `make create-kind-cluster` hardcodes an older node image, so we create the cluster ourselves with kagent's `scripts/kind/kind-config.yaml` settings, then the released kagent v1.0.1 `kagent install`. Phase 0 checks those feature gates on 1.37.
  - Then agentgateway, otel-lgtm, the RustFS bucket and the proxy.
  - `make demo-seed` and `make demo-reset`.
- **Demo for others:** one EC2 instance behind an **externally facing ALB**, in a temporary AWS account that will be deleted afterwards. The stand-up procedure is a deliverable.
  - **Terraform** only, never CloudFormation.
  - **No login front**: public, disposable, short-lived. Access can be restricted later if wanted.
  - The DNS name and certificate come with the temporary sandbox account; the owner handles them, so the docs don't describe them.
  - Instance size: decided from memory measured on the laptop in phase 0.
- **Optional:** a long-lived cloud VM later, if maintainers want one; the owner would fund it.

## Phases (cumulative; each ends with e2e acceptance tests)

| Phase | Adds |
| --- | --- |
| 0 | Spikes, proxy skeleton, identity, observability stack (otel-lgtm), minimal `/ui`, deployment on the laptop |
| 1 | A2A: async send, automatic replies, per-session queue, envelope, loop guard. PR scenario without objects or KV. |
| 2 | KVStore. PR tips in KV. |
| 3 | Channels and scenario C, with the shared incident-registry KV |
| 4 | Permissions on A2A, KV and Channel (`policy` enforce) |
| 5 | ObjectStore with claim checks for fetch and upload. PR context loading; incident reports. |
| 6 | Permissions on objects |
| 7 | Polish: the EC2 + ALB demo, and the optional items |

**Phase-0 spikes:**
- `trusted-proxy` works with the UI and the proxy;
- `ResolveAgentIdentity` over h2c on :8083;
- RustFS presigned URLs downloaded from inside a session, and uploads through the proxy (measured in the spikes; the RustFS wiring joins the deployment in phase 5 (objects));
- the proxy's own events cover every visualizer widget (phase 0 writes the widget map; the live check on both scenarios runs at the phase 3 (channels) test gate);
- trace continuity across proxy-delivered A2A (phase 0 checks it through the external entry and agentgateway; the full `a2a_send` and reply chain runs in phase 1 (A2A));
- gVisor on WSL2;
- `CreateSession` then `SendMessage`;
- how a busy session is detected and how its turn end is detected for the queue;
- kagent's kind feature gates on Kubernetes 1.37;
- peak memory of the cluster during both scenarios (EC2 sizing): measured in phase 5 (objects), the first phase with both full scenarios.

The phase-0 plan answers (2026-11-30, bead `kc-ef8.2`, [plans/phase-0.md](plans/phase-0.md) §9) moved those three parts and also decided: no insecure auth fallback; agentgateway tracing configured in phase 0 and required in its trace check; the proxy image goes onto the node with `kind load` (no local registry); the toolchain runs in pinned Docker images; one cluster per phase, `kagent-collab-p<n>`.

## Documents to produce

1. `ai/spec.md`: behaviour-focused and readable by a human. Explains what the demo does and provides. No big interface or data-structure tables.
2. `ai/ui-spec.md`: the visualization and demo controls, per scenario.
3. `ai/glossary.md`: the one glossary that all specs and all later work use.
4. `ai/architecture/`: a `README.md` overview (component map, how the pieces fit), plus one file per component. Each file gives contracts, error semantics, plain-text state machines for complex logic, and the integration tests the contract needs. Components:
   - proxy MCP layer;
   - identity;
   - policy;
   - CRDs and reconciler;
   - A2A forwarder and queue;
   - channels;
   - KV store;
   - object store / claim check;
   - observability;
   - UI architecture;
   - agents and harness;
   - test strategy.
5. `ai/deployment-spec.md`: the laptop kind setup, and the EC2 + external ALB stand-up procedure (Terraform).
