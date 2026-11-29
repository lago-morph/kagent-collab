# Mixture-of-experts review of `ai/spec.md` v0.2

Date: 2026-11-28. Beads: epic `kc-5yj`; this report is `kc-5yj.1`; the follow-up spec revision is `kc-5yj.12`.

## How the review was run

Nine reviewers each wrote an independent review (round 1). They then held a direct peer discussion (round 2): each reviewer owned one contested topic, negotiated it with the relevant peers, and wrote up the result. Claims were checked against source rather than memory, using kagent `v1.0.1` (`558e3d7`) and the kagent-dev Substrate fork at `v1.0.0`, both cloned read-only. The infra reviewer also inspected this host, read-only.

| Role | Round-1 review | Topic owned in round 2 |
| --- | --- | --- |
| Infrastructure specialist (this shared host) | [infra.md](infra.md) | [T6 Demo environment and access](consensus/T6.md) |
| Architect (component definitions) | [architect.md](architect.md) | [T4 A2A semantics and timing](consensus/T4.md) |
| Demo, sales and marketing (maintainer buy-in) | [demo.md](demo.md) | [T9 Narrative and the ask](consensus/T9.md) |
| UI designer (kagent-ui fit) | [ui.md](ui.md) | [T5 Live view and UI](consensus/T5.md) |
| kagent expert | [kagent.md](kagent.md) | [T1 Security posture](consensus/T1.md) |
| Agent-substrate expert | [substrate.md](substrate.md) | [T3 Identity resolution](consensus/T3.md) |
| Kubernetes API-conventions expert | [k8s-api.md](k8s-api.md) | [T2 Policy shape](consensus/T2.md) |
| Agent developer (moving from a plain pod to kagent) | [agent-dev.md](agent-dev.md) | [T7 Naming and developer surface](consensus/T7.md) |
| Tester and k8s admin (a day or more of maintainer abuse) | [tester.md](tester.md) | [T8 Test harness and quality gates](consensus/T8.md) |

Every topic reached consensus on direction, and every participant replied. The remaining disagreements are narrow and listed below as decisions for the author.

## Overall verdict

**The four primitives, the platform-identity principle and the phased plan are sound, and all nine reviewers would build this.** The Substrate identity design matches how Substrate intends third-party services to verify actor JWTs. The external contracts (tools, errors, CRDs) are well specified.

**v0.2 should not be built or pitched as written.** Source checks found:
- one security hole that defeats the policy story;
- several wrong platform facts;
- a timing model that breaks on kagent's real per-turn suspend behaviour;
- no internal component contracts;
- a near-empty UI and demo-environment design;
- a pitch that misses the maintainers' own vocabulary and design docs.

## The headline changes (cross-cutting consensus)

1. **Close the insecure-mode bypass (T1).** In the chart-default `insecure` mode, any agent session with a shell can act as any user against the controller:
   - the egress gateway injects the actor JWT only when the request already carries an `Authorization` header;
   - the gateway passes `X-User-Id` through unchanged;
   - so a session can drive any user's sessions and edit Agents directly.

   The fix:
   - Every shared or maintainer-facing environment runs the controller in **`trusted-proxy` mode** behind a JWT-injecting human front, with a NetworkPolicy on :8083.
   - The demo always runs enforced, and the live flip goes from audit to enforce.
   - If trusted-proxy slips, enforcement is labelled advisory and the bypass is announced up front.
2. **Use kagent's own identity API (T3).** `AgentIdentityService/ResolveAgentIdentity` (audience `kagent-agent-info`) resolves session → Agent, with UID and labels.
   - Port kagent's stricter `actor_jwt.go` verifier.
   - The owner lookup (`ListSessions{all_creators, agent}`) is the only remaining shim.
   - The MCP server becomes stateless, like core `/mcp`.
3. **Design for cold starts (T4).** kagent suspends every session after every turn, and session creation runs synchronously, taking up to 2 minutes.
   - `a2a_send` becomes a durable send job on a detached context: create first, then provenance, then dispatch.
   - It returns `pending` or `queued` states with a `message_id` handle.
   - The proxy queues sends to busy sessions in a per-session FIFO.
   - New: `session_key` get-or-create, plus the `a2a_wait` and `a2a_cancel` tools.
   - Quotas use sliding windows and global caps.
4. **Restructure the policy shape (T2).**
   - Replace the Agent annotation with an **`AgentAccessPolicy` CRD** (`targetRef`, validated at apply).
   - Keep `spec.access` inline on the resource CRDs.
   - Frame the rules as the data of an **EP-1270 `Authorizer` plug-in**, with the OSS default staying open.
   - Label-selector subjects get read-class verbs only.
   - Agent verbs become `sessions:create` and `sessions/shared:send`.
   - Modes become `open | audit | enforce`, with an `AccessEnforced` condition.
5. **Rename and fix the developer surface (T7).**
   - `AgentMemory` → `AgentKVStore` and `AgentBlob` → `AgentObjectStore`, because kagent already ships "memory".
   - `object_fetch` must not assume curl, which no harness image has.
   - Bundles go in `/tmp`, not `/data`.
   - Add an optional per-Agent channel consumer, a glossary, a hello-world and a guarded `--dev` mode.
6. **Give the live view a real design and data contract (T5).**
   - One React package on kagent's actual stack: Vite, React 19, antd 6 and Emotion, with kagent's `theme.ts` tokens.
   - Served at `/ui` from phase 1.
   - Versioned event and state schemas, SSE resume, cookie viewer auth.
   - Proxy-named sessions in the kagent rail, and calm "Blocked by policy" denials.
   - Recorded JSONL doubles as the stage replay and the test fixtures.
   - The kagent UI extension is a phase-7 should-have.
7. **Specify the environment (T6).**
   - Use the released `kagent install`, not the from-source Makefile path.
   - This host runs build, rehearsal and the presenter demo.
   - A time-boxed cloud VM runs the multi-day self-serve environment, the soak and the chaos tests.
   - One namespace and identity per maintainer.
   - Capacity and spend caps, keys from the secret store, and a reset in under 2 minutes.
8. **Testable quality gates (T8).**
   - A turn-server stub driven by Go (plus YAML fixtures) so stateful checks can be scripted.
   - kagent's `forEachHarness` pattern across the kagent, Claude and Codex harnesses.
   - Internal ports with fakes, and a fake clock.
   - Six test tiers, numeric gates per phase, and a separate gate before maintainers get access.
9. **Pitch in the maintainers' words (T9).**
   - Open with kagent's own "not implemented" list (`docs/architecture/README.md:121-131`, `a2a-subagents.md:55-57`).
   - Fix §0.2's wrong description of kagent memory.
   - Lead with alert diagnostics.
   - Replace "no core changes" with an enumerated, small core diff.
   - Provide 2-minute and 15-minute scripts, a three-level stage fallback and a self-serve kit.
   - Make the ask an EP-shaped list of 12 decision questions, with structured feedback capture.

## Factual corrections to v0.2 (verified in source)

| Spec says | Reality | Evidence (in the kagent or substrate clone) |
| --- | --- | --- |
| Controller on `:8080` (§2, §3.4, §9.3, §9.5) | **8083**. 8080 is the UI. | `helm/kagent/values.yaml:312-316` |
| Insecure-mode impersonation needs "anyone who can reach the controller" (§4.5) | **Every agent session** can do it. | `docs/architecture/a2a-gateway.md:243-247`; Substrate `HttpRuleEffects` |
| Sessions stay warm; a 10 s controller call fits in 25 s | Every session quiesces after every turn, and create is synchronous, taking up to 2 min. | `database/session_tasks.go:218`, `service/session/service.go:129` |
| Per-agent memory is "inside one agent's process" (§0.2) | It is a controller-side store per (agent, user) in pgvector. | `database/memory.go`, EP-1256 |
| `object_fetch` returns a curl command | No built-in harness image has curl, and the Python image has no git. | `go/Dockerfile:36`, `go/harness/*/Dockerfile`, `python/Dockerfile:10` |
| `tools:` directly in the Agent spec (§9.4) | Tools belong under `spec.template.inline.tools`. The Claude harness ignores tool selection anyway. | kagent review |
| Install with `make kagent-cli-deploy` | That is a from-source build (buildx, Go, push). Use the released `kagent install`. | `Makefile:303,454,612-619`; `pkg/install/plan.go` |
| Egress is an Envoy path (Substrate citations) | The fork's charts run **agentgateway**, with 60 s router parking and timeouts. | substrate review (fork diff: 82 ahead, 0 behind) |
| `Mcp-Session-Id` binding (§7.7) | Core `/mcp` is stateless, and each cold boot starts a new MCP client. | `internal/mcp/server.go:141` |
| No identity API for downstream services | `ResolveAgentIdentity` exists for exactly this. | `docs/architecture/agent-identity-lookup.md` |

## §13 open questions answered from source

| OQ | Answer |
| --- | --- |
| 0 (new) | Does a gVisor session actor start on this WSL2 kernel at all? Untested; run on day 1. Fallback: cloud VM. |
| 1 | Yes. Injection is per origin with no path match, so `curl /v1/objects/...` gets the JWT if it sends any `Authorization` header. |
| 2 | Yes. The `ate-system` NetworkPolicies are ingress-only. |
| 3 | Yes. Plain `http://` works, as it does for the controller origin, but the token is cleartext from the gateway to the proxy. |
| 4 | Yes. gRPC h2c works on the shared listener at **8083**, with `x-user-id` metadata in insecure mode. |
| 5 | Yes. The session ID is the `contextId`. Copy core's `taskReply` for reply extraction. |
| 6 | A send to a session with a running task is **rejected immediately**. Only a session whose runtime hasn't settled gets a 10 s retry. The proxy queues the send. |
| 7 | Yes. A suspended session stays READY and the router resumes it on dial. Every turn is a cold resume. |
| 8 | The Claude and Codex harnesses ignore `RemoteMCPServer.timeout`. Their own limits still need measuring. |
| 9 | Not answered; non-blocking. |
| 10 | Sessions show in the rail only for the owner, and all get the same auto-title. The proxy must name the sessions it creates. |
| 11 | Partly answered. The chart sets no timeout or buffering, and agentgateway's defaults are unknown. Keep the 200 MiB spike. |
| 12 | Yes. `scripts/kind/kind-config.yaml` enables `ClusterTrustBundleProjection`. |

## Menu: must-before-build items

There are 56 "must" rows across the topic files. Grouped by topic, with full answers in each file:

- **T1 Security** ([T1](consensus/T1.md)):
  - T1.1 State the bypass in §4.5.
  - T1.2 Default to `trusted-proxy`.
  - T1.3 Define how humans, the driver and the proxy authenticate.
  - T1.4 Add the :8083 NetworkPolicy and never publish it.
  - T1.9 Nine-test security suite, with `known_gap` tests.
- **T2 Policy** ([T2](consensus/T2.md)):
  - T2.1 `AgentAccessPolicy` CRD.
  - T2.2 `sessions:create` and `sessions/shared:send` vocabulary.
  - T2.3 Selector subjects read-only.
  - T2.4 New §0.4 on EP-1270 alignment.
- **T3 Identity** ([T3](consensus/T3.md)):
  - T3.1 Ported verifier.
  - T3.2 `ResolveAgentIdentity` with a dual-audience token.
  - T3.3 Owner-lookup shim.
  - T3.4 Port 8083.
  - T3.6 Stateless MCP.
- **T4 A2A** ([T4](consensus/T4.md)):
  - T4.1 Durable send jobs with long detached timeouts.
  - T4.2 Create, then provenance, then dispatch.
  - T4.3 `pending` and `queued` results with a `message_id` handle.
  - T4.4 Busy-session FIFO.
  - T4.5 Step order.
  - T4.6 Restart contract.
  - T4.11 Quotas.
  - T4.15 Never cancel a create mid-flight.
- **T5 UI** ([T5](consensus/T5.md)):
  - T5.1 Event and state schemas.
  - T5.2 SSE resume.
  - T5.3 Viewer auth.
  - T5.4 Session naming in the rail.
- **T6 Environment** ([T6](consensus/T6.md)):
  - T6.1 Released install path.
  - T6.2 Controller URL.
  - T6.3 gVisor on WSL.
  - T6.4 Host prerequisites (kind, inotify ≥ 1024, separate kubeconfigs and cluster names).
  - T6.5 Where each environment runs.
  - T6.6 How API keys get into the cluster.
  - T6.7 Global spend and capacity caps.
  - T6.9 Maintainer access and identity.
  - T6.19 VM ownership.
- **T7 Developer surface** ([T7](consensus/T7.md)):
  - T7.1 Renames.
  - T7.2 No-curl transfer command.
  - T7.4 `/tmp` versus `/data`.
  - T7.6 Glossary.
- **T8 Testing** ([T8](consensus/T8.md)):
  - T8.1 Turn-server stub.
  - T8.2 Driver API.
  - T8.3 Internal ports and fakes.
  - T8.5 Fake clock.
  - T8.6 Sliding-window fan-out.
  - T8.9 Phase gates.
- **T9 Narrative** ([T9](consensus/T9.md)):
  - T9.1 Frame §0.1 with kagent's own gaps.
  - T9.2 Fix §0.2 memory.
  - T9.3 Honest core-change claim.
  - T9.4 §0.4 Authorizer fit.
  - T9.7 2-minute and 15-minute scripts.
  - T9.8 Stage fallback.
  - T9.10 The ask and feedback capture.
  - T9.13 No over-claiming of containment.

Should and could items (about 60 more) are in each topic file's menu table.

Missing pieces the reviewers want added as new spec sections:
- a component and package layout with Go interfaces (architect.md §findings 1, T8.3);
- a §1.1 glossary;
- a §5.6 "writing a receiving agent";
- a §11.0.1 stub and driver protocol;
- a real §12 UI design (wireframes in ui.md);
- a demo-environment and runbook section (infra.md, tester.md);
- §0.4 on the EP-1270 fit;
- a content brief for each diagram placeholder (architect.md).

## Decisions only the author can make

| # | Decision | Options | Reviewers' recommendation |
| --- | --- | --- | --- |
| A1 | Fund and own a cloud VM for the multi-day self-serve environment, soak and chaos | Yes, time-boxed / no (self-serve becomes run-it-yourself only, and the soak result is weaker) | Yes, owned by the author for about 2 weeks, then torn down |
| A2 | Identity provider for hands-on mode | Dex static users (distribute passwords) / Tailscale tsidp (adopt Tailscale; host-owner call via ai-sandbox) | tsidp if Tailscale is acceptable |
| A3 | Deadline for falling back to advisory enforcement | — | End of phase 4 |
| A4 | Store kind names | `AgentKVStore`/`AgentObjectStore` (k8s-api, demo, agent-dev) / `SharedKV`/`SharedObjects` (kagent) | `AgentKVStore` / `AgentObjectStore` |
| A5 | KV tool prefix | `kv_*` / `memory_*` | `kv_*`, with descriptions saying "shared memory" |
| A6 | Type of the `agent` parameter | string `ns/name` (agent-dev) / object `{namespace, name}` matching core `invoke_agent` (kagent) | Object; never a union |
| A7 | Re-authorize a dedupe hit | yes / no | Yes, re-run policy |
| A8 | Proxy readiness after startup when the IdP or controller fails | Drop out of the Service (tester) / startup gates only, with degradation shown in `/v1/state` (architect, substrate) | Startup gates only |
| A9 | Tombstone grace period default | 10 min / 24 h | 1 h, configurable, 0 in tests |
| A10 | Alert source for scenario C | LLM poller (one paid turn per poll) / Alertmanager webhook (needs a non-session publisher principal) | Poller during demo windows only; list a non-session publisher as a deferral |
| A11 | Shared channel consumer concurrency | Documented overlapping batches / delivered-range leasing | Documented overlap |
| A12 | Accept growth beyond §1's "target size" | 14+ tools (`a2a_wait`, `a2a_cancel`, keep `collab_whoami`), 4 CRDs, both stub modes, internal ports as a hard requirement | Accept |
| A13 | kagent UI extension (caller-card renderer) in scope for the maintainer meeting | Yes / phase-7 should-have | Should-have, off the critical path |
| A14 | Raise host `fs.inotify.max_user_instances` and install kind | Needs the host owner's OK via ai-sandbox | Yes, before phase 0 |

## Errata in the round-1 reviews

- tester.md says a send to a busy session blocks for 10 s and then returns `KAGENT_SEND_NOT_ACCEPTED`. That is wrong: it is rejected immediately. See OQ 6 above and T4 point 4.
- Some round-1 files use the pre-consensus names (`AgentMemory`, `caller-sessions`, `request_id`, port 8080 in quoted spec text). The consensus files supersede them.

## Still unverifiable from source (run in phase 0)

- Egress replace-only and no-strip behaviour: agentgateway's `substrateEgress` code isn't in the fork. Run T1 tests (a), (b) and (h).
- Create and resume latency, measured per harness, to set `createTimeout` and `sendTimeout`.
- Killing the proxy mid-create, then retrying: the "uncertain prior creation" path.
- Image contents and wget through agentgateway; a 200 MiB transfer and a stall over 60 s.
- Whether a skill image can ship a runnable `collab` binary.
- Whether an empty API key aborts `kagent install`.
- gVisor on WSL2.
