# Tester / Kubernetes cluster-admin review of spec v0.2

## Verdict

I would build phases 0 to 2 from this spec, but I would not hand the environment to a group of kagent maintainers for a day of "find the limits and break it" as the spec stands. The functional checks in §11 are mostly the right ones. But the harness in §11.0 can't drive most of them deterministically (the stub replays static tool calls, and most checks need values from earlier tool results). There are no negative, chaos, soak or cost tiers. There is no reset, observability or evidence-collection story, and no plan for several people sharing one cluster as `admin@kagent.dev`. Confidence in the core design is high; confidence that the demo stays up for 24 h of adversarial use is low until the items below are in the spec.

## Strengths

- Every primitive has explicit limits, error codes and `retryable` flags (§8). That makes negative tests easy to write and to assert on.
- The loop guard applies in every mode, from phase 1 (§5.5), so open mode is not unbounded.
- `/v1/events` doubles as the test oracle (§11.0, §12.1). The JSON decision log on stdout is the right evidence source.
- Data is keyed by UID and there is no finalizer (§3.3, §6.1). Delete/recreate behaviour is simple, testable, and can't wedge `kubectl delete`.
- Phases are cumulative and each ends with a runnable demo. That gives natural entry/exit gates for a test plan.
- Open questions (§13) come with a check and a fallback each, which is the right format. Several can already be answered from source (finding 14).

## Findings

1. **[blocker] Controller port is 8083, not 8080** — §2 row 1, §3.4, §9.3 `kagent.controllerURL`, §9.5.
   - Problem: the chart's controller Service and bind address are 8083; 8080 is the UI Service. The proxy, as configured, would talk to the UI's nginx. Every phase-0 check would fail in a confusing way.
   - Evidence: `helm/kagent/values.yaml:313-316` (`controller.service.ports.port: 8083`), `:494` (UI 8080); `templates/controller-configmap.yaml:11` (`bindAddress` = controller targetPort); `Makefile` `kagent-cli-port-forward` uses `8083:8083`; `go/core/test/e2e/README.md` uses `KAGENT_E2E_API_URL=http://<controller>:8083`.
   - Suggestion: fix to 8083 everywhere. Add a `/readyz` check that calls a controller gRPC method (not only TCP). A wrong port then fails readiness with a clear message.

2. **[blocker] The §11.0 scripted model can't run the stateful checks deterministically** — §11.0, §11.2–11.5.
   - Problem: kagent already ships a stub, `github.com/kagent-dev/mockllm` v0.1.0, used across `go/core/test/e2e`. It matches on message content (`match_type: contains`) and returns a fixed response, including fixed tool-call arguments. Many collab checks need a later tool call to carry values the proxy returned earlier:
     - `a2a_get_task(session_id, task_id)` after a `wait_seconds: 0` send;
     - `memory_put(if_version: <version just read>)`;
     - `channel_read(after: <next_cursor>)`;
     - `a2a_send(session_id: <from a2a_list_sessions>)`.

     A pure replay stub can't produce these. "Echoed by the stub into the session's final text" also needs templating.
   - Evidence: `go/core/test/e2e/mocks/invoke_mcp_agent.json` (static `arguments`); `go/core/hack/mockllm/main.go`.
   - Suggestion: specify the stub precisely. Either:
     - (a) extend mockllm with templated arguments, resolved from the previous tool result in the request (`{{last_tool_result.session_id}}`, JSONPath); or
     - (b) a **driver-controlled stub**: the model server long-polls the Go driver for "the next assistant turn", so the test code decides each tool call from real results.

     I recommend (b). It turns every e2e check into ordinary Go code. For assertions, put kagent's existing model recorder in front of the stub (`interaction_test.go:1438` `startModelRecorder`). Each tool result then appears verbatim in the next model request, so the driver asserts on what the agent actually saw, not on stub-echoed text.

3. **[major] Claude and Codex harnesses can be covered deterministically and should be** — §11.0 ("Claude and Codex harnesses are covered by the live demo").
   - Problem: the kagent e2e suite already runs the same mock-model assertions on the kagent, Codex, Claude and BYO harnesses (`forEachHarness`). Leaving Claude and Codex to the live demo means the first time a maintainer tries a Claude agent is also the first test of:
     - its MCP 30 s timeout (OQ 8);
     - its handling of `isError` results;
     - its re-initialize behaviour after a proxy restart (finding 9).
   - Evidence: `go/core/test/e2e/harness_test.go:24-65`; `README.md` ("Shared AgentTemplate and Session tests use `forEachHarness`…"); `actor_jwt_test.go` `TestMCPActorJWTInjection` already proves actor-JWT injection to an MCP server on every harness.
   - Suggestion: build the collab e2e suite in the same style (or vendor `forEachHarness`). Run tier-2 checks on all three harnesses. Keep only scenario-quality judgements for the live model.

4. **[major] Fan-out budget per root is lifetime-scoped: a long-lived publisher session exhausts it within hours** — §5.5, §6.2 notify.
   - Problem: a notify-created session takes "the root of the last session that published in the debounce window", and `maxSessionsPerRoot` is 20 with no time window and no provenance pruning (§3.3 has no TTL). One scenario C run creates about 4 proxy sessions (triage, k8s, logs, and rag the first time). A maintainer who keeps one `alert-source` chat open and publishes alerts every so often gets `quota_exceeded` on about the 5th or 6th alert. That looks like "notify is broken". The same applies to an orchestrator chat reused all day in scenario A.
   - Suggestion: state the scope explicitly. Options:
     - count only *live* proxy-created sessions per root;
     - use a sliding window (e.g. 20 per root per hour);
     - make notify start a new root per notify window and attribute it to the publisher in provenance only.

     Add a check: "6 alerts from one alert-source session over 30 min all open triage sessions". Also show remaining budget in `/v1/state`, so a maintainer can see why they were refused.

5. **[major] There is no global or per-human cap, so a single maintainer can burn real-model spend and cluster capacity for everyone** — §5.5, §8.4, §4.5.
   - Problem: the caps are per root and per notify entry only. N maintainers × M chats × 20 sessions × several turns is unbounded. kagent itself has no send rate limiting: no rate limiter in `go/core/internal/a2agateway` or `service/session`; `reserveDispatch` only serializes per session.
   - Problem (capacity): each actor defaults to `runtimeDefaults.cpu: 1, memory: 1Gi` (`values.yaml`). The kind cluster is one node with one WorkerPool. Substrate's router parks requests for a 5 s budget, then returns `503 "no worker has room for the actor"` (`substrate/docs/concepts/request-parking.md`). Twenty parallel reviewer sessions on one kind node will hit this. It would surface to the agent as `upstream_error`/`target_unavailable` and look like a proxy bug.
   - Suggestion: add these limits:
     - `limits.maxLiveProxySessions` (global, default about 10 on kind);
     - `limits.maxProxySessionsPerOwnerPerHour`;
     - `limits.maxConcurrentA2ACallsPerOwner`.

     For spend, require a provider-side hard budget on the API key used by the demo `ModelConfig`, and preferably an LLM gateway (agentgateway or LiteLLM) in front with per-ModelConfig token-per-minute limits. Document the per-run token cost of each scenario. Add an "emergency brake": `policy.enforce` stays as is, plus `limits.a2aDisabled: true` / `notifyDisabled: true`, hot-reloadable from the ConfigMap. Size the default fan-out (§11.2 two reviewers) and `maxSessionsPerRoot` to what one kind node can actually host. Measure it in phase 1 and record the result.

6. **[major] Several maintainers sharing one environment as `admin@kagent.dev` will collide** — §5.2, §9.3 `notify.owner`, §10.
   - Problem: everything is in namespace `kagent`, with one `review-gotchas`, one `alerts` channel and one `incident-notes`. All proxy-created sessions land in one user's UI rail.
     - Scenario C keys `incidents/<alertname>/<startsAt>`: two maintainers pasting the canonical demo alert overwrite each other or get CAS `conflict`.
     - One maintainer's denial-flip demo (§11.5, editing `diag-triage`'s annotation) breaks notify for everyone.
     - `maxNotifiesPerEntryPerHour: 10` is a shared budget: whoever publishes first spends it for all.
   - Evidence: insecure auth takes the user from `?user_id=` or `X-User-Id`, defaulting to `admin@kagent.dev` (`go/core/internal/httpserver/auth/authn.go:22-31`). Distinct users are free to choose.
   - Suggestion: make **namespace per maintainer** the supported sharing model. `make demo-tenant NAME=alice` would apply a kustomize overlay into `kagent-alice` containing the Agents, RemoteMCPServer, CRDs and ModelConfig. The spec already resolves bare names to the caller's namespace (§7), which fits. Each maintainer uses their own user ID (`?user_id=alice@…`, or a header-injecting port-forward wrapper), so their rails separate. Make `notify.owner` per channel namespace, or derive it from a namespace annotation set by the cluster admin (still not per object, so §5.2's safety argument holds). The namespace must be in kagent's `watchNamespaces` (`controller-configmap.yaml:9-10`).

7. **[major] No guardrails stop a maintainer from breaking the environment for everyone** — §9 and an implicit §4.5 assumption.
   - Problem: with the default kind kubeconfig every maintainer is cluster-admin. One `kubectl delete crd agentmemories.collab.kagent.dev` deletes every store's data via the sweep, and so does `kubectl delete ns kagent`. Editing the proxy ConfigMap or scaling the Deployment has the same blast radius. These are legitimate "find its limits" moves, so the spec should decide which ones are in scope.
   - Suggestion: a "Shared demo operations" section:
     - **Access.** Hand maintainers a generated kubeconfig bound to a `collab-maintainer` ClusterRole. It allows:
       - get/list/watch on everything;
       - create/update/delete on `agents`, `agentchannels`, `agentmemories`, `agentblobs`, `remotemcpservers` and `modelconfigs` in their own namespace;
       - port-forward to `kagent-collab` and `kagent-ui`.

       It denies writes to `kagent-system`, `ate-system`, CRDs, the proxy ConfigMap and the Deployment. Keep the admin kubeconfig with the host owner.
     - **Breakage that stays safe.** Offer a separate "breakable" namespace or a second kind cluster for people who want to kill pods.
     - **Out-of-band admin.** Admin paths (`/v1/state`, viewer token) should not need cluster-admin.

8. **[major] No reset to a known-good state, no seed data, no fixtures** — §6.5, §11.
   - Problem: after a day of use the environment has accumulated hundreds of kagent sessions (Postgres), provenance rows, poisoned memory values (§4.5 makes this an explicit attack), stale cursors, consumed quotas and edited annotations. The spec doesn't say how to get back to "demo-ready" in minutes, or whether that's possible without recreating the cluster.
   - Suggestion: specify three levels.
     - `make demo-reset`: re-apply canonical manifests (server-side apply with `--force-conflicts`, so edited annotations revert), delete and recreate the collab CRs (new UIDs, so empty data), and load fixtures. The fixtures: 3 gotchas, a pre-built `widgets` bundle uploaded by a seeding Job (so phase 5+ demos don't need a live-model seed-builder run), and an empty `alerts` channel. Also clear quota counters (`POST /v1/admin/reset-quotas`, viewer/admin token) and delete proxy-created kagent sessions via the controller's `DeleteSession` as their owners. Target: under 2 minutes, no pod restarts.
     - `make demo-reset-hard`: scale the proxy to 0, delete the PVC, then reapply.
     - `make demo-rebuild`: delete the kind cluster and recreate it from pinned versions and images. Measure and record its duration, about 15–30 min.

     Add a nightly CronJob, or a systemd user timer on this host, that runs `demo-reset` followed by the tier-2 smoke suite and posts the result.

9. **[major] Proxy restart behaviour toward in-flight MCP sessions and calls is unspecified** — §6.5 ("Proxy restarts: only the event ring buffer is lost"), §7.7.
   - Problem: the `Mcp-Session-Id` → principal binding is presumably in memory, so it is lost on restart.
     - Every runtime then holds a stale session ID. Whether each harness's MCP client re-initializes on HTTP 404, as MCP streamable HTTP requires, is unverified. If one doesn't, all live agents of that harness break until their sessions end.
     - In-flight work is undefined too: long-polls, `a2a_send` between steps 7 and 8 (sent but provenance not recorded), notify debounce windows (`notify_state` is persisted, but is a pending window fired after restart?), and partial uploads (temp files on the PVC).
     - With `Recreate`, a restart has downtime. kind image pulls can make that minutes.
   - Suggestion: state the restart contract.
     - Persist MCP session bindings in SQLite, or make the binding stateless: an HMAC-signed session ID containing `session_principal`.
     - Run provenance insert *before* the controller call, as an intent row keyed by the deterministic message ID, and reconcile it on restart.
     - Sweep `objects/tmp/` on start.
     - Fire overdue debounce windows on start.

     Add chaos checks for each item (tier 4 below).

10. **[major] Soak-relevant resources have no bounds or TTLs** — §3.3, §8.3, §12.1.
    - Unbounded growth over 24 h+ of use:
      - `a2a_provenance` has no TTL;
      - `a2a_send_dedupe` expiry is stated, but nothing says who deletes the rows;
      - MCP session bindings;
      - SSE subscribers (each `/ui` tab and each port-forward reconnect);
      - `channel_cursors` for dead sessions, which needs an O(sessions) `all_creators` scan every 5 min per §6.1/§3.4;
      - the SQLite WAL, if any reader holds a transaction across a long-poll.
    - There is also a 24 h edge: after `a2a_send_dedupe` expires, reusing a `request_id` with *different* content reaches the controller with the same deterministic message ID. The controller answers `ErrIdempotencyConflict` → `ErrInvalidRequest` ("message ID was already used with a different request", `go/core/internal/service/session/interactions.go:453`). §8.2 maps that to `invalid_argument`, not `conflict`.
    - Suggestion: add a "Resource bounds" table with every in-memory and on-disk structure, its bound and its eviction rule:
      - SSE: a slow-subscriber drop policy, max 32 subscribers;
      - long-polls: never hold a SQLite transaction while waiting;
      - WAL: `PRAGMA wal_autocheckpoint`, plus a periodic `wal_checkpoint(TRUNCATE)`;
      - metrics: a goroutine-count gauge;
      - the controller's message-ID conflict: map it to `conflict`.

11. **[major] No metrics, dashboards or alerting; "it broke" has no evidence path** — §12, §14.6 (metrics deferred).
    - Problem: §14.6 defers Prometheus counters, but a day-long shared environment needs them more than the demo graph does. Today a maintainer report becomes "scroll stdout of a pod that may have restarted".
    - Evidence: the kagent Makefile already has `kagent-addon-install` (Prometheus, Grafana, metrics-server). Substrate ships an SLO and alert guide (`substrate/docs/guides/slos-and-alerts.md`) and a metrics registry (`docs/metrics/registry/metrics.yaml`).
    - Suggestion: un-defer a minimal `/metrics`:
      - tool calls by tool, code and decision;
      - latency histograms;
      - controller call errors;
      - quota refusals;
      - live sessions per root and owner;
      - SQLite size and WAL size;
      - PVC bytes used;
      - goroutines, fds and RSS (from the Go collector);
      - SSE subscribers;
      - JWKS refresh failures.

      Ship one Grafana dashboard JSON and 6–8 alert rules: proxy not ready, `upstream_error` rate, `internal` > 0, PVC > 80%, WAL > 256 MiB, goroutines growing, actor-capacity 503s, and spend near cap. Add `make demo-evidence` (runbook below). Give each tool call a request ID returned in the error object (`details.request_id`), so a maintainer's report can be grepped.

12. **[major] PVC "5 Gi" is not enforced on kind, and objects can fill the host disk** — §9.2, §6.4.
    - Problem: kind's `standard` StorageClass is rancher local-path, a hostPath directory inside the node container with no quota. With the defaults (5 versions × 256 MiB × N stores), plus temp files from killed uploads, writes land on the Docker host's filesystem. On this host that is the WSL2 VM disk. Disk exhaustion would take down kagent's Postgres and Substrate snapshots too, not just the proxy.
    - Suggestion:
      - Enforce a proxy-side byte budget (`limits.maxObjectStoreBytesTotal`, default 2 GiB) and return `quota_exceeded` above it.
      - Keep 10% free-space headroom checks in `/readyz`, and expose them as a metric.
      - Run a "disk full" chaos test with a small loopback-backed PV, or a `limits.maxObjectStoreBytesTotal` of 50 MiB.
      - State what SQLite does on `SQLITE_FULL`: `internal`, `retryable: true`, and readiness flips.

13. **[minor] §6.5 lifecycle table misses several cases the testers will try**
    - Missing cases:
      - delete a CR while a `channel_read` long-poll or an object download is in flight;
      - delete and recreate within the informer lag, where a call races to the old UID;
      - delete the CRD itself;
      - delete the target `Agent`, or its namespace, while provenance points at it;
      - change `notify[].agent` while a debounce window is pending;
      - lower `retention.maxMessages` below a live cursor (§6.5 says it trims "on the next publish"; a read before the next publish still sees old messages, and that should be stated);
      - restore a deleted CR from GitOps (new UID, so data loss, which is surprising under GitOps and should be a documented footgun);
      - edit `spec` without a `generation` bump on the annotation path (`policy_changed` should still fire).
    - Suggestion: add rows and one check each in tier 3.

14. **[minor] Several §13 open questions can be closed or sharpened from source**
    - Closable:
      - **OQ 12**: yes. `scripts/kind/kind-config.yaml:21-25` enables `ClusterTrustBundle`, `ClusterTrustBundleProjection` and `PodCertificateRequest`.
      - **OQ 4**: the e2e suite calls `SessionService` over gRPC on the controller endpoint with `x-user-id` metadata (`session_sharing_test.go:27`), on port 8083.
      - **OQ 5 (first half)**: `database/sessions.go:149` sets `ContextId = Id` on creation, and `resolveSend` rejects mismatched contexts (`interactions.go:435`).
      - **OQ 6**: a send to a busy session retries the dispatch reservation for up to **10 s**, then returns `ErrSendNotAccepted` (`ErrUnsupportedOperation`, ErrorInfo `reason: KAGENT_SEND_NOT_ACCEPTED`, `retryAfterMs: 100`) (`interactions.go:216-247`). That 10 s matches the proxy's `requestTimeout: 10s` exactly, so the proxy will often time out at the same instant. Set `requestTimeout` > 10 s, or budget for it, and map that reason to `target_unavailable` with `retryable: true`.
    - Sharpen **OQ 7**: kagent quiesces idle sessions by suspending the actor to a VOLUMES snapshot (`service/session/quiescence.go`, `workflow.go:56-90`). Session-level `Suspend` "has no public Session RPC" (`workflow.go:101-103`). So the §11.4 check "a subscriber session is suspended" can't be driven directly. The driver must wait for the Substrate actor to reach `ACTOR_STATE_SUSPENDED`, as the kagent e2e `findSubstrateActor` helper does. Specify that.
    - Sharpen **OQ 11**: add the request-parking budget (5 s default, `request-parking.md`) and the Envoy ext_proc timeout as factors for large downloads to a resuming actor.

15. **[minor] Abuse cases in §4.5's threat model have no checks**
    - Problem: §4.5 names "a compromised or prompt-injected agent session" as *the* attacker, but §11 has only three identity negatives (§11.1).
    - Suggestion: add a tier-3 abuse suite (list below). All of it is drivable with the driver-controlled stub, because the stub *is* the compromised agent.

16. **[minor] Checks that are not deterministic or not observable as written**
    - Weak spots:
      - §11.2 "appear in the UI under the originating user": automate it via `ListSessions` as that user; keep the UI glance manual.
      - §11.2 "within the budget": define the tolerance, e.g. ≤ `wait_seconds` + 1 s.
      - §11.4 "exactly one triage session": wait debounce + 2 × poll interval, then assert the count stays 1 for 30 s more.
      - §11.5 rule flips: they rely on informer propagation. Assert "within 5 s", and define that as the SLO instead of "next call".
      - §11.6 "bytes never appear in a tool result or event": implement as a canary test that uploads random bytes containing a unique 32-byte marker, then greps every event, decision-log line and recorded model request for it.
      - §11.8: "shows every event type" needs a Playwright test against `/ui` with a fixed event fixture.

17. **[minor, outside lens] Annotation-borne policy has no admission feedback**
    - Problem: §4.3 makes invalid annotations grant nothing with only a `policy_invalid` event. Maintainers will hand-edit annotations, and a typo silently denies.
    - Suggestion: also surface it as a Kubernetes Event on the Agent (`kubectl describe agent` is where a k8s admin looks), and in `collab_list` for the target.

## Gaps and question menu

1. **What is the stub-model contract?** Suggested: a driver-controlled turn server (finding 2), backed by `mockllm` for the static cases. A test ID in the first user message routes it. A model recorder captures every request, and assertions read tool results from recorded requests plus `/v1/events`.
2. **Can tests bypass the model entirely?** Suggested: yes, for an integration tier. Run the proxy in-process with:
   - an `httptest` OIDC issuer and JWKS (mint actor-shaped JWTs);
   - a fake controller implementing `ListSessions`, `SendMessage` and `GetTask` with injectable delays and errors;
   - envtest for the CRDs.

   This covers about 70% of §11 in seconds, with no kind. Specify that `authn` and `controller client` are interfaces for this purpose.
3. **What are the test tiers and their gates?** Suggested: see "Proposed test plan" below.
4. **How do several maintainers share the environment?** Suggested: namespace per maintainer plus a distinct user ID each. Say so in a README banner and in `/ui`.
5. **Who has kubectl, and with what role?** Suggested: a `collab-maintainer` ClusterRole kubeconfig; admin is kept by the host owner; a separate breakable namespace or cluster for chaos volunteers.
6. **How do we reset?** Suggested: `demo-reset` (< 2 min), `demo-reset-hard`, `demo-rebuild`, with fixtures for gotchas and the bundle (finding 8).
7. **What protects real-model spend?** Suggested:
   - a provider-side budget;
   - per-owner and global session caps in the proxy;
   - an LLM gateway token/min limit;
   - a hot kill switch;
   - default demo agents on a cheap model, with the expensive model opt-in per maintainer namespace;
   - a spend gauge if the gateway exposes one.
8. **What are the capacity numbers?** Suggested: measure in phase 1 the maximum concurrent actors on the kind node, and set `maxSessionsPerRoot` and `maxLiveProxySessions` below it. State host requirements (`nproc`, RAM, disk).
9. **What is the restart contract?** Suggested: MCP sessions survive or are re-initialized cleanly; overdue notifies fire; temp files are swept; provenance intent is reconciled (finding 9).
10. **What is the quota scope?** Suggested: live sessions or a sliding window, with remaining budget in `/v1/state` and a reset endpoint (finding 4).
11. **How is a "it broke" report triaged?** Suggested: `make demo-evidence SINCE=30m` collects:
    - proxy logs from the current and previous container (`--previous`);
    - `/v1/state`;
    - the last 10k events (dumped from the ring);
    - `sqlite3 .dump` of provenance, quota and notify_state;
    - `kubectl get` of collab CRs, Agents and events in all collab namespaces;
    - controller and egress-gateway logs filtered by session IDs found in the decision log;
    - Substrate actor states;
    - the Grafana snapshot link.

    It tars everything to `/home/claude/src/kagent-collab/evidence/<ts>.tgz`. No secrets: the viewer token and ModelConfig secrets are excluded.
12. **What is in the 24 h soak?** Suggested: a scripted traffic generator (CronJob or a systemd timer on the host) running scenario A and C on the stub every 10 min, plus a live-model run every 2 h. It also adds a CAS storm and a channel burst hourly. Pass criteria are under tier 5 below.
13. **What happens across the 24 h channel retention boundary and the 24 h dedupe expiry?** Suggested: tests with `maxAge: 2m` and a dedupe TTL of 2 m in a test config, so the boundary is checked in minutes, not days. Make the TTLs configurable for that purpose.
14. **Is `/ui` safe with several viewers on flaky port-forwards?** Suggested: SSE resume via `Last-Event-ID` against the ring; drop slow clients; max-subscriber limit.
15. **How does a maintainer tell the proxy's own config?** Suggested: `/v1/state` includes the effective config (limits, enforce list, version and git SHA), so reports state what was running.
16. **What does the proxy do when kagent Postgres or Substrate is down?** Suggested: `/readyz` false; tools return `upstream_error retryable`; no data-path writes are lost. Add a chaos check.

## Proposed test plan

Tiers. Each tier lists its scope, how it runs, and its gate.

**T1 Unit (`go test ./...`, < 1 min, every commit).**
- Policy matcher: a table test mirroring the upstream `RuleAllows` cases, plus the `agent-sessions` ⊇ `caller-sessions` extension.
- Selector edge cases: empty selector, `matchExpressions`, a label removed mid-cache.
- Key and name validators: exhaustive alphabet, 1/256/257 bytes, `..`, a leading `/`, `//`, a trailing `/`, Unicode homoglyphs, NUL, `%2F`.
- Error mapping (§8.2), including `KAGENT_SEND_NOT_ACCEPTED` and `ErrIdempotencyConflict`.
- UUIDv5 message IDs; the cursor state machine; retention trimming; debounce timer logic with a fake clock; CAS semantics; the blob temp-file/rename path with fault injection.

**T2 Integration, in-process (< 3 min, every commit; no kind).**
- Fake issuer and JWKS, fake controller and envtest.
- All §11 functional checks that don't need a real runtime.
- JWT negatives:
  - `alg: none`;
  - HS256 signed with the public key;
  - an unknown `kid` flood (assert the refetch rate limit);
  - expired, `nbf` in the future, wrong `aud`, audience arrays;
  - a `worker-for-actor` token;
  - `sub` not matching `actorName`;
  - a session-shaped actorName for a nonexistent session.

**T3 e2e on kind via the stub, all three harnesses (about 20 min, on PR and nightly).**
- The §11 checks for the current phase.
- The abuse suite:
  - a forged `[collab]` text and a forged `collab.kagent.dev/caller` metadata, sent directly by a human and by an agent (assert the proxy-generated envelope is always first and distinguishable);
  - an agent passing `X-User-Id` and `Mcp-Session-Id` from another session;
  - an MCP session replay after the owning session is deleted (works for ≤ 60 s, then `unauthenticated`; assert that bound);
  - a JSON-RPC batch, a huge argument object, deep nesting, a 64 KiB + 1 payload at every limit, and a multi-MB body without Content-Length (expect `too_large` before buffering);
  - `wait_seconds` of -1, 26 or 1e9, and a float;
  - `max: 0` or 101;
  - `page_token` tampering;
  - 10,000 keys, then the 10,001st (`quota_exceeded`), plus `memory_list` paging over 10k with concurrent writes (no duplicates or skips across pages, or the documented weaker guarantee);
  - a CAS storm: 50 concurrent writers × 100 rounds on one key (exactly one winner per version; no `internal`; no SQLITE_BUSY leaking out);
  - a notify storm: 1,000 publishes in 1 s (one window, one session; the rate cap holds over 11 windows);
  - depth = `maxDepth` allowed and `maxDepth` + 1 refused; fan-out of exactly 20 then the 21st refused, both in parallel (the race on the counter);
  - an agent asking `object_upload` for another store's URL then PUTting to a third (policy checked on the path, not the token);
  - path traversal in `{object}` and `{store}`;
  - a direct curl to the controller from a session's shell (it reaches the controller with an actor JWT; document what it can do);
  - prompt-injection payloads in memory and channels, asserting nothing in the proxy changes behaviour. Model obedience is the live tier's job.

**T4 Chaos (about 45 min, nightly on a dedicated cluster; never on the shared demo during working hours).**
- Proxy kills:
  - `kubectl delete pod` mid-upload (no visible version; temp file swept);
  - mid-download (client gets a short read; `curl -f` fails, so the checksum still matters);
  - mid-debounce (window fires after restart, exactly once);
  - mid-`a2a_send` between dispatch and provenance;
  - during 20 long-polls (all return or error cleanly; agents recover on the next call; MCP re-init works on every harness).
- Controller restart during `a2a_get_task` polling.
- Postgres restart.
- IdP JWKS rotation via `kubectl ate admin` (`substrate/docs/guides/actor-jwts.md` §"Signing keys and rotation"): no auth gap beyond the documented window.
- IdP unreachable (cached JWKS keeps working; readiness reflects it).
- PVC full with a small budget.
- Informer disconnect (API server restart in kind via `docker restart kagent-control-plane`).
- Full `docker restart` of the kind node (everything comes back with no manual step: the proxy, PVC data, port-forwards documented as needing a restart).
- Host reboot (systemd user units restore port-forwards and the soak driver).

**T5 Soak (24–72 h, before opening to maintainers, then continuously on the shared environment).**
- Load: stub traffic every 10 min plus an hourly storm plus a live-model smoke every 2 h.
- Pass criteria (from `/metrics`):
  - RSS growth < 10% after the first hour;
  - goroutines flat (± 50);
  - fds flat;
  - WAL < 64 MiB after checkpoints;
  - SQLite size consistent with retention (channel rows ≤ `maxMessages` × channels);
  - provenance and dedupe rows bounded;
  - event ring at 10k with seq monotonic;
  - SSE subscriber count returns to 0 when viewers close;
  - zero `internal`; `upstream_error` < 1%;
  - scenario success rate 100% on the stub;
  - session-cache hit rate as expected (TTL actually expiring: count controller `ListSessions` calls per minute).
- Cross the 24 h channel `maxAge` and dedupe TTL naturally at least once.

**T6 Live-model smoke (manual or scheduled, budget-capped).**
- Scenarios A and C on each harness, each with a spend ceiling per run.
- Record tokens and wall time, and check that the agents follow prompt guidance: `if_version` use, `after` use, and treating `[collab]` as non-user.

**Entry/exit per phase.**
- Entry: the previous phase's T1–T3 are green, and this phase's §13 spikes have answers recorded.
- Exit:
  - T1–T3 green on all harnesses;
  - the T4 subset for components added in this phase is green;
  - a 4 h mini-soak is green;
  - `demo-reset` returns the environment to a green T3 smoke in < 2 min;
  - the demo script has been dry-run once on a live model within budget.
- Before inviting maintainers (after phase 4 at the earliest), additionally:
  - 24 h soak green;
  - full T4 green;
  - per-maintainer namespaces and kubeconfigs issued;
  - dashboards and alerts live;
  - spend caps verified by deliberately hitting them.

## Runbook outline (to add as a spec section or `docs/demo-ops.md`)

1. **Topology and access:**
   - cluster and namespaces;
   - who holds admin;
   - how to get a maintainer kubeconfig and user ID;
   - port-forward helpers as systemd user units: UI, proxy `/ui`, Grafana.
2. **Health at a glance:**
   - the Grafana dashboard;
   - `make demo-status` (readyz of the proxy, controller, IdP and Substrate; PVC use; quota state; last soak result);
   - the alert routing during the day (where alerts land: a desktop notification or a GitHub issue via `gh`).
3. **Common failures → action:**
   - `quota_exceeded`: show the budget, then reset quotas;
   - actor-capacity 503: lower fan-out or scale the WorkerPool;
   - `unauthenticated` storm: JWKS or issuer, check the IdP;
   - `upstream_error`: controller or Postgres;
   - notify silent: check the annotation, `policy_invalid`, and the rate cap;
   - disk: check PVC use and object retention.
4. **Reset levels:** `demo-reset`, `demo-reset-hard`, `demo-rebuild`, with expected durations and what each destroys.
5. **Evidence collection:** `make demo-evidence SINCE=…`, where it goes, and what to attach to an issue (request ID, session ID, timestamp).
6. **Kill switches:** disable A2A, disable notify, switch all demo ModelConfigs to the stub.
7. **Change control:** who may change the proxy ConfigMap or image; a version banner in `/ui` and `/v1/state`.
8. **Daily routine:** nightly reset plus a T3 smoke; morning check of the dashboard and the spend; weekly rebuild from pinned versions.

## Likely tensions with other roles

- **Demo/sales expert:** wants one shared namespace, `admin@kagent.dev` everywhere, and a live-model wow moment. I want per-maintainer namespaces, a cheap default model, caps that sometimes refuse, and a reset that wipes "learned" gotchas. Compromise: the canonical demo runs in `kagent`, and maintainers get their own namespaces.
- **Architect / kagent expert:** I push to un-defer metrics, persisted MCP bindings, a global session cap and an admin reset endpoint. They grow the "target size" (§1) and the proxy surface beyond what maps to core. Argue these are ops scaffolding that core gets from the controller for free.
- **Infrastructure specialist:** the kind single node, local-path storage, and the WorkerPool size versus fan-out. They may prefer a bigger cluster to my capacity caps.
- **Substrate expert:** chaos on the IdP or router may hit Substrate bugs that aren't ours. We need agreement on which failures the demo must survive versus document.
- **UI designer:** `/ui` must show quota budgets, the version banner and request IDs for bug reports, which competes with a clean graph.
- **Agent developer:** a driver-controlled stub means test agents aren't "real" agents. Prompt-guidance compliance is only measured in T6, under a budget.
- **K8s API-conventions expert:** Kubernetes Events on Agents for `policy_invalid`, and status on CRs showing quota or bytes used, may stretch what a proxy should write to another controller's objects.
