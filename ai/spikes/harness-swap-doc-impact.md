# Harness swap: what the docs would change if every demo agent used the kagent harness

**Applied** by bead `kc-5yj.14` (2026-11-30): the docs now describe the kagent harness, with Harness `kagent-default` used directly (no `collab-kagent`). The phase-0 re-run is in [README.md](README.md#phase-0-checks-re-run-on-the-switched-config-bead-kc-5yj14-2026-11-30).

Bead `kc-1jk.38`. This is an impact analysis only: it edits no other doc. The question is what would change if every demo Agent used the **kagent harness** (Harness `kagent-default`, the Go ADK runtime, image `golang-adk`) instead of the Claude harness (`claude-default`, our Harness `collab-claude`).

Sources:
- kagent v1.0.1 at `/tmp/ref/kagent`. Paths below are relative to it.
- Three checks run for this note on 2026-11-29 on cluster `kagent-collab-dev`:
  - **Image check.** A shell in the deployed `ghcr.io/kagent-dev/kagent/golang-adk@sha256:d3b1151d…` (the `workloadImage` of the spike Agent `adk-stream`).
  - **Trace check.** A Tempo read of an existing kagent-harness trace, service `adk-a`, trace `9cf92f35…`, for a one-line Haiku answer.
  - **Image sizes.** `docker images`.
- The earlier spike row "kagent harness (`kagent-default`, Go ADK) with an Anthropic key, and `stream`" in [README.md](README.md).

Effort scale:
- **trivial**: a wording or name change.
- **small**: a section rewrite, a manifest change or a new test case.
- **medium**: needs a new spike or measurement, or an owner decision on behaviour.

## Summary of verified differences

| Topic | Claude harness (today's docs) | kagent harness (verified) |
| --- | --- | --- |
| Reasoning | `MAX_THINKING_TOKENS=1024` env on the Harness; 53 reasoning tokens measured | No thinking knob at all on the ADK Anthropic path. `buildAnthropicParams` sets model, messages, `max_tokens`, system, temperature, top_p, top_k, output format, tools and cache breakpoints, never `thinking` (`go/adk/pkg/models/anthropic_adk.go:60-112`). The ModelConfig `anthropic` block has `baseUrl`, `maxTokens`, `temperature`, `topP`, `topK`, `promptCaching`, `cacheTTL` only (`go/api/v1alpha3/modelconfig_types.go:129-191`). The trace check shows `gen_ai.usage.reasoning.output_tokens` = **0**. "Low reasoning" becomes "no extended thinking", with no way to turn it up without a kagent change. |
| Shell tool | Claude Code's `Bash`, under `--dangerously-skip-permissions` | ADK built-in `bash` (`bash -c`, cwd `/data/workspace`, default timeout 60 s, `timeout_seconds` up to 600, output capped at 64 KiB), plus `read_file`, `write_file`, `edit_file`, `list_files`, `grep_file` and `ask_user` (`go/adk/pkg/tools/builtin.go`, `command.go:97-104`, `ask_user.go`; wired in `go/adk/pkg/agent/agent.go:77-80,229-246`). There are no approval prompts. The only switches are cluster-wide, under `config.runtimeDefaults.builtinTools` (`disableBash`, `disableFileSearch`, `disableAskUser`, `bashVenvPath`; `helm/kagent/values.yaml:214-219`). No per-Agent or per-Harness override exists (`docs/architecture/human-in-the-loop.md` §"Configuring built-in questions"). |
| Image | `claude-harness`, `alpine:3.22`, about 500 MB | `golang-adk`, built from `go/Dockerfile` (`Makefile:358-362`): `alpine:3.24` plus `bash ca-certificates git`, user 65532, about 238 MB. **Image check:** Alpine 3.24.4, BusyBox v1.37.0; `bash`, `git`, `wget`, `tar`, `gzip`, `base64` and `sha256sum` are present; `curl`, `python3`, `node` and `kubectl` are missing. busybox `wget` offers only `--post-data` and `--post-file` (no PUT). |
| Reply shape | 1 artifact of many small text parts (37 for three sentences), whatever `stream` is set to | 1 artifact of 1 part for a text-only turn, with `stream` true or false (earlier spike). The executor uses `adka2a.OutputArtifactPerEvent` (`go/adk/pkg/a2a/executor.go:120`), and kagent's part contract has `function_call` and `function_response` DataParts (`go/adk/pkg/a2a/consts.go:12`, `converter.go:74-102`). So **a turn with tool calls probably gives several artifacts, some of them DataParts carrying tool arguments and results. Not yet measured.** |
| MCP tool allowlist | **Not honoured.** The Claude compiler exposes the whole server whenever it can't verify the selection. With `actorJwt` it never can, because discovery needs a running actor (`go/core/internal/translator/claude/mcp.go:89-110`, warning "exposing the whole server"). | **Honoured at run time.** `tools[]` from the binding is passed as the toolset filter (`adkconfig/mcp.go:13-50`), and `tools/list` results are filtered in `go/adk/pkg/mcp/discovery.go:116-158`. No compile warning is emitted. |
| Actor JWT on MCP | The gateway injects it (spike: measured) | Same mechanism: `MCPActorJWTHeaders` puts `Authorization: Bearer kagent-credential-injected` on the server's headers (`adkconfig/mcp.go:15-17`, `translator/credentials.go:22-36`), and the harness-independent `CompileCredentials` binds the origin to the actor-JWT credential (`translator/credentials.go:126-139`). The MCP origin joins the egress list in `adkconfig/builder.go` `agentConfigDestinations`. Not yet measured on this harness. |
| Spans | kagent wrapper `invoke_agent <agent>`, `chat <model>`, `execute_tool <tool>`, plus Claude Code's `claude_code.interaction` and `claude_code.llm_request` (service `claude-code`) | **Trace check** (service = Agent name, resource `kagent.runtime=adk-go`):<br>- `a2a.request`, scope `go/adk/pkg/a2a/server`, with `gen_ai.agent.id`, `gen_ai.agent.name` (hyphenated), `a2a.task.id`, `a2a.task.state`, `kagent.invocation.segment` and `user.id`;<br>- its child, the ADK's `invoke_agent adk_a` (scope `gcp.vertex.agent`; **hyphens become underscores**);<br>- below that, `generate_content claude-haiku-4-5` with usage, and the Anthropic SDK's `anthropic.messages.create` (`gen_ai.operation.name=chat`, same usage again);<br>- tool spans `execute_tool <tool>`.<br>No `claude_code.*`. This matches `docs/architecture/telemetry.md` §"Who emits what", row Go ADK. |
| Tokens per trivial turn | about 21.7k input (mostly Claude Code's cached system prompt), 59 output | **Trace check:** 1,869 input, 34 output, 0 cache. That is about 11 times fewer input tokens. |
| Built-in questions (HITL) | Not offered by our setup | `ask_user` is **on by default** in the Go ADK. Calling it parks the task in `input-required` (`docs/architecture/human-in-the-loop.md`). Our watcher already treats `input-required` as ended (`a2a.md`), so the "reply" would be a question nobody answers. Set `disableAskUser: true`. |

## Every doc statement that depends on the Claude harness

### `ai/owner-decisions.md` (owner-only edits)

| # | Section | Current statement | Under the kagent harness | Effort |
| --- | --- | --- | --- | --- |
| 1 | Identity and platform facts, "Harness and model" | "Every demo agent uses the **Claude harness, Haiku, low reasoning**, through a ModelConfig … No ADK or Codex harness agents." | Becomes "kagent harness (`kagent-default`), Haiku, no extended thinking, through a ModelConfig; no Claude or Codex harness agents". "Low reasoning" can't be a budget: the ADK Anthropic path has no thinking option (summary table). This is the owner's call. | trivial |
| 2 | Objects, "harness image has no PUT-capable client" and "downloads with a client in its harness image" | busybox only; base64 because `--post-file` stops at the first NUL | **Still true.** `golang-adk` has the same BusyBox 1.37.0 `wget` (image check). No change, except to name the image if it is cited. | trivial |
| 3 | §0 core changes | No Claude-driver bullet here (it is only in `spec.md` §6) | No change. | none |

### `ai/glossary.md`

| # | Section | Current statement | Under the kagent harness | Effort |
| --- | --- | --- | --- | --- |
| 4 | Demo cluster objects, row "ModelConfig `collab-haiku`, Harness `collab-claude`" | "Haiku, Claude harness, low reasoning (`MAX_THINKING_TOKENS=1024` on the Harness)" | Either drop `collab-claude` and reference kagent's own Harness `kagent-default` (no env is needed any more), or add `collab-kagent` (`kagent: {}`). Drop `MAX_THINKING_TOKENS`. Add `stream: false` on `collab-haiku` (kagent #3328: streamed Go-runtime turns write the whole task per chunk; the trace check shows 17 `UpdateTask` calls for one line, and the reply is 1 part either way). | trivial |
| 5 | (new names) | none | Add, before use, the names the docs would start relying on:<br>- the ADK built-in tools `bash`, `read_file`, `write_file`, `edit_file`, `list_files`, `grep_file` and `ask_user`;<br>- the config key `config.runtimeDefaults.builtinTools.disableAskUser` (and `disableFileSearch` if used);<br>- the kagent span names `a2a.request` and `generate_content <model>`. | trivial |
| 6 | "claim check" | "ready-to-run busybox `command`" | Still true (image check). | none |

### `ai/spec.md`

| # | Section | Current statement | Under the kagent harness | Effort |
| --- | --- | --- | --- | --- |
| 7 | §2.5 The tools an agent sees | Lists only the collab tools | The agent also sees the ADK built-ins (`bash`, `read_file`, `write_file`, `edit_file`, `list_files`, `grep_file`, and `ask_user` unless disabled). One sentence. Under Claude it saw Claude Code's own tool set, which the doc also didn't mention. | trivial |
| 8 | §3.6 Claim-check objects | "busybox `wget` in its harness image … the harness image has no client that can PUT" | Still true for `golang-adk`. | none |
| 9 | §4 scenarios intro | "All demo agents use the Claude harness with Haiku at low reasoning, set through a ModelConfig and the Harness" | "the kagent harness with Haiku (no extended thinking), set through the ModelConfig". The Harness no longer carries anything. | trivial |
| 10 | §6 What changes in kagent core, bullet 5 | "A non-streaming mode … or coalescing text deltas into one part at turn end, **in the Claude harness driver** … a reply arrives as dozens of parts" | **Drop it.** The kagent harness gives 1 part with `stream` true or false. If kept, mark it "Claude harness only", with kagent #3759 as the reference. A replacement candidate is "a per-Agent switch for the ADK built-in tools (`ask_user`, `bash`)": today they are cluster-wide only. | trivial |
| 11 | §9 Known limitations | "Claude harness with Haiku only. ADK and Codex harnesses are not exercised." | "kagent harness (Go ADK) with Haiku only. Claude and Codex harnesses are not exercised." | trivial |

### `ai/architecture/README.md`

| # | Section | Current statement | Under the kagent harness | Effort |
| --- | --- | --- | --- | --- |
| 12 | Component diagram | box "(Claude harness, Haiku)" | "(kagent harness, Haiku)" | trivial |
| 13 | Request flows, step 6 (claim check), and the `POST /v1/claims/{token}` row | busybox `command`, base64 body | Still true. | none |

### `ai/architecture/agents-and-harness.md`

| # | Section | Current statement | Under the kagent harness | Effort |
| --- | --- | --- | --- | --- |
| 14 | kagent shapes used, `ModelConfig` row | `provider`, `model`, `apiKeySecret`, `apiKeySecretKey` | Add `stream` (set `false`). Optionally add `anthropic.maxTokens`. `promptCaching` would do nothing: our prompts are under Haiku's minimum cacheable prefix (`modelconfig_types.go:150-169`). | trivial |
| 15 | "Claude harness facts that shape the design" (4 bullets) | The Claude compiler accepts only `baseUrl`; `--dangerously-skip-permissions` gives Bash; image `alpine:3.22` with busybox; `OwnsEnvironment` | Replace with kagent-harness facts:<br>(a) ModelConfig Anthropic options are honoured, but none sets thinking (`anthropic_adk.go:60-112`).<br>(b) The built-in tools and their cluster-wide switches (`builtin.go`, `agent.go:77-80,229-246`, `values.yaml:214-219`).<br>(c) The image is `golang-adk`, `alpine:3.24` (`go/Dockerfile`), user 65532, with the verified binary list.<br>(d) Harness `env` passes straight through (`adkconfig/builder.go` `HarnessEnvironment`); there is no reserved list to check. | small |
| 16 | Shared objects YAML, `Harness collab-claude` | `claude: {}` + `env: MAX_THINKING_TOKENS=1024` | Delete it and point the Agents at `kagent-default` (installed by `kagent install`, spike-confirmed), or keep our own as `kagent: {}` with the same `substrate` block and no env. Add `stream: false` to `collab-haiku`. | small |
| 17 | "Model and reasoning" bullet | "Reasoning lives in the Harness as `MAX_THINKING_TOKENS=1024` … a phase-0 spike confirms Claude Code honours it" | "The ModelConfig carries model and key; the ADK Anthropic path sends no `thinking`, so reasoning is off (measured: 0 reasoning tokens)." | trivial |
| 18 | "No custom harness image" bullet | "busybox … in the stock Claude image (measured: no curl, python or node)" | Same conclusion for `golang-adk` (image check: no curl, python or node; busybox `base64` present). Keep `workload.image` unset. | trivial |
| 19 | "`harnesses.enabled` … would also render a `claude-default` Harness; we use our own so the env var does not touch other agents" | Reason for our own Harness | That reason goes away: with no env var, `kagent-default` can be used as is. | trivial |
| 20 | "The RemoteMCPServer origin is added to every agent's egress automatically … (kagent translator `claude/mcp.go`)" | Cites the Claude translator | The behaviour is the same; cite `adkconfig/builder.go` `agentConfigDestinations` and `adkconfig/mcp.go:15-17` (`MCPActorJWTHeaders`). | trivial |
| 21 | Common Agent skeleton | `harnessRef: {name: collab-claude}` | `harnessRef: {name: kagent-default}` | trivial |
| 22 | "The `tools` list limits what the model sees. It is a usability filter, not a security boundary" | Assumes the filter works | **Becomes true** (`go/adk/pkg/mcp/discovery.go:116-158`). Under the Claude harness it is **false today**: `claude/mcp.go:89-110` exposes the whole `collab` server, because `actorJwt` stops discovery. This is a latent doc bug in the current design. | trivial |
| 23 | "`collab_list` and `a2a_send` are left out to keep Haiku's tool menu small", and the policy-probe tool lists | Menu-size rationale | The menu is the listed collab tools plus 7 ADK built-ins, or 6 with `disableAskUser` and 4 with `disableFileSearch` as well. `disableBash` is not an option, because claim checks need `bash`. The probe lists now matter, because the filter is real. | small |
| 24 | Lines every prompt includes | 4 lines | Unchanged if `disableAskUser` is set. Otherwise add "Never call `ask_user`; nobody answers". The "Do not explain your tool calls" line matters a bit more: with one artifact per event, any text before a tool call becomes its own reply part (row 29). | trivial |
| 25 | pr-reviewer step 4: "check `test -f …` in Bash"; specialist step 4: "Write the investigation to … in Bash" | Claude Code's tool name `Bash` | Name the ADK tools: "with the `bash` tool". The specialist can use `write_file`, which needs no quoting and is easier for Haiku. The `command` is still run "exactly as given" with `bash`. | trivial |
| 26 | Tests: "Each Agent reaches `Ready=True` … and no warnings about the tool filter" | Expected no warning | Under the kagent harness the ADK compiler emits no tool-selection warning, so this passes. Under Claude it would **fail** today (row 22). | trivial |
| 27 | Tests: "`Harness collab-claude` produces a session whose environment has `MAX_THINKING_TOKENS=1024`" | env check | Replace with: (a) `generate_content` spans report `gen_ai.usage.reasoning.output_tokens` = 0; (b) the model's tool list has no `ask_user`, which can be checked through `tools` on the `generate_content` request or a probe prompt. | small |
| 28 | Tests: "A session of `pr-reviewer` and of a specialist can run `wget`, `tar` and `sha256sum` … and write under `/data/workspace`" | busybox present | Still holds (image check; `/data` is owned by 65532 in `go/Dockerfile`). Run it through the `bash` tool. | trivial |

### `ai/architecture/a2a.md`

| # | Section | Current statement | Under the kagent harness | Effort |
| --- | --- | --- | --- | --- |
| 29 | Platform facts, `GetTask` row | "On a completed Claude-harness task `status.message` is empty, and the answer is in `artifacts[].parts[].text`, split into many small parts" | Text-only turn: 1 artifact, 1 part (measured). Turn with tool calls: probably **one artifact per ADK event**, including `function_call` and `function_response` DataParts (`executor.go:120`, `consts.go:12`). If so, a reply forwarded verbatim would carry tool arguments and results, such as presigned claim-check URLs and KV values, to the caller and into the visualizer. **Needs a spike** (one `object_fetch` turn, then dump `GetTask`), then an owner decision: forward DataParts verbatim, which is what the rule says today, or forward text parts only. | medium |
| 30 | Platform facts, "Replies arrive as many parts, and this can't be turned off" | Claude driver `--include-partial-messages`; 37 parts | Delete it, or move it to a "Claude harness only" note. Replace it with the ADK artifact-per-event fact from row 29. | trivial |
| 31 | Platform facts, "The task has ended when it is terminal … or `input-required` / `auth-required`" | Harness-independent | Still true. With `ask_user` on by default, though, a Haiku turn can end `input-required`, and the proxy would deliver the question as the reply. Requires `disableAskUser: true` (row 54). | small |
| 32 | How replies work, rule 1 | "A reply of 37 parts is delivered as 38 parts" | Use a neutral example ("N parts → N+1"). The rule itself is harness-agnostic. | trivial |
| 33 | Trace propagation: "The controller's `otelhttp` handler continues the trace into `invoke_agent`" | Claude wrapper span | "… into the runtime's `a2a.request`, parent of the ADK's `invoke_agent <agent_with_underscores>`" (trace check). | trivial |
| 34 | Contract test: "the answer split across several `artifacts[].parts[].text` parts, as the Claude harness does" | Fake mimics Claude | Keep the multi-part case, because the verbatim rule must hold for any shape. Add a single-part case and a multi-artifact case with DataParts in the ADK shape. | small |

### `ai/architecture/object-store.md`

| # | Section | Current statement | Under the kagent harness | Effort |
| --- | --- | --- | --- | --- |
| 35 | Platform facts, image row | "The Claude harness image is `alpine:3.22` plus `bash ca-certificates git` … (`kagent/go/harness/claude/Dockerfile`)" | "`golang-adk` is `alpine:3.24` plus `bash ca-certificates git` (`kagent/go/Dockerfile`), user 65532; verified: busybox 1.37.0 `wget`, `tar`, `gzip`, `base64`, `sha256sum`; no curl." | trivial |
| 36 | `object_upload`: "Measured in phase 0: the Claude harness image has busybox `wget` …" and the base64 rationale | Claude image measured | The same busybox `wget` is in `golang-adk`, so the NUL truncation and the base64 workaround still apply. Reword the source; re-run the in-session upload spike on the kagent harness to confirm through egress. | small |
| 37 | The download and upload `command` lines, `/tmp` discarded at quiesce | busybox shell lines | They work unchanged, run through the ADK `bash` tool (`bash -c`). New limits:<br>- a **60 s default timeout** per call (up to 600 s via `timeout_seconds`, which the model must set);<br>- a **64 KiB output cap** (`builtin.go` `bashDescription`).<br>A large object at `limits.objects.maxBytes` must download and expand within 60 s, or the prompt tells the agent to pass `timeout_seconds`. | small |
| 38 | Contract tests: the command "run in an `alpine:3.22` container (busybox only)", twice | Matches the Claude image | Use `alpine:3.24` to match `golang-adk`. | trivial |

### `ai/architecture/mcp-layer.md`

| # | Section | Current statement | Under the kagent harness | Effort |
| --- | --- | --- | --- | --- |
| 39 | Purpose: "Bound each call's time so it returns inside the harness's MCP timeout" | Claude Code's MCP timeout | The ADK uses the RemoteMCPServer's `timeout` (30 s) as the client timeout (`adkconfig/mcp.go:36-38`). Say so. | trivial |
| 40 | "the harness may start a new MCP client after each cold boot" | Stateless rationale | Still true. The ADK client is the go-sdk streamable HTTP client and works with a stateless server. | none |

### `ai/architecture/observability.md`

| # | Section | Current statement | Under the kagent harness | Effort |
| --- | --- | --- | --- | --- |
| 41 | Pipeline diagram | "agent runtimes (Substrate actors, Claude harness)" | "(Substrate actors, kagent harness)" | trivial |
| 42 | kagent export config: "What kagent then emits for a Claude harness turn" | SERVER span → `invoke_agent <agent>` (kagent wrapper, with `gen_ai.agent.id`, `a2a.task.*`, `kagent.invocation.segment`) → `chat`, `execute_tool`; plus the native Claude Code spans | Rewrite from the trace check:<br>- SERVER span, then `a2a.request`, which now holds `gen_ai.agent.id`, `a2a.task.*` and `kagent.invocation.segment`;<br>- below it, the ADK `invoke_agent <name_with_underscores>`, then `generate_content <model>`, then `anthropic.messages.create`, plus `execute_tool <tool>`;<br>- no second service.<br>Note `telemetry.md`: the Go ADK writes `gcp.vertex.agent.tool_call_args` and `tool_response` whatever the capture setting (google/adk-go#1634). Tool arguments and results (claim URLs, KV values) would then reach Tempo unless the collector drops them, so add kagent's `transform/genai_content` processor, or an equivalent, to `collab-collector`. | small |
| 43 | Measured paragraph (trace continuity; 21,695 input, 53 reasoning tokens) and the "MAX_THINKING_TOKENS" conclusion | Claude numbers | Re-run the trace-continuity spike on the kagent harness. One data point already exists: 1,869 input, 34 output, 0 reasoning. | small |
| 44 | Cost hint: "about 22k input tokens, mostly the cached Claude Code system prompt" | Claude cost | About 1.9k input tokens per trivial turn (trace check), with no large system prompt. | trivial |
| 45 | "Step 5's fallback makes trace continuity independent of whether the Claude Code native process sends `traceparent` on MCP calls" | Claude uncertainty | The ADK MCP client is `otelhttp`-wrapped (`go/adk/pkg/mcp/registry.go`), so `parent_source=header` is expected. Keep the fallback; S-OBS-2 records the result. | trivial |
| 46 | Resulting PR trace tree | `invoke_agent pr-reviewer (runtime)` → `chat claude-haiku-…` | `a2a.request` → `invoke_agent pr_reviewer` → `generate_content claude-haiku-…` (+ `anthropic.messages.create`) / `execute_tool object_fetch`. The same applies to the incident-trace line. | trivial |
| 47 | Phase-0 spike: "Use two Claude-harness test Agents"; S-OBS-1 "include `invoke_agent echo-a`"; S-OBS-3 "the `invoke_agent` span end" | Claude span names | "kagent-harness test Agents". S-OBS-1 expects `invoke_agent echo_a` (underscore, trace check). S-OBS-3 compares against the end of `a2a.request`, which spans the whole segment. | trivial |
| 48 | "A runtime's [env overrides] go in `Harness.spec.env`, within Substrate's 32-variable budget" | Harness env | Still true (`HarnessEnvironment`). | none |

### `ai/architecture/test-strategy.md`

| # | Section | Current statement | Under the kagent harness | Effort |
| --- | --- | --- | --- | --- |
| 49 | Tiers table, `e2e` row; E2E setup ("Every agent uses the Claude harness with Haiku at low reasoning"); Test agents ("two minimal Claude-harness Agents") | Claude | "kagent harness". `echo-a` and `echo-b` move to `kagent-default`. | trivial |
| 50 | Spend cap: "well under $2 on Haiku (an estimate)" | Based on Claude Code prompt size | Expect roughly 10 times less (row 44). Re-measure in phase 1 (A2A) as planned. | trivial |
| 51 | Making model-driven tests robust; one retry for model variance | Prompts tuned under Claude Code's system prompt | The harness is independent of the prompts, which aren't written yet. Haiku without Claude Code's system prompt behaves differently, though, so plan for prompt tuning in the first e2e run of each phase. No doc change beyond noting this. | small |
| 52 | Playwright: fixtures "recorded from real e2e runs"; `ui-e2e` checks the kagent UI sidebar | Harness-neutral wording | The sidebar check is unaffected. Recorded reply fixtures would have 1 part, plus DataParts if row 29 confirms them. The component tests join text parts, so they are unaffected. In the kagent UI, ADK sessions show tool-call cards. | trivial |

### `ai/deployment-spec.md`

| # | Section | Current statement | Under the kagent harness | Effort |
| --- | --- | --- | --- | --- |
| 53 | §1 names table, Harness row | "Harness `collab-claude` — Claude harness, low reasoning" | "Harness `kagent-default` (installed by `kagent install`) — kagent harness". | trivial |
| 54 | §2.3 `deploy/kind/kagent-values.yaml` | `config.runtimeDefaults` sets telemetry only | Add `builtinTools: {disableAskUser: true}` (optionally `disableFileSearch: true`) under `config.runtimeDefaults`. It must live in this values file, because §2.3 forbids bare `helm upgrade` (it resets the key). It is cluster-wide and also affects any other ADK agents on the cluster. | small |
| 55 | §2.9 Harness YAML and "Why low reasoning lives on the Harness" (3 bullets citing `claude/compiler.go` and `OwnsEnvironment`) | Claude | Delete the Harness and the three bullets, and add `stream: false` to `collab-haiku`. Replace them with one line: "No reasoning setting: the ADK Anthropic path sends no `thinking` (`anthropic_adk.go`)." | small |
| 56 | §2.9 "All use `harnessRef: {name: collab-claude}`" | Claude | `kagent-default` | trivial |
| 57 | §2.12 Capacity estimates and §3.3 sizing inputs | Per-session memory and CPU measured on the Claude harness (spike "Load": 0.15 GiB per active session, 5.1 cores peak at session start) | The method in §3.3 is harness-neutral and unchanged. The inputs must be **re-measured**: no Claude Code process runs, the image is about 238 MB instead of 500 MB (`docker images`), and the ADK opens a SQLite session store before readiness (`docs/architecture/runtime-and-lifecycle.md` §"Go ADK"). Expect lower numbers. Re-run the 10-session load spike on `kagent-default`. | medium |
| 58 | §3.3 "Disk … kind images (harness images are large)" | Claude image size | The image is smaller; keep 100 GiB. | trivial |
| 59 | §4 Phase-0 checks: "**Reasoning.** `MAX_THINKING_TOKENS` takes effect in the Claude harness with Haiku" | Claude check | Becomes "Built-ins: `ask_user` absent, and reasoning tokens 0 on `generate_content`." | trivial |
| 60 | §2.3 install list ("Harnesses `kagent-default`, `codex-default`, `claude-default`") | Informational | We now **depend on** `kagent-default` existing. `kagent install` renders it (spike). | trivial |
| 61 | §2.6, §2.7, §2.8 egress gotchas: FQDN only, `collab-rustfs` port 80 because egress strips the `Host` port, NetworkPolicy `collab-rustfs-ingress`, OTLP over HTTP FQDN | Measured on Claude sessions | Unchanged: these are Substrate sandbox and egress-gateway properties, not harness ones. The ADK compiler adds the OTLP and MCP origins to egress the same way (`kagent/compiler.go:70-73`, `agentConfigDestinations`). | none |

### `ai/spikes/README.md` (the spike record; rows to re-run, not to rewrite)

| # | Row | Under the kagent harness | Effort |
| --- | --- | --- | --- |
| 62 | "Tools in the Claude harness image" | Already redone for `golang-adk` (image check above). Add a row. | trivial |
| 63 | "Haiku turn on the Claude harness", "`MAX_THINKING_TOKENS` on the Harness reaches the runtime", "Why replies arrive fragmented", "Cost hint" | Historical, Claude-only. The kagent-harness equivalents are the existing `kagent-default` row plus this note's trace check. | trivial |
| 64 | "Actor JWT injection to a RemoteMCPServer" (first `/mcp` request at turn start) | Re-run with an Agent on `kagent-default` against the echo server. The mechanism is shared (`credentials.go:126-139`), but the ADK sends a placeholder bearer that the gateway must replace. | small |
| 65 | "Presigned RustFS GET from inside a session" and "Proxy-relayed upload … base64" | Re-run through the ADK `bash` tool. Same busybox, so it is expected to pass; check the 60 s tool timeout on the 300 KB case. | small |
| 66 | "Load: 10 concurrent Haiku sessions" and "Memory" | Re-run for the EC2 sizing inputs (row 57). | medium |
| 67 | Session cold start and quiesce: `CreateSession` 95 ms from the golden snapshot; turns of 4.6 s | Lifecycle is controller- and Substrate-owned (quiesce after every turn, golden snapshot), so the statements in `owner-decisions.md` "Session lifecycle" and `a2a.md` platform facts still hold. The numbers were measured on Claude: re-time `CreateSession` and a first turn on `kagent-default` with the load spike. A smaller image and no Claude Code start also reduce pressure on the hard-coded 30 s golden-image timeout (core-change bullet). | small |

## What gets easier

- **The tool allowlist works.** `tools[]` really limits what the model sees (`go/adk/pkg/mcp/discovery.go`). Under Claude it silently exposes the whole server (row 22). This makes the policy probes and the "small tool menu" rationale real.
- **One reply part** for text answers, with no core change needed, so the §6 Claude-driver bullet goes away.
- **Cost and latency.** About 1.9k instead of 21.7k input tokens per trivial turn. The image is half the size.
- **Writing files.** `write_file` and `read_file` save Haiku from shell quoting in the specialist report step.
- **Subagents.** ADK Shared subagents may have their own MCP tools and skills. The Claude compiler rejects both ("Claude local agent … cannot contain MCP or nested agent tools yet", "… skills or plugins yet", `translator/claude/compiler.go:152-156`). Not needed by the demo, but a richer option.
- **kagent-tools.** Binding the `kagent-tool-server` RemoteMCPServer with a short `tools` list works on ADK. On Claude the whole server (dozens of tools) is exposed, because Claude does not support partial selection (`claude/mcp.go` second warning).
- **Trace propagation into MCP** is likely by default (an `otelhttp` client).
- **Harness extras**, if ever wanted: `kagent.compaction` and `kagent.memory` on the Harness (`harness_types.go:25-101`).

## What gets harder

- **No reasoning budget.** Thinking can't be enabled at all on the ADK Anthropic path. This is fine for "low", but there is no knob if the owner wants some reasoning.
- **HITL by default.** `ask_user` is on unless the cluster-wide `disableAskUser` is set. Even then, MCP `requireApproval` would still pause; we don't use it.
- **Built-in tool switches are cluster-wide only.** There is no per-Agent way to hide `bash` or the file tools. `disableBash` would break claim checks.
- **Reply content.** Tool-call DataParts may appear in artifacts, which collides with the verbatim-forwarding rule (row 29). This is the one item that needs an owner decision.
- **Telemetry hygiene.** The Go ADK records tool arguments and results on spans whatever the capture setting, so the collector must drop them.
- **Span names change shape.** ADK agent names use underscores (`invoke_agent pr_reviewer`), and the task identity moves to `a2a.request`.
- **Shell limits.** The `bash` tool's 60 s default timeout and 64 KiB output cap.
- **Skills.** Neither image has Python, so Python skills need `bashVenvPath` or a custom image on either harness. This is no harder than on Claude.

## Counts

| Effort | Count | Rows |
| --- | --- | --- |
| trivial | 41 | 1, 2, 4, 5, 7, 9, 10, 11, 12, 14, 17, 18, 19, 20, 21, 22, 24, 25, 26, 28, 30, 32, 33, 35, 38, 39, 41, 44, 45, 46, 47, 49, 50, 52, 53, 56, 58, 59, 60, 62, 63 |
| small | 16 | 15, 16, 23, 27, 31, 34, 36, 37, 42, 43, 51, 54, 55, 64, 65, 67 |
| medium | 3 | 29 (tool-call DataParts in replies: a spike and an owner decision), 57 (EC2 sizing inputs), 66 (the load re-run behind 57) |
| none (checked, still holds) | 7 | 3, 6, 8, 13, 40, 48, 61 |

Total: 67 rows, of which 60 need a change.

## Measured after this analysis was written (lead, 2026-11-29)

- **Tool-call data parts in replies: measured, on BOTH harnesses.** On the kagent harness, a turn that ran one bash command ended with 3 artifacts: [text + data(tool call)], [data(tool result)], [text]. The Claude harness also returned two non-text (data) artifacts before its fragmented text artifact. Verbatim forwarding therefore carries tool calls and results (which can include claim URLs and KV values) whichever harness is used. This is an owner decision, not a harness-swap effect.
- **Actor-JWT injection on the kagent harness: measured, pass.** Same claims; aud `kagent-collab` + `kagent-agent-info`, 900 s.
- **Load on the kagent harness: measured.** 10 concurrent sessions all completed; node 5.84 → 6.26 GiB (+0.42 GiB, against +1.44 GiB on the Claude harness).
- **Latency: measured.** 1.6–1.8 s against 4.6–5.8 s for a new session plus a one-line answer.
