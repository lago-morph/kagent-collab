# kagent Collaboration Primitives: Demo Spec (v0.3)

Nov 29, 2026 · @Jonathan

This is the story of the demo: what it shows, how the pieces behave, and what a viewer sees. It deliberately leaves out schemas, error tables and state machines. Those live in the architecture files (section 10). Where this spec and [owner-decisions.md](owner-decisions.md) disagree, the decisions win. Every name used here is defined in [glossary.md](glossary.md), the one glossary for the repo.

## 1. What this is

kagent 1.0 runs every agent conversation (a **session**) in its own sandboxed Substrate actor. That gives strong isolation, but it also means each session is on its own. This demo adds a small object model that lets sessions work together:

- **Sessions talk to sessions** over A2A, asynchronously. The callee's answer comes back to the caller automatically, as a new message.
- **Channels** let one writer session publish to a set of listener sessions (pub-sub).
- **KV stores** give sessions a shared place to keep small facts: tips, status, an incident registry.
- **Object stores** let sessions fetch prepared context, such as a repo snapshot or a coding standard, and upload their own results, such as an incident report, by claim check.
- **Access rules** say which Agents may do what, written in Kubernetes RBAC shape.

It is an executable demo of that abstraction. The questions it answers are: does the object model fit kagent, and does it work in two realistic scenarios? The kagent maintainers have already said they support exploring this, so the demo does not argue for the idea. It shows the idea working and gives the maintainers something concrete to discuss (section 7).

Everything runs on stock kagent v1.0.1 and Substrate in a kind cluster. A single component outside kagent core, the **collab proxy**, provides the primitives. It serves MCP tools to agents, forwards A2A between sessions and delivers the replies, hosts the channel instances and the stores, and serves the visualizer at `/ui` (it is also the visualizer's backend). Agents reach it the way they reach any MCP server: through a `RemoteMCPServer` with Substrate actor JWTs. The proxy is scaffolding. Section 6 lists the small core changes that would make most of it unnecessary.

This is a controlled demo, not a secure or production system, and nothing in it needs to survive a restart. There are no fallback states and no recovery paths: if something breaks, the demo breaks, and that is fine.

## 2. The object model

Everything lives in the API group `collab.kagent.dev/v1alpha1`. It follows kagent's naming style: plain PascalCase nouns, `categories=kagent` (plus `collab`), and short names where they help. There are three new kinds and one annotation:

| Object | What it is | Who may use it |
| --- | --- | --- |
| Annotation on `Agent` | Which Agents this Agent accepts A2A messages from | RBAC-shaped rules in the annotation |
| `Channel` | Definition of a pub-sub group: one writer, n listeners | The writer and the listeners named in the spec |
| `KVStore` | A shared key-value store | `spec.access` rules |
| `ObjectStore` | A bucket of objects, seeded or uploaded | `spec.access` rules |

Two rules shaped this:

- If something would naturally be a field on an existing kagent CRD, it goes in an annotation on that CRD. Annotations can't be validated at admission, and we accept that.
- We never add a new CRD just because kagent's CRDs can't take new fields. That is why there is no separate access-policy kind.

Each primitive has a policy mode, **open** or **enforce**, set in the proxy config; changing it needs a proxy restart. In open mode every call is allowed. In enforce mode the access rules decide. There is no audit mode.

Access rules have the shape of an RBAC `PolicyRule` (`verbs`) with RoleBinding-style `subjects` next to them. The object that holds the rules is the implied resource. Subjects are Agents, named directly or picked with a label selector. Selectors work for any verb.

### 2.1 Sessions talking to sessions: the Agent annotation

A session can send a message to another Agent. If the message names no session, a new session of that Agent is created. If it names one, that session continues. The receiving Agent decides who may do this, with the annotation `collab.kagent.dev/access`. It is **one list**: the Agents this Agent accepts A2A messages from. Its only verb is `send`, and a grant covers both opening a new session and sending to an existing one.

Replies need no grant: a reply answers a message the caller itself sent. Channel deliveries need none either, because the `Channel` is their access model. Requests from outside (the visualizer's buttons) come through the proxy's external entry and aren't checked, because the caller is not an Agent.

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: Agent
metadata:
  name: platform-incident-responder
  namespace: kagent
  annotations:
    collab.kagent.dev/access: |
      - verbs: [send]
        subjects:
        - kind: Agent
          selector: {matchLabels: {collab.kagent.dev/role: specialist}}
spec:
  # harnessRef, template.inline (tools, prompt) as usual
```

In the demo, the two incident responders accept messages from their specialist Agents. The PR reviewer gets its requests only from the visualizer through the external entry, so it lists no Agents; an Agent that sent it PR requests would go on its list. The specialists list no Agents. There is no wider "any session of this Agent" scope: sharing sessions across callers is part of the "Teams" discussion (section 7).

### 2.2 Channels

A `Channel` is a static definition. It names one **writer** Agent and one or more **listener** Agents, and that pairing is its whole access model. A Channel has no `spec.access`.

Channel **instances** are dynamic. They live in memory inside the proxy and are not Kubernetes objects. Each time a request reaches the writer Agent without a session, a new instance starts, with a fresh session for every listener Agent (section 3.5).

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
  - {name: security-specialist}
```

The field names `writer` and `listeners` are owned by [architecture/crds.md](architecture/crds.md).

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

An `ObjectStore` is a set of objects in our own bucket on Substrate's bundled RustFS. It has two verbs: `read` (fetch an object) and `write` (upload one). `make demo-seed` seeds the initial objects, and agents can upload more during the demo.

```yaml
apiVersion: collab.kagent.dev/v1alpha1
kind: ObjectStore
metadata: {name: incident-reports, namespace: kagent}
spec:
  description: Incident reports written by specialists, one per incident and specialty.
  access:
  - verbs: [write]
    subjects:
    - kind: Agent
      selector: {matchLabels: {collab.kagent.dev/role: specialist}}
  - verbs: [read]
    subjects:
    - kind: Agent
      selector: {matchLabels: {collab.kagent.dev/role: responder}}
```

The demo has two stores: `pr-context` (seeded; `pr-reviewer` may read) and `incident-reports` (empty at start; specialists write, responders read).

### 2.5 The tools an agent sees

Each demo agent lists the collab proxy under `spec.template.inline.tools`. The proxy's MCP endpoint is stateless, like core's `/mcp`. These are the tools:

- `collab_whoami`, `collab_list`: who am I (Agent and session), and which channels and stores can I see.
- `a2a_send`: send a message to an Agent, optionally to a given session. It returns a `message_id`, which the reply will name.
- `channel_publish`: publish to the channel instance this writer session owns. It also returns a `message_id`.
- `kv_get`, `kv_list`, `kv_put`, `kv_delete`: use a KV store.
- `object_fetch`: get a download claim check (a short-lived download URL and a ready-to-run command) for an object.
- `object_upload`: get an upload claim check (a short-lived upload URL and a command that packs and uploads a directory) for a new object.

The kagent harness also gives every agent its own built-in tools: `bash`, `read_file`, `write_file`, `edit_file`, `list_files` and `grep_file`. Its `ask_user` is turned off for the whole cluster, because nobody would answer the question. The `tools` list on each Agent limits which collab tools it sees; it does not hide the built-ins.

There is no tool for replying: an agent's final answer to a message is its reply. Inputs, outputs and errors are defined in [architecture/mcp-layer.md](architecture/mcp-layer.md) and the component files.

## 3. How the pieces behave

### 3.1 Identity: who is calling

Every tool call carries the session's Substrate actor JWT. The proxy verifies it with a port of kagent's own verifier (`go/core/internal/substrate/actor_jwt.go`). It then asks kagent which Agent the session belongs to, using `AgentIdentityService/ResolveAgentIdentity` on the controller at `kagent-controller.kagent:8083`, which returns namespace, name, UID and labels. Agents never hold credentials of their own, and identity always comes from the platform.

For sessions it creates, the proxy acts as the same user the kagent UI uses (`admin@kagent.dev`). Everyone shares that one identity, there are no tenants, and name prefixes avoid clashes. Proxy-created sessions get readable names, so they make sense in the kagent sidebar. kagent runs in `trusted-proxy` auth mode, and the proxy sends the same shared token as the UI; there is no insecure fallback. Details are in [architecture/identity.md](architecture/identity.md).

### 3.2 Async A2A with automatic replies

`a2a_send` takes an `agent` (namespace/name, always required) and an optional `session_id`. kagent's session ID is also the A2A `contextId`.

- **Without `session_id`:** the proxy creates a session of the target Agent and waits for it (up to 20 seconds; a timeout is an error), records where it came from (parent session and depth), and only then sends the first message.
- **With `session_id`:** the proxy first checks that the session belongs to `agent`, then continues it.

The call returns at once with a `message_id`, and the caller's turn goes on. The proxy sends the message with kagent's "return immediately" option, then polls kagent for the callee's task about every 2 seconds. That poll reads kagent's store and never wakes the callee. When the task ends, the proxy takes the callee's final output and delivers it as a **new message into the caller's session**, marked as a reply and naming the `message_id` it answers. That wakes the caller, so nobody blocks. A caller that sent to several agents matches each reply by that ID. The reply carries everything the callee produced, tool calls and tool results included. Those reach the caller as text holding their JSON exactly as kagent returned it, because kagent would otherwise take them for the caller's own tool calls; the proxy's record and the visualizer keep them as they came.

Receivers never send a reply themselves: their final answer is the reply. Replies never earn a reply of their own, so conversations can't bounce back and forth. Messages from outside the cluster (the visualizer's buttons) get replies too; they come back to the proxy, and the visualizer shows them. In the PR scenario, the review in the reviews box is the reviewer's reply.

Sessions in kagent go quiet after every turn and resume from the Agent's golden snapshot, which is fast. The demo adds no extra "starting" states.

### 3.3 Per-session queue

kagent rejects a send immediately if the target session is already running a task. The proxy keeps an in-memory inbound queue per session, for every kind of message (sends, replies and channel deliveries):

- It holds the rejected message and retries about every 3 seconds.
- It delivers queued messages in order, and sends the next one as soon as it sees the session's turn end.
- During normal operation it never drops a message.

The session can't see the queue. The visualizer shows a queue count per session. Real inbound queues are a core change (section 6). Details are in [architecture/a2a.md](architecture/a2a.md).

### 3.4 Caller envelope

Every message the proxy delivers starts with one line naming the sender Agent and session, the kind of message (a send, a reply or a channel delivery) and its `message_id`. Channel deliveries also name the channel; replies also name the message they answer and the callee's task. The exact format is in [architecture/a2a.md](architecture/a2a.md). That is how a receiver knows who is talking, and how a caller matches a reply. The line is not signed (section 9).

### 3.5 Channels: writer-driven setup, pure pub-sub

Channels follow NATS core semantics: every listener sees every message, and a listener that doesn't exist misses it. There are no cursors, no retention, no replay and no "read" tool. A busy listener doesn't miss anything, because its per-session queue holds the message.

The writer drives setup. When a request arrives for a writer Agent and names no session, the proxy handles it, all or nothing:

1. It creates one session per listener Agent.
2. It creates the channel instance in memory.
3. It sends the request to a new writer session.
4. It returns the writer's session ID to the external caller, who keeps it and sends later requests to that session.

Rules for channel instances:

- Each channel has one writer.
- A listener session belongs to exactly one channel instance and is never shared.
- There are no networks of channels.
- Cleanup follows kagent's normal session expiry.

The writer calls `channel_publish(payload)` with JSON in a small demo schema. The proxy wraps the payload in its envelope and sends it to every listener session as an A2A message, queueing per session. Listeners know nothing about channels: to them it is just an incoming message, and their system prompt tells them what to do with it. When a listener's turn ends, its final answer goes back to the writer session as a reply naming the publish. A listener whose prompt says the message is not for it answers "not processing this message"; that reply is delivered like any other, and the writer's prompt ignores it. Details are in [architecture/channels.md](architecture/channels.md).

### 3.6 Claim-check objects

Objects never pass through a tool result. A session that wants context calls `object_fetch`. The proxy verifies the JWT, resolves the session's Agent through kagent and checks the `ObjectStore` rules for `read`. It then returns a presigned RustFS download URL that is valid for about 5 minutes, plus a ready-to-run command. The agent downloads the object with busybox `wget` in its harness image and unpacks it into its persistent data directory, so the object survives the session's quiet periods between turns.

Uploading works the same way in reverse. The session writes its files into an upload directory and calls `object_upload`. The proxy checks `write` and returns a short-lived, single-use upload URL on the proxy itself, plus a command that packs the directory and posts it there with busybox `wget` (the harness image has no client that can PUT to RustFS). The proxy streams the upload into RustFS with its own credentials.

The proxy mints every claim check, so it knows which objects each session has fetched and uploaded, and the visualizer draws them. Details are in [architecture/object-store.md](architecture/object-store.md).

### 3.7 Loop guard

A loop guard caps spend, not behaviour. The proxy tracks depth and fan-out per root conversation, using the provenance it recorded at create time. A send that would exceed either limit is refused. The defaults are high and configurable, and one switch turns the guard off. There are no hourly or global caps.

### 3.8 Front door

External A2A comes in through **agentgateway**. agentgateway routes requests for channel-writer Agents by path to the collab proxy's external entry, because the proxy has to set up the channel instance and queue later requests. agentgateway can't route on the A2A body (route matches are path, method, headers and query only), so path routing is the plan.

The visualizer's buttons call the same external entry inside the proxy, so every button press is a real message through the per-session queue, and its reply comes back to the proxy. See [architecture/README.md](architecture/README.md).

### 3.9 What the visualizer is built from

Every send, reply, channel delivery, queue change, KV change, claim check and denial passes through the proxy. So the proxy keeps its own record of all of it and streams it live to the visualizer. Everything the visualizer shows as a message is a real message that passed through the proxy, and its text comes from that message, never from traces or logs. Content capture in kagent's telemetry stays off.

Traces and logs are still collected from day one, by a Grafana `otel-lgtm` stack in the cluster, so nobody reads pods one by one. A chain of session to session to reply, including channel fan-out, appears as one trace. kagent already propagates trace context, and the proxy adds its own spans. Traces are not real time, so they are for debugging and for the visualizer's "Trace" links into Grafana, not for animating the view. A check confirms that the proxy's own events cover every widget (a written map in phase 0, a live run at the phase 3 (channels) test gate); only where the proxy lacks a fact would the live view look at logs, then traces. Details are in [architecture/observability.md](architecture/observability.md) and [architecture/ui.md](architecture/ui.md).

## 4. The scenarios

All demo agents use the kagent harness (kagent's own Harness `kagent-default`) with Haiku, set through a ModelConfig so the model stays configurable. Reasoning is off: kagent v1.0.1 has no way to turn it on for Anthropic on this harness. The visualizer plays every outside actor (the webhook sender, the alert sender) with buttons. There are no real repositories, webhooks, reviews or broken clusters.

### 4.1 Scenario A: PR review (leads the demo)

**Cast.**
- One Agent, `pr-reviewer`.
- Two fictional repos, A and B, which exist only in the visualizer.
- From phase 2 (KV): one KVStore, `pr-tips`, which `pr-reviewer` can read and write.
- From phase 5 (objects): one ObjectStore, `pr-context`, holding each repo's snapshot, coding standards and an architecture analysis of the whole repo.

**What drives it.** The visualizer acts as the webhook handler and keeps a cache of repo → session. The first PR for a repo goes out without a session, so a new `pr-reviewer` session is created and its ID is cached. Later PRs for that repo go to the cached session.

**What a session does with each request.**
1. It reads the request.
2. It looks up, in a routing table in its system prompt, which context objects this repo needs.
3. It checks whether those objects are already in its data directory.
4. If not, it fetches them by claim check.
5. It writes a made-up review as its final answer.

It also writes tips and status into KV under a prefix taken from the first characters of its session UUID. In phases before objects exist, it skips steps 2-4 and just answers that it reviewed the PR.

**Results.** The review is the session's reply to the PR request. The reply comes back to the proxy, which shows it in a scrolling reviews box in the visualizer.

**What the viewer watches** (full build, from phase 5 (objects)):

1. **"PR on repo A".** The repo → session cache gains an entry for A, and a new `pr-reviewer` session appears. Object boxes for A's snapshot, standards and architecture notes fill in that session's card. A review for A scrolls into the reviews box, and a few tips under that session's prefix appear in the KV panel next to the pre-populated tips.
2. **"PR on repo B".** A second session appears and loads B's objects, not A's. A second review arrives.
3. **"PR on repo A" again.** The cached session handles it. No new session is created and no objects are fetched, because they are already loaded. The review comes back faster.
4. **"PR on repo A" clicked three times quickly.** The first click starts a turn. The other two show up as a queue count of 2 on A's session, which counts down as each turn ends. Three reviews arrive in order.
5. **Reset.** The cache, sessions and KV contents clear, ready for another run.

### 4.2 Scenario C: incident response

**Cast.**
- Two writer Agents: `platform-incident-responder` and `edge-incident-responder`.
- Two Channels, one per responder, with their own specialist listeners: `platform-incidents` (Kubernetes, infrastructure, security) and `edge-incidents` (infrastructure, security). The infrastructure and security specialists appear in both channels, so they get a separate session in each.
- One KVStore, `incident-registry`, which only the two responders can read and write. Specialists have no access.
- From phase 5 (objects): one ObjectStore, `incident-reports`, which specialists write and responders read.

**What drives it.** The visualizer acts as the alert sender. It picks the responder for each alert and keeps one session per responder. The first alert to a responder sets up its channel instance, so the listener sessions appear first, then the writer session.

**What a responder does.** It triages the alert. Then it either handles the alert alone, or it publishes a JSON help request with `incident_type`, `incident_id` and `summary`. Its final answer is its reply to the alert sender, which the visualizer shows.

**What a specialist does.** It acts only on the incident types in its prompt. For one of its types it writes mock findings that sound right for its specialty and, from phase 5 (objects), uploads them as an incident report to `incident-reports`, named after the incident and its specialty. Its final answer, the findings plus the report name, goes back to the responder as a reply. For any other type it answers "not processing this message", and the responder ignores that reply.

**What the viewer watches:**

1. **"Gateway API controller crashed".** The platform responder's channel instance comes up: the three specialist sessions appear, then the responder session. The responder registers an active incident in `incident-registry`, and the viewer sees the key appear. It publishes a help request, and the graph shows one delivery fanning out to all three specialists. The Kubernetes and infrastructure specialists upload their reports (boxes appear on their cards and in the incident-reports panel) and reply with findings; the security specialist replies "not processing this message". If replies land close together, they wait in the responder's queue.
2. **"503s on the external load balancer".** The edge responder's instance comes up. The responder checks KV, finds the gateway-controller incident, and decides the 503s are a symptom. It marks the alert as dependent ("noted, not triaged") and does not fan out. The graph stays quiet on the edge channel, which is the point.
3. **"Clear KV store".** The registry empties. This uses a demo-only proxy admin endpoint, the only write path that doesn't go through an agent.
4. **"503s on the external load balancer" again.** The edge responder session (cached by the alert sender) finds no active incident this time. It registers its own and fans out to its infrastructure and security specialists, whose replies come back.

Throughout, the visualizer shows every message to and from the responders, channel deliveries, replies, queues, KV contents and uploaded reports. A final incident report, RAG and real breakage are out of scope.

The UI for both scenarios is described in [ui-spec.md](ui-spec.md).

## 5. Phases

Each phase adds to the one before and ends with end-to-end acceptance tests against the real Haiku model. The tests assert outcomes (messages, KV values, sessions created, objects, denials) from the proxy's own records, not wording. Every contract also has unit tests and per-component integration tests, and Playwright drives the UI and the demo buttons ([architecture/test-strategy.md](architecture/test-strategy.md)).

**Phase 0: foundations and spikes.**
- Adds: the proxy skeleton with identity, the otel-lgtm stack, a minimal `/ui`, and the laptop deployment (kind with the ai-sandbox node image, Kubernetes 1.37.0).
- Spikes and checks:
  - `trusted-proxy` auth with the UI and the proxy;
  - `ResolveAgentIdentity` over h2c on :8083;
  - RustFS presigned downloads from inside a session (measured: works), and uploads through the proxy (the RustFS wiring joins the deployment in phase 5 (objects));
  - the proxy's own events cover every visualizer widget (a written map now; the live check at the phase 3 (channels) test gate);
  - trace continuity across proxy-delivered A2A, including agentgateway's spans (the full chain with `a2a_send` and replies in phase 1 (A2A));
  - gVisor on WSL2;
  - `CreateSession` followed by `SendMessage`;
  - how a busy session is detected, and how quickly `GetTask` shows the end of its turn;
  - kagent's kind feature gates on Kubernetes 1.37;
  - the cluster's peak memory during both scenarios, to size the EC2 instance (measured in phase 5 (objects), when both full scenarios exist).
- At the end: a session calls `collab_whoami` and sees its own Agent and session, the trace shows in Grafana, and `/ui` loads.

**Phase 1: A2A.**
- Adds: async send, automatic replies, the per-session queue, the envelope and the loop guard.
- At the end: scenario A without objects or KV. The repo → session cache fills, rapid clicks queue and drain in order, and "reviewed the PR" replies scroll by.

**Phase 2: KV.**
- Adds: `KVStore`.
- At the end: PR sessions write tips and status under their prefix, and the visualizer shows pre-populated and new tips.

**Phase 3: channels.**
- Adds: `Channel`, writer-driven setup, `channel_publish`, and scenario C with the shared incident registry.
- At the end: the full four-button incident script runs.

**Phase 4: enforcement for A2A, KV and channels.**
- Adds: policy mode `enforce` for those three, fully implemented and tested.
- At the end: both scenarios still pass with enforcement on, and the tests show that calls nobody granted are refused, for example a specialist writing the incident registry. Showing a denial on screen is optional (section 8).

**Phase 5: objects.**
- Adds: `ObjectStore` with download and upload claim checks, context loading for PR review, and incident reports in scenario C.
- At the end: scenario A as told in section 4.1, with object boxes in each session's card, and scenario C with uploaded reports.

**Phase 6: enforcement for object stores.**
- Adds: `enforce` for `ObjectStore`, fully implemented and tested.
- At the end: the tests show a reviewer without `read` on `pr-context` is denied a download claim check, and a responder is denied an upload to `incident-reports`.

**Phase 7: polish.**
- Adds: the EC2 + ALB demo for others, and whichever optional items (section 8) there is time for.
- At the end: someone outside the laptop can run the demo.

## 6. What changes in kagent core

The proxy stands in for a few small core changes. Adopting the model would need roughly these:

- **Enforcement at the egress gateway.** Substrate's egress gateway already sees every call a session makes. It would call back into the controller for a policy decision. That is a small controller change, with no separate enforcement point.
- **Owner or policy for session lookup.** Today only the owner of a session can look it up. That becomes "the owner, or someone allowed by policy". The proxy's only shim today is listing all sessions for an Agent and matching on the ID.
- **A controller-set caller identity** passed to the runtime, replacing the proxy's unsigned envelope line.
- **Inbound A2A queues for sessions,** replacing the proxy's in-memory retry queue and its task polling for replies.
- **Suggested: per-Agent switches for the kagent harness's built-in tools.** Today `bash`, the file tools and `ask_user` can only be switched on or off for the whole cluster (`config.runtimeDefaults.builtinTools`). These primitives need a per-Agent switch for two reasons:
  - *They make headless sessions normal.* A session can now be started by another session, by a channel delivery or by an external caller, with no human watching. In such a session `ask_user` parks the turn in `input-required`, the turn counts as ended, and the automatic reply is a question nobody will answer. So collab Agents need `ask_user` off. A person chatting with an Agent in the kagent UI on the same cluster wants it on. A cluster-wide switch forces one answer on both.
  - *Access is granted per Agent everywhere else.* Who may message whom, and who may read or write each store, is set per Agent, but every Agent gets the same shell. Claim checks need `bash` only in the Agents that fetch or upload objects. A responder that only triages and publishes doesn't need it. Replies are forwarded verbatim, tool results included, so a claim URL can show up in another session's reply. A shell for every Agent means any of them can use that URL.
- **A configurable golden-image startup timeout.** It is hard-coded at 30 s where kagent calls Substrate. It should be configurable through Substrate, with a health endpoint.

## 7. Discussion points for maintainers

The demo exists to make these questions concrete. It takes a position on each so there is something to react to, but none of them is settled.

- **What are the right semantics for a channel?** The demo uses pure pub-sub with one writer and listeners created per instance. Is that the right base, or should channels have retention, replay or shared consumers?
- **Inbound queues per session.** Should an Agent declare whether it accepts queued messages, and how many? What happens when the queue is full?
- **Separate permissions for opening a new session versus sending to an existing one.** The demo uses one list per Agent for both. Should an Agent be able to let some callers continue existing sessions without letting them open new ones?
- **Session-level access and "Teams".** How should Agents, sessions, channels and stores be grouped, for a mix of per-request and long-lived sessions? The demo leaves out an "any session of this Agent" scope because sharing belongs here.
- **Discovery of shared sessions.** How does a caller find a long-lived session it is allowed to use, rather than being handed its ID?
- **Networks of channels.** What changes when a listener is also a writer, so that channels chain?

## 8. Optional

These are built only if time allows. Phases 4 (enforcement for A2A, KV and channels) and 6 (enforcement for object stores) stay fully implemented and tested either way; only *showing* a denial is optional. [ui-spec.md](ui-spec.md) §10 has the same list with the screen details.

- **Policy probe buttons** that show a denial on screen. With correct prompts no agent tries a forbidden action, so a probe asks one to: a specialist reads the incident registry, a specialist messages the PR reviewer, a PR on a restricted area of repo B needs an object the reviewer may not read, a responder tries to upload a report.
- **The kagent UI extension:** caller cards in the kagent chat, showing who sent each collab message and which message a reply answers.
- **The 2-minute recorded version:** a screen recording of a good run, kept as the live-demo backup (with a presenter mode in the visualizer).
- **"Read by" tags** on KV rows when an agent reads a key.
- **Download confirmation** on loaded-object boxes, if a simple signal exists.
- **Restricting access to the EC2 demo**, which is otherwise public.
- **A long-lived cloud VM**, if the maintainers want one; the owner would fund it.

## 9. Known limitations and non-goals

- Not a secure demo: enforcement is advisory against a compromised session; core fixes this.
- Substrate egress caches actor JWTs by actor name (agent-substrate/substrate#2208). Never recreate an actor under the same name.
- The caller envelope is unsigned, so anyone who can send a message can forge one.
- One shared user identity, with no tenants or per-viewer isolation.
- Queues, channel instances, recorded replies and the repo/alert session caches are in memory and are lost when the proxy restarts. There is no recovery; `make demo-reset` starts again.
- No channel retention, replay or cursors. A listener that doesn't exist misses the message.
- One writer per channel. No shared listener sessions and no networks of channels.
- Channel and session cleanup are left to kagent's normal session expiry.
- Turns the proxy did not start (a human chatting in the kagent UI) don't appear in the visualizer; they are visible in Grafana.
- No real repos, webhooks, clusters or incidents. All outcomes are mocked by the model.
- kagent harness (Go ADK) with Haiku only, with reasoning off. The Claude and Codex harnesses are not exercised. The Claude harness remains an option for an Agent that wants it, but its replies arrive as dozens of text parts until its driver gets a non-streaming mode (kagent #3759).
- The kagent harness's built-in tools can only be switched off for the whole cluster, not per Agent.
- Chrome only, with no colour-blind accommodation.
- The EC2 demo has no login: it is public, in a disposable, short-lived account.
- No chaos tests, soak tests, stub LLM or extra test tiers.

## 10. Where the detail lives

- [owner-decisions.md](owner-decisions.md): the decisions this spec follows. Read it first.
- [glossary.md](glossary.md): every name, used exactly as written there.
- [ui-spec.md](ui-spec.md): the visualizer and the demo controls for each scenario.
- [architecture/README.md](architecture/README.md): the component map and how the pieces fit. It links to one file per component: `mcp-layer.md`, `identity.md`, `policy.md`, `crds.md`, `a2a.md`, `channels.md`, `kv-store.md`, `object-store.md`, `observability.md`, `ui.md`, `agents-and-harness.md`, `test-strategy.md`.
- [deployment-spec.md](deployment-spec.md): the laptop kind setup, and the Terraform stand-up for EC2 behind an external ALB.
