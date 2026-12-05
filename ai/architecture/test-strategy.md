# Test strategy

Owner: bead kc-5yj.12.7. This file defines the test tiers, the shared fakes and containers, how the per-phase e2e tests stay robust on a real model, Playwright, and how everything runs on the laptop. Each component file lists its own contract tests. This file says how they are built and run. Names follow the [glossary](../glossary.md).

**Out of scope** (owner-decisions §Testing): chaos tests, soaks, a stub LLM, tenant setup, and any tier beyond the five below. This is a controlled demo, so there are no tests for recovery after crashes, restarts or deleted sessions: if those happen, the demo breaks.

## Tiers

| Tier | What | Runs with | Command | Rough time |
| --- | --- | --- | --- | --- |
| `unit` | Pure logic, no I/O | `go test`; Vitest | `make test` | < 1 min |
| `contract` | One component behind its real interface, with its dependencies faked or in test containers. Covers happy paths, every error condition and edge cases. | `go test -tags contract`; Docker for test containers | `make test-contract` | < 5 min |
| `ui-component` | UI components and the built UI, with mocked backends | Vitest + RTL + MSW; Playwright (Chrome) with route mocks | `make ui-test` | < 3 min |
| `e2e` | Per-phase acceptance on the laptop kind cluster, with the real kagent harness and Haiku. Asserts outcomes. | `go test -tags e2e ./test/e2e/...` | `make e2e PHASE=n` | 5–20 min per phase |
| `ui-e2e` | Playwright on Chrome, driving the `/ui` demo buttons and checking the kagent UI, against the live cluster | Playwright | `make ui-e2e PHASE=n` | 5–15 min |

Test IDs are written `<tier>: <component>/<case>`, for example `contract: identity/expired-jwt` or `e2e: P3/incident-dependent-alert`. The component files use these IDs.

`make acceptance PHASE=n` runs `e2e` and then `ui-e2e` for **every phase ≤ n**, because phases are cumulative. A phase is done when `make test test-contract ui-test acceptance PHASE=n` is green.

## Unit tests

Go `unit` tests live next to the code, as table-driven tests, with a fake clock (`internal/clock`) wherever time matters. Main targets:
- policy: rule matching, name and selector subjects, open versus enforce ([policy.md](policy.md));
- annotation and CRD parsing and validation ([crds.md](crds.md));
- the actor-JWT verifier port, against kagent's own test vectors where they exist (`go/core/internal/substrate/actor_jwt_test.go`) ([identity.md](identity.md));
- queue ordering, retry timer and loop-guard counters ([a2a.md](a2a.md));
- envelope rendering, channel payload schema validation, KV key validation and revisions, presign request building;
- live-view reducers: proxy live event in, view-model delta out;
- the SSE ring.

UI `unit` tests (Vitest) cover the store reducer, selectors, graph layout and SSE id handling ([ui.md](ui.md) §Tests).

## Contract tests

### Shared fakes and containers

They live in `internal/testkit/`. Every component's contract tests use these and nothing ad hoc.

| Fake | What it is | Behaviour it can script | Used by |
| --- | --- | --- | --- |
| `fakecontroller` | An in-process server on one h2c listener, like `kagent-controller:8083`. gRPC `SessionService` (`CreateSession`, `GetSession`, `ListSessions{all_creators, agent}`) and `AgentIdentityService/ResolveAgentIdentity`, plus the A2A JSON-RPC HTTP endpoint `/agents/{ns}/{name}` (`SendMessage`, `GetTask`). | Busy rejection N times, then accept. Scripted task states with delays for `GetTask` (submitted, working, then completed, failed or input-required) and the final output the watcher reads. Non-busy refusals (for example `InvalidRequest`). `Unavailable`. Slow responses, including a `CreateSession` slower than `a2a.createTimeout`. Owner-auth checks in `trusted-proxy` mode (a bare `X-User-Id` is refused, as the real controller does). Its A2A endpoint answers `-32009 VERSION_NOT_SUPPORTED` unless the request carries `A2A-Version: 1.0`, as the real controller does; busy is `-32004` "resource conflict", reason `UNSUPPORTED_OPERATION`, returned at once; a completed task returns, like the kagent harness, an empty `status.message` and the answer in `artifacts[]`: a text reply is one artifact of one text part, and a turn with a tool call adds artifacts with `function_call` and `function_response` `data` parts (scripts can also put the parts in `status.message` only, as a failed task does). It records every request with its headers (`authorization`, `x-user-id`, `traceparent`, `a2a-version`) and the time. | identity, mcp-layer, a2a, channels, admin/demo actions, observability |
| `fakejwks` | A test issuer: OIDC discovery and JWKS over `httptest`, with a test-signed key, and a minting helper for actor JWTs with chosen `sub`, `aud`, `exp`, `nbf` and `kid`. | Key rotation, unknown `kid`, wrong `aud`, expired token, `alg` tricks, oversized tokens. | identity, mcp-layer, admin (actor-JWT rejection on `/ui/api`) |
| `envtest` | `sigs.k8s.io/controller-runtime/pkg/envtest` with our CRDs plus kagent's `Agent`, `ModelConfig` and `RemoteMCPServer` CRDs, copied from kagent v1.0.1 `helm/kagent-crds`. | Create, update and delete of Agents with annotations, Channels, KVStores and ObjectStores. Invalid specs. Label changes for selectors. | crds/reconciler, policy informers, agents-and-harness (manifests apply cleanly) |
| RustFS testcontainer | `testcontainers-go` running `rustfs/rustfs:1.0.3`, the same image and digest as Substrate's chart (`substrate/charts/substrate/values.yaml`), with default credentials, bucket `kagent-collab` created by the test. | Presigned GET within and after expiry and with a tampered signature, a missing object, a wrong bucket; the proxy decoding a base64 upload body and writing it into the bucket (PutObject) byte-identical to the original tarball, invalid base64, an over-size decoded body, and a claim token reused or expired. | object-store |
| otelcol testcontainer | `otel/opentelemetry-collector-contrib` at the same version as deployment, loaded with our collector config, and a fake OTLP sink. | Config validation, filelog parsing of recorded CRI lines. | observability |
| `spanrecorder` | `go.opentelemetry.io/otel/sdk/trace/tracetest` plus an in-memory log exporter. | Assert span names, parents, links, events and attributes, and log `event.name`s. | every component that emits telemetry |
| MCP client | The go-sdk MCP client over HTTP against the real `internal/mcp` handler. | Tool calls with chosen bearer tokens. | mcp-layer, kv, objects, channels, a2a |

Rules:
- Contract tests never call a real model, the internet or the kind cluster.
- Testcontainers need Docker, which the laptop host has. They are started once per package (`TestMain`) and reaped by Ryuk.
- Fakes are strict. An unscripted call fails the test, so every request a component makes is asserted.
- Each component file lists its contract cases. This file adds only the cross-cutting ones:
  - `contract: testkit/fakecontroller-fidelity`. The fakes' request and response shapes are generated from the same kagent v1.0.1 protos (`proto/kagent/api/v1/*.proto`) and a2a-go types the proxy uses, so a proto mismatch fails at compile time. A small `e2e: P0/fake-fidelity` test replays the same scripted calls against the real controller.
  - `contract: ui/types`. The Go view-model JSON parses with the UI's TS types ([ui.md](ui.md)).
  - `contract: telemetry/*` and `contract: liveview/*` ([observability.md](observability.md)).

## E2E acceptance tests on real Haiku

### Setup

- The cluster is the phase's laptop kind cluster `kagent-collab-p<n>`, built from scratch by `make demo-up demo-seed PHASE=<n>` ([deployment-spec.md](../deployment-spec.md)): `kind create cluster --name kagent-collab-p<n> --image "$(ai-sandbox-kind-image)" --config deploy/kind/kind-config.yaml` (kind 0.33.0, Kubernetes 1.37.0), `kagent install`, agentgateway with its tracing policy, otel-lgtm with collab-collector, the proxy, and from phase 5 (objects) the RustFS wiring and bucket. A new phase runs the earlier phases' e2e tests on its new cluster before building anything.
- The tests run from the host, in the pinned Go image (`hack/tool.sh --kube`: host networking, the cluster's own kubeconfig file read-only), against the demo port-forwards: proxy `:8090` and `kagent-edge` `:8088` (A2A as the owner). The controller's gRPC `:8083` is reached through an in-process client-go port-forward that closes with the test, and Tempo (`:3200`) and Loki (`:3100`) through the API server's service proxy to `otel-lgtm`, so no extra port-forward is left behind.
- The API key comes from `~/.secrets/claude-api-key`. The test binary never prints it.
- Every agent uses the kagent harness (Harness `kagent-default`) with Haiku, reasoning off, through the demo ModelConfig `collab-haiku` ([agents-and-harness.md](agents-and-harness.md)).
- The prompts are written for the kagent harness, which has no large harness system prompt. Plan for prompt tuning in the first e2e run of each phase.
- The test package is `test/e2e/phaseN/` with shared helpers in `test/e2e/e2ekit`:
  - proxy client (`/v1/*`, `/ui/api/*`, SSE);
  - kagent client (owner identity);
  - Tempo and Loki query clients;
  - `Eventually(cond, timeout, every)`.

### Making model-driven tests robust

The model's wording is never asserted. Tests assert facts that the proxy or kagent records. Assertions on UI and live data use the proxy's records (`/ui/api/snapshot` and the SSE stream). Message and review text comes only from the messages the proxy forwarded, never from traces or logs. Trace assertions are used only for trace continuity:

| Assert | Read from |
| --- | --- |
| Sessions created: count, Agent, provenance, readable name | `/ui/api/snapshot` sessions; kagent `ListSessions` as owner |
| Messages sent and delivered: kind, from, to, order, text | snapshot edges and `GET /ui/api/messages/{id}` (the forwarder's own record of each message). A reply's parts are the callee's, verbatim; a test that needs one string joins the text parts locally, for the assertion only ([a2a.md](a2a.md#reply-parts-and-display)) |
| Reviews | snapshot reviews: the `pr-reviewer` session's automatic reply to each PR request, received by the proxy as the external caller |
| Automatic replies: kind, `in_reply_to`, target | snapshot edges with `kind: reply` |
| Tool calls made (`a2a_send`, `channel_publish`, `kv_put`, `object_fetch`, `object_upload`) | the proxy's live events for the session (each `mcp.tool/*` call is also a span, for Grafana) |
| KV values | `GET /v1/kv/{ns}/{name}`, parsed as the JSON schema the agent prompts fix |
| Denials | `collab.policy.decision allowed=false` |
| Objects fetched and uploaded | `GET /v1/objects` (`direction: fetch\|upload`, state `issued` or `uploaded`) |
| One trace per button press | Tempo `GET /api/v2/traces/<id>` from the demo action's `traceId` |

To make the model's part predictable:
- Agent prompts ([agents-and-harness.md](agents-and-harness.md)) name the exact tool to call in each case and give JSON shapes for KV values and channel payloads, for example an incident record `{incident_id, type, status: "active"|"dependent", depends_on?}`. Tests assert those **fields**, never the free text.
- **Thresholds, not exact counts, where the model decides.**
  - Exact counts are asserted only where the proxy decides: one session per repo, N listener sessions per channel instance, queue delivers every held message in order, none dropped.
  - Where the model decides: "at least one `kv_put` under the session's prefix"; "every specialist whose prompt matches `incident_type` sent a substantive reply"; a specialist outside the type still sends a reply (its "not processing this message" answer; the test asserts the reply exists, not its wording), and the responder takes no action on it (no KV write, no publish).
- **Order** is asserted only where the system guarantees it: per-session queue order, setup before the first writer delivery, an automatic reply after the callee's turn ends. Replies from different specialists may arrive in any order.
- **Timeouts are generous and explicit.** One turn ≤ 90 s, one scenario step ≤ 3 min, polled every 2 s.
- **Isolation.** Each test starts with `POST /ui/api/demo/forget-sessions` for its scenario and clears the KV stores it uses (then re-seeds from fixtures if needed). It uses fresh alert IDs and PR numbers. Tests run **serially** (`-p 1 -parallel 1`), so busy sessions and spend are predictable.
- **One retry for model variance.** A test whose model-driven assertion fails reruns once, from a clean state. It is marked `flaky-model` in the report. If it fails twice, it fails. Proxy-side assertions, such as queue order, setup order and denials in enforce mode, never retry.
- **Spend cap.** The cluster's proxy config, which the demo and the e2e tests share, lowers the loop guard (max depth 4, fan-out 8 per root), so a runaway agent loop stops fast. A full `make acceptance PHASE=7` run is expected to cost well under $2 on Haiku (an estimate). **Measured in phase 1 (A2A)** (bead `kc-dtf.17`, 2026-12-05, `hack/spend.sh`: the `gen_ai.usage.*` of every runtime `generate_content` span that started during the run, from Tempo, at Haiku's list price of $1 per million input and $5 per million output tokens; there is no billing API): one `make acceptance PHASE=1` (e2e phases 0 and 1, then ui-e2e phases 0 and 1, 5.6 min) made **100 model calls, 262,710 input and 3,796 output tokens (0 cache reads), $0.28**. The e2e part alone was 89 calls and $0.25 (by Agent: `echo-a` 137k tokens, `echo-b` 54k, `echo-relay` 25k, `pr-reviewer` 20k, `echo-one-audience` 4k); ui-e2e added 11 calls and $0.03. A model call averages about 2.6k input and 40 output tokens, so the cost is almost all input: each turn resends the system prompt and the tool definitions (prompt caching is off). The later phases add longer prompts and more turns, but `PHASE=7` should stay near $1.
- **On failure** the test saves to `test/e2e/out/<test>/`:
  - the `/ui/api/snapshot` JSON;
  - the test window's Loki logs for namespaces `kagent` (controller and proxy) and `ate-system`;
  - the traces of every action;
  - `kubectl get events -A`.

### Test agents

Besides the demo agents, the e2e tests use minimal kagent-harness test Agents (Harness `kagent-default`, ModelConfig `collab-haiku`, label `collab.kagent.dev/role: test`):
- `echo-a`: told to call a tool, it calls exactly that tool once and answers with the result as one line of JSON. From phase 1 (A2A): told to send something to `echo-b`, it calls `a2a_send` once with exactly that message and ends its turn; told to send several times, it calls `a2a_send` once per send, each without `session_id`. When a `kind=reply` message arrives, it answers in one line and makes no tool calls.
- `echo-b`: answers with one line of text. Its turn output is the automatic reply; it never calls `a2a_send`.
- `echo-relay` (phase 1 (A2A) on, for `P1/loop-guard` only): the body is `{"relay": n}`; if n > 0 it calls `a2a_send(agent: echo-relay, message: {"relay": n-1})` exactly once and answers `sent`; if n = 0 it answers `done`; a `kind=reply` message gets one line and no tool calls. Its tools are `[a2a_send]`.

They are in `test/e2e/manifests/` (`echo.yaml`, `echo-relay.yaml`, prompts in `prompts/<agent>.p<n>.md`). They make A2A and queue tests depend on the model as little as possible. In phase 0 (foundations) `echo-a` and `echo-b` list only `collab_whoami` and `collab_list`; from phase 1 they also list `a2a_send`, and `make demo-up` picks the `.p1.md` prompts. Each later prompt keeps every rule of the one before (a `make test` lint), so the phase 0 e2e tests still pass on a later phase's cluster.

Measured on phase 1's cluster when T8 deployed them (one try each): `echo-a` → `echo-b` → reply into `echo-a` worked; `{"relay": 6}` gave hops 1 to 4 delivered and the send at hop 5 refused with `quota_exceeded`, `limit: max_depth`, value 5, max 4. But every `kind=reply` turn of `echo-relay` ended `TASK_STATE_FAILED`, with "no function call event found for function responses ids" from the Go ADK: the reply carries the callee's tool-call and tool-result parts verbatim, and the caller's runtime refuses a function response whose call is not in its own history. `echo-a`'s reply turn passed because `echo-b` calls no tool. Owner decision 2026-12-05 (`kc-dtf.20`): a reply now delivers those data parts as text parts holding the same JSON ([a2a.md](a2a.md#reply-delivery-form)), which the contract tests cover. It is not yet measured on a cluster; until it is, the e2e tests must not assert that such a reply turn succeeds.

## Playwright

Chrome only: one project, `devices['Desktop Chrome']`, on Playwright's Chromium. No Firefox or WebKit. We follow kagent's conventions (`ui/playwright.config.ts`, `ui/playwright/README.md`): drive by `data-testid` and assert on visible text, using the IDs fixed in [ui-spec.md](../ui-spec.md) §9.1.

**`ui-component`**, mocked backends (`ui/tests/`):
- `vite preview` serves the built UI.
- `page.route('**/ui/api/**')` answers from fixtures.
- A mock SSE route streams a recorded event script with controllable timing. The scripts are recorded from real e2e runs, so the fixtures stay realistic: on the kagent harness a text reply is one text part, and a turn with tool calls adds artifacts with tool-call and tool-result `data` parts. Components that show reply text join the text parts, so either shape works.
- Cases:
  - every view's empty state;
  - the PR script (cache fills, queue count up and down, reviews);
  - the incident script (channel rows, fan-out, KV registry);
  - denials;
  - object boxes;
  - reconnect with `Last-Event-ID`;
  - resync on a new epoch;
  - the offline banner;
  - control error toasts.
- They run in seconds and need no cluster.

**`ui-e2e`**, live cluster (`test/ui-e2e/`):
- It drives the real demo buttons and asserts that the UI reflects outcomes, with the same thresholds as Go e2e. For example, `pr-new-pr-a` twice gives one `session-card-*` under `agent-group-pr-reviewer` and two `review-item-A-*`.
- It also drives the **kagent UI** (`:8080`, through the same front as in deployment) to check that proxy-created sessions appear in its sidebar with their readable names. In phase 7 (polish) it checks the optional kagent UI extension if it is built.
- Serial, with one retry, as in Go e2e. Traces and video are kept on failure.

## Running on the laptop

```
make test                      # unit, Go + Vitest
make test-contract             # needs Docker
make ui-test                   # Vitest + Playwright component tests
make e2e PHASE=3               # e2e for phases 0..3 (cluster must be up and seeded); E2E_PHASES=3 for phase 3 only
make ui-e2e PHASE=3            # ui-e2e for phases 0..3 (phases are cumulative)
make acceptance PHASE=3        # e2e + ui-e2e for phases 0..3
```

- `make e2e` checks its preconditions first and fails fast with a clear message:
  - the cluster context;
  - `/ui/api/health` all ok;
  - the API key file present;
  - the CRDs applied;
  - `snapshot.phase ≥ PHASE`.
- `make e2e` ends by printing the run's model spend (`hack/spend.sh`, see "Spend cap"); `make acceptance` prints the spend of the whole run, e2e and ui-e2e together. Both write `test/e2e/out/spend-<label>.json`.
- The host is a persistent WSL2 machine, so full suites and parallel Go builds are fine. Only e2e is serial.
- CI is optional: `unit`, `contract` and `ui-component` need no secrets and could run on GitHub Actions. e2e and ui-e2e stay on the laptop, because of the API key and the kind cluster.

## Per-phase acceptance list

Each line is one e2e test (`e2e: P<n>/<case>`) unless it is marked `ui-e2e`. Phase n's suite includes all earlier phases. Details of each contract are in the component files.

### Phase 0 (foundations and spikes): skeleton, identity, observability, minimal `/ui`

- `P0/spikes-recorded`: every phase-0 spike in owner-decisions has a result file under `ai/spikes/`, or names the bead of the later phase the owner moved it to (the full S-OBS-2 chain, phase 1 (A2A); the live S-OBS-7 check, phase 3 (channels); the capacity measurement, phase 5 (objects)). This is checked by the test runner, not by a model.
- `P0/proxy-ready`: the proxy is ready. The owner probe passed in `trusted-proxy` mode (there is no insecure fallback).
- `P0/whoami`: `echo-a`, told to call `collab_whoami`, gets its own namespace, name and session ID. This comes from the `mcp.tool/collab_whoami` span attributes, not from the model's reply.
- `P0/create-then-send`: the proxy creates a session, then sends to it. The session is visible to the owner in kagent `ListSessions`.
- `P0/telemetry`: the observability spikes S-OBS-1, 2 (phase-0 form) and 6 as tests:
  - spans from controller, runtime, proxy and agentgateway (agentgateway is required: owner decision, 2026-11-30);
  - one trace for a demo action. Phase 0 has no demo buttons, so a request through the proxy's external entry is the demo action: its trace runs from the proxy's root span through the controller and the runtime turn to `mcp.tool/collab_whoami`. A request through `kagent-edge` gives one trace with agentgateway's span above the controller's;
  - Loki has lines from `kagent`, `ate-system`, `agentgateway-system` and the proxy.
- `P0/identity-one-audience`, `P0/turn-end-lag` (S-OBS-3) and `P0/edge-routing`: see [plans/phase-0.md](../plans/phase-0.md) §6. Since phase 1 (A2A), where `pr-reviewer` exists, `P0/edge-routing` probes `/agents/kagent/pr-reviewer` with a `GetTask`, which only the proxy answers with its own shape (`-32004`, `collab_code` `invalid_argument`, "only SendMessage is served here") whether the Agent exists or not; the phase 0 plan's `not_found` check held only while it didn't.
- In Go, each `e2e: P0/<case>` is the subtest `TestP0/<case>` of `test/e2e/phase0` (run one with `make e2e PHASE=0 E2E_RUN='TestP0/whoami'`); `P0/telemetry` has the subtests `one-trace` (S-OBS-1 and the phase-0 S-OBS-2, 5 runs), `edge-trace` and `central-logs` (S-OBS-6). Measured numbers go to `test/e2e/out/results.json` and the node memory to `test/e2e/out/memory.json`.
- `ui-e2e: P0/system-view`: `/ui/system` shows health all ok, the Agent list and at least one recent trace (from an external-entry request) with a working Grafana link.
- `ui-e2e: P0/kagent-sidebar`: a proxy-created session shows in the kagent UI sidebar, through `kagent-front`.
- `P0/fake-fidelity`: the fakecontroller's scripted calls succeed against the real controller.

### Phase 1 (A2A): the PR scenario without objects or KV

- `P1/async-send`: `echo-a`'s `a2a_send` returns before `echo-b`'s turn starts. The send span ends before `echo-b`'s `invoke_agent` starts.
- `P1/automatic-reply`: when `echo-b`'s task ends, the task watcher delivers `echo-b`'s final output into `echo-a`'s session as `kind=reply` with `in_reply_to` = the `message_id` that `a2a_send` returned, and `echo-a` gets a second turn.
- `P1/no-reply-to-reply`: `echo-a`'s turn that handles the reply earns nothing back: `echo-b` receives exactly one message.
- `P1/fan-out-replies`: `echo-a` told to send to `echo-b` twice in two new sessions gets exactly two replies, each with the `in_reply_to` of its own send.
- `P1/envelope`: every delivered message's text starts with the caller envelope `[collab] from agent=<ns>/<name> session=<uuid> kind=<send|reply|channel> message=<message_id>`, with `in_reply_to` and `task` on replies. This is checked on the forwarder's record of the message (`GET /ui/api/messages/{id}`), which is deterministic.
- `P1/create-waits`: `a2a_send` without `session_id` returns only after `CreateSession`, always with a `session_id`.
- `P1/queue-order`: three sends to one busy session give three deliveries in send order, with ≥ 1 busy retry, none dropped, and each next delivery made as soon as the watcher sees the previous turn end. The proxy never sends into a turn it started itself (it waits for the turn end), so the test makes the session busy with a turn the proxy did not start: a `SendMessage` straight to the controller through `kagent-edge`, as the owner. The proxy's first attempt then meets kagent's busy signal and retries.
- `P1/loop-guard`: a chain past the configured max depth is refused with the loop-guard error at exactly depth + 1: `echo-relay` with `{"relay": 6}` gives hops 1 to 4 delivered and the send at hop 5 a refused edge (`limit: max_depth`, value 5, max 4) in the snapshot. The off switch is covered by `contract: a2a/loop-guard` only (plans/phase-1.md, owner decision 2).
- `P1/pr-first-and-cached`: `demo/pr A` twice gives one session for A, cached; then two reviews in the snapshot (the automatic replies to the repo's next two PRs, each with the `in_reply_to` of its request). The proxy's PR counter only grows while it runs, so the numbers are #101 and #102 only on a freshly started proxy; the test reads them from the click answers.
- `P1/pr-rapid-clicks`: three fast clicks on A give one session, the queue count reaches ≥ 1, and three reviews in PR order. The clicks go through the proxy's external entry, so the per-session queue applies.
- `P1/pr-two-repos`: A and B get separate sessions.
- `P1/one-trace-per-click`: each click's trace contains its delivery, the callee's turn and the automatic reply (trace continuity only).
- `P1/s-obs-2-chain`: spike S-OBS-2 in its full form ([observability.md](observability.md), bead `kc-dtf.6`): one external-entry request → `echo-a` → `a2a_send` → `echo-b` → automatic reply → `echo-a` → automatic reply to the proxy, every span in one trace ID with no orphan root, 5 of 5 runs; `collab.parent_source` on `mcp.tool/a2a_send` recorded.
- In Go, each `e2e: P1/<case>` is the subtest `TestP1/<case>` of `test/e2e/phase1` (run one with `make e2e PHASE=1 E2E_PHASES=1 E2E_RUN='TestP1/loop-guard$'`). Every test starts with `forget-sessions` for `pr`. Model-driven steps (`echo-a` makes the sends it was asked for, `echo-relay` relays) retry once; everything else is the proxy's and never retries.
- **Reply format.** No phase 1 test asserts that a reply turn after a tool-using callee succeeds (see "Test agents"): `echo-b` calls no tool, so `echo-a`'s reply turns are checked (`P1/automatic-reply`, `P1/s-obs-2-chain`), and `echo-relay`'s reply turns are not (`P1/loop-guard`). If the reply format changes so those turns succeed, `P1/loop-guard` can also assert them; if it changes what a reply's parts or text are, `P1/envelope` (the reply message's text after the envelope) and the `pr-reviewer` reviews (`P1/pr-*`, which never read the text) are the tests to recheck.
- `ui-e2e: P1/pr-view`: the buttons fill the cache rows, the session cards, the queue count and the reviews box.

### Phase 2 (KV): KVStore and PR tips

- `P2/kv-tools`: put, get, list and delete through an agent. Each change gives a revision increment and one `collab.kv.change`.
- `P2/seeded-tips`: after `make demo-seed` the `pr-tips` store holds the seeded keys.
- `P2/tips-written`: after a review, at least one key exists under the session's prefix (the first characters of its UUID), and its value parses as the tip schema.
- `P2/admin-clear`: `POST /v1/admin/kv/.../clear` empties the store, and the UI KV table goes empty. For `pr-tips` the seed entries are re-applied afterwards ([kv-store.md](kv-store.md)).
- `ui-e2e: P2/kv-table`.

### Phase 3 (channels): the incident scenario

- `P3/setup-order`: the first alert creates one session per listener of `platform-incidents`. All are ready before the writer's first delivery (span order). The writer session ID is returned and cached.
- `P3/publish-fanout`: the responder's `channel_publish` gives exactly one delivery per listener session in that instance, and the payload has `incident_type`, `incident_id` and `summary`.
- `P3/specialist-replies`: every listener's output comes back to the responder session as an automatic reply with `in_reply_to` = the publish's `message_id`. In the gateway script `security-specialist` replies too ("not processing this message"), and the responder makes no KV write and no publish in the turn that handles it.
- `P3/registry-active`: after "Gateway API controller crashed", the registry has an incident with `status: active` by the platform responder.
- `P3/dependent-alert`: "503s" gives an edge registry record marked `dependent` on the gateway incident, and no `channel_publish` from the edge responder for that alert.
- `P3/clear-then-new-incident`: clear KV, then "503s" again. The edge responder registers its own `active` incident and publishes to `edge-incidents`.
- `P3/separate-instances`: the same specialist Agent in both channels runs as two different sessions.
- `ui-e2e: P3/incident-view`: the full demo script with its four steps.

### Phase 4 (enforcement for A2A, KV and channels)

Enforcement is fully built and tested in this phase. The denials are asserted directly: each negative test runs an Agent with a fixed test prompt (or a test Agent with the same labels) that makes exactly the forbidden call, and asserts the `permission_denied` result and the `collab.policy.decision allowed=false` record. Showing a denial on screen with the policy probe buttons is optional ([spec.md](../spec.md), Optional).

- `P4/badges`: the snapshot policy shows enforce for a2a, kv and channel.
- `P4/allowed-paths`: all of the phase 1 to 3 scenario tests still pass in enforce mode. Automatic replies (including specialists' replies to the responder) are not policy-checked.
- `P4/kv-denied`: a specialist's `kv_put` on `incident-registry` is denied, and the denial event names the subject, verb and object. Nothing is written.
- `P4/a2a-denied-reviewer`: a specialist with a test prompt (or a test Agent labelled role `specialist`) calls `a2a_send` to `pr-reviewer` and is denied (`pr-reviewer` accepts messages from no Agent).
- `P4/a2a-denied-specialist`: a responder's `a2a_send` to a specialist session is denied (specialists accept messages from no Agent; channel deliveries are not checked).
- `P4/a2a-grant`: `echo-a` → `echo-b` is denied while `echo-b`'s annotation does not list `echo-a`, and allowed once it grants `send`.
- `P4/channel-denied`: `channel_publish` by a non-writer Agent is denied.
- `ui-e2e: P4/denials` (optional, only if the policy probe buttons are built): each probe gives a denial card.

### Phase 5 (objects): ObjectStore, PR context loading and incident reports

- `P5/claim-check`: `object_fetch` returns a presigned URL that works for about 5 minutes and is expired after that. The fetch emits `collab.object.fetch` and is listed in `GET /v1/objects` with `direction: fetch`, state `issued`.
- `P5/context-loaded`: the first repo A PR gives claim checks issued for exactly the objects in repo A's routing table. The test checks that a review (the automatic reply) arrived, not its text.
- `P5/no-refetch`: a second PR to the same session issues no new claim checks for objects already loaded.
- `P5/incident-report-upload`: after "Gateway API controller crashed", each replying specialist calls `object_upload` on `incident-reports` for `<incident_id>-<specialty>`. `GET /v1/objects` shows each upload with `direction: upload`, reaching state `uploaded` (the specialist's base64-encoded `wget --post-file` reached the proxy's claim URL, and the key exists in the collab bucket with the size and sha256 the proxy reported), and the specialist's automatic reply names the object.
- `P5/report-readable`: a responder test session (responders have EgressPolicy `collab-rustfs`) calls `object_fetch` for an uploaded report and runs the returned command; the report lands in its data directory and the sha256 matches. The scripted responder prompts don't fetch reports.
- `ui-e2e: P5/object-boxes`: loaded-object boxes on PR session cards and uploaded-object boxes on specialist cards.

### Phase 6 (enforcement for object stores)

Fully built and tested, like phase 4; denials are asserted directly, not through the optional probe buttons.

- `P6/allowed-objects`: phase 5 (objects) still passes with object policy in enforce mode: `pr-reviewer` reads `pr-context`, specialists write `incident-reports`, responders read them.
- `P6/fetch-denied`: an Agent without `read` on `pr-context` (with `pr-reviewer` removed from its access) gets `permission_denied` from `object_fetch`, no URL is minted, and the review still lands noting "context unavailable".
- `P6/upload-denied`: a responder's `object_upload` to `incident-reports` gets `permission_denied` (responders hold only `read`), and no upload claim check is minted.
- `ui-e2e: P6/object-denial` (optional, only if the restricted-area probe is built).

### Phase 7 (polish)

- `ui-e2e: P7/full-demo`: scenario A then C, end to end, on the laptop.
- `ui-e2e: P7/ec2-smoke`: the same against the EC2 + ALB stand-up, with `BASE_URL`. There is no login front to pass.
- `ui-e2e: P7/kagent-extension`: only if the optional extension is built.
- The optional 2-minute screen recording is not a test.
