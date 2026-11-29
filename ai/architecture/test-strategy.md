# Test strategy

Owner: bead kc-5yj.12.7. This file defines the test tiers, the shared fakes and containers, how the per-phase e2e tests stay robust on a real model, Playwright, and how everything runs on the laptop. Each component file lists its own contract tests. This file says how they are built and run.

**Out of scope** (owner-decisions §Testing): chaos tests, soaks, a stub LLM, tenant setup, and any tier beyond the five below.

## Tiers

| Tier | What | Runs with | Command | Rough time |
| --- | --- | --- | --- | --- |
| `unit` | Pure logic, no I/O | `go test`; Vitest | `make test` | < 1 min |
| `contract` | One component behind its real interface, with its dependencies faked or in test containers. Covers happy paths, every error condition and edge cases. | `go test -tags contract`; Docker for test containers | `make test-contract` | < 5 min |
| `ui-component` | UI components and the built UI, with mocked backends | Vitest + RTL + MSW; Playwright (Chrome) with route mocks | `make ui-test` | < 3 min |
| `e2e` | Per-phase acceptance on the laptop kind cluster, with the real Claude harness and Haiku. Asserts outcomes. | `go test -tags e2e ./test/e2e/...` | `make e2e PHASE=n` | 5–20 min per phase |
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
- live-view reducers: span or log in, view-model delta out;
- the SSE ring.

UI `unit` tests (Vitest) cover the store reducer, selectors, graph layout and SSE id handling ([ui.md](ui.md) §Tests).

## Contract tests

### Shared fakes and containers

They live in `internal/testkit/`. Every component's contract tests use these and nothing ad hoc.

| Fake | What it is | Behaviour it can script | Used by |
| --- | --- | --- | --- |
| `fakecontroller` | An in-process server on one h2c listener, like `kagent-controller:8083`. gRPC `SessionService` (`CreateSession`, `GetSession`, `ListSessions{all_creators, agent}`) and `AgentIdentityService/ResolveAgentIdentity`, plus the A2A JSON-RPC HTTP endpoint `/agents/{ns}/{name}` (`SendMessage`, `GetTask`). | Busy rejection N times, then accept. Task transitions with delays (working, then completed, failed or input-required). `Unavailable`. Slow responses. Owner-auth checks in both `trusted-proxy` and `insecure` modes. It records every request with its headers (`authorization`, `x-user-id`, `traceparent`) and the time. | identity, mcp-layer, a2a, channels, admin/demo actions, observability |
| `fakejwks` | A test issuer: OIDC discovery and JWKS over `httptest`, with a test-signed key, and a minting helper for actor JWTs with chosen `sub`, `aud`, `exp`, `nbf` and `kid`. | Key rotation, unknown `kid`, wrong `aud`, expired token, `alg` tricks, oversized tokens. | identity, mcp-layer, admin (actor-JWT rejection on `/ui/api`) |
| `envtest` | `sigs.k8s.io/controller-runtime/pkg/envtest` with our CRDs plus kagent's `Agent`, `ModelConfig` and `RemoteMCPServer` CRDs, copied from kagent v1.0.1 `helm/kagent-crds`. | Create, update and delete of Agents with annotations, Channels, KVStores and ObjectStores. Invalid specs. Label changes for selectors. | crds/reconciler, policy informers, agents-and-harness (manifests apply cleanly) |
| RustFS testcontainer | `testcontainers-go` running `rustfs/rustfs:1.0.3`, the same image and digest as Substrate's chart (`substrate/charts/substrate/values.yaml`), with default credentials, bucket `kagent-collab` created by the test. | Presign, GET within and after expiry, a missing object, a wrong bucket, the container being down. | object-store |
| otelcol testcontainer | `otel/opentelemetry-collector-contrib` at the same version as deployment, loaded with our collector config, and a fake OTLP sink. | Config validation, filelog parsing of recorded CRI lines, tap-down behaviour. | observability |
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

- The cluster is the laptop kind cluster from [deployment-spec.md](../deployment-spec.md): `make create-kind-cluster`, `kagent install`, agentgateway, otel-lgtm with collab-collector, the RustFS bucket and the proxy, followed by `make demo-seed`.
- The tests run from the host against port-forwards: proxy `:8090`, controller `:8083`, Grafana/Tempo/Loki through the otel-lgtm Service.
- The API key comes from `.secrets/Claude-API-key`. The test binary never prints it.
- Every agent uses the Claude harness with Haiku at low reasoning, through the demo ModelConfig ([agents-and-harness.md](agents-and-harness.md)).
- The test package is `test/e2e/phaseN/` with shared helpers in `test/e2e/e2ekit`:
  - proxy client (`/v1/*`, `/ui/api/*`, SSE);
  - kagent client (owner identity);
  - Tempo and Loki query clients;
  - `Eventually(cond, timeout, every)`.

### Making model-driven tests robust

The model's wording is never asserted. Tests assert facts that the proxy or kagent records:

| Assert | Read from |
| --- | --- |
| Sessions created: count, Agent, provenance, readable name | `/ui/api/snapshot` sessions; kagent `ListSessions` as owner |
| Messages sent and delivered: kind, from, to, order | snapshot edges; `collab.message` events |
| Turns ended and their task state | `collab.turn.ended`; `invoke_agent` spans |
| Tool calls made (`a2a_send`, `channel_publish`, `kv_put`, `object_fetch`, `demo_post_review`) | `mcp.tool/*` spans for the session |
| KV values | `GET /v1/kv/{ns}/{name}`, parsed as the JSON schema the agent prompts fix |
| Denials | `collab.policy.decision allowed=false` |
| Objects issued | `/v1/objects/loaded` |
| One trace per button press | Tempo `GET /api/v2/traces/<id>` from the demo action's `traceId` |

To make the model's part predictable:
- Agent prompts ([agents-and-harness.md](agents-and-harness.md)) name the exact tool to call in each case and give JSON shapes for KV values and channel payloads, for example an incident record `{incident_id, type, status: "active"|"dependent", depends_on?}`. Tests assert those **fields**, never the free text.
- **Thresholds, not exact counts, where the model decides.**
  - Exact counts are asserted only where the proxy decides: one session per repo, N listener sessions per channel instance, queue delivers every held message in order, none dropped.
  - Where the model decides: "at least one `kv_put` under the session's prefix"; "every specialist whose prompt matches `incident_type` replied at least once"; "a specialist outside the type did not reply" is checked as at most zero `a2a_send` from that session.
- **Order** is asserted only where the system guarantees it: per-session queue order, setup before the first writer delivery, the auto-reply after the turn end. Replies from different specialists may arrive in any order.
- **Timeouts are generous and explicit.** One turn ≤ 90 s, one scenario step ≤ 3 min, polled every 2 s.
- **Isolation.** Each test starts with `POST /ui/api/demo/forget-sessions` for its scenario and clears the KV stores it uses (then re-seeds from fixtures if needed). It uses fresh alert IDs and PR numbers. Tests run **serially** (`-p 1 -parallel 1`), so busy sessions and spend are predictable.
- **One retry for model variance.** A test whose model-driven assertion fails reruns once, from a clean state. It is marked `flaky-model` in the report. If it fails twice, it fails. Proxy-side assertions, such as queue order, setup order and denials in enforce mode, never retry.
- **Spend cap.** The e2e proxy config lowers the loop guard (max depth 4, fan-out 8 per root), so a runaway agent loop stops fast. A full `make acceptance PHASE=7` run is expected to cost well under $2 on Haiku (an estimate, to be measured in phase 1).
- **On failure** the test saves to `test/e2e/out/<test>/`:
  - the `/ui/api/snapshot` JSON;
  - the test window's Loki logs for namespaces `kagent` (controller and proxy) and `ate-system`;
  - the traces of every action;
  - `kubectl get events -A`.

### Test agents

Besides the demo agents, phase 0 and 1 use two minimal Claude-harness Agents:
- `echo-a`: told to send its input to `echo-b` with `a2a_send`, then end its turn.
- `echo-b`: told to reply with `a2a_send` to the session named in the envelope.

They are in `test/e2e/manifests/`. They make A2A and queue tests depend on the model as little as possible.

## Playwright

Chrome only: one project, `devices['Desktop Chrome']`, on Playwright's Chromium. No Firefox or WebKit. We follow kagent's conventions (`ui/playwright.config.ts`, `ui/playwright/README.md`): drive by `data-testid` and assert on visible text, using the IDs fixed in [ui-spec.md](../ui-spec.md) §9.1.

**`ui-component`**, mocked backends (`ui/tests/`):
- `vite preview` serves the built UI.
- `page.route('**/ui/api/**')` answers from fixtures.
- A mock SSE route streams a recorded event script with controllable timing. The scripts are recorded from real e2e runs, so the fixtures stay realistic.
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
- It also drives the **kagent UI** (`:8080`, through the same front as in deployment) to check that proxy-created sessions appear in its sidebar with their readable names. In phase 7 it checks the optional extension if it is built.
- Serial, with one retry, as in Go e2e. Traces and video are kept on failure.

## Running on the laptop

```
make test                      # unit, Go + Vitest
make test-contract             # needs Docker
make ui-test                   # Vitest + Playwright component tests
make e2e PHASE=3               # e2e for phase 3 only (cluster must be up and seeded)
make ui-e2e PHASE=3
make acceptance PHASE=3        # e2e + ui-e2e for phases 0..3
```

- `make e2e` checks its preconditions first and fails fast with a clear message:
  - the cluster context;
  - `/ui/api/health` all ok;
  - the API key file present;
  - the CRDs applied;
  - `snapshot.phase ≥ PHASE`.
- The host is a persistent WSL2 machine, so full suites and parallel Go builds are fine. Only e2e is serial.
- CI is optional: `unit`, `contract` and `ui-component` need no secrets and could run on GitHub Actions. e2e and ui-e2e stay on the laptop, because of the API key and the kind cluster.

## Per-phase acceptance list

Each line is one e2e test (`e2e: P<n>/<case>`) unless it is marked `ui-e2e`. Phase n's suite includes all earlier phases. Details of each contract are in the component files.

### Phase 0: spikes, skeleton, identity, observability, minimal `/ui`

- `P0/spikes-recorded`: every phase-0 spike in owner-decisions has a result file under `ai/spikes/`. This is checked by the test runner, not by a model.
- `P0/proxy-ready`: the proxy is ready. The owner-mode probe passed in `trusted-proxy` mode, or in `insecure` mode if the spike fell back.
- `P0/whoami`: `echo-a`, told to call `collab_whoami`, gets its own namespace, name and session ID. This comes from the `mcp.tool/collab_whoami` span attributes, not from the model's reply.
- `P0/create-then-send`: the proxy creates a session, then sends to it. The session is visible to the owner in kagent `ListSessions`.
- `P0/telemetry`: S-OBS-1, 2, 6 as tests:
  - spans from controller, runtime and proxy;
  - one trace for a demo action;
  - Loki has lines from `kagent`, `ate-system` and the proxy.
- `ui-e2e: P0/system-view`: `/ui/system` shows health all ok, the Agent list and at least one recent trace with a working Grafana link.
- `P0/fake-fidelity`: the fakecontroller's scripted calls succeed against the real controller.

### Phase 1: A2A and the PR scenario without objects or KV

- `P1/async-send`: `echo-a`'s `a2a_send` returns before `echo-b`'s turn starts. The send span ends before `echo-b`'s `invoke_agent` starts.
- `P1/reply-delivery`: `echo-b`'s reply is delivered as a new message into `echo-a`'s session, and `echo-a` gets a second turn.
- `P1/envelope`: every forwarded message's text starts with the proxy envelope naming the sender Agent and session. This is checked on `collab.message`, which is deterministic.
- `P1/queue-order`: three sends to one busy session give three deliveries in send order, with ≥ 1 `a2a.attempt busy`, and none dropped.
- `P1/loop-guard`: a chain past the configured max depth is refused with the loop-guard error at exactly depth + 1. The off switch lets it through.
- `P1/pr-first-and-cached`: `demo/pr A` twice gives one session for A, cached; then two `demo_post_review` calls with PR numbers #101 and #102.
- `P1/pr-rapid-clicks`: three fast clicks on A give one session, the queue count reaches ≥ 1, and three reviews in PR order. Pending kc-5yj.12.12 for the path.
- `P1/pr-two-repos`: A and B get separate sessions.
- `P1/one-trace-per-click`: each click's trace contains its delivery, turn and review tool span.
- `ui-e2e: P1/pr-view`: the buttons fill the cache rows, the session cards, the queue count and the reviews box.

### Phase 2: KVStore and PR tips

- `P2/kv-tools`: put, get, list and delete through an agent. Each change gives a revision increment and one `collab.kv.change`.
- `P2/seeded-tips`: after `make demo-seed` the `pr-tips` store holds the seeded keys.
- `P2/tips-written`: after a review, at least one key exists under the session's prefix (the first characters of its UUID), and its value parses as the tip schema.
- `P2/admin-clear`: `POST /v1/admin/kv/.../clear` empties the store, and the UI KV table goes empty.
- `ui-e2e: P2/kv-table`.

### Phase 3: Channels and the incident scenario

- `P3/setup-order`: the first alert creates one session per listener of `platform-incidents`. All are ready before the writer's first delivery (span order). The writer session ID is returned and cached.
- `P3/publish-fanout`: the responder's `channel_publish` gives exactly one delivery per listener session in that instance, and the payload has `incident_type`, `incident_id` and `summary`.
- `P3/specialist-replies`: each specialist whose type matches replies to the responder session with `a2a_send`. Non-matching specialists send nothing.
- `P3/registry-active`: after "Gateway API controller crashed", the registry has an incident with `status: active` by the platform responder.
- `P3/dependent-alert`: "503s" gives an edge registry record marked `dependent` on the gateway incident, and no `channel_publish` from the edge responder for that alert.
- `P3/clear-then-new-incident`: clear KV, then "503s" again. The edge responder registers its own `active` incident and publishes to `edge-incidents`.
- `P3/separate-instances`: the same specialist Agent in both channels runs as two different sessions.
- `ui-e2e: P3/incident-view`: the full demo script with its four steps.

### Phase 4: Permissions on A2A, KV and Channel (enforce)

- `P4/badges`: the snapshot policy shows enforce for a2a, kv and channel.
- `P4/allowed-paths`: all of the phase 1–3 scenario tests still pass in enforce mode.
- `P4/kv-denied`: a specialist's `kv_get` on `incident-registry` is denied, and the denial event names the subject, verb and object.
- `P4/a2a-create-denied`: a specialist's `a2a_send` with no session to `edge-incident-responder` is denied (`create-session`).
- `P4/channel-denied`: `channel_publish` by a non-writer Agent is denied.
- The probe triggers are pending kc-5yj.12.13.
- `ui-e2e: P4/denials`: the probe buttons give denial cards.

### Phase 5: ObjectStore and PR context loading

- `P5/claim-check`: `object_fetch` returns a presigned URL that works for about 5 minutes and is expired after that. The fetch emits `collab.object.fetch issued`.
- `P5/context-loaded`: the first repo A PR gives claim checks issued for exactly the objects in repo A's routing table. The review mentions their use; the test checks `demo_post_review` was called, not the text.
- `P5/no-refetch`: a second PR to the same session issues no new claim checks for objects already loaded.
- `ui-e2e: P5/object-boxes`.

### Phase 6: Permissions on objects

- `P6/object-denied`: the restricted-area PR probe gives an `object_fetch` denial, and the review still lands.
- `P6/allowed-objects`: phase 5 still passes with object policy in enforce mode.

### Phase 7: Polish

- `ui-e2e: P7/full-demo`: scenario A then C, end to end, on the laptop.
- `ui-e2e: P7/ec2-smoke`: the same against the EC2 + ALB stand-up, with `BASE_URL`.
- `ui-e2e: P7/kagent-extension`: only if the optional extension is built.
- The screen recording is not a test.
