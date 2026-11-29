# kagent expert review of spec v0.2

Paths below are relative to `/tmp/ref/kagent` (v1.0.1, commit 558e3d7) unless they say otherwise.

## Verdict

The bolt-on approach works on stock kagent 1.0.1. Almost every §2 fact holds up, and the owner-impersonation shim works for both creating and continuing sessions. I would not build from v0.2 as written, though, for four reasons:
1. The controller port is wrong.
2. The spec misses the sanctioned identity API, `AgentIdentityService/ResolveAgentIdentity`, which kagent built for exactly this proxy.
3. A send to a busy session is rejected, not queued. That breaks the shared `diag-rag` pattern.
4. In `insecure` mode any agent session can bypass the proxy entirely, because Substrate injects the actor JWT only when a header is present. The stated threat model therefore does not hold in the demo.

Confidence: high on the source facts, medium on the predictions about maintainer reactions.

## Strengths

- The core mechanics are read correctly: `PrepareSend`, owner-scoped session lookup, `contextId == session id`, message-ID idempotency, `returnImmediately`, `actorJwt` on all three harness compilers, and the library hooks in `pkg/app/app.go`.
- The prototype fills a gap that kagent itself names as deferred. `docs/architecture/a2a-subagents.md` says "Public cross-session delegation ... deferred: credential and lineage policy". The spec should cite this; it is the strongest framing for maintainers.
- Choosing MCP plus `RemoteMCPServer.actorJwt` as the agent surface is sound: it is the only harness-portable, credential-free path kagent supports today.
- §4.5 and §14.4 are honest about shims and the read-vs-send split, which matches kagent's own reasoning (see the session shares below).

## §2 fact check

| # | Claim | Result | Evidence |
|---|---|---|---|
| 1 | A2A at `POST /agents/{ns}/{name}`; HTTP, gRPC and gRPC-web on one listener | **Confirmed** | `go/core/internal/a2agateway/http.go:35-36`; `go/core/pkg/app/app.go:450-485`; `grpcserver/server.go:183-210`, which enables h2c with `SetUnencryptedHTTP2` when TLS is off |
| 1b | "Service `kagent-controller`, port 8080 in chart defaults" | **Refuted** | `helm/kagent/values.yaml:312-316` sets `controller.service.ports.port: 8083`. Port 8080 is the **UI** Service (`values.yaml:494`). `controller-configmap.yaml:11` binds `:8083`. §3.4, §9.3 `controllerURL` and §9.5 must use 8083. |
| 2 | `controlPlaneUrl` and `gatewayUrl` default to the controller URL; actor egress injects an actor JWT | **Confirmed, with a caveat** | `helm/kagent/templates/controller-configmap.yaml:15`; `go/core/internal/substrate/policy.go:46-54` injects a `kagent-runtime` JWT, 300 s. Injection is replace-only (see finding 1). |
| 3 | `PrepareSend` authenticates, authorizes, resolves or creates, checks `READY`, then reserves dispatch | **Confirmed** | `go/core/internal/service/session/interactions.go:144-186, 405-443` |
| 4 | Lookup `WHERE id = $1 AND user_id = $2`; only the creator can send | **Confirmed** | `go/core/internal/database/sessions.go:189-196`; `service/session/service.go:149-177`. `GetSessionByID` exists, but only for `ControlPlaneSession`. |
| 5 | `NoopAuthorizer` allows `all_creators` | **Confirmed** | `go/core/pkg/auth/auth.go` (`NoopAuthorizer`); `service/session/service.go:228-231` checks `SessionAllCreators`; `app.go:140-150` makes Noop the default |
| 6 | Auth modes `insecure` (`X-User-Id`, default `admin@kagent.dev`) and `trusted-proxy` (claim, unverified) | **Confirmed** | `go/core/cmd/controller/main.go:95-104`; `internal/httpserver/auth/authn.go:22-38` (insecure also accepts a `?user_id=` query parameter); `proxy_authn.go:28-66` uses `ParseUnverified` |
| 7 | `PrincipalID` = b64url(authority) + "." + b64url(subject); creator stores it | **Confirmed** | `go/core/pkg/auth/credential.go:12-14`; `proxy_authn.go:60`; `service.go:421-434` returns `RuntimeBinding.CreatorID` for actors |
| 8 | Only two gateway timestamp keys are stripped | **Confirmed** | `go/api/a2a/metadata.go:67-90`. However, `docs/architecture/a2a-metadata.md` says runtime adapters discard non-canonical SDK metadata, so OQ9 probably resolves to "the model does not see it". |
| 9 | A retried message ID returns the saved task | **Confirmed, and it goes further** | `interactions.go:165-176` (`ErrMessageAccepted`). Session *creation* is also deduplicated: `requestID = uuidv5("a2a/ns/name/"+messageID)` per creator (`interactions.go:426-428`), so a retried create never opens a second session. |
| 10 | `returnImmediately` is honoured | **Confirmed, with a caveat** | `a2agateway/interactions.go:73` handles the accepted-task branch; for a new dispatch the request goes to the runtime unchanged (`:85`). Session **creation runs synchronously** before any of this (`service.go:92-140`, `workflow.Create`), so the first send blocks for the actor's cold start. |
| 11 | `RemoteMCPServer.actorJwt` takes 1 to 16 audiences, `kagent-runtime` reserved, 300 to 3600 s, default 900 | **Confirmed** | `go/api/v1alpha3/actor_jwt_types.go`. `remotemcpserver_types.go:36-37` adds: `actorJwt` excludes `tokenPassthrough` and Authorization in `headersFrom`. |
| 12 | The ADK, Claude and Codex compilers emit `actorJwt`; origin added to egress; default 30 s timeout | **Partly confirmed** | `translator/adkconfig/mcp.go:16`, `claude/mcp.go:75`, `codex/mcp.go:64`, `credentials.go:126-139`. **Claude and Codex ignore `timeout`**: they warn when it is not 30 s (`claude/mcp.go:135`, `codex/mcp.go:82`) and use their CLIs' native limits. Only ADK passes it through. **Claude does not support partial `tools` selection** and exposes the whole server (`claude/mcp.go:88-112`). |
| 13 | Checkpoint fork is owner-only and volume-only | **Confirmed** | `service/checkpoint/service.go:316-370`; `database/checkpoints.go:410` |
| 14 | UI extensions: routes, nav, slots, `chatPartRenderers`, `KAGENT_UI_EXTENSION_*` | **Confirmed** | `ui/docs/app-extensions.md:45, 534, 570-621`; also `agentRailItems` |
| 15 | §0.3 library hooks `SetupWithManager`, `ExtraMigrations`, `GRPCServices` (+ `MethodPolicies`), `MCPExtensions` | **Confirmed** | `go/core/pkg/app/app.go:91-136`. The spec omits two more: **`Authorizer auth.CollectionAuthorizer`** and `EgressPolicyCompilers`. |
| 16 | Session ID == A2A `contextId` (OQ5) | **Confirmed** | `database/sessions.go:149`; `checkpoints.go:83`; `proto/kagent/api/v1/sessions.proto` (`context_id` is "equal to this session's ID"); `docs/architecture/a2a-gateway.md:19`. Forks get a new ID. |
| 17 | `ListSessions` takes `all_creators` and returns the agent ref | **Confirmed** | `sessions.proto:85-90` (`all_creators`, plus an `agent` filter); `Session.agent.ref`, `creator`, `a2a_authority`. The DB query filters by agent (`database/sessions.go:204-218`). |
| 18 | gRPC `SessionService` reachable on the shared listener (OQ4) | **Confirmed from source** | h2c above; `grpcserver/interceptors.go:31-36` forwards `x-user-id` metadata as `X-User-Id`; `policy.go:83-90` puts `ListSessions` and `GetSession` in `AccessRead`. A plain grpc-go client with insecure credentials works. The A2A gRPC binding is also registered (`server.go:164`). |

## Findings

1. **[blocker] In `insecure` mode every agent session can bypass the proxy** (§4.5, §0.1 "never with a credential the agent holds", §11.5 denials). Substrate replaces `Authorization` only when the actor *sends* that header. kagent's own doc says: "a request without it follows the configured user authentication policy. Insecure mode intentionally permits unauthenticated user access" (`docs/architecture/a2a-gateway.md:243-247`; Substrate `docs/guides/egress-credential-injection.md:17-21`). Every actor can reach the controller (fact 2). A Claude or Codex session with a shell can therefore run `curl -H 'X-User-Id: anyone' http://kagent-controller...:8083/agents/kagent/pr-reviewer`. That call creates or continues any user's sessions and lists every session. The same trick lets it edit Agents, and so its own `collab.kagent.dev/access` annotation, through `AgentService`. The §4.5 attacker ("a compromised or prompt-injected agent session") wins trivially, and §4.5 only says "anyone who can reach the controller", without noting that every session can. Options, best first:
   - (a) Run the controller in `trusted-proxy` mode. The egress gateway then always overwrites the actor's `Authorization` to the controller with a `kagent-runtime` JWT, and a request with no header fails `ProxyAuthenticator`, which requires exactly one. Agents lose the bypass. The proxy mints its own unsigned `iss: collab` JWTs with `sub: <owner>`. Cost: the UI and the test driver need a JWT-injecting proxy, and owners become `PrincipalID("trusted-proxy:collab", sub)`.
   - (b) Keep `insecure` but say plainly in §4.5 and in the demo script that enforcement is advisory against sessions with a shell. Run the denial demos only from agents without shell tools.

   Either way, list this in §14.6 as a ratified deferral.

2. **[major] The controller port is 8083, not 8080** (§2, §3.4, §9.3, §9.5). See fact 1b. The proxy would be talking to the UI.

3. **[major] The spec misses `AgentIdentityService/ResolveAgentIdentity`, kagent's sanctioned "who is this actor" API** (§3.1 identity resolver, §4.1 steps 3-4, §3.4, §0.3 row 4). `docs/architecture/agent-identity-lookup.md` and `go/core/internal/service/agentidentity/service.go` describe it. Set `actorJwt.audiences: [kagent-collab, kagent-agent-info]`; the proxy then forwards the same token over gRPC. The controller verifies the signature, the actor UID binding to a live session, and the Agent UID. It returns `{agent: {ns, name, uid, labels, annotations}, sessionId, runtimeRevision}`. That replaces §4.1 step 4 (an Agent informer for labels) and most of step 3, and it is the identity mechanism maintainers already designed for downstream services. It does **not** return the owner, so the owner still needs a lookup. Narrow it with `ListSessions{all_creators: true, agent: <ref>}` (agent-filtered, not a full scan). For an O(1) demo shortcut, a page token of `base64url(uuid(target)-1)` with page size 1 works, because tokens are plain base64 IDs and results are ordered by `id > after` (`service.go:459-472`). That relies on an opaque format, so label it a shim. Rewrite the §0.3 row "Session lookup by scanning all_creators" accordingly.

4. **[major] A send to a session with a running task is rejected, not queued** (OQ6, §5.4, scenario C `diag-rag`). `ReserveSessionDispatch` returns `ErrConflict` while any task is `SUBMITTED` or `WORKING`, or a checkpoint is `CREATING` (`database/session_tasks.go:50-63`). That maps to `ErrUnsupportedOperation("resource conflict")` (`interactions.go:455-457`). Only "runtime not yet settled" is retried, for 10 s, before `KAGENT_SEND_NOT_ACCEPTED` with `retryAfterMs: 100` (`interactions.go:216-245`). Two triage sessions querying the one `diag-rag` session at the same time will collide. Suggestion: a per-target-session FIFO in the proxy that retries `target_unavailable` within the call budget. State in the tool description that a shared session serves one turn at a time. Add a phase-1 check with two concurrent sends to `diag-rag`.

5. **[major] Creating a session is synchronous and can outlast the 10 s controller timeout, and then `a2a_get_task` cannot recover** (§5.4 steps 7-9, §8.4). The first `SendMessage` blocks for actor creation (`service.go:127`, `workflow.Create`) before `returnImmediately` applies. If the proxy times out, it has no `task_id` to poll. Recovery: re-issue the *identical* `SendMessage` (same message ID). kagent deduplicates both the session (requestID) and the task (`ErrMessageAccepted`), and the retry converges. Either make `a2a_get_task` accept `request_id`, or have the proxy re-drive the create internally. Also raise `kagent.requestTimeout` for creates, or measure the kind cold start in phase 0.

6. **[major] §0.3 "only the A2A gate needs a change inside `PrepareSend`" understates the core change** (§0.3, §14.4). Owner scoping lives in three places:
   - `runtimeauth/authorizer.go:24-52`: actors may only get, send to or update **their own** session, and "Empty create never grants a new Session".
   - `service/session/service.go:399-434`: `authorize` returns the actor's `CreatorID`, and lookup is creator-filtered.
   - `interactions.go` (`storedSession`).

   The prototype's "MCP tools on the controller's `/mcp`" also has no supported wiring for agents. A `RemoteMCPServer` with `actorJwt` aimed at the control-plane origin is rejected ("runtime authorization header is reserved", `substrate/policy.go:33`). The `kagent-runtime` audience is reserved, and no translator binds agents to core `/mcp`. So `MCPExtensions` tools can be reached by users today but not by agents with their identity, and "Everything except the A2A gate can move there without touching core files" is not quite true. Spell out the core touch-points: runtimeauth actor policy, session lookup, and an agent-to-core-`/mcp` binding.

7. **[major] Putting the RBAC rule evaluator "in the controller" conflicts with kagent's stated authorization stance** (§0.3 row 2, §14.4). EP-1270 (`design/EP-1270-scoped-authorization.md`) lists "Define roles, policies, claims, subjects, grants" as a **non-goal**. Policy stays behind the pluggable `Authorizer` / `CollectionAuthorizer` interface, which `app.Options.Authorizer` already exposes. Maintainers are likely to push back on core evaluating inline RBAC rules. Reframe the core path:
   - Core adds the actor-caller resource types and verbs (e.g. `Agent` `create-session`; `Session` `send` with a caller principal carrying `RuntimeBinding`) and consults the Authorizer for runtime principals instead of hard-coding self-only.
   - The inline-rules evaluator ships as an `Authorizer` implementation, the collab library, plugged in through `app.Options`.

   This also makes "a field on Agent replaces the annotation" unnecessary.

8. **[major] Overlap with kagent's own roadmap and tools is not acknowledged** (§0.2, §7.2). Four things already exist:
   - **Core `/mcp` already has `invoke_agent`, `list_agents`, `list_sessions` and task tools**, plus the MCP Tasks extension for async (`go/core/internal/mcp/server.go:26-130`, `tasks.go`). Its input shape is `{session_id | agent, message, message_id}`. Aligning `a2a_send` with it (names, `message_id` for retries) lets the tools "stay the same" in core.
   - **Dedicated subagents (`subAgent.agentRef`) are deliberately commented out** (`go/api/v1alpha3/agenttemplate_types.go:84-85`: "Deferred until Dedicated subagents can create and invoke their own Session").
   - `a2a-subagents.md` lists what kagent wants before cross-session delegation: "scoped credentials, lineage/depth/cycle enforcement, and streamed child execution".
   - The Go ADK has a remote A2A tool with lineage headers (`go/adk/pkg/tools/remote_a2a_tool.go:36-55`). The translator does not wire it in 1.0.1: `grep RemoteAgents go/core` finds nothing.

   Maintainers may prefer A2A delegation as a native `ToolBinding` (streaming child, propagation of `input-required`) over MCP polling. MCP is uncontroversial for channels, memory and blobs. Add §0.2 and §14 text mapping `a2a_*` to `agentRef` and lineage enforcement.

9. **[major] §0.2 misdescribes kagent memory** (§0.2 bullet 3). kagent memory is not "inside one agent's process". It is a controller-side, pgvector-backed store keyed by `(agent, user)` and shared across all of that Agent's sessions for that user (`go/core/internal/database/memory.go:54-70`, `design/EP-1256-memory.md`, `runtimev1.MemoryService`). The accurate distinction for AgentMemory: cross-agent, per-object policy, exact key/value with CAS, and not semantic search. Expect a maintainer question: "why not a shared scope on MemoryService?"

10. **[minor] Proxy-created sessions all get the same title in the UI** (OQ10, §5.3, §11.2 check 2). The rail lists only the caller's *owned* sessions for the current Agent, newest-created first (`ui/src/components/agent/AgentRail.tsx:334-364`, `agent-instances/conversationOrder.ts`). Unnamed sessions are auto-titled from the first message text (`ui/src/api/hooks/useConversationTitles.ts`, `instanceLabels.ts:179`). Every proxy session would read "[collab] from agent kagent/pr-orchestrator (session 0f3c…)…". Give each one a name instead: `CreateSession{name}` over gRPC, then A2A send with `contextId`, or `UpdateSessionName` as the owner. For example "collab · pr-orchestrator → PR #12". Alternatively, put the envelope after the task text.

    The UI sends no `X-User-Id` (no hit in `ui/src` outside mocks), so in `insecure` mode the UI user is always `admin@kagent.dev`. Proxy sessions appear as long as the owner is `admin@kagent.dev`; with any other owner they never appear in the demo UI.

11. **[minor] The caller-metadata key does not follow kagent's metadata convention** (§5.3). `a2a-metadata.md` reserves `kagent.dev/a2a/<name>` for kagent-owned keys and uses an extension URI as the key for versioned extensions. Use an A2A extension URI, e.g. `https://collab.example/ext/caller/v1`, and declare it in `SendMessage` service params. Don't invent a `*.kagent.dev` key.

12. **[minor] The tool wiring YAML path is wrong** (§9.4). In v1alpha3, `Agent.spec` has only `template` (inline or ref), `harnessRef` and `egressPolicyRefs` (`agent_types.go:46-66`). Tools go under `spec.template.inline.tools[]` or `AgentTemplate.spec.tools[]` (`agenttemplate_types.go:208`). Note too that `RemoteMCPServer` tool discovery is skipped when `actorJwt` is set (`controller/remotemcpserver/reconciler.go:138-139`). The UI tool picker therefore shows no collab tools, and Claude gets the whole server.

13. **[minor] OQ7 answered: idle suspension keeps `READY`** (§13 OQ7). Idle quiescence suspends the Substrate actor to VOLUMES without changing the session state (`service/session/quiescence.go`, `workflow.go:56-90`). `RUNTIME_STATE_SUSPENDED` is set only by controller deadline cleanup (`workflow.go:100-106`). The router wakes the actor on send. However, `sessions.idleTtl` defaults to 7 days, after which the **expiration worker deletes** the session (`values.yaml:191`, `expiration.go`). A "long-running" `diag-rag` will vanish; §5.4 should handle a `not_found` target by creating a new session.

14. **[minor] Reply extraction should copy core's `taskReply`** (OQ5b, §5.4). `go/core/internal/mcp/server.go:270-292` concatenates the status message and the artifacts, falls back to the latest agent history message, and emits structured-output parts as JSON. §5.4's "status, else artifacts" differs. Also handle the `input-required` and `auth-required` states (HITL, `requireApproval`), which §7.2 `state` does not list.

15. **[minor] The proxy must not send `Authorization` to the controller.** `InsecureAuthenticator` captures it and `ForwardCredential` forwards it to the runtime (`authn.go:31-37`, `credential.go:48-64`). A Bearer token carrying the actor issuer would also route to actor verification (`runtimeauth/provider.go:62-80`).

16. **[minor] `notify.owner` and every owner value are raw strings only in `insecure` mode** (§9.3). Under `trusted-proxy` they become `PrincipalID` encodings. Document this.

17. **[minor] The Agent annotation is exposed to full-object updates.** `kubecrud.Update` is a full `client.Update` (`service/kubecrud/service.go:113-131`). If the UI's Agent editor round-trips without metadata, it would drop `collab.kagent.dev/access` (unclear; check `ui/src` Agent forms). Add a phase-4 check: edit an Agent in the UI, then confirm the annotation survives.

## Judgement on specific questions

- **Does the owner shim work for creating and continuing?** Yes.
  - Create: `X-User-Id` becomes `principal.ID` and is stored as `creator` (`service.go:96-118`).
  - Continue: `contextId = session_id`, looked up with `GetSession(id, X-User-Id)` (`service.go:149-177`), plus the Agent-membership check (`interactions.go:72-85`).
  - `GetTask` follows task → session → owner check (`interactions.go:471-487`).
- **Do the sessions appear in the UI?** Yes, provided the owner is `admin@kagent.dev` (finding 10).
- **Annotation vs label vs binding CRD.**
  - A label cannot hold a structured value (63 characters). Keep labels only for subject selection.
  - The annotation is a defensible interim choice, and kagent already treats Agent annotations as downstream policy input: `ResolveAgentIdentity` returns them "unchanged", and edits are "visible immediately".
  - Its costs: no admission validation, grant rights tied to Agent `update` (which in `insecure` mode means everyone, agents included, finding 1), and the risk of full-update clobbering.
  - A targetRef'd policy CRD (`AgentAccessPolicy{targetRef: Agent, access: [...]}`, in the Gateway API policy-attachment style) would give CEL validation, a status condition, separate RBAC and no Agent mutation. It costs one more kind. My recommendation: keep the annotation for the demo. Do not promise "a field on Agent" for core. Point at the Authorizer path (finding 7).
- **Naming `collab.kagent.dev`.** `kagent.dev` is the project's domain (`api.kagent.dev`, `kagent.dev/discovery`, `kagent.dev/a2a/*`). That is acceptable only if this is pitched as an upstream proposal; say so explicitly. Otherwise use a neutral group, so nobody reads the CRDs as official.

## Gaps and question menu

1. *How does the proxy get verified agent identity?* Suggested: `ResolveAgentIdentity` with a dual-audience `actorJwt`, plus an agent-filtered `ListSessions` for the owner (finding 3).
2. *Which auth mode does the demo run, and what does it claim about containment?* Suggested: `trusted-proxy` with a dev JWT injector in front of the UI and driver; otherwise an explicit "advisory only" caveat (finding 1).
3. *What happens when two callers send to one session at once?* Suggested: a proxy FIFO per target session, retries within the budget, and a documented one-turn-at-a-time rule (finding 4).
4. *How does a timed-out create recover?* Suggested: an idempotent re-send keyed on `request_id`; `a2a_get_task` accepts `request_id` (finding 5).
5. *How are proxy sessions named in the UI?* Suggested: `CreateSession{name}` and then send with `contextId` (finding 10).
6. *What happens when the target session was deleted by the idle TTL?* Suggested: `not_found` from `a2a_send` with `session_id`; for the RAG pattern, `a2a_list_sessions` plus create (finding 13).
7. *Could polling use A2A push notifications?* kagent has a signed push worker (`service/session/push_*.go`, `config.push`). It needs `push.allowHttp` and `allowPrivateNetworks` for an in-cluster proxy. Suggested: defer, but mention it in §14.6 as the path to `reply_channel`.
8. *How is read-vs-send split in core?* Session shares already give read-only access to one session, including A2A get, list and subscribe (`database/shares.go`, `sessions.proto` `SessionShare`). Cite them as the precedent in §14.4.
9. *What timeout do the Claude and Codex MCP clients actually enforce?* kagent does not pass `timeout` to them (finding, fact 12). Keep OQ8, but reword it.
10. *What is the core-path wiring for agents to reach `/mcp` extension tools?* It needs a core change (finding 6). List it in §0.3.
11. *What does the spec say to maintainers about `agentRef` dedicated subagents?* Suggested: position `a2a_*` as a prototype of the deferred work, with the policy and lineage it requires (finding 8).

## Likely tensions with other roles

- **Demo/sales:** wants the denial demo to look like real containment. Finding 1 says it isn't, unless the auth mode changes, which adds a UI auth proxy and setup cost.
- **Infrastructure / tester:** `trusted-proxy` mode means a JWT-injecting proxy for the UI and the driver, and principal-ID-encoded owners in fixtures. Port 8083 affects every manifest.
- **Architect:** the Authorizer-plugin framing (finding 7) changes the §0.3 "evaluated by the controller" story. `ResolveAgentIdentity` changes the §3.1 resolver boundary.
- **Kubernetes API conventions:** may prefer a policy-attachment CRD over the annotation, and object to the `kagent.dev` subdomain without upstream agreement.
- **UI designer:** proxy session naming, and possibly a `chatPartRenderer` for the envelope; the rail shows owned sessions only.
- **Agent developer:** a shared session serves one turn at a time. Claude exposes every collab tool regardless of `tools`. Claude and Codex timeouts are not controlled by the CRD.
- **Substrate expert:** finding 1 depends on replace-only injection. They should confirm that the egress gateway never strips `X-User-Id` and that no rule option forces the header.
