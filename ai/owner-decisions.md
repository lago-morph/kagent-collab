# Owner decisions for spec v0.3 (2026-11-28/29)

The source of truth for the v0.3 rewrite. Where these differ from `ai/spec.md` v0.2 or from the review files in `ai/reviews/`, **these win**. The review files are background for verified platform facts only. Bead history: `kc-5yj.12`, `kc-5yj.13`.

## Purpose and framing

- The prototype is an executable demo of an **abstraction and object model**: does it fit kagent, and does it work in real scenarios?
- The kagent maintainers already support doing this (two community meetings). Don't sell the idea.
- Not secure, not production, and nothing needs to survive a restart. It is for the owner's review on the laptop first, then for others on a throwaway EC2 instance.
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

## Object model

API group `collab.kagent.dev/v1alpha1`. kagent naming convention: plain PascalCase nouns, `categories=kagent` (plus `collab`), short names where they help.

| Object | Kind | Lifecycle | Access |
| --- | --- | --- | --- |
| Agent A2A grants | **Annotation** `collab.kagent.dev/access` on kagent's `Agent`, YAML, RBAC-shaped | with the Agent | Verbs `create-session`; `send` on resource `caller-sessions`. No `agent-sessions` scope: sharing belongs to Teams. |
| Channel | CRD `Channel` | The CRD is a static definition. Channel **instances** are dynamic, live inside the proxy, and are not Kubernetes objects. | The CRD names one **writer** Agent and 1..n **listener** Agents. That is the access model; there is no `spec.access`. |
| KV store | CRD `KVStore` | static (`kubectl apply`) | `spec.access` rules with verbs `read` and `write`; subjects are Agents, by name or label selector |
| Object store | CRD `ObjectStore` | static; objects are seeded with `make demo-seed` | `spec.access` with `read` and `write` |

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
  - Try `trusted-proxy` everywhere, laptop included.
  - If it doesn't work, fall back to `insecure`.
  - The login front for EC2 is undecided; leave it as an open item.
- **Owner identity.** The proxy creates sessions as the **same identity the kagent UI uses** (`admin@kagent.dev` in insecure mode). Everyone shares one identity; prefixes avoid name clashes. No tenants.
- **Session lifecycle.**
  - kagent quiesces sessions after every turn.
  - New sessions start from the Agent's golden snapshot, which is fast. Don't add slow-create states.
  - A send to a session with a running task is rejected immediately.
  - The session ID equals the A2A `contextId`.
- **Tools.** Agent tools sit under `spec.template.inline.tools`.
- **Harness and model.** Every demo agent uses the **Claude harness, Haiku, low reasoning**, through a ModelConfig, so this stays configurable. No ADK or Codex harness agents.
- **API key.** `.secrets/Claude-API-key` on the sandbox; the owner adds it before implementation. It is capped at about $40, so a leak is low risk.

## A2A between sessions

- **Addressing uses kagent semantics, not SPIFFE:**
  - `agent` (namespace/name) is always required.
  - `session_id` is optional. Without it a new session is created; with it, the message continues that session, after checking the session belongs to `agent`.
  - Use kagent's names (`session_id`, not `context_id`).
  - Do not model anything on core's `invoke_agent` tool; it only works on some harnesses.
  - Move to Substrate SPIFFE IDs only when real actor-to-actor transport exists.
- **Asynchronous.**
  - `a2a_send` returns immediately.
  - When the callee finishes, the proxy delivers the reply as a **new A2A message into the caller's session**, which wakes it. Callers don't poll.
- **Create order.**
  1. `CreateSession` first.
  2. Record provenance (parent and depth for the loop guard).
  3. Send the first message.
- **Per-session inbound queue**, inside the proxy and in memory only.
  - When kagent rejects a send because the session is busy, hold the message.
  - Retry about every 3 s, delivering in order when the turn ends.
  - Never drop a message.
  - The session doesn't see the queue.
  - The spec notes that core needs real inbound queues.
- **Caller envelope.** Every forwarded message starts with a line naming the sender Agent and session. Receivers reply with `a2a_send` to that session.
- **Dropped:**
  - `a2a_wait`, `a2a_cancel`, `session_key`
  - the shared `agent-sessions` scope
  - `a2a_list_sessions`, `a2a_get_task`
  - durable send jobs
- **Loop guard only for spend.** Max depth and fan-out per root, with high configurable defaults and one off switch. No hourly or global caps.

## Channels: pure pub-sub (NATS core semantics)

- No cursors, retention, consumption, at-least-once delivery, `after`/`from`, `channel_read` or `notify`.
- Every listener sees every message, and a listener that doesn't exist misses it. A busy listener is not "missing": the per-session queue holds the message.
- **Setup is driven by the writer.** A request to a writer Agent that arrives with no session goes to the proxy, which:
  1. creates one session per listener Agent and waits until they are up;
  2. creates the channel instance;
  3. sends the request to the writer;
  4. returns the writer's session ID to the external caller.

  The caller keeps that ID and sends later requests to it.
- **Listeners know nothing about channels**; only their system prompt tells them how to behave.
- **Publishing.** `channel_publish(payload)` takes JSON in a demo schema of our own. The proxy wraps it in its envelope and sends it to every listener session as an A2A message, queueing per session.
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
- No off-the-shelf S3 MCP server.
- If RustFS can't presign, find another **very simple** solution with the owner.
- Agents don't upload in the demo; seeding is `make demo-seed`. Whether `object_upload` exists at all is an open question for the owner.
- Because the proxy mints every claim check, it knows which objects each session has loaded.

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
- **Results.** Each review is sent to the proxy, which shows it in a scrolling message box in the visualizer. The mechanism is TBD, for example a demo-only MCP tool.
- **KV.**
  - ONE KV store that the PR-reviewer Agent can read and write.
  - Each session writes tips and status under a key prefix taken from a short unique ID (the first characters of its session UUID).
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
  3. specialists act only on the types in their prompt, and reply with `a2a_send` to the responder session named in the envelope. The replies are mock text that sounds right for the specialty.
- **Shared KV incident registry.** Read-write for the two responders only; specialists have no access.
- **Demo script:**
  1. Button "Gateway API controller crashed": the platform responder registers an active incident and fans out.
  2. Button "503s on the external load balancer": the edge responder checks KV, finds the gateway-controller incident, and marks the alert as dependent ("noted, not triaged").
  3. Button "Clear KV store". This uses a demo-only proxy admin endpoint; it is the only write path outside the agents.
  4. "503s" again: the edge responder registers its own incident and fans out.
- **The visualizer shows** every message to and from the responders, channel deliveries, queues and KV contents.
- **Out of scope:** a final report, RAG, objects and real breakage.

## Front door and routing

- **agentgateway** (the product: a Gateway API controller with A2A routing) fronts all external A2A.
  - Requests for channel-writer Agents go to the collab proxy.
  - Ideally agentgateway routes on whether the A2A message names a session: with a session, to the controller; without, to the proxy. Phase-0 spike.
  - Fallback: all writer-agent traffic goes to the proxy, which passes session requests through.
- **Gap to resolve in the architecture:** if later alerts bypass the proxy, the visualizer must see them through telemetry.

## Observability

- **Traces and logs from day one**, with logs collected centrally so nobody reads pods one by one.
- **Stack:** Grafana `otel-lgtm` all-in-one, installed in the kind cluster.
- A session → session → reply chain, including async replies and channel deliveries, must show up as one coherent trace. kagent propagates trace context well; the proxy adds its own spans and links.
- **The live view** is built on existing telemetry (traces, metrics, logs, Kubernetes events) before any custom instrumentation. A phase-0 spike checks it is practical.
- The architecture document defines exactly what emits what, which collector and store are used, and which messages or queries the UI depends on.

## UI

- **Our visualizer** shows the live graph, queues, KV contents, loaded objects and message boxes. It also has the **demo controls**: the per-scenario buttons above and the reset/clear actions.
- **Stack:** kagent's own UI stack (Vite, React 19, antd 6, Emotion, lucide), with kagent's `theme.ts` tokens copied, plus `@xyflow/react` for the graph.
- It is served by the proxy at `/ui` and ships minimally from phase 1, growing each phase.
- Chrome only. No colour-blind accommodation.
- The kagent UI extension (caller cards in the kagent chat) is optional, in phase 7.
- Proxy-created sessions get readable names in the kagent sidebar.
- Keep a **screen recording** of a good run as the live-demo backup; who makes it is decided later.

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
  - kind v0.33.0 (the owner installs it through ai-sandbox; use the `kind` skill) with node image `kindest/node:v1.35.0`. `fs.inotify.max_user_instances` is already 512.
  - `make create-kind-cluster`, then the released kagent v1.0.1 `kagent install`.
  - Then agentgateway, otel-lgtm, the RustFS bucket and the proxy.
  - `make demo-seed` and `make demo-reset`.
- **Demo for others:** one EC2 instance behind an **externally facing ALB**, in a temporary AWS account that will be deleted afterwards. The stand-up procedure is a deliverable. The login front is TBD.
- **Optional:** a long-lived cloud VM later, if maintainers want one; the owner would fund it.

## Phases (cumulative; each ends with e2e acceptance tests)

| Phase | Adds |
| --- | --- |
| 0 | Spikes, proxy skeleton, identity, observability stack (otel-lgtm), minimal `/ui`, deployment on the laptop |
| 1 | A2A: async send, reply delivery, per-session queue, envelope, loop guard. PR scenario without objects or KV. |
| 2 | KVStore. PR tips in KV. |
| 3 | Channels and scenario C, with the shared incident-registry KV |
| 4 | Permissions on A2A, KV and Channel (`policy` enforce) |
| 5 | ObjectStore with claim check. PR context loading. |
| 6 | Permissions on objects |
| 7 | Polish: the optional kagent UI extension, the EC2 + ALB demo, the screen recording |

**Phase-0 spikes:**
- `trusted-proxy` works with the UI and the proxy;
- `ResolveAgentIdentity` over h2c on :8083;
- agentgateway routing on the A2A session field;
- RustFS presigned URLs, downloaded from inside a session;
- live view from telemetry;
- trace continuity across proxy-delivered A2A;
- gVisor on WSL2;
- `CreateSession` then `SendMessage`;
- how a busy session is detected and how its turn end is detected for the queue.

## Documents to produce

1. `ai/spec.md`: behaviour-focused and readable by a human. Explains what the demo does and provides. No big interface or data-structure tables.
2. `ai/ui-spec.md`: the visualization and demo controls, per scenario.
3. `ai/architecture/`: an `README.md` overview (component map, how the pieces fit, glossary), plus one file per component. Each file gives contracts, error semantics, plain-text state machines for complex logic, and the integration tests the contract needs. Components:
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
4. `ai/deployment-spec.md`: the laptop kind setup, and the EC2 + external ALB stand-up procedure.
