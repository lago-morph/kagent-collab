# Agent developer review of spec v0.2

Reviewer lens: I write agent loops (LangGraph, Claude Agent SDK) and ship them as a container in a
Deployment that talks HTTP to other services with env-var API keys. I am moving to kagent and
learning Agent / AgentTemplate / Harness / ModelConfig / RemoteMCPServer / EgressPolicy and
"a conversation is a sandboxed actor" along the way. I read the spec as the person who has to write
the agents, the prompts and the YAML for them.

## Verdict

I could build the demo agents from this spec, but on day one I would hit avoidable failures. The
biggest ones: `object_fetch` hands back a `curl` command, and none of the built-in harness images
ship curl. A bare `unauthenticated` error covers six different wiring mistakes. Channel cursors
belong to each session, so they don't hold up across notify-opened sessions. A shared session can
only be found through list-and-pick, which races. The ideas behind the four primitives are right
and most tool shapes feel familiar, but the spec has no glossary, no quickstart, no story for
"receiving agent" authors, and no local dev loop. It also drifts from kagent core's own MCP tool
names, which it says it will later merge with. My confidence that the abstraction is right: medium-high.
My confidence that a new developer gets it working without help: low until the items below are fixed.

## Strengths

- One mental model for authorization (RBAC-shaped rules on the target object). Its RBAC verbs and
  subjects are things I already half-know from `kubectl`. `/v1/can-i` mirrors `kubectl auth can-i`.
- Identity is never something my code handles. No API key in env, no token plumbing. For an agent
  developer this is the single best property of the design.
- Memory CAS semantics match JetStream KV / etcd closely (`if_version: 0` = create-only, mod-revision
  compare), so the migration path is honest (§6.3).
- Timeouts are explicit (`wait_seconds` is the whole budget, under the 30 s MCP timeout), and
  "expiry is not an error" is the right call for LLM callers (§8.1, §8.4).
- Prompt guidance per primitive (§7.8) and "write `description` for the model" (§6.1) show the
  author thinks about the model as the real API consumer.
- Open mode in phases 1 to 3 lets me get collaboration working before policy. That is the right order for a developer.

## Findings

1. **[blocker] `object_fetch` / `object_upload` return a `curl` command, but no built-in harness image
   has curl** — §7.5, §10.1 — The Go runtime image installs only `bash ca-certificates git` on
   alpine (`/tmp/ref/kagent/go/Dockerfile:36`). The Claude harness adds `libgcc libstdc++ ripgrep`
   (`go/harness/claude/Dockerfile:27`), the Codex harness adds `libgcc libstdc++`
   (`go/harness/codex/Dockerfile:26`), and the Python image is debian-slim with `bash ca-certificates
   libstdc++6` only, with no git either (`python/Dockerfile:10`). So on day one Scenario A's reviewer
   runs the returned command and gets `curl: command not found`. On the Python ADK, `git clone
   widgets.bundle` fails as well. Busybox `wget` exists in the alpine images. — Suggestion: (a) add a
   phase-0 spike: "which HTTP client and git exist in each harness image"; (b) return a `wget`
   variant (busybox supports `--header`), or return `commands: {curl, wget}` and let the tool
   description say which to use; (c) better, ship a tiny static `collab` CLI as a kagent skill/plugin
   image (`AgentTemplate.spec.skills` / `plugins`, `agenttemplate_types.go:170,216`), so the
   command is `collab fetch repo-seeds/widgets -o widgets.bundle` on every harness. It also verifies the sha256, which a model never will.
   State in §9.4 that object tools need a harness with a shell tool. The kagent ADK bash tool can be
   disabled (`DisableBash`, `go/adk/pkg/agent/agent.go:80`).

2. **[major] `unauthenticated` is one error for six distinct developer mistakes** — §4.1, §8.1 — On day one my
   first MCP call fails because I forgot `actorJwt`, put the wrong audience (the URL instead of
   `kagent-collab`), pointed a BYO client at the URL without the placeholder `Authorization` header,
   or the session was deleted. All of these surface as the same `unauthenticated`. — Suggestion: add
   `details.reason` with a closed enum: `no_token`, `bad_signature`, `wrong_audience` (include
   expected vs got), `not_session_actor`, `session_not_found`, `mcp_session_mismatch`. None of
   these leak anything a caller could abuse. Apply the same to `permission_denied`: include
   `details.verb`, `details.resource`, `details.subject` (the resolved caller), and a `hint` such as
   "add a rule to Agent kagent/pr-reviewer `collab.kagent.dev/access` granting `create-session` to
   Agent kagent/pr-orchestrator". The model passes that hint straight to the user, which is the
   fastest debugging loop available.

3. **[major] Channel cursors are per session, but the consumers I need are per Agent** — §6.2, §7.3, §3.3
   `channel_cursors(channel_uid, session_id)` — Coming from Kafka consumer groups or NATS durable
   consumers, I expect the cursor to belong to a named consumer, usually "the diag-triage agent",
   not to one conversation. Notify opens a new session per debounce window. If triage session 1
   dies halfway, its messages are not redelivered to session 2, because session 2 starts its own
   cursor at its own `from_seq`. So "at-least-once" (§8.5) holds only within one session, and for
   notify-driven agents a session lasts one window. Also, a non-notify session that subscribes late
   gets `from: earliest` by default and replays up to 1000 retained messages into its context. —
   Suggestion: add an optional `consumer` parameter. The default stays the session, and
   `consumer: agent` shares the cursor across all sessions of the caller's Agent, which is the
   Kafka group-id analogue. Or make a notify-opened session inherit the previous notify session's
   uncommitted range. At minimum, state in §8.5 that delivery is at-least-once per session only, and
   document what a crashed notify session loses.

4. **[major] Shared-session discovery is list-and-pick, which races and gives the model nothing to pick by** —
   §7.2 `a2a_list_sessions`, §10.2 diag-rag — `a2a_list_sessions` returns `[{session_id,
   created_at, created_by}]`. Two triage sessions started close together both see an empty list and
   both create a diag-rag session, and from then on the model must pick between them with no name.
   A Redis or etcd developer would expect get-or-create by key. kagent Sessions already have a
   display name (`go/core/internal/mcp/sessions.go:52`, `rename_session`). — Suggestion: add
   `session_key` to `a2a_send`. It means "continue the session with this key under my scope
   (caller-sessions or agent-sessions), creating it atomically if absent". Store it in provenance
   and set it as the kagent session name, so it is visible in the UI. This removes list-then-send
   from the Scenario C flow, and `a2a_list_sessions` becomes a debugging aid. Also state what
   happens when the shared session is idle-deleted after 7 days (`config.sessions.idleTtl`,
   `docs/architecture/runtime-and-lifecycle.md:125`). With `session_key`, it is transparently
   recreated.

5. **[major] Tool names and shapes drift from kagent core's own `/mcp` tools, which §0.3 says they will join** —
   §0.3 last row, §7.2 — Core already serves `list_agents`, `invoke_agent`, `list_sessions`,
   `get_task`, `create_session`, `get_session` (`go/core/internal/mcp/server.go:27-28,112`,
   `sessions.go:26-31`). `invoke_agent` takes `session_id` or `agent: {namespace, name}`, `message`
   and `message_id`, and returns `{session_id, task_id, context_id, state, text}`
   (`server.go:58-74`). That is almost exactly `a2a_send`, but with different names: `request_id`
   vs `message_id`, `reply` vs `text`, and a `target_agent` string vs an `agent` object. Core names
   are verb_noun, while the spec is noun_verb. `MCPExtensions` replaces any colliding name
   (`docs/architecture/mcp.md`, "registering a name core already uses replaces it"). A developer
   who learns both will mix them up, and the "same tools in core" promise breaks either the names
   or the semantics. — Suggestion: choose now. Either (a) make `a2a_send` / `a2a_get_task` /
   `a2a_list_sessions` exact policy-aware twins of `invoke_agent` / `get_task` / `list_sessions`,
   with the same parameter and result field names, and say core keeps the core names; or (b) keep
   the `a2a_` prefix but adopt core's field names (`message_id`, `text`, `agent`). Also adopt core's
   `ToolAnnotations` (`readOnlyHint` on `collab_list`, `memory_get`, `memory_list`, `channel_read`,
   `a2a_get_task`, as in `server.go:115`). Harnesses use these hints for approval and
   parallel-call decisions.

6. **[major] Polling for fan-out costs one model turn per poll** — §7.2, §7.8, §14.6 "multi-task wait" —
   With a 25 s cap and reviewers that clone and review for minutes, an orchestrator fanning out to
   2 reviewers makes roughly 2 x (300 s / 20 s) = 30 tool calls. Each one is a model turn that
   re-reads the growing context, which is real token cost and pushes harness max-turn limits. The
   prompt line "poll each with `a2a_get_task`" also makes the model wait serially on the slowest
   task first. — Suggestion: bring forward a minimal `a2a_wait(tasks: [{session_id, task_id}],
   wait_seconds, mode: any|all)`. It is one tool and removes most turns. Also consider the MCP Tasks
   extension, which kagent core already implements for `invoke_agent` (`docs/architecture/mcp.md`
   "MCP Tasks"), for harnesses that support it. Add `a2a_cancel` (or `cancel: true` on
   `a2a_get_task`) so an orchestrator that gives up stops paying for the child.

7. **[major] No glossary. "Session vs Agent vs actor vs owner vs principal" will be misread** — §1, §4.1, §5 —
   From a Deployment background my default model is "my agent is a service that handles many
   requests". In kagent, one Agent has many Sessions, each Session is its own Substrate Actor
   (sandbox, own disk, suspends when idle), and the owner is a human. The spec uses "session",
   "agent session", "session principal", "caller session", "actor", "owner" and "creator" without
   defining them. Day-one mistakes this causes: expecting in-process state to be shared between
   reviewer sessions; not realizing that `a2a_send` without `session_id` boots a new actor (cold
   start, new context, a new entry in the human's session list); labelling the AgentTemplate or pods
   instead of the Agent CR for `selector` subjects. — Suggestion: add a §1.1 glossary table (Agent,
   Session, Actor, owner, caller session, principal) and one diagram, "one Agent → N Sessions →
   each 1 Actor; collab tools are called by a Session; policy names Agents". State explicitly that
   label selectors match `Agent.metadata.labels`.

8. **[major] `caller-sessions` / `agent-sessions` and `create-session` without `send` are hard to say and redundant** —
   §4.3 verbs table, §5.1, §10.2 — Every A2A grant in the spec that lets an Agent create a session
   also grants `send` on `caller-sessions` (pr-reviewer, diag-k8s, diag-logs). Opening a
   conversation you cannot continue is almost never what a developer means. The only exception is
   the channel subject, where continuation is moot. "caller-sessions" reads like "the sessions of
   the caller", which is the opposite of what it means. — Suggestion: either make `create-session`
   imply `send` on sessions created for that same caller session (and keep `agent-sessions` as the
   explicit widening), or rename the resources to `sessions/own` and `sessions/shared`. Add one
   sentence-level example per scope in plain English next to the table.

9. **[major] An access rule in an annotation is unvalidated, invisible, and fails closed silently at the phase-4 flip** —
   §4.3 Validation, §4.2 — A typo or bad indentation in a YAML-inside-a-string annotation grants
   nothing. The only signal is a `policy_invalid` event on the proxy's SSE stream, which a developer
   does not watch. Combined with open mode, the day-one experience is "everything worked through
   phase 3, then I enabled enforce and every call is `permission_denied`". — Suggestion: (a) add an
   `audit` mode per primitive (like Pod Security Admission `warn`/`audit`): allow, but emit
   `would_deny` events and add a `details.would_deny` to tool results, so I can stage rules before
   enforcing; (b) prefer a small `AgentAccessPolicy` CRD over the annotation for the prototype (see
   the proposal below), so `kubectl apply` validates it and `status.conditions` reports
   `Accepted=False` with a reason; (c) if the annotation stays, at least have the proxy write a
   Kubernetes Event on the Agent, so `kubectl describe agent` shows the parse error.

10. **[major] Non-kagent-native agents are neither a goal nor a non-goal** — §1 Goals/Non-goals, §14.3, §14.6 —
    My existing LangGraph pod has no actor JWT and cannot be a subject. There are three cases, and
    the spec should name each:
    (a) **BYO Harness** (my LangGraph image run as a kagent Session). This works in principle: the
    BYO compiler builds the same ADK config and credentials (`go/core/internal/translator/byo/compiler.go:35-88`),
    but my image must read the MCP URL from `/config` and send a placeholder `Authorization` header
    ("arbitrary tools and BYO clients supply their own placeholder", `docs/architecture/credential-injection.md:171`).
    It must also implement the private A2A gRPC + TaskStore contract
    (`configuration-and-compilation.md:399-404`). The LangGraph sample README even says "see the
    current examples and E2E fixtures for the resource shape" (`python/samples/langgraph/currency/README.md`).
    (b) **A plain Deployment in the cluster.** This is the realistic publisher (an Alertmanager
    webhook adapter) and the realistic seed builder (a CI job). Scenario C's `alert-source` *agent*
    and Scenario A's `seed-builder` *agent* exist only because a plain pod can't be a principal.
    (c) **Outside the cluster**, deferred in §14.3. — Suggestion: add to Non-goals: "Principals other
    than kagent session actors (plain pods, CI jobs, external apps)". Add BYO to the Goals with one
    e2e check (a BYO fixture calling `collab_whoami`). Add to §14.6 a `ServiceAccount` subject kind,
    authenticated with a projected SA token (audience `kagent-collab`) via TokenReview. RBAC
    subjects already have `kind: ServiceAccount`, so it is the most natural extension of "RBAC
    syntax", and it is cheap.

11. **[minor] `if_version: 0` will be misused by models as "no condition"** — §6.3, §7.4 — LLMs fill optional
    integer fields with 0. In this design that turns an intended upsert into a `conflict` on every
    existing key. — Suggestion: keep the JetStream semantics but make the create-only case an
    explicit flag: `if_absent: true` (or `mode: create|update|upsert`), and reject `if_version: 0`
    with `invalid_argument` pointing to `if_absent`. Also pick one word: the spec has store
    `revision` and key `version`, while JetStream and etcd both say revision. Use `revision`
    throughout, or `version` throughout.

12. **[minor] `memory_get` on a missing key is an error** — §7.4, §8.1 `not_found` — Redis returns nil, and
    JetStream KV returns `ErrKeyNotFound`, which every client special-cases. For a model, `isError:
    true` on the normal "nothing learned yet" path reads as a failure, and some harnesses surface
    tool errors differently. — Suggestion: return `{key, found: false}`, and keep `not_found` for an
    unknown store. Add `include_values: true` to `memory_list` (bounded by total bytes), so "read all
    gotchas" is one call, not 1 + N.

13. **[minor] The semantics of `after` beyond the happy path are undefined, and parallel tool calls break auto-commit** —
    §7.3 — Open: what does `after: 5` do when the committed position is 10 (seek back? ignored?);
    `after` greater than the head; `from` passed on a non-first read (ignored silently?). Claude and
    OpenAI models issue parallel tool calls, so two concurrent `channel_read` calls in one session
    commit each other's batches when `after` is omitted. — Suggestion: define `after` < committed as
    re-read without moving the commit backwards (or as an explicit seek). Return `cursor_created:
    true` on a first read, and return `ignored: ["from"]` when `from` was ignored. Recommend `after`
    in every tool description, not only in the prompt line. Consider renaming `next_cursor` to
    `last_seq`, since it is a seq, not an opaque cursor.

14. **[minor] Mixed-type parameter `from` (enum string or integer seq)** — §7.3 — Union-typed JSON Schema
    is poorly supported. kagent core already avoids top-level `oneOf` because Gemini rejects it
    (`go/core/internal/mcp/server.go:121`). OpenAI strict mode also dislikes it. — Suggestion: split
    it into `from: earliest|latest|seq` plus `from_seq: int`.

15. **[minor] Wiring snippet is not valid as written, and the tool picker will be empty** — §9.4 — `tools:` sits
    under `AgentTemplate.spec.tools` or `Agent.spec.template.inline.tools`, not directly under an
    Agent spec (`go/api/v1alpha3/agent_types.go:49,74`, `agenttemplate_types.go:208`). Also, actorJwt
    servers have global discovery disabled, so "their tools do not appear in the UI tool picker"
    (`docs/architecture/credential-injection.md:153-156`). A developer will think the proxy is broken.
    A misspelled or not-yet-shipped name in the 12-name allowlist presumably just hides that tool.
    — Suggestion: show a complete AgentTemplate and Agent pair. Say that the UI tool picker is
    empty by design. Say that the allowlist can be omitted to get all tools, or have the proxy
    publish a `collab-tools` list per phase. Mention `allowedNamespaces` on the RemoteMCPServer
    (`remotemcpserver_types.go:82`) as the alternative to one server per namespace.

16. **[minor] The caller envelope is a prose line, and the receiving side has no contract** — §5.3 — An agent author
    receiving collab calls needs to know three things: how to recognise one, how to reply (the
    final answer is the reply), and what happens with `input-required`. The envelope's prose format
    is not stable to parse. kagent's own metadata convention is `kagent.dev/a2a/<name>`
    (`docs/architecture/a2a-metadata.md`), and adapters discard SDK-specific metadata, which
    suggests open question 9 resolves to "no harness shows metadata". — Suggestion: fix the format
    as one machine-parseable line, e.g. `[collab caller=agent:kagent/pr-orchestrator
    session=0f3c… owner=admin@kagent.dev]`. Add a §5.6 "Writing a receiving agent" with the prompt
    line and reply rules.

17. **[minor] `input-required`, `auth-required`, `failed` and `rejected` states are not handled** — §7.2 —
    `state` values are not enumerated. If a reviewer's tool has `requireApproval`
    (`agenttemplate_types.go:67`), the child enters `input-required`. `a2a_send` has no `task_id`
    to answer that task, and the approval belongs to the human owner. — Suggestion: enumerate the
    A2A states in the result schema. State that `input-required` is surfaced to the caller as is
    and the human answers it in the kagent UI (the session is theirs). Either add `task_id` to
    `a2a_send` for continuation or say it is unsupported.

18. **[minor] Session litter** — §5.2, §5.5 — Every fan-out creates sessions in the human's UI list, up to 20
    per root, and they live 7 days idle. — Suggestion: state this in the demo script, and consider
    tagging collab-created sessions in their name (e.g. `collab: pr-orchestrator → pr-reviewer`) so
    the human's list stays readable. kagent session names are free text.

19. **[minor] Naming inconsistency across the object primitive** — §6.4, §7.5, §12.1 — The CRD is `AgentBlob`,
    the tools are `object_*`, the param is `store`, the events are `object.*`, and §0.1 says "Object
    storage". — Suggestion: pick one, e.g. `AgentObjectStore` + `object_*`, or `AgentBlob` + `blob_*`.

20. **[minor] Keep `collab_whoami`** — §11.1 — It is the `kubectl auth whoami` of this system and the first
    thing I'd call when debugging wiring. Removing it in phase 1 removes the developer's best tool.
    Keep it permanently. It also returns the effective verbs per visible object, which makes it a
    tool-side `can-i`.

Outside my lens, briefly: §7.6 serves the MCP endpoint on the controller's HTTP port. Core's `/mcp`
is documented on port 8083 (`docs/architecture/mcp.md`), while §2 says one listener on 8080, so
someone should reconcile that. `AgentIdentityService/ResolveAgentIdentity`
(`docs/architecture/agent-identity-lookup.md`) resolves a verified actor JWT to Agent, labels and
Session ID in one call. With audience `kagent-agent-info` added to the RemoteMCPServer's
`actorJwt.audiences`, it could replace the `all_creators` scan for everything except the owner. The
kagent expert should evaluate it.

## Gaps and question menu

1. **Is there a "hello world"?** There should be: §9.6 "Two agents talking in 10 minutes": one
   Harness (chart default), two AgentTemplates and Agents, one RemoteMCPServer, prompts, and the
   exact chat message to type, with the expected `[collab]` message in the second agent's session.
   Suggested answer: the YAML in the proposal below.
2. **How do I test my agent against the proxy without a cluster?** Suggested answer: a proxy `--dev`
   mode. It runs as a local binary, keeps SQLite in a temp dir, and reads CRDs from a directory of
   YAML files (file-watched). Identity comes from static dev tokens (`Authorization: Bearer
   dev:<ns>/<agent>/<session>`). A2A forwards to a configurable controller URL or to a built-in
   echo agent. The binary refuses to start with dev auth when `KUBERNETES_SERVICE_HOST` is set,
   unless forced. Then I can point MCP Inspector, Claude Code (`claude mcp add --transport http
   collab http://localhost:8090/mcp --header "Authorization: Bearer dev:kagent/pr-orchestrator/s1"`)
   or a pytest MCP client at it. Publish the scripted-model stub from §11.0 as a reusable dev tool
   too.
3. **How do I test a prompt change end to end on kind quickly?** Suggested answer: a `make
   collab-dev` target that builds, loads and restarts the proxy, plus a `kagent session invoke`
   recipe (the CLI exists: `go/core/cli/internal/commands/session/invoke.go`) for driving agents
   from the terminal.
4. **What does a developer see when a call is denied, from the agent and from kubectl?** Suggested
   answer: a tool error with a `hint`, a Kubernetes Event on the target object, and a `kubectl
   kagent collab can-i` (or curl recipe) that doesn't need the viewer token over a port-forward.
5. **Is BYO a supported participant in the prototype?** Suggested answer: yes, with one e2e fixture.
   Document the placeholder header requirement.
6. **Are plain pods, CI jobs or webhooks participants?** Suggested answer: non-goal for v0.2 and
   stated; `ServiceAccount` subject (TokenReview) listed as the first post-prototype extension.
7. **Who is the consumer of a channel: a session or an Agent?** Suggested answer: the session by
   default, with `consumer: agent` opt-in (Finding 3).
8. **How does a model find "the" shared session of an Agent?** Suggested answer: `session_key`
   (Finding 4).
9. **What happens to the orchestrator's turn budget during long fan-outs?** Suggested answer:
   `a2a_wait` over multiple tasks (Finding 6).
10. **What does a receiving agent need in its prompt?** Suggested answer: the §5.6 section (Finding 16).
11. **Which harness capabilities are required per primitive?** Suggested answer: a matrix.
    Messaging, memory and channels need MCP over Streamable HTTP only. Objects need a shell, an
    HTTP client and git (Scenario A). Check per harness (kagent Go, kagent Python, Claude, Codex,
    BYO) in phase 0.
12. **Does the tool schema change between phases, and how do I pin to it?** Suggested answer:
    publish `tools/list` snapshots per phase in the repo and version the server (`serverInfo.version`).
13. **How do I make a tool description change without redeploying agents?** Suggested answer: tool
    descriptions live in the proxy, and agents rediscover them per invocation (Go ADK discovers
    during invocation preparation, `docs/architecture/mcp.md`). State that, and say whether a
    running session picks them up.
14. **Should the MCP server `instructions` carry the §7.8 guidance?** Suggested answer: yes. Put it
    in the server instructions and in the tool descriptions, as core does (`server.go:103`), and
    ship it as a kagent skill (`collab`) too, so developers don't paste five lines into every
    system prompt. Note that clients may ignore server instructions (`docs/architecture/mcp.md`).
15. **Can a message carry structured data or a file reference?** Suggested answer: text only in the
    prototype, stated. Pass blobs by `store/object@version` reference, not inline.

## Proposed developer-facing abstraction

Principles: the caller side declares what an agent uses (wiring and discovery, no authority). The
target side declares who may use it (authority). The two halves form a handshake, which is the
pattern kagent already uses for RemoteMCPServer and ModelConfig: caller-side tool bindings, and
target-side `spec.allowedNamespaces` described as "a bidirectional handshake ... following the
pattern used by Gateway API" (`go/api/v1alpha3/common_types.go:74-77`). Keep the RBAC rule syntax for
the authority half. It is good. But put it in validated fields, not strings.

**Prototype (no kagent core change): an `AgentAccessPolicy` CRD instead of the annotation.**

```yaml
apiVersion: collab.kagent.dev/v1alpha1
kind: AgentAccessPolicy
metadata: {name: pr-reviewer, namespace: kagent}
spec:
  targetRef: {kind: Agent, name: pr-reviewer}   # one policy per Agent; CEL: unique per target
  access:
  - verbs: [create-session]                     # implies send to sessions this caller created
    subjects: [{kind: Agent, name: pr-orchestrator}]
status:
  conditions:
  - {type: Accepted, status: "True", reason: Valid}
```

A typo is rejected at `kubectl apply`, `kubectl get agentaccesspolicies` shows who can reach what,
and in core the `access` list moves verbatim into `Agent.spec.access`.

**Core (eventual): both halves on kagent's own types.**

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: AgentTemplate
metadata: {name: pr-orchestrator, namespace: kagent}
spec:
  modelConfig: {name: default-model-config}
  systemPrompt: |
    You coordinate PR reviews. Ask the pr-reviewer agent to review each changed area...
  tools:
  - agent: {name: pr-reviewer}          # caller side: wiring + discovery only, no authority
  - collab:                             # replaces RemoteMCPServer + 12-name allowlist
      memory: [{name: review-gotchas}]
      objects: [{name: repo-seeds}]
---
apiVersion: api.kagent.dev/v1alpha3
kind: Agent
metadata:
  name: pr-reviewer
  namespace: kagent
  labels: {team: review}
spec:
  template: {ref: {name: pr-reviewer}}
  harnessRef: {name: claude-default}
  access:                               # target side: authority (RBAC-shaped)
  - verbs: [create-session]
    subjects: [{kind: Agent, name: pr-orchestrator}]
  - verbs: [send]
    resources: [sessions/shared]        # today: agent-sessions
    subjects: [{kind: Agent, selector: {matchLabels: {team: review}}}]
```

The controller compiles `tools[].collab` and `tools[].agent` into the MCP binding, egress and tool
allowlist. A `tools[].agent` without a matching grant on the target gives the caller Agent a
`CollaborationReady=False` condition with the missing grant spelled out, so I find the gap at
apply time, not at the model's first call. Channels and stores keep `spec.access` as in v0.2.
Labels are for widening (teams); names are for the common one-to-one case.

**Example tool transcript (orchestrator, phase 6)**, showing the shapes after Findings 2, 4, 6 and 11:

```text
user: Review PR #42 on acme/widgets.

assistant -> collab_list({})
  <- [{"kind":"Agent","name":"kagent/pr-reviewer","description":"Reviews one area of a PR...","verbs":["create-session"]},
      {"kind":"AgentMemory","name":"kagent/review-gotchas","verbs":["read"]},
      {"kind":"AgentBlob","name":"kagent/repo-seeds","verbs":["read"],
       "objects":[{"object":"widgets","latest_version":3,"bytes":48211337,"sha256":"9f1c…"}]}]

assistant -> a2a_send({"target_agent":"pr-reviewer","session_key":"pr42-auth","message_id":"pr42-auth-1",
                       "message":"Review the auth/ changes in PR #42. Seed: repo-seeds/widgets@3.","wait_seconds":0})
  <- {"session_id":"7a1e…","task_id":"t-1","state":"submitted","created_session":true}
assistant -> a2a_send({"target_agent":"pr-reviewer","session_key":"pr42-api", ... "wait_seconds":0})
  <- {"session_id":"c09b…","task_id":"t-2","state":"submitted","created_session":true}

assistant -> a2a_wait({"tasks":[{"session_id":"7a1e…","task_id":"t-1"},{"session_id":"c09b…","task_id":"t-2"}],
                       "mode":"all","wait_seconds":25})
  <- {"done":[],"pending":["t-1","t-2"]}            # not an error; call again
assistant -> a2a_wait({... same ...})
  <- {"done":[{"task_id":"t-1","state":"completed","text":"auth/: token refresh races (gotcha auth/token-refresh)..."}],
      "pending":["t-2"]}
...
assistant -> memory_put({"store":"review-gotchas","key":"api/pagination","value":"..."})
  <- isError: {"code":"permission_denied","retryable":false,
     "message":"kagent/pr-orchestrator may not write AgentMemory kagent/review-gotchas",
     "details":{"subject":"Agent kagent/pr-orchestrator (session 0f3c…)","verb":"write",
                "object":"AgentMemory kagent/review-gotchas","granted_verbs":["read"],
                "hint":"Ask the owner to add a rule with verbs [write] for Agent pr-orchestrator to spec.access of AgentMemory kagent/review-gotchas."}}
assistant: Reviews done (summary...). I could not record the new pagination gotcha: I only have read
           access to review-gotchas. An admin can grant write if you want me to.
```

And the receiving side, as the reviewer sees it:

```text
user: [collab caller=agent:kagent/pr-orchestrator session=0f3c… owner=admin@kagent.dev]
      Review the auth/ changes in PR #42. Seed: repo-seeds/widgets@3.
assistant -> object_fetch({"store":"repo-seeds","object":"widgets","version":3})
  <- {"command":"collab fetch kagent/repo-seeds/widgets@3 -o widgets.bundle","sha256":"9f1c…","bytes":48211337}
assistant -> bash("collab fetch kagent/repo-seeds/widgets@3 -o widgets.bundle && git clone widgets.bundle widgets && cd widgets && git pull")
assistant -> memory_list({"store":"review-gotchas","prefix":"auth/","include_values":true})
assistant: auth/: token refresh races ...   # final answer = the reply returned to the orchestrator
```

## Likely tensions with other roles

- **Kubernetes API-conventions expert:** may resist `AgentAccessPolicy`, because policy attachment is
  contentious and adds a CRD beyond the "3 CRDs" target. They may also prefer `{namespace, name}`
  objects over `ns/name` strings in tool params (kagent core uses objects: "Names never contain
  `namespace/name`", `docs/architecture/cross-namespace-references.md`). For tools I'd keep strings,
  because models handle them better. For CRDs, objects.
- **Architect:** will push back on `session_key`, `consumer: agent`, `a2a_wait` and `a2a_cancel` as
  surface growth beyond the "12 tools" target (§1 Target size). My view: these remove model turns
  and races, which is the real cost driver for agent developers.
- **Security-minded reviewers (infrastructure, kagent expert):** detailed `permission_denied` hints
  and `unauthenticated` reasons tell a prompt-injected agent about the policy layout. I think the
  leak is minor, since the caller already knows its own identity and target, but it needs a ruling.
- **Demo/sales expert:** wants `alert-source` and `seed-builder` as visible agents. I want the spec to
  admit they stand in for a webhook and a CI job, and to put the ServiceAccount principal on the
  roadmap.
- **Tester/k8s-admin:** an `audit` mode and a `--dev` mode with static tokens add test matrix and a
  foot-gun (dev auth enabled in cluster). The guard on `KUBERNETES_SERVICE_HOST` needs a test.
- **Substrate expert:** may say a `collab` CLI skill image versus raw `curl`/`wget` should be decided by
  what egress actually injects for non-MCP clients (open question 1). The answer affects Finding 1.
- **UI designer:** session naming via `session_key` and collab tags in session names changes what the
  kagent UI rail shows (open question 10).
