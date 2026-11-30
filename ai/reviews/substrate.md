# Substrate expert review of spec v0.2

Reviewer lens: Substrate actors, atespaces, atenet router, egress gateway, actor JWT IdP, pod-certificate signer, suspend/resume/checkpoint.
Sources: `/tmp/ref/substrate` (kagent-dev fork, tag `v1.0.0` → commit `563df06f`) and `/tmp/ref/kagent` (v1.0.1, `558e3d7`). Paths below are relative to those roots (`S:` = substrate, `K:` = kagent).

## Verdict

The Substrate facts the design depends on are almost all correct, and the identity path (egress-injected actor JWT → proxy verifies → session principal) is how Substrate intends third-party services to work. I would build from it, after three changes. (1) Timeouts are sized for warm actors, but kagent suspends every session after **every** turn and restores only `/data`, so session creates and resumes are cold starts that the 10 s controller timeout and 25 s tool budget can cut off mid-flight. (2) The spec misses kagent's built-in `AgentIdentityService/ResolveAgentIdentity`, which is the intended "which Agent is this actor" signal and checks the actor UID binding, which the proposed resolver skips. (3) The spec's Substrate citations describe upstream's Envoy dataplane, but kagent installs the fork's Helm chart, which runs **agentgateway** for both the router and egress. My confidence in the rest is high.

## Strengths

- Every call carries a token injected by the gateway, and the runtime never holds a credential. This is exactly the pattern in `S:docs/guides/egress-credential-injection.md` and `S:docs/guides/actor-jwts.md`.
- The verification steps in §4.1 follow the relying-party recipe in `S:docs/guides/actor-jwts.md#verifying-a-token` almost line for line, including rejecting `worker-for-actor` tokens and the rate-limited JWKS refetch.
- The proxy reaches actors only through the controller and never through the router. This is correct: the router admits only the controller's SPIFFE ID (below).
- §14.1 correctly notes that egress cannot carry NATS or SigV4. That matches the protocol table in `S:docs/guides/egress-traffic.md`: HTTP(S) and SNI passthrough only, WebSocket and CONNECT blocked.
- Object bytes never pass through MCP. Shell `curl` through the same origin is the right pattern for Substrate.

## Fact check: §2 and §4.1 against the fork

Fork provenance: the spec says the fork "was not diffed". I compared upstream `b34fbee` with fork `563df06f` (`gh api .../compare`). The fork is **82 commits ahead and 0 behind**. The deltas are the Helm charts (`charts/substrate*`, all fork-only), agentgateway image publishing, Postgres/credential-provider wiring, and router timeouts exposed as Helm values with **60 s defaults** ("charts/substrate: expose router timeouts with 60s defaults"). There are **no changes** to `cmd/ate-idp-server`, actor-JWT minting, `cmd/atenet/internal/router/egress`, or the egress and JWT guides. Every JWT and egress-semantics fact therefore carries over. Dataplane and timeout facts do not (see F3). Note that tag `v1.0.0` is an annotated tag object `d14caf15` pointing to commit `563df06f`, not `b34fbee`.

| # | Spec claim | Status | Evidence |
| --- | --- | --- | --- |
| 1 | `sub` = `actor/<atespace>/<name>`, claim `actor.ate.dev` = `{atespace, actorName, actorUID}` | Confirmed | `S:docs/guides/actor-jwts.md` (Claims table); `K:go/core/internal/substrate/actor_jwt.go` `actorClaims` |
| 2 | `aud` is always an array; `nbf` = `iat` − 5 min; `jti` present | Confirmed (not stated in spec) | `S:docs/guides/actor-jwts.md` |
| 3 | `worker-for-actor` tokens use the same keys, `sub` `worker-for-actor/...`, claim `worker-for-actor.ate.dev`; relying parties must reject them | Confirmed | `S:docs/guides/actor-jwts.md` step 5; discovery `claims_supported` lists both |
| 4 | Session actors are named `session-<uuid>` | Confirmed, and stable: `ActorName(id) = "session-" + strings.ToLower(id)` | `K:go/core/internal/substrate/client.go:284`; canonical-UUID check in `actor_jwt.go` `SessionID()` |
| 5 | Issuer `https://idp.ate-system.svc`, OIDC discovery at `/.well-known/openid-configuration`, JWKS at `/openid/v1/jwks` | Confirmed. Issuer must be https, host only, no path | `S:docs/guides/actor-jwts.md#the-issuer`; `K:helm/kagent/values.yaml:203` |
| 6 | IdP cert from `servicedns.podcert.ate.dev/identity`, trusted via ClusterTrustBundle `podcert.ate.dev/canarying: live` | Confirmed | `K:helm/kagent/templates/controller-deployment.yaml:98-106` |
| 7 | JWKS keys reread at most once a minute; refetch on unknown `kid`, rate-limited | Confirmed (Substrate guidance). kagent's own verifier deliberately does **not** refetch on unknown `kid` (fixed 1 min refresh). Both are valid | `S:docs/guides/actor-jwts.md`; `K:.../actor_jwt.go` `jwk.WithRefreshInterval(time.Minute)` |
| 8 | `actorJwt.audiences` 1–16, `kagent-runtime` reserved, lifetime 300–3600 s, default 900 | Confirmed | `K:go/api/v1alpha3/actor_jwt_types.go:17-25`; `K:go/core/internal/egress/credentials.go` `validateActorJWT` |
| 9 | Gateway replaces a placeholder `Authorization` header; the value never enters the runtime | Confirmed. Placeholder is `Bearer kagent-credential-injected`. Replaced **only if the header is present** | `K:go/core/internal/translator/credentials.go:22-35`; `S:api/ateapi/v1/*.proto` `HttpRuleEffects` |
| 10 | Gateway token reuse | Confirmed, unstated in spec: a token is reused until 1/3 of its lifetime is left, so the upstream always sees at least 300 s remaining (900 s default). Cached **by actor name** (stale-UID issue #2208) | `S:docs/guides/egress-credential-injection.md#actor-jwts` |
| 11 | MCP server origin added to egress automatically with injected JWT | Confirmed. One `http`/`https` rule per origin (host + port); credentials keyed by origin + header; conflicting bindings for the same origin are an error | `K:go/core/internal/substrate/policy.go` `ActorEgressPolicy`, `egress/credentials.go` `CanonicalCredentials` |
| 12 | Controller reachable from every actor with injected JWT | Confirmed: `controlPlaneUrl` = `http://kagent-controller...:8080`, aud `kagent-runtime`, **300 s** fixed lifetime | `K:helm/kagent/templates/controller-configmap.yaml:2,15`; `policy.go` |
| 13 | All actor TCP goes through egress except DNS and loopback; DNS filtered to policy hostnames | Confirmed. Also: link-local blocked; non-TCP/UDP rejected; DNS policy changes apply within ~5 s; denied names give `NXDOMAIN` | `S:docs/guides/network-egress.md`, `egress-traffic.md` |
| 14 | No actor-to-actor networking | Confirmed by construction: an actor can only egress to policy hosts, and the router admits only allow-listed SPIFFE IDs | as 13 + 15 |
| 15 | Router authorization is an exact SPIFFE ID allow-list (`cmd/atenet/internal/router`) | Confirmed, but the cited code is the Envoy path. kagent installs the agentgateway router, where it is CEL `source.spiffeId in [...]`. kagent's installer sets it to the controller SA only | `S:charts/substrate/templates/atenet-router.yaml:45-48`; `K:go/core/pkg/install/plan.go:238-250` |
| 16 | Router routes only to a fully resolved `ate-target-actor` | Confirmed; duplicate headers → 404 (fork addition) | `S:charts/substrate/templates/atenet-router.yaml:96-110` |
| 17 | Checkpoints are volume-only, fork is owner-only | Confirmed | `K:go/core/internal/service/checkpoint/service.go:325,353,363` |
| 18 | Egress PEP re-checks the actor is `RESUMING`/`RUNNING` on every CONNECT | Not in spec, relevant: a suspended or deleted actor cannot call out; a deleted actor's JWT mint fails closed (403) | `S:docs/guides/network-egress.md#client-authorization`; injection table |
| 19 | No revocation; tokens are bearer; "a relying party should check `sub` or `actor.ate.dev` as well as `aud`" | Not in spec | `S:docs/guides/actor-jwts.md#known-limitations` |

## Findings

1. **[blocker] Sessions are suspended after every turn and restored only from `/data`; timeouts assume warm actors.** §5.4, §8.4, §13 Q7.
   - **Problem:** kagent quiesces (suspends) a session as soon as a task reaches a terminal state, `input-required` or `auth-required`. Snapshots are `SNAPSHOT_FIDELITY_VOLUMES`, so each resume cold-boots the container from the image with only the DurableDir `/data` restored. The process, memory and rootfs are discarded.
   - **Consequences:**
     - Every `a2a_send` that continues a session hits a suspended actor and waits for a cold boot.
     - Every create is actor create plus first boot: `sessions.Create` runs inside `PrepareSend`, bounded by `RuntimeOperationTimeout` = 2 min, plus the wakeup probe `/readyz` with a 30 s timeout.
     - The proxy's `kagent.requestTimeout: 10s` and the 25 s tool budget can cancel a controller call while a create or resume is in flight.
   - **Evidence:** `K:go/core/internal/database/session_tasks.go:218,254` (`boundary` → `quiescence_pending`); `K:go/core/internal/service/session/quiescence.go` ("suspends idle sessions to VOLUMES"); `K:.../session/workflow.go:53-90` (`Quiesce` keeps logical READY, requires VOLUMES); `K:go/core/internal/substrate/actor_template.go:118-136` (wakeup probe, VOLUMES, `/data`); `K:go/core/internal/database/runtime_instances.go:135`; `K:go/core/internal/service/session/interactions.go:428`; `S:docs/reference/glossary.md` (VOLUMES: "containers start afresh from the OCI image").
   - **Suggestion:**
     - Decouple the controller call from the tool budget. Run `SendMessage` on a detached context with a timeout at or above the router parking budget plus slack (≥ 75 s for resume, ≥ 150 s for create).
     - Return to the agent when `wait_seconds` expires with `state: submitted`. If the session ID is not yet known, include a proxy handle such as `pending_id` (the `request_id`) that `a2a_get_task` accepts.
     - Retrying is safe: kagent dedupes creates by message ID per creator (`interactions.go:425-428`, `uuid.NewSHA1(... req.Message.ID)`), and the proxy's message ID is deterministic.
     - Add a phase-0 spike that measures p50/p95 create and resume latency on kind.

2. **[major] Use kagent's `AgentIdentityService/ResolveAgentIdentity` for session → Agent resolution, and bind the actor UID.** §4.1 steps 3–4, §3.4, §0.3.
   - **Problem:** kagent 1.0.1 ships a lookup built for downstream services. The service presents the actor's JWT (audience `kagent-agent-info`, which may be one of several audiences) to the controller over gRPC. It gets back `{agent: {namespace, name, uid, labels, annotations}, session_id, runtime_revision}`.
     - The lookup checks the token's `actorUID` against the session's recorded actor UID and the Agent's current UID. Deleted sessions, obsolete actors and deleted or recreated Agents fail.
     - The spec's resolver skips both checks. It also scans `all_creators` and reads Agent labels from its own informer.
     - Substrate's docs say "`sub` names the actor, not one incarnation… bind to `actorUID`".
   - **Evidence:** `K:docs/architecture/agent-identity-lookup.md` (its example is literally `audiences: ["https://mcp.example.com", "kagent-agent-info"]`); `K:proto/kagent/api/v1/agent_identity.proto`; `K:go/core/internal/service/agentidentity/service.go:64-115`; `K:go/core/internal/grpcserver/interceptors.go:74-80`; `S:docs/guides/actor-jwts.md` ("The subject names the actor, not one incarnation").
   - **Suggestion:**
     - Set the `RemoteMCPServer` to `actorJwt.audiences: [kagent-collab, kagent-agent-info]`.
     - The proxy verifies the token itself for `kagent-collab`, then calls `ResolveAgentIdentity` with the same bearer token, cached by `jti`/`exp` or by session for 60 s.
     - This replaces the Agent and labels half of the resolver, which is no longer a demo shim, and adds UID binding.
     - The owner still needs `GetSession`/`ListSessions`, the remaining shim.
     - In §0.3, change "Session lookup by scanning `all_creators`" to say that only the owner lookup remains.
     - Note the caveat: Agent labels come from the live Agent with the same UID, so label edits take effect immediately. That is what the policy engine wants.

3. **[major] The spec cites the Envoy dataplane; kagent's install runs agentgateway (fork Helm chart).** §2 rows "Substrate ingress" and "Actor networking", §13 Q11.
   - **Problem:** `make kagent-cli-deploy` installs Substrate from `charts/substrate`, which configures **agentgateway v1.7.0** for both `atenet-router` and `atenet-egress`. The `cmd/atenet/internal/router` Envoy/xDS code and `manifests/ate-install/atenet-egress.yaml` are not what runs.
     - Behaviour is the same where it matters: SPIFFE allow-list, per-request HTTP rules, credential injection.
     - Timeouts and status codes differ. With agentgateway, injection failures return **403** where Envoy returns 500 (injection table in the guide).
     - Router parking budget and request timeout are **60 s** in the chart, versus 5 s in the router binary default.
   - **Evidence:** `S:charts/substrate/templates/atenet-egress.yaml:23-116`, `atenet-router.yaml:25-120`; `S:charts/substrate/values.yaml:150-155,250`; `K:Makefile:612-618`.
   - **Suggestion:** Change the §2 "Where" column to the chart templates, and state the 60 s resume budget. In §8.2, map a 403 from the gateway (before the proxy is reached) distinctly from a proxy `permission_denied`. The agent cannot tell them apart otherwise; see Q-menu 6.

4. **[major] Shell transfers and git checkouts must live under `/data`, and that inflates every suspend and resume.** §7.5, §10.1.
   - **Problem:** Only `/data` survives the per-turn quiesce (F1). ADK's workspace defaults to `/data/workspace`, so a reviewer's `git clone widgets.bundle` lands there and persists, which is good for continued sessions. However:
     - DurableDir contents are uploaded to object storage (rustfs on kind) on every suspend and downloaded on every resume.
     - A 256 MiB bundle plus a checkout per reviewer session is paid for on every turn. That can erase the "fetch-and-pull beats clone" demo win, and it fills rustfs.
   - **Evidence:** `K:go/adk/pkg/tools/builtin.go:129`; `K:go/harness/{claude,codex}/cmd/main.go:26` (`dataDir = "/data"`); `S:docs/concepts/architecture.md` "State Management & Persistence"; `S:docs/guides/observability.md` (`atelet.snapshot.upload.duration`).
   - **Suggestion:**
     - State in the tool description and prompt guidance where to put files. Download bundles to `/tmp`, which is discarded on suspend, and keep only the needed checkout in `/data/workspace`, or delete the bundle after cloning.
     - Measure suspend and resume time with the checkout in place, and include it in the demo's timing comparison.
     - Mention that the long-running `diag-rag` session (§10.2) keeps no in-memory state between turns. Any index must sit in `/data`.

5. **[major] The proxy's JWT verification should copy kagent's verifier exactly, with three additions to §4.1.**
   - **Problem:** §4.1 matches Substrate's recipe, but kagent's `ActorJWTVerifier.Verify` is stricter and is the reference implementation the proxy should copy. It lives under `internal/`, so it can't be imported; it has to be copied (~120 lines). The extra checks:
     - Require a `kid` and that the key's `alg` equals the token `alg`, with `use=sig`.
     - Restrict valid methods to `ES256`/`RS256`/`RS384`/`RS512`.
     - Require `exp`, `nbf` and `iat`, with 30 s leeway.
     - Reject when `aud` also contains `kagent-runtime`, so a token that grants runtime authority is never accepted elsewhere.
     - Require non-empty `atespace`, `actorName` and `actorUID` with no `/`.
     - Require `sub` == `actor/<atespace>/<actorName>` exactly, not "starts with".
     - Require a canonical lowercase UUID after `session-`.
     - Require exactly one `Authorization` header with the `Bearer` scheme.
     - Do not follow redirects on discovery or JWKS, and require discovery `issuer` == configured issuer.
   - **Evidence:** `K:go/core/internal/substrate/actor_jwt.go:44-185`; `K:go/core/internal/runtimeauth/auth.go:37-55`.
   - **Suggestion:** Replace §4.1 step 1–2 with this list, and say "port `actor_jwt.go`". Add "never echo request headers or the token in errors, events or `/v1/state`". Substrate warns that an upstream that echoes headers hands the token back to the actor (`actor-jwts.md` Known limitations).

6. **[major] Open question 1 is answerable from source: yes, with caveats.** §7.5, §13 Q1.
   - **Answer:** Egress rules are per origin (hostname + port), with no path or method matching. `replaceHeaders` applies to any request on that rule that carries the header.
   - **Consequences:**
     - The shell's `curl -H 'Authorization: x' http://kagent-collab.kagent.svc.cluster.local:8090/v1/objects/...` gets a `kagent-collab` token.
     - The hostname resolves because it is in the policy (DNS filter).
     - Omitting the header sends the request through unauthenticated, giving a 401 from the proxy.
     - Any process in the actor, including untrusted code the model runs (git hooks, build scripts), can do the same and can call `/mcp` directly. Identity stays the session's, so this is acceptable. Section 9.4 already says `tools` is not a boundary.
   - **Evidence:** `K:go/core/internal/substrate/policy.go:47-61`; `S:api/ateapi/v1/*.proto` `HttpRule`/`HttpRuleEffects` (hostnames + ports only); `S:cmd/atenet/internal/router/README.md` "egress legs" (every request decided on `Host` + dialed port).
   - **Suggestion:** Mark Q1 resolved-by-source and keep a phase-0 smoke test. Drop the download-token fallback, or keep it only for §14.2.

7. **[minor] Open questions 2, 3 and 12 are answered by source; 11 is only partly answerable.**
   - **Q2 (NetworkPolicy):** All `ate-system` NetworkPolicies are `policyTypes: [Ingress]` only, so nothing restricts the egress gateway's outbound traffic. The kagent chart ships no NetworkPolicies. kindnet enforces policy, but none applies. There is also existence proof: every actor already reaches `kagent-controller.kagent:8080` through the same gateway. The proxy's own outbound to `idp` is admitted to any source (`ate-idp-server` policy). Evidence: `S:charts/substrate/templates/ate-system-networkpolicies.yaml`; `S:manifests/ate-install/ate-system-networkpolicies.yaml` (`ate-idp-server`, `atenet-egress`).
   - **Q3 (plain http + actorJwt):** Supported. The default control-plane origin is `http://` with an injected `kagent-runtime` JWT. Substrate's API comment warns that on HTTP the credential crosses the gateway → upstream hop in cleartext. Acceptable in-cluster for a prototype; add it to §4.5. Evidence: `K:helm/kagent/templates/controller-configmap.yaml:2`; `policy.go:58-60`; `HttpRuleEffects` proto comment.
   - **Q12 (feature gate):** Enabled. `scripts/kind/kind-config.yaml` sets `ClusterTrustBundle`, `ClusterTrustBundleProjection` and `PodCertificateRequest` to true, and `setup-kind.sh:13,63` uses it. Close Q12.
   - **Q11 (large bodies):** Not fully answerable. The chart's agentgateway egress config sets no request timeout and no body buffering on the HTTP/HTTPS routes (`atenet-egress.yaml:58-116`). Upstream's Envoy config, for comparison, streams with `request_body_mode: NONE`, route `timeout: 0s` and inner `stream_idle_timeout: 0s`. agentgateway v1.7.0's own defaults are not in this repo. Keep the 200 MiB experiment, and also test a transfer that stalls for more than 60 s.

8. **[minor] Token lifetime is fine for long MCP sessions and long downloads, if the proxy authenticates at request start only.** §7.7, §8.4.
   - **Problem:** The gateway re-injects on every HTTP request, and an injected token always has at least 1/3 of its lifetime left (≥ 300 s at 900). MCP sessions are safe because §7.7 authenticates each POST.
   - **Rules for the proxy:**
     - Long downloads and uploads must not re-verify mid-stream. A 256 MiB transfer that outlives `exp` is fine if it was authorized at its start.
     - Do not cache an identity past the token's `exp`.
     - The 60 s session cache can outlive a deleted session. This is stated, but kagent's lookup (F2) closes most of it.
     - On the MCP side, every cold boot (F1) gives the harness a new MCP client, so a new `Mcp-Session-Id` appears each turn. Old IDs must expire (idle TTL), and unknown IDs must get HTTP 404 per the MCP streamable-HTTP spec so clients re-initialize. The proxy must not treat them as `unauthenticated`.
   - **Suggestion:** Add these rules to §7.7.

9. **[minor] Q7 is answered: a quiesced session stays `READY`, and the router resumes it on dial.** §13 Q7.
   - **Answer:** `Quiesce` "durably suspends the runtime without changing the Session's logical READY state". The idle claim skips sessions with an active dispatch (`dispatch_expires_at`), so it cannot race a send. The router parks a dial for up to 60 s while resuming.
   - **Test impact:** The phase-3 check "a subscriber session is suspended" needs no special action. Every session suspends after its turn ends, and kagent has no public suspend RPC (`workflow.go:100-103`), so the check cannot suspend explicitly. Rephrase it as "after the subscriber's turn completes".
   - **Evidence:** `K:go/core/internal/database/session_quiescence.go:51-60`; `S:charts/substrate/values.yaml:150-155`; `S:docs/concepts/request-parking.md`.

10. **[minor] Notify has no wait budget, so give it its own timeout.** §6.2.
    - **Problem:** Notify always creates a new session, which is a cold create (F1), not a resume. It runs in the proxy's background worker, so the 25 s limit does not apply, but the 10 s `requestTimeout` does.
    - **Suggestion:**
      - Use a separate `kagent.createTimeout` (≥ 150 s).
      - Hold `notify_state.pending_*` until the controller returns, retrying with the same deterministic message ID.
      - Record the resulting session ID before advancing the window.

11. **[minor] `atespace` and session ID are available from the token alone.** §4.1.
    - **Problem:** kagent creates session actors in the atespace of the runtime revision's ActorTemplate. That appears to be the Agent's namespace, as the credential-provider policy maps atespace = namespace (`K:go/core/pkg/install/plan.go:250-253`). I did not find an explicit guarantee, so this is unclear.
    - **Suggestion:** Even without F2, the proxy can reject early when `atespace` ≠ the namespace of the session's Agent. With F2, compare `ResolveAgentIdentity.agent.namespace` to the token's `atespace`.

12. **[minor] The §10.1 argument against golden checkpoints does not hold in the demo.** §10.1, §14.2.
    - **Problem:** Fork is owner-only, but in `insecure` mode every demo user is `admin@kagent.dev`, and the proxy can act as any owner via `X-User-Id`. A shared "golden" checkpoint works in the demo. The AgentBlob argument is about production, so say so.
    - **Conflict in §14.2:** Its "golden image" idea (attach blobs during setup) conflicts with Substrate's golden initialization. kagent's golden egress policy grants bootstrap authority only to the controller origin (`policy.go` `bootstrapEgressPolicy`), so a golden snapshot cannot fetch from the collab proxy without changing that policy.

13. **[minor] One `RemoteMCPServer` per origin is a hard constraint, not a convention.** §9.4.
    - **Problem:** Credential bindings are keyed by origin + header. Two `RemoteMCPServer`s on the same proxy origin with different `actorJwt` (audiences or lifetime) fail egress compilation with "conflicting credentials". When compilation fails, the controller installs a deny-all policy (`egress.go:57-60`), and the agent loses all egress.
    - **Evidence:** `K:go/core/internal/egress/credentials.go:107-112`; `K:go/core/internal/substrate/egress.go:57-60`.
    - **Suggestion:** Say "exactly one `actorJwt` shape per proxy origin across all namespaces' RemoteMCPServers". If F2 is adopted, every namespace must use the identical audience list.

14. **[minor] Stale-UID tokens after an actor is recreated.**
    - **Problem:** The gateway caches tokens by actor name. If kagent ever recreates `session-<uuid>` under the same name (revert/restore), then for up to 2/3 of the token lifetime the injected token carries the old `actorUID`. With F2's UID binding, the proxy would return `unauthenticated` for up to 600 s.
    - **Evidence:** `S:docs/guides/actor-jwts.md` (#2208); `K:go/core/internal/substrate/lifecycle.go:130` (`PrepareActorRevert`). I could not confirm whether revert keeps the UID, so this is unclear.
    - **Suggestion:** Document it as a known limitation, and map it to `target_unavailable` (retryable) instead of a hard `unauthenticated` when the session ID resolves but the UID mismatches.

## Gaps and question menu

1. **What are measured create, resume and suspend latencies on kind for each harness (kagent ADK, Claude, Codex)?** Suggested: a phase-0 spike that records p50/p95, then derives `requestTimeout`, `createTimeout` and the default `wait_seconds` from the numbers.
2. **What does `a2a_send` return when the create is still in flight at budget expiry?** Suggested: `{state: "submitted", pending_id: <request_id>}`. `a2a_get_task` accepts `pending_id` until the session ID is known. The proxy keeps the controller call running on a detached context.
3. **Does `sessions.Create` in `PrepareSend` block until the actor is READY, or can it return a session that is still provisioning?** If the latter, `resolveSend` returns `ErrUnsupportedOperation`, which maps to `target_unavailable`, and the proxy should retry within its own budget. (A kagent-expert question; see `K:.../session/interactions.go:434-438`.)
4. **Will the proxy use `ResolveAgentIdentity`?** Suggested: yes (F2). Then: what is the cache key? Suggested: session ID + actor UID, TTL = min(60 s, token `exp`).
5. **Where should agents write fetched objects, and how large may `/data` get?** Suggested: bundles in `/tmp`, checkouts in `/data/workspace`, and a stated per-session `/data` budget. Does rustfs on kind have the capacity for N reviewers × checkout × versions?
6. **How does an agent tell a gateway refusal from a proxy refusal?** The gateway returns a 403 with an implementation-specific body when policy denies the origin, and a 403/503 when the JWT mint fails. The proxy's 401/403 carries the JSON error object. Suggested: the proxy always returns its JSON body. The MCP client surfaces a non-JSON 403 as transport failure, and the tool description should say so.
7. **What happens to MCP sessions across cold boots?** Suggested: idle TTL of 15 min on `Mcp-Session-Id`, 404 for unknown IDs, no state that must survive a client re-initialize.
8. **Does the proxy accept tokens whose `aud` contains extra audiences?** Suggested: accept extras (needed for F2), reject `kagent-runtime`, and log the full audience list at debug level only.
9. **Is plain HTTP between the gateway and the proxy acceptable for the demo?** Suggested: yes, recorded in §4.5. A TLS upgrade would use a `servicedns.podcert.ate.dev/identity` pod certificate, and the origin would switch to `https://`, which requires the actor to trust the gateway's MITM CA. That already exists (`/run/kagent/egress/trust-bundle.pem`, `K:actor_template.go:37-90`).
10. **What does the proxy do when the IdP is unreachable at startup or during refresh?** Suggested: `/readyz` stays false until the first JWKS load. If a refresh fails, keep serving with cached keys and emit an event. This matches kagent (`actor_jwt.go` ErrorSink).
11. **Is `atespace` guaranteed to equal the Agent's namespace?** Kagent expert to confirm (F11).
12. **Do Sandbox actors (§14.6) carry an actor JWT and what are they named?** Their templates are named `sandbox-<revision>` (`K:go/core/internal/substrate/sandbox.go:114`). Actor naming and egress are for the deferral note. `SessionID()` already rejects them, so the proxy fails closed.

## Likely tensions with other roles

- **Agent developer / demo:** They will want `wait_seconds: 20` to "usually return a reply". Under the per-turn quiesce, the first send to any session is a cold start, so "usually" may not hold on kind. The fan-out pattern with `wait_seconds: 0` also blocks on create latency unless F1's pending handle exists.
- **Kagent expert:** F2 moves identity onto a kagent API, which is good for "path to core" but adds a gRPC dependency in phase 0 (Q4, h2c). They should also confirm Q-menu 3 and 11.
- **Infrastructure / tester:** The `/data` snapshot cost (F4) and rustfs capacity. Timeouts need real numbers. The phase-3 "suspend" test is trivially satisfied (F9) and cannot suspend explicitly.
- **Architect:** Detaching controller calls from the tool budget (F1) adds proxy-owned background jobs and persisted pending state, which is a new component in §3.1.
- **Kubernetes API conventions:** Requiring one `actorJwt` shape per origin cluster-wide (F13) is a cross-object invariant that admission can't enforce. It probably belongs in proxy `/v1/state` diagnostics.
