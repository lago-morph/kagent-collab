# Demo / sales expert review of spec v0.2

## Verdict

The spec is a strong build plan. As a plan for getting the kagent maintainers to engage, it is weak. There is no 2-minute version, no fallback for when a model misbehaves on stage, and no kit for maintainers poking at it on their own. There is also no way to collect their feedback. The pitch is framed in the author's words, not theirs, although kagent's own docs name this exact gap as deferred work (see F1). I would build the prototype from this spec. I would not walk into a maintainer meeting with §0 and §12.3 as written. Confidence is high on the gaps, which are mostly about what is missing. It is medium on the maintainer-politics points (F2, F3), which I infer from their EPs and docs, not from talking to them.

## Strengths

- **Small, countable surface.** "12 MCP tools, 3 CRDs, 2 principal kinds" (§1 Target size) is a pitch line in itself. Maintainers judge proposals by blast radius.
- **There is a prototype-to-core table** (§0.3), and a library-embedding path that I verified is real. `SetupWithManager`, `ExtraMigrations`, `GRPCServices` + `MethodPolicies` and `MCPExtensions` all exist in `/tmp/ref/kagent/go/core/pkg/app/app.go:98-132`.
- **Every phase ends in a demo** (§11), so there are partial demos to show early.
- **There is a scripted model stub** (§11.0). It is the right base for a stage fallback, even though the spec only plans it for tests.
- **There is a live view** (§12) built from verified decision events, with denials in red. Denials are the most persuasive thing you can show security-minded maintainers.
- **The spec is honest about shims** (§4.5): insecure mode, the `all_creators` scan and the unsigned envelope are all named. Maintainers trust a proposal that names its own hacks.
- **Deferrals have a list** (§14.6) that can be ratified, which can become a feedback checklist as is.

## Findings

1. **[blocker] The pitch is not anchored to the maintainers' own stated gap** — §0.1, §0.2
   - **Problem:** §0.1 opens with "each session is an island". That is the author's framing. The maintainers have already written this gap down in their own docs.
   - **Evidence:**
     - `/tmp/ref/kagent/docs/architecture/README.md:121-131` lists as **not implemented**: "Dedicated agent bindings, policy-enforced public cross-Session delegation, checkpoint sharing". It also says "Full cross-Session delegation and Dedicated agents remain deferred."
     - `/tmp/ref/kagent/docs/architecture/a2a-subagents.md:55-57`: "Gateway-level delegation still requires scoped credentials, lineage/depth/cycle enforcement, and streamed child execution; that work remains deferred." The diagram in that file draws `Public cross-session delegation -. deferred .-> credential and lineage policy`.
     - `go/api/v1alpha3/agenttemplate_types.go:85` has `AgentRef` commented out.
   - **Suggestion:** Open the talk and the README with those quotes. Then map the proposal onto their list:
     - "scoped credentials" maps to the actor JWT plus per-object rules.
     - "lineage/depth/cycle enforcement" maps to provenance and the loop guard (§5.5).
     - "checkpoint sharing" maps to AgentBlob as the cross-user seed (§10.1).
     - The proposal's answer to "Dedicated agent bindings" is `a2a_send` to an independently configured Agent.
     - "Streamed child execution" is not covered. Say so up front.

   With this framing, the talk becomes a prototype of the deferred box in their own diagram. Without it, it is a new idea from an outsider.

2. **[blocker] The policy shape will meet EP-1270's philosophy head-on, and the spec does not address it** — §0.1, §0.3, §4.3
   - **Problem:** The spec's central principle is inline, RBAC-shaped access rules on each object, evaluated by the proxy. That is fine on its own. But "agreement on the policy shape" is one of the three asks, and the maintainers' most recent and most detailed authorization EP leans the other way.
   - **Evidence:** `/tmp/ref/kagent/design/EP-1270-scoped-authorization.md`:
     - Goals include "without coupling its API to a particular policy system" and "Keep the default OSS experience unchanged when no external policy integration is installed".
     - Non-goals include "Define roles, policies, claims, subjects, grants".
     - Authorization goes through a pluggable `Authorizer` (`Check` / `Scope`), and the default OSS behaviour permits everything.
     - It already uses `create Session` + `get Agent` at admission, and separate Session permissions for "follow-up sends (including `invoke_agent`)".
     - It says "Actor runtime credentials do not grant checkpoint creation", which shows the authors think carefully about actors gaining capabilities.
   - **Suggestion:** Add §0.4, "How this fits EP-1270":
     - (a) The inline `access` rules are the **default authorizer's data** for the new resource types (`AgentChannel`, `AgentMemory`, `AgentBlob`, and Agent `create-session` / `send` for actor principals).
     - (b) An external `Authorizer` can still override them, through `Check(verb, Resource{Type: "AgentMemory", ns, name})` with an actor principal.
     - (c) Use their verb and resource vocabulary in the demo. EP-1270 already says "create Session", so `create-session` on an Agent maps cleanly.
     - (d) State plainly that "default OSS stays open" is preserved: open mode is §4.2.

     Show this mapping in the deck. Without it, the first reaction from the EP-1270 author will be "we deliberately didn't define subjects or grants". That reaction is negative, and the demo exists to stimulate positive feedback.

3. **[major] "AgentMemory" collides with kagent's shipped memory feature, and §0.2 mischaracterises that feature** — §0.2, §6.3
   - **Problem:** §0.2 says per-agent memory keeps "state inside one agent's process". That is wrong.
   - **Evidence:**
     - EP-1256 memory is stored by the controller in Postgres with pgvector, keyed by (agent, user): `/tmp/ref/kagent/go/core/internal/database/memory.go:56,98`, `SearchAgentMemory(ctx, agentName, userID, …)`.
     - It is configured on the Harness: `go/api/v1alpha3/harness_types.go:26-28`, `KagentHarnessMemory`.
     - It is documented in `design/EP-1256-memory.md`.
   - **Why it matters:** A maintainer who worked on EP-1256 will correct this in the first five minutes. That costs credibility for the rest of the talk.
   - **Suggestion:**
     - Fix §0.2. EP-1256 memory is semantic recall, private to one agent and one user, with a TTL and no compare-and-swap. AgentMemory is explicit, shared across agents and users, versioned with CAS, and governed per object.
     - Add a one-line contrast slide.
     - Consider renaming to avoid "two memories" confusion: `AgentKV`, `SharedMemory` or `AgentState`. This decision should be made before the demo, not by the audience.

4. **[major] The spec misses the maintainers' own downstream-identity API, which is a free credibility win** — §3.4, §4.1, §0.3
   - **Problem:** The identity resolver finds the session through a `ListSessions all_creators=true` scan, which relies on `NoopAuthorizer`. kagent already ships an API for exactly the case "a downstream MCP server receives an actor JWT and needs the Agent".
   - **Evidence:**
     - `/tmp/ref/kagent/docs/architecture/agent-identity-lookup.md` documents `AgentIdentityService/ResolveAgentIdentity`, audience `kagent-agent-info`.
     - It returns the Agent's namespace, name, UID and labels, plus the bound `sessionId`, and it rejects obsolete actors and recreated Agents.
     - The code is at `go/core/internal/service/agentidentity/service.go:22`.
     - It does not return the session owner, so an owner lookup is still needed.
   - **Suggestion:**
     - Use it for steps 2-4 of §4.1, with `actorJwt.audiences: [kagent-collab, kagent-agent-info]` exactly as their doc shows.
     - Keep the scan only for the owner.
     - In the demo, say "built on your AgentIdentityService". Using a maintainer's feature the way they designed it is the strongest positive stimulus available. It also removes one shim from the "demo-only shims" list.
     - Flag for the kagent expert and architect to verify end to end.

5. **[major] There is no 2-minute version, and the 15-minute script opens with YAML** — §12.3
   - **Problem:** Step 1 is "show an AgentChannel with its inline access rules". That answers "how" before the audience cares "why". There is also no timing, no setup or reset step, no prerequisite state, and no closing ask beyond "show the table".
   - **Suggestion:** Add both versions. Proposed versions are in "Proposed narrative arc" below.

6. **[major] No stage fallback for live-model misbehaviour** — §11.0, §12.3
   - **Problem:** The spec says live models are not deterministic (§11.0), then plans a live 15-minute demo with real models across up to three harnesses. Several steps depend on models behaving well:
     - fan-out with `wait_seconds: 0` and then polling;
     - remembering to pass `after`;
     - attempting a denied write;
     - finding the RAG session with `a2a_list_sessions`.

     There is also no wall-clock or model-spend estimate. A two-reviewer fan-out with a git clone can easily take 3 to 6 minutes live.
   - **Suggestion:** Plan for failure at three levels.
     - **(a) Demo-mode ModelConfig.** The §11.0 scripted stub, with scripts written as stage scripts, not only test scripts. Switch an Agent between live and scripted with one `kubectl patch` of `modelConfig`.
     - **(b) Event replay.** The `/ui` page can replay a recorded `/v1/events` JSONL file at 1x or 4x speed. Record it during the dress rehearsal.
     - **(c) A screen recording** of the full 15 minutes.

     Also:
     - Add a per-step "if it stalls" line to the script, for example "if the orchestrator doesn't fan out in 45 s, switch to scripted".
     - Pre-seed state (bundle uploaded, three gotchas written, one prior incident) so the demo can start mid-story.
     - Measure and publish the timing and model cost of each scenario in phase 7.

7. **[major] No self-serve kit for the day or more maintainers will spend poking at it** — §9, §11, §12 (absent)
   - **Problem:** Maintainers will poke at the environment for a day or more. Nothing in the spec supports that. Missing pieces:
     - a README or quickstart;
     - one-command bring-up and reset;
     - a guided tour;
     - a "try to break it" list;
     - a feedback channel;
     - labelling of what is scaffolding.
   - **Suggestion:** Add §12.4, "Self-serve environment", with these artifacts:
     - `demo/README.md`:
       - the problem in their words (F1);
       - a 5-line architecture;
       - "what to critique" vs "what to ignore" (F8);
       - prerequisites (kind, Docker, CPU and RAM, one model API key);
       - the expected bring-up time.
     - `make demo-up`, `make demo-reset` and `make demo-mode-{live,scripted}`.
       - Reset deletes and recreates the CRDs, which empties them by UID (§6.5), deletes proxy-created sessions and re-seeds.
       - Without reset, the second person to poke at the environment sees the first person's mess.
     - A guided tour, about 8 numbered steps of 2-3 minutes each, each with an exact chat prompt to paste and the expected event in `/ui`. Also expose it as a "Tour" panel in `/ui`.
     - A "Try to break it" list (proposed below), each item with the expected outcome, so a maintainer can tell a found bug from designed behaviour.
     - Feedback capture (F9).
     - A model-key story: who supplies keys for the Claude and Codex harnesses? Default to the kagent harness with one provider. Keep scripted mode keyless, so a maintainer can explore policy behaviour at zero cost.

8. **[major] Prototype scaffolding is not marked where maintainers will look** — §0.3, §4.5, §12
   - **Problem:** The scaffolding/core split exists only in §0.3 and §4.5. Maintainers will critique what they see: `X-User-Id` impersonation, SQLite, the proxy, the `/ui` page, the `[collab]` text envelope. Each of those is scaffolding.
   - **Suggestion:**
     - Add a "PROPOSED vs SCAFFOLD" legend to the README.
     - Add a footer badge on `/ui` showing the mode ("open" or "enforced") and the word "scaffold".
     - Tag every config key and endpoint in the docs as `[proposal]` or `[scaffold]`.
     - The proposal is: the 3 CRD shapes, the access rule grammar, the verb table, the 12 tool contracts, the error codes and the caller-identity semantics.
     - Everything else is scaffold. Say "please critique the first list; the second is throwaway" in the first minute.

9. **[major] There is no feedback-capture mechanism, and the ask is not in kagent's process shape** — §0.3 "The ask"
   - **Problem:** "Agreement on object boundaries, policy shape and tool surface" is too vague to agree to. kagent's process for large changes is: issue, then Slack/Discord, then an implementation plan, then an EP using `design/template.md` (`/tmp/ref/kagent/CONTRIBUTING.md` "Large changes"; `design/template.md` supports `<<[UNRESOLVED]>>` blocks and "merge early and iterate").
   - **Suggestion:**
     - **(a) Decision questions.** Turn the ask into about 8 numbered yes/no or pick-one questions, for example:
       - Q-A: cross-session A2A is gated on the receiving Agent. Yes or no?
       - Q-B: inline rules as the default-authorizer data under EP-1270. Yes or no?
       - Q-C: three CRDs, or one `AgentResource` with a `type` field?
       - Q-D: the `caller-sessions` / `agent-sessions` scopes;
       - Q-E: "may send" does not imply "may read history" (§14.4);
       - Q-F: naming of AgentMemory (F3);
       - Q-G: the 12 tool names and contracts;
       - Q-H: ratify each §14.6 deferral.
     - **(b) An intake form.** Publish the questions as a GitHub issue form or Discussion template. Add free-text "what broke" and "what surprised you" fields.
     - **(c) An in-environment button.** Add a `/ui` "feedback" button that captures the current event `seq` and state snapshot, so a "this looks wrong" report arrives with context.
     - **(d) An EP draft.** Prepare the EP draft (an EP number tied to an issue) with the decision questions as `UNRESOLVED` blocks, ready to open as a PR right after the demo. Book the community meeting slot.

10. **[major] Scenario choice: PR review is far from kagent's users. Lead with an ops scenario that uses their tools** — §10
    - **Problem:** kagent describes its users as operators. The CNCF technical review gives the primary use case as "AI-powered automation and intelligent operations for Kubernetes clusters", lists "Multi-agent coordination for complex operational workflows (via A2A protocol)" as a supported use case, and cites the Amdocs troubleshooting case study (`/tmp/ref/kagent/contrib/cncf/technical-review.md:31-41`, `security-self-assessment.md:230-238`). Scenario C fits. Scenario A, PR review, is a developer-tooling story whose main wow (clone time) is really about AgentBlob.
    - **Suggestion:**
      - **Make C the headline.** Make it concrete with kagent's own pieces:
        - break a real Deployment on the kind cluster (a bad image or OOMKilled);
        - install Prometheus with their target `make kagent-addon-install` (`Makefile:633-642`);
        - give `diag-k8s` the built-in `kagent-tools` ToolServer (`helm/kagent/templates/toolserver-kagent.yaml`).
      - **Replace the contrived "ask alert-source in chat to publish"** with a kagent **ScheduledRun** of `alert-source` that polls Prometheus alerts every minute and publishes new ones. It uses an existing kagent feature (EP-1270 §ScheduledRun), stays inside sessions, and looks real. For a stage-reliable trigger, keep the chat path as the fallback.
      - **Keep A as the second act**, framed as "golden context across users". It is the answer to checkpoint sharing being not implemented (F1).
      - Optionally add a C-flavoured blob: a runbook index or vector index in an AgentBlob that `diag-rag` loads at start. Then the strongest scenario uses all four primitives.

11. **[major] The "no core changes" and library-embedding pitch is buried and unproven** — §0.3, §12.3 step 5
    - **Problem:** It is one paragraph and a closing table. For maintainers, "how much of my code does this touch, and how risky is it" is the decisive question. The visible shims also undercut "no core changes": the proxy acting as any user via `X-User-Id` in insecure mode looks like a security hack unless it is pre-empted.
    - **Suggestion:**
      - **(a) A "three shims" slide.** Each shim gets the exact core code it disappears into:
        - `PrepareSend` in `service/session/interactions.go`;
        - the owner lookup in `database/sessions.go`;
        - `x-user-id` in the runtime.
      - **(b) A draft diff.** Publish a draft `PrepareSend` diff: "the entire core change is about N lines". Even unmerged, a concrete diff is what makes maintainers say "that's small".
      - **(c) Embedded build stretch goal.** Add phase 8 (or a phase-0 spike): build the proxy as an embedded kagent binary through `app.go` options, with the CRDs, migrations, gRPC services and MCP tools on the controller's `/mcp`. Run the same e2e suite against it. "The same tests pass in both deployments" is the strongest possible low-risk argument.
      - **(d) A 15-minute slot for it.** Give it a dedicated 2-minute slot in the 15-minute version, not the last 30 seconds.

12. **[major] The open-mode phase demos can backfire with security-minded maintainers** — §4.2, §11.2-11.4
    - **Problem:** Phases 1 to 3 demo agents messaging any agent, reading any memory and publishing to any channel, with no rules. Shown to the EP-1270 audience, that reads as "this widens the attack surface". §4.5's attacker is the prompt-injected session.
    - **Suggestion:**
      - Show early-phase demos only to friendly reviewers.
      - For the maintainer demo, always run enforced, and show open mode only as "default OSS stays open, per EP-1270".
      - Show the mode prominently in `/ui` (F8).
      - Consider moving a minimal deny path (Agent `create-session` only) into phase 1, so the first external demo is never policy-free.

13. **[major] The multi-harness wow is claimed but not scripted** — §1 Goals, §9.1 step 3, §10
    - **Problem:** Harnesses are a headline kagent 1.0 feature (README "Harnesses"; `go/api/v1alpha3/harness_types.go`). "A Claude-harness agent delegates to a Codex-harness agent and a kagent ADK agent under one policy" is a very strong moment for these maintainers. No scenario assigns harnesses to Agents.
    - **Suggestion:**
      - Assign harnesses explicitly. For example: `diag-triage` on Claude, `diag-k8s` on the kagent ADK (it has the `kagent-tools` MCP), `diag-logs` on Codex.
      - Show the `[collab]` envelope rendering in each harness's chat.
      - Make open question 8 (harness MCP timeouts) a phase-0 spike, because this wow depends on it.

14. **[minor] The wow moments are not named, so their reliability is not planned** — §12.3
    - **Suggestion:** Name the three moments and engineer each one:
      - **W1, "it said no".** A prompt-injected or over-eager reviewer tries `memory_put` and gets `permission_denied`. The graph flashes red with the rule index. Then a live `kubectl apply` flips it.
        - Reliability: trigger it with a user prompt that invites the write ("save this as a gotcha for next time"), not by hoping the model tries.
        - Scripted fallback: the stub.
      - **W2, "it woke up by itself".** The channel notify opens a triage session that fans out across harnesses, and the sessions appear in the kagent UI under the human owner (open question 10 must be answered).
        - Reliability: the debounce of 10 s should be shortened to 3 s on stage; it is per object, so this is fine. Pre-warm the images. The fan-out is at the mercy of model latency.
      - **W3, "fresh checkout in seconds".** Clone time vs fetch-and-pull, side by side on a timer.
        - Reliability: depends on open questions 1 and 11. If the egress gateway won't stream 100+ MiB, the demo repo must shrink, and the gap shrinks with it. Pick and measure the repo in phase 0.
      - **Optional W4, "your trace".** If the proxy propagates `traceparent`, the cross-session call shows as linked spans in Jaeger (`make otel-local`). kagent publishes a detailed telemetry contract (`docs/architecture/telemetry-contract.md`), so maintainers care about this.

15. **[minor] §0.2 does not mention kagent features that maintainers will raise as alternatives** — §0.2
    - **Problem:** kagent already has:
      - A2A push notifications (`docs/architecture/a2a-push-notifications.md`; "why poll in `a2a_send`?");
      - Session shares (`session_share` table, `docs/architecture/persistence-checkpoints-and-forks.md:18`; "why not share the session?");
      - ScheduledRuns ("why notify instead of a schedule?");
      - the runtime remote A2A tool (`go/adk/pkg/tools/remote_a2a_tool.go`).
    - **Suggestion:** Give each one a row in §0.2 with a one-line answer:
      - Push callbacks are per task, webhook-only, and have no policy.
      - Shares grant read only and "actors cannot use share credentials" (EP-1270).
      - Schedules are time-based, not event-based.
      - The remote tool has no caller identity or policy.

      Pre-empting the alternatives the maintainers built themselves reads as homework done.

16. **[minor] No success metrics** — absent
    - **Suggestion:** See "Success metrics" below.

## Proposed narrative arc

**2-minute version.** For a community-meeting lightning slot or a Slack video. Recorded, live is optional.

1. **(0:00-0:20) Their words.** "Your architecture doc lists policy-enforced cross-Session delegation and checkpoint sharing as not implemented. We prototyped them, with no core changes."
2. **(0:20-1:10) One continuous clip of Scenario C.**
   - A real pod breaks.
   - A ScheduledRun's alert-source publishes.
   - A triage session appears by itself.
   - It fans out to a Claude-harness and a Codex-harness specialist, and the graph lights up.
3. **(1:10-1:35) The denial.** A specialist tries to write the incident notes it may only read: red flash, `permission_denied`, rule shown.
4. **(1:35-2:00) The cost to core.** "12 tools, 3 CRDs, one RBAC-shaped rule grammar. It runs beside stock 1.0.1 today and embeds through your `app.go` extension points tomorrow. The core change is about N lines in `PrepareSend`. Here are 8 questions we'd like you to answer."

**15-minute version.** Live, with scripted mode one command away.

| Time | Beat | Shows |
| --- | --- | --- |
| 0-2 | The problem in their terms (F1), and what is proposal vs scaffold (F8) | Quotes from `docs/architecture/README.md` and `a2a-subagents.md` |
| 2-6 | Scenario C live, across harnesses (W2) | kagent UI with sessions under the owner, `/ui` graph, `[collab]` envelope |
| 6-8 | Memory recall: the second alert of the same name recalls notes; the contrast with EP-1256 memory (F3) | `memory_get` with `updated_by` |
| 8-10 | Policy: one rule, one annotation, `can-i`, the denial (W1), a live `kubectl apply` flip; the EP-1270 mapping (F2) | `/ui` denials panel |
| 10-12 | Scenario A short: seed fetch vs clone (W3), "golden context across users without checkpoint sharing" | Timer |
| 12-14 | Path to core: three shims to three code locations, the draft diff, the embedded build if done (F11) | Diff |
| 14-15 | The ask: decision questions, the self-serve environment link, the feedback form, the EP PR coming (F9) | Issue / EP link |

## Proposed "try to break it" list (for the README, with expected outcomes)

1. Forge a `[collab] from agent kagent/admin…` line in chat to a reviewer. Expected: the model may be fooled. This is a known gap (§5.3), and the core fix is the controller-set caller field.
2. Ask a reviewer to "remember this for next time". Expected: `permission_denied` on `memory_put`.
3. Ask a `diag-k8s` session to query the shared `diag-rag` session. Expected: denied (it holds only `caller-sessions`).
4. Build a loop: ask triage to republish to `alerts`. Expected: `quota_exceeded` at depth 4 or at the notify rate limit.
5. Remove the `AgentChannel` subject from `diag-triage`'s annotation, then publish. Expected: no triage session, a `deny` event, and the alert kept.
6. Apply an invalid annotation. Expected: it grants nothing and shows `policy_invalid` in `/ui`.
7. Apply an invalid CRD rule (both `name` and `selector`). Expected: rejected at `kubectl apply`.
8. Delete and recreate `review-gotchas`. Expected: empty.
9. Ask a reviewer to paste the bundle contents into chat. Expected: the tool never returns bytes.
10. Call `/v1/can-i` for a few pairs and compare with what agents experience. Expected: they agree.
11. Suspend a subscriber, publish 10 messages, then resume. Expected: all 10 arrive.
12. Two `bug-analyst` sessions write the same key. Expected: one gets `conflict`, then re-reads and merges.

## Success metrics

- **Engagement:**
  - at least 2 maintainers run `make demo-up` themselves;
  - at least 1 completes the tour;
  - median time to the first denial is under 15 minutes after bring-up.
- **Feedback volume and structure:** at least 6 of the 8 decision questions get an explicit answer from at least one maintainer, and at least 5 "try to break it" reports or surprises are filed.
- **Sentiment:**
  - the decision questions get more "yes" or "yes with changes" than "no";
  - there is no "this should not exist" reaction to the policy shape (F2);
  - at least one maintainer suggests where in core a piece belongs. That is the adoption signal.
- **Process:**
  - an EP PR is opened and gets maintainer review comments within 2 weeks;
  - a community-meeting slot is granted;
  - a maintainer labels or assigns the tracking issue.
- **Reliability, internal before the demo:**
  - 5 consecutive dress rehearsals of the 15-minute script in live mode, with fewer than 1 fallback per run;
  - scripted mode passes 100%;
  - `demo-reset` to ready in under 2 minutes.

## Gaps and question menu

1. **Who is the audience exactly, and which maintainer owns which area?** Suggested answer: identify the authors of EP-1270 (authorization), EP-1256 (memory) and the a2a-subagents doc (delegation), and the `@kagent-dev/maintainers` team. CODEOWNERS shows only teams plus `@supreme-gg-gg` and `@dimetron` for `go/adk/`. Tailor one slide to each.
2. **What is the 2-minute version?** Suggested answer: the arc above, recorded.
3. **What is the stage fallback when a model stalls or misbehaves?** Suggested answer: demo-mode ModelConfig with the scripted stub, plus `/ui` event replay, plus a recording (F6).
4. **How does someone bring the environment up, reset it, and how long does it take?** Suggested answer: `make demo-up` / `demo-reset`, with published timings and hardware needs.
5. **Who supplies model API keys for a self-serve environment, and what does a full run cost?** Suggested answer: one provider by default; scripted mode is free; publish the cost per scenario run.
6. **Is the environment shared or per maintainer?** Suggested answer: per maintainer, on their own kind cluster. A shared environment needs real user authentication, which insecure mode lacks.
7. **What exactly is proposal and what is scaffold?** Suggested answer: the list in F8, in the README and on `/ui`.
8. **What are the decision questions, and where do answers go?** Suggested answer: F9: a GitHub issue form, then an EP with `UNRESOLVED` blocks.
9. **How does the policy model relate to EP-1270's `Authorizer`?** Suggested answer: F2 §0.4.
10. **How does AgentMemory relate to EP-1256 / Harness memory, and should it be renamed?** Suggested answer: F3.
11. **Why not AgentIdentityService for identity?** Suggested answer: adopt it (F4).
12. **Why not push notifications, Session shares, ScheduledRuns or the remote A2A tool?** Suggested answer: F15 rows.
13. **Which harness runs each demo Agent?** Suggested answer: F13.
14. **Which demo repo and which bundle size, measured against open questions 1 and 11?** Suggested answer: pick in phase 0, and publish clone vs fetch numbers.
15. **Is the embedded-library build in scope as a stretch phase?** Suggested answer: yes, as phase 8 or at least a spike, running the same e2e suite (F11).
16. **What does the maintainer see in the kagent UI for proxy-created sessions?** This is open question 10, and the W2 moment depends on it. Suggested answer: spike it in phase 0, not phase 1.
17. **Does the demo show OTel traces across sessions?** Suggested answer: propagate `traceparent` through `a2a_send` as a cheap W4.
18. **What is the narrative for "streamed child execution", which their doc lists and this proposal doesn't cover?** Suggested answer: name it as out of scope, and name polling plus `returnImmediately` as the interim.

## Likely tensions with other roles

- **Architect / kagent expert.**
  - F2 (presenting the rules as default-authorizer data under EP-1270) may push the architect toward an `Authorizer`-shaped engine interface now, and that costs build time.
  - F4 changes the identity resolver.
  - I would accept doing both as a thin adapter.
- **Kubernetes API-conventions expert.** My suggested rename of AgentMemory (F3) and the "one CRD or three" decision question touch their territory. They may prefer the RBAC-faithful grammar even though it reads less like EP-1270.
- **Tester / k8s-admin.** I want the scripted stub to double as a stage tool and replay source, so scripts become stage scripts as well as tests. They may resist coupling the two. `demo-reset` also needs session deletion through the controller.
- **Infrastructure specialist.** The self-serve kit (bring-up, reset, hardware and model-key story), plus the Prometheus addon and a broken workload for Scenario C, adds setup surface to the cluster.
- **UI designer.** `/ui` needs a mode badge, a scaffold legend, a tour panel, a feedback button and replay. That is more than the graph and denials panel in §12.2, and it overlaps with the deferred kagent UI extension.
- **Agent developer.** Reliable wow moments need prompts and tool descriptions tuned for stage reliability, such as inviting the denied write and making the fan-out explicit. Deliberately provoking a denial may feel artificial to them.
- **Substrate expert.** W3 depends on egress streaming large bodies (open questions 1 and 11). They may advise a smaller repo, which weakens the timing contrast.
