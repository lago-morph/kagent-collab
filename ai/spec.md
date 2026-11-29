# kagent Collaboration Primitives: Demo Spec (v0.3)

Nov 29, 2026 · @Jonathan

This is the story of the demo: what it shows, how the pieces behave, and what a viewer sees. It deliberately leaves out schemas, error tables and state machines. Those live in the architecture files (section 9). Where this spec and `ai/owner-decisions.md` disagree, the decisions win.

## 1. What this is

kagent 1.0 runs every agent conversation (a **session**) in its own sandboxed Substrate actor. That gives strong isolation, but it also means each session is on its own. This demo adds a small object model that lets sessions work together:

- **Sessions talk to sessions** over A2A, asynchronously, with the reply delivered back to the caller.
- **Channels** let one writer session publish to a set of listener sessions (pub-sub).
- **KV stores** give sessions a shared place to keep small facts: tips, status, an incident registry.
- **Object stores** hand sessions prepared context, such as a repo snapshot or a coding standard, by claim check.
- **Access rules** say which Agents may do what, written in Kubernetes RBAC shape.

It is an executable demo of that abstraction. The questions it answers are: does the object model fit kagent, and does it work in two realistic scenarios? The kagent maintainers have already said they support exploring this, so the demo does not argue for the idea. It shows the idea working and gives the maintainers something concrete to discuss (section 7).

Everything runs on stock kagent v1.0.1 and Substrate in a kind cluster. A single component outside kagent core, the **collab proxy**, provides the primitives. It serves MCP tools to agents, forwards A2A between sessions, hosts the channel instances and the stores, and serves the visualizer at `/ui`. Agents reach it the way they reach any MCP server: through a `RemoteMCPServer` with Substrate actor JWTs. The proxy is scaffolding. Section 6 lists the small core changes that would make most of it unnecessary.

This is not a secure demo, not production, and nothing in it needs to survive a restart.

## 2. The object model

Everything lives in the API group `collab.kagent.dev/v1alpha1`. It follows kagent's naming style: plain PascalCase nouns, `categories=kagent` (plus `collab`), and short names where they help. There are three new kinds and one annotation:

| Object | What it is | Who may use it |
| --- | --- | --- |
| Annotation on `Agent` | A2A grants for sessions of that Agent | RBAC-shaped rules in the annotation |
| `Channel` | Definition of a pub-sub group: one writer, n listeners | The writer and the listeners named in the spec |
| `KVStore` | A shared key-value store | `spec.access` rules |
| `ObjectStore` | A bucket of prepared objects | `spec.access` rules |

Two rules shaped this:

- If something would naturally be a field on an existing kagent CRD, it goes in an annotation on that CRD. Annotations can't be validated at admission, and we accept that.
- We never add a new CRD just because kagent's CRDs can't take new fields. That is why there is no separate access-policy kind.

Each primitive has a policy mode, **open** or **enforce**, set in the proxy config; changing it needs a proxy restart. In open mode every call is allowed. In enforce mode the access rules decide. There is no audit mode.

Access rules have the shape of an RBAC `PolicyRule` (`verbs`, optionally `resources`) with RoleBinding-style `subjects` next to them. The object that holds the rules is the implied resource. Subjects are Agents, named directly or picked with a label selector. Selectors work for any verb.

### 2.1 Sessions talking to sessions: the Agent annotation

A session can send a message to another Agent. If the message names no session, a new session of that Agent is created. If it names one, that session continues. The receiving Agent decides who may do this, using the annotation `collab.kagent.dev/access`. There are two verbs:

- `create-session`: the caller may open a new session of this Agent.
- `send` on resource `caller-sessions`: the caller may send to sessions of this Agent that it is already in conversation with. These are sessions created for the caller, or sessions that have sent or published to the caller (pending kc-5yj.12.10).

The decisions drop the wider "any session of this Agent" scope on purpose. Sharing sessions across callers is part of the "Teams" discussion (section 7).

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: Agent
metadata:
  name: platform-incident-responder
  namespace: kagent
  annotations:
    collab.kagent.dev/access: |
      - resources: [caller-sessions]
        verbs: [send]
        subjects:
        - kind: Agent
          selector: {matchLabels: {collab.kagent.dev/role: specialist}}
spec:
  # harnessRef, template.inline (tools, prompt) as usual
```

### 2.2 Channels

A `Channel` is a static definition. It names one **writer** Agent and one or more **listener** Agents, and that pairing is its whole access model. A Channel has no `spec.access`.

Channel **instances** are dynamic. They live in memory inside the proxy and are not Kubernetes objects. Each time a request reaches the writer Agent without a session, a new instance starts, with a fresh session for every listener Agent (section 3.4).

```yaml
apiVersion: collab.kagent.dev/v1alpha1
kind: Channel
metadata: {name: platform-incidents, namespace: kagent}
spec:
  description: Help requests from the platform incident responder.
  writer: {name: platform-incident-responder}
  listeners:
  - {name: kubernetes-specialist}
  - {name: infrastructure-specialist}
```

The field names `writer` and `listeners` are owned by `architecture/crds.md`.

### 2.3 KV stores

A `KVStore` is created with `kubectl apply` and holds small values under string keys. It has two verbs, `read` and `write`. Agents avoid clashes by giving their own keys a prefix.

```yaml
apiVersion: collab.kagent.dev/v1alpha1
kind: KVStore
metadata: {name: incident-registry, namespace: kagent}
spec:
  description: Active incidents, keyed by incident id. Responders only.
  access:
  - verbs: [read, write]
    subjects:
    - {kind: Agent, name: platform-incident-responder}
    - {kind: Agent, name: edge-incident-responder}
```

### 2.4 Object stores

An `ObjectStore` is a static set of prepared objects in a bucket on Substrate's bundled RustFS. `make demo-seed` seeds it, and agents don't upload during the demo. It uses the same `read` and `write` verbs.

```yaml
apiVersion: collab.kagent.dev/v1alpha1
kind: ObjectStore
metadata: {name: pr-context, namespace: kagent}
spec:
  description: Repo snapshots, coding standards and architecture notes for repos A and B.
  access:
  - verbs: [read]
    subjects:
    - {kind: Agent, name: pr-reviewer}
```

### 2.5 The tools an agent sees

Each demo agent lists the collab proxy under `spec.template.inline.tools`. The proxy's MCP endpoint is stateless, like core's `/mcp`. These are the tools:

- `collab_whoami`, `collab_list`: who am I (Agent and session), and which channels and stores can I see.
- `a2a_send`: send a message to an Agent, optionally to a given session.
- `channel_publish`: publish to the channel instance this writer session owns.
- `kv_get`, `kv_list`, `kv_put`, `kv_delete`: use a KV store.
- `object_fetch`: get a claim check (a short-lived download URL) for an object.

Inputs, outputs and errors are defined in `architecture/mcp-layer.md` and the component files.

## 3. How the pieces behave

### 3.1 Identity: who is calling

Every tool call carries the session's Substrate actor JWT. The proxy verifies it with a port of kagent's own verifier (`go/core/internal/substrate/actor_jwt.go`). It then asks kagent which Agent the session belongs to, using `AgentIdentityService/ResolveAgentIdentity` on the controller at `kagent-controller.kagent:8083`, which returns namespace, name, UID and labels. Agents never hold credentials of their own, and identity always comes from the platform.

For sessions it creates, the proxy acts as the same user the kagent UI uses (`admin@kagent.dev` in insecure mode). Everyone shares that one identity, there are no tenants, and name prefixes avoid clashes. Proxy-created sessions get readable names, so they make sense in the kagent sidebar. The proxy tries `trusted-proxy` auth first and falls back to `insecure`. Details are in `architecture/identity.md`.

### 3.2 Async A2A with replies delivered back

`a2a_send` takes an `agent` (namespace/name, always required) and an optional `session_id`. kagent's session ID is also the A2A `contextId`.

- **Without `session_id`:** the proxy creates a session of the target Agent, records where it came from (parent session and depth), and only then sends the first message.
- **With `session_id`:** the proxy first checks that the session belongs to `agent`, then continues it.

The call returns at once and the caller's turn goes on. When the callee's turn finishes, the proxy delivers the reply as a **new A2A message into the caller's session**. That wakes the caller, so nobody polls and nobody blocks.

Two kinds of message never produce an automatic reply: deliveries from a channel, and messages the proxy classifies as replies. A reply is a send to a session that previously delivered to you, either directly or through a channel. If the callee already replied with `a2a_send` during its turn, the automatic reply is skipped. This keeps conversations from bouncing back and forth (pending kc-5yj.12.9).

Sessions in kagent go quiet after every turn and resume from the Agent's golden snapshot, which is fast. The demo adds no extra "starting" states.

### 3.3 Per-session queue

kagent rejects a send immediately if the target session is already running a task. The proxy keeps an in-memory inbound queue per session:

- It holds the rejected message and retries about every 3 seconds.
- It delivers queued messages in order once the turn ends.
- It never drops a message.

The session can't see the queue. The visualizer shows a queue count per session. Real inbound queues are a core change (section 6). Details are in `architecture/a2a.md`.

### 3.4 Caller envelope

Every message the proxy forwards starts with one line naming the sender Agent and session, and whether it is a send, a reply or a channel delivery. Channel deliveries also name the channel. The exact format is in `architecture/a2a.md`. That is how a receiver knows who is talking and where to reply: with `a2a_send` to the session in the envelope. The line is not signed (section 8).

### 3.5 Channels: writer-driven setup, pure pub-sub

Channels follow NATS core semantics: every listener sees every message, and a listener that doesn't exist misses it. There are no cursors, no retention, no replay and no "read" tool. A busy listener doesn't miss anything, because its per-session queue holds the message.

The writer drives setup. When a request arrives for a writer Agent and names no session, the proxy handles it:

1. It creates one session per listener Agent and waits until they are up.
2. It creates the channel instance in memory.
3. It sends the request to a new writer session.
4. It returns the writer's session ID to the external caller, who keeps it and sends later requests to that session.

Rules for channel instances:

- Each channel has one writer.
- A listener session belongs to exactly one channel instance and is never shared.
- There are no networks of channels.
- Cleanup follows kagent's normal session expiry.

The writer calls `channel_publish(payload)` with JSON in a small demo schema. The proxy wraps the payload in its envelope and sends it to every listener session as an A2A message, queueing per session. Listeners know nothing about channels: to them it is just an incoming message, and their system prompt tells them what to do with it. Details are in `architecture/channels.md`.

### 3.6 Claim-check objects

Objects never pass through a tool result. A session that wants context calls `object_fetch`. The proxy verifies the JWT, resolves the session's Agent through kagent and checks the `ObjectStore` rules. It then returns a presigned RustFS URL that is valid for about 5 minutes. The agent downloads the object with a client in its harness image and unpacks it into its persistent data directory, so the object survives the session's quiet periods between turns.

The proxy mints every claim check, so it knows which objects each session has loaded, and the visualizer draws them. If RustFS can't presign, we pick another very simple option with the owner. Details are in `architecture/object-store.md`.

### 3.7 Loop guard

A loop guard caps spend, not behaviour. The proxy tracks depth and fan-out per root conversation, using the provenance it recorded at create time. A send that would exceed either limit is refused. The defaults are high and configurable, and one switch turns the guard off. There are no hourly or global caps.

### 3.8 Front door

External A2A comes in through **agentgateway**. Requests for channel-writer Agents go to the collab proxy, because it has to set up the channel instance. Ideally agentgateway routes on whether the message names a session: with a session it goes to the controller, without one it goes to the proxy (a phase-0 spike). The fallback is to send all writer-agent traffic to the proxy, which passes session requests through.

The demo buttons always send through the proxy's external entry, so the per-session queue and the visualizer see every request (pending kc-5yj.12.11). If traffic ever bypasses the proxy, the visualizer has to pick it up from telemetry. See `architecture/README.md`.

### 3.9 Observability

Traces and logs are collected from day one by a Grafana `otel-lgtm` stack in the cluster, so nobody reads pods one by one. A chain of session to session to reply, including async replies and channel fan-out, appears as one trace. kagent already propagates trace context, and the proxy adds its own spans and links. The visualizer's live view uses existing telemetry and Kubernetes events before any custom instrumentation. Details are in `architecture/observability.md`.

## 4. The scenarios

All demo agents use the Claude harness with Haiku at low reasoning, set through a ModelConfig so it stays configurable. The visualizer plays every outside actor (the webhook sender, the alert sender) with buttons. There are no real repositories, webhooks, reviews or broken clusters.

### 4.1 Scenario A: PR review (leads the demo)

**Cast.**
- One Agent, `pr-reviewer`.
- Two fictional repos, A and B, which exist only in the visualizer.
- From phase 2: one KVStore, `pr-tips`, which `pr-reviewer` can read and write.
- From phase 5: one ObjectStore, `pr-context`, holding each repo's snapshot, coding standards and an architecture analysis of the whole repo.

**What drives it.** The visualizer acts as the webhook handler and keeps a cache of repo → session. The first PR for a repo goes out without a session, so a new `pr-reviewer` session is created and its ID is cached. Later PRs for that repo go to the cached session.

**What a session does with each request.**
1. It reads the request.
2. It looks up, in a routing table in its system prompt, which context objects this repo needs.
3. It checks whether those objects are already in its data directory.
4. If not, it fetches them by claim check.
5. It writes a made-up review.

It also writes tips and status into KV under a prefix taken from the first characters of its session UUID. In phases before objects exist, it skips steps 2-4 and just reports that it reviewed the PR.

**Results.** Each review goes to the proxy, which adds it to a scrolling message box in the visualizer. The exact mechanism, for example a demo-only MCP tool, is defined in `architecture/mcp-layer.md`.

**What the viewer watches** (full build, phase 5 onward):

1. **"PR on repo A".** The repo → session cache gains an entry for A, and a new `pr-reviewer` session appears in the graph. Object boxes for A's snapshot, standards and architecture notes fill in that session's data directory. A review for A scrolls into the message box, and a few tips under that session's prefix appear in the KV panel next to the pre-populated tips.
2. **"PR on repo B".** A second session appears and loads B's objects, not A's. A second review arrives.
3. **"PR on repo A" again.** The cached session handles it. No new session is created and no objects are fetched, because they are already loaded. The review comes back faster.
4. **"PR on repo A" clicked three times quickly.** The first click starts a turn. The other two show up as a queue count of 2 on A's session, which counts down as each turn ends. Three reviews arrive in order.
5. **Reset.** The cache, sessions and KV contents clear, ready for another run.

In phase 6, with object policy set to enforce (a proxy config setting that takes effect on restart), removing `pr-reviewer` from `pr-context`'s access makes the next fetch fail, and the denial shows in the graph.

### 4.2 Scenario C: incident response

**Cast.**
- Two writer Agents: `platform-incident-responder` and `edge-incident-responder`.
- Two Channels, one per responder, with their own specialist listeners: `platform-incidents` (Kubernetes, infrastructure) and `edge-incidents` (infrastructure, security). The infrastructure specialist appears in both channels, so it gets a separate session in each.
- One KVStore, `incident-registry`, which only the two responders can read and write. Specialists have no access.

**What drives it.** The visualizer acts as the alert sender. It picks the responder for each alert and keeps one session per responder. The first alert to a responder sets up its channel instance, so the listener sessions appear first, then the writer session.

**What a responder does.** It triages the alert. Then it either handles the alert alone, or it publishes a JSON help request with `incident_type`, `incident_id` and `summary`. Each specialist acts only on the incident types in its prompt. It replies with `a2a_send` to the responder session named in the envelope, using mock text that sounds right for its specialty.

**What the viewer watches:**

1. **"Gateway API controller crashed".** The platform responder's channel instance comes up: Kubernetes and infrastructure specialist sessions appear, then the responder session. The responder registers an active incident in `incident-registry`, and the viewer sees the key appear. It publishes a help request, and the graph shows one delivery fanning out to both specialists. Both reply to the responder. Their messages arrive as new turns, and if they land close together one waits in the responder's queue.
2. **"503s on the external load balancer".** The edge responder's instance comes up. The responder checks KV, finds the gateway-controller incident, and decides the 503s are a symptom. It marks the alert as dependent ("noted, not triaged") and does not fan out. The graph stays quiet on the edge channel, which is the point.
3. **"Clear KV store".** The registry empties. This uses a demo-only proxy admin endpoint, the only write path that doesn't go through an agent.
4. **"503s on the external load balancer" again.** The edge responder session (cached by the alert sender) finds no active incident this time. It registers its own and fans out to its infrastructure and security specialists, whose replies come back.

Throughout, the visualizer shows every message to and from the responders, channel deliveries, queues and KV contents. A final incident report, RAG, objects and real breakage are out of scope.

The UI for both scenarios is described in `ai/ui-spec.md`.

## 5. Phases

Each phase adds to the one before and ends with end-to-end acceptance tests against the real Haiku model. The tests assert outcomes (events, KV values, sessions created, denials), not wording. Every contract also has unit tests and per-component integration tests, and Playwright drives the UI and the demo buttons (`architecture/test-strategy.md`).

**Phase 0: foundations and spikes.**
- Adds: the proxy skeleton with identity, the otel-lgtm stack, a minimal `/ui`, and the laptop deployment.
- Spikes:
  - `trusted-proxy` auth with the UI and the proxy;
  - `ResolveAgentIdentity` over h2c on :8083;
  - agentgateway routing on the A2A session field;
  - RustFS presigned URLs downloaded from inside a session;
  - a live view built from telemetry;
  - trace continuity across proxy-delivered A2A;
  - gVisor on WSL2;
  - `CreateSession` followed by `SendMessage`;
  - how to detect a busy session and the end of its turn.
- At the end: a session calls `collab_whoami` and sees its own Agent and session, the trace shows in Grafana, and `/ui` loads.

**Phase 1: A2A.**
- Adds: async send, reply delivery, the per-session queue, the envelope and the loop guard.
- At the end: scenario A without objects or KV. The repo → session cache fills, rapid clicks queue and drain in order, and "reviewed the PR" messages scroll by.

**Phase 2: KV.**
- Adds: `KVStore`.
- At the end: PR sessions write tips and status under their prefix, and the visualizer shows pre-populated and new tips.

**Phase 3: channels.**
- Adds: `Channel`, writer-driven setup, `channel_publish`, and scenario C with the shared incident registry.
- At the end: the full four-button incident script runs.

**Phase 4: permissions on A2A, KV and channels.**
- Adds: policy mode `enforce` for those three.
- At the end: both scenarios still pass with enforcement on. Removing a grant produces a visible denial. For example, a specialist that tries to write the incident registry is refused.

**Phase 5: objects.**
- Adds: `ObjectStore` with claim check, and context loading for PR review.
- At the end: scenario A as told in section 4.1, with object boxes in each session's data directory.

**Phase 6: permissions on objects.**
- Adds: `enforce` for `ObjectStore`.
- At the end: a reviewer without `read` on `pr-context` is denied a claim check, and the denial shows.

**Phase 7: polish.**
- Adds: the optional kagent UI extension (caller cards in the kagent chat), the EC2 + ALB demo for others, and a screen recording of a good run as the live-demo backup.
- At the end: someone outside the laptop can run the demo.

## 6. What changes in kagent core

The proxy stands in for a few small core changes. Adopting the model would need roughly these:

- **Enforcement at the egress gateway.** Substrate's egress gateway already sees every call a session makes. It would call back into the controller for a policy decision. That is a small controller change, with no separate enforcement point.
- **Owner or policy for session lookup.** Today only the owner of a session can look it up. That becomes "the owner, or someone allowed by policy". The proxy's only shim today is listing all sessions for an Agent and matching on the ID.
- **A controller-set caller identity** passed to the runtime, replacing the proxy's unsigned envelope line.
- **Inbound A2A queues for sessions,** replacing the proxy's in-memory retry queue.
- **A configurable golden-image startup timeout.** It is hard-coded at 30 s where kagent calls Substrate. It should be configurable through Substrate, with a health endpoint.

## 7. Discussion points for maintainers

The demo exists to make these questions concrete. It takes a position on each so there is something to react to, but none of them is settled.

- **What are the right semantics for a channel?** The demo uses pure pub-sub with one writer and listeners created per instance. Is that the right base, or should channels have retention, replay or shared consumers?
- **Inbound queues per session.** Should an Agent declare whether it accepts queued messages, and how many? What happens when the queue is full?
- **Session-level access and "Teams".** How should Agents, sessions, channels and stores be grouped, for a mix of per-request and long-lived sessions? The demo leaves out an "any session of this Agent" scope because sharing belongs here.
- **Discovery of shared sessions.** How does a caller find a long-lived session it is allowed to use, rather than being handed its ID?
- **Networks of channels.** What changes when a listener is also a writer, so that channels chain?

## 8. Known limitations and non-goals

- Not a secure demo: enforcement is advisory against a compromised session; core fixes this.
- Substrate egress caches actor JWTs by actor name (agent-substrate/substrate#2208). Never recreate an actor under the same name.
- The caller envelope is unsigned, so anyone who can send a message can forge one.
- One shared user identity, with no tenants or per-viewer isolation.
- Queues, channel instances and the repo/alert session caches are in memory and are lost when the proxy restarts.
- No channel retention, replay or cursors. A listener that doesn't exist misses the message.
- One writer per channel. No shared listener sessions and no networks of channels.
- Channel and session cleanup are left to kagent's normal session expiry.
- No agent uploads to object stores. Whether `object_upload` should exist is an open question for the owner.
- No real repos, webhooks, clusters or incidents. All outcomes are mocked by the model.
- Claude harness with Haiku only. ADK and Codex harnesses are not exercised.
- Chrome only, with no colour-blind accommodation.
- The login front for the EC2 demo is undecided.
- No chaos tests, soak tests, stub LLM or extra test tiers.

## 9. Where the detail lives

- `ai/ui-spec.md`: the visualizer and the demo controls for each scenario.
- `ai/architecture/README.md`: the component map, how the pieces fit, and the glossary. It links to one file per component: `mcp-layer.md`, `identity.md`, `policy.md`, `crds.md`, `a2a.md`, `channels.md`, `kv-store.md`, `object-store.md`, `observability.md`, `ui.md`, `agents-and-harness.md`, `test-strategy.md`.
- `ai/deployment-spec.md`: the laptop kind setup, and the stand-up procedure for EC2 behind an external ALB.
- `ai/owner-decisions.md`: the decisions this spec follows.
