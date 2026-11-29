# Architect review of spec v0.2

## Verdict

I would not hand this spec to two or more builders as it stands. It defines external contracts well: tools, errors, CRDs, access rules and config. It does not define internal ones: there are no package boundaries, no Go interfaces, no transaction rules and no restart or recovery behaviour, so every builder would invent them differently. Three verified platform facts would change the A2A forwarder's design. Session creation runs synchronously inside `SendMessage`. Core's `/mcp` is stateless. A session admits only one dispatch at a time. Confidence: high on the gaps, medium-high on the source-backed findings (read from code, not run).

## Strengths

- The component table (§3.1) separates "owns" from "does not own" and keeps policy out of the stores. That is the right shape.
- Data is keyed by resource UID (§3.3), and the lifecycle (§6.5) follows from it. This keeps reconciliation simple and avoids finalizers.
- Memory semantics deliberately mirror JetStream KV revisions and CAS (§6.3), so the tool contract will survive a backend swap.
- Identity comes only from verified data (§4.1), and every request is authenticated on its own (§7.7).
- Phases are cumulative, with per-phase checks (§11). Open mode (§4.2) lets the data path land before policy.
- The deterministic A2A message ID (UUIDv5 of caller session and `request_id`, §8.3) correctly uses the controller's message-ID idempotency (`PrepareSend` → `reserveDispatch` / `ErrMessageAccepted`, `go/core/internal/service/session/interactions.go:165`).
- §0.3 names real extension points. They exist exactly as described: `Options.SetupWithManager`, `ExtraMigrations`, `GRPCServices`, `MethodPolicies` and `MCPExtensions` in `go/core/pkg/app/app.go:98-132`.

## Findings

1. **[blocker] No internal interfaces, so parallel work is impossible** (§3.1, §3.2)
   - **Problem:** §3.1 lists components but no package, no Go interface, no shared types (Principal, Decision, Request, Event) and no direction of calls. Many questions are left open:
     - Who calls the policy engine: the MCP layer or each service? §3.1 says the MCP layer makes no decisions and the forwarder "asks the engine first". That implies every service calls the engine, but this is never stated.
     - Who builds the `/v1/state` snapshot, which reads every store?
     - Who owns the Agent informer? The identity resolver needs labels in phase 0, the policy engine needs annotations, and `collab_list` needs Agent descriptions in phase 1. Yet the "CRD reconciler" only arrives in phase 2.
     - How do the HTTP object endpoints (§7.6) share authorization with `object_fetch`?
   - **Suggestion:** add a §3.5 "Internal contracts" with the package layout and interfaces proposed at the end of this review. Fix the call direction as `mcp` → service → (`policy`, `guard`, store), with stores policy-free. Move the shared kube cache (Agent, AgentChannel, AgentMemory, AgentBlob informers via one controller-runtime manager) to phase 0. Define the policy `Request` type completely in phase 0, so the phase 2-3 call sites do not change when phase 4 switches rules on.

2. **[blocker] Session creation can exceed the tool budget, and the `a2a_send` contract cannot return IDs during a cold start** (§5.4 steps 6-9, §7.2, §8.4)
   - **Problem:** a create (no `contextId`) runs the entire actor create workflow inside the `SendMessage` request, before any dispatch.
   - **Evidence:**
     - `resolveSend` calls `s.sessions.Create` (`interactions.go:428`).
     - `Service.Create` calls `s.workflow.Create` synchronously (`service/session/service.go:129`).
     - The workflow is bounded by `RuntimeOperationTimeout = 2 * time.Minute` (`internal/database/runtime_instances.go:135`).
     - The session is then rejected if it is not `READY` (`interactions.go:440`).
   - **Impact:** the proxy's 10 s controller timeout and 25 s tool budget can both expire before a session ID exists. `a2a_send` with `wait_seconds: 0`, the fan-out pattern in §7.2, then has nothing to return.
   - **Suggestion:** make creation a durable, asynchronous send job:
     1. `a2a_send` inserts a `send_jobs` row (state `pending`) and returns `{request_id, state: "pending"}` if the job does not finish within the budget.
     2. `a2a_get_task` accepts `request_id` in place of `session_id`/`task_id` until the job knows them.
     3. A worker drives the job with retries. Use `CreateSession` (gRPC, request-ID deduped, `proto/kagent/api/v1/sessions.proto:19`), then `SendMessage` with `contextId`.
   - The worker should also retry `KAGENT_SEND_NOT_ACCEPTED` (`ErrUnsupportedOperation` with `retryAfterMs: 100`, `interactions.go:246`) within the budget, as the kagent CLI does (`cli/internal/commands/session/invoke.go:204`). Today §8.2 hands that straight back to the model as `target_unavailable`.

3. **[blocker] Provenance is written after the send, which opens a loop-guard bypass** (§5.4 step 8, §5.5)
   - **Problem:** with `returnImmediately=true`, the child session's model can already be running and calling `a2a_send` before step 8 records its provenance. A child with no provenance gets depth 0 and becomes its own root (§5.5), so depth and fan-out limits reset. A crash between steps 7 and 8 leaves the same orphan permanently. That orphan also falls outside both send scopes (§4.3), so its creator can never talk to it again.
   - **Suggestion:**
     - Create the session first (`CreateSession`), commit the provenance row in the same SQLite transaction as the fan-out count check, and only then dispatch the message.
     - The fan-out count must count pending jobs too. Otherwise 20 parallel `wait_seconds: 0` sends all pass the check concurrently.
     - Notify does the same, with message ID `collab-notify-` + UUIDv5(channel UID, entry key, `from_seq`), so a retry after restart dedupes at the controller.

4. **[major] Step order in §5.4 is wrong in two places, and one target check is missing** (§5.4, §8.3)
   - **Dedupe runs too late.** It is step 5, after the loop guard (step 4). An exact retry of a create that consumed the last fan-out slot therefore gets `quota_exceeded` instead of its stored result. Dedupe lookup should run right after authentication. Policy should then be re-checked for a stored hit (or not: decide and state it).
   - **The policy scope needs data that arrives later.** The policy decision for `send` (step 3) depends on the target session's provenance, which decides `caller-sessions` versus `agent-sessions`. That lookup is only implied at step 6.
   - **Missing check.** Nothing verifies that `session_id` belongs to `target_agent`. Otherwise a grant on Agent A authorizes a send to a session of Agent B, which the controller then rejects with `ErrUnauthorized` "context does not belong to this Agent" (`interactions.go:80`). §8.2 maps that to `permission_denied` and logs it "as a configuration fault", which is wrong.
   - **Suggestion:** the forwarder computes the scope from provenance, checking `prov.target_agent == target_agent`, and passes it into a pure policy engine as `Request{Resource: "caller-sessions"|"agent-sessions"}`. Write the step list as a table: step, component, inputs, error code, whether an event is emitted.

5. **[major] MCP session binding has no counterpart in core and breaks on restart** (§7.7, §11.1)
   - **Evidence:** core's `/mcp` runs `StreamableHTTPOptions{Stateless: true}` (`go/core/internal/mcp/server.go:141`).
   - **Problem:** the proxy's in-memory `Mcp-Session-Id` binding is a component that will not migrate. It is also lost on every `Recreate` restart, when clients holding a session ID get errors. How each harness reacts to that is unknown.
   - **Suggestion:** run the proxy stateless, like core. Per-request JWT authentication already gives the security property. Drop the binding and the replay check in phase 0, or reduce it to "stateless: any `Mcp-Session-Id` is ignored".

6. **[major] Concurrency and transactions are unspecified** (§3.3, §6, §8.5)
   - **Problem:** "single SQLite writer" is the only statement. Unstated:
     - The driver (`modernc.org/sqlite` or cgo `mattn`).
     - The connection pool: one writer connection plus a WAL reader pool, `busy_timeout`, `BEGIN IMMEDIATE`.
     - The transaction boundaries.
   - **Suggested per-operation transactions:**
     - `channel_publish`: allocate seq (`max+1`), insert the message, trim retention, open or extend `notify_state`. Commit, then wake readers.
     - `channel_read`: commit the cursor (`after` or `delivered_seq`) and select a batch, in one transaction. Two parallel reads by the same session (models do issue parallel tool calls) must serialise per cursor.
     - `memory_put`/`memory_delete`: check the version, bump `memory_meta.revision`, enforce the key count, write the row.
     - Object publish: `max+1` version, retention delete of rows, file deletion after commit (§6.4 currently says "file removed once no row references it" but not when).
     - `a2a_send`: insert the dedupe row first as `in_progress` under a unique key, so a concurrent duplicate waits rather than double-sending.
   - **Long-poll mechanics:** state that waiters never hold a transaction and wake from an in-process per-channel broadcast signalled after commit. Also state how the 25 s waits drain on SIGTERM. Recommend: return the current state at once and set `terminationGracePeriodSeconds` ≥ 30.

7. **[major] Notify and debounce are split across components with no interface, and restart behaviour is undefined** (§3.1, §6.2, §3.3 `notify_state`)
   - **Ownership is backwards.** §3.1 gives "notify and debounce" to the channel store, but notify opens a session through the A2A path, needs the policy engine (channel principal), the loop guard and `notify.owner`. A store cannot own that.
   - **Restart is undefined.** The spec does not say what happens to a pending debounce window or an in-flight notify send when the proxy restarts. `notify_state.pending_since` suggests persistence, but recovery is never described.
   - **Semantics are undefined:**
     - Is the window fixed from the first publish or trailing? §6.2 reads as fixed.
     - What happens to publishes that arrive while the notify send is in flight?
     - On a `deny` or `quota` outcome, is the window dropped, retried or kept?
     - Does an `access` or `notify[]` edit cancel a pending window?
   - **The key is positional.** `notify_state` is keyed by `notify_index`, so reordering `notify[]` silently reassigns pending windows and rate counters to a different Agent.
   - **Suggestion:**
     - Add a `notify` component. It owns timers rebuilt from `notify_state` on startup: fire at `pending_since + debounce`, or immediately if that is past.
     - It submits through the same send-job worker as finding 2.
     - Key it by a stable entry key (`agent ns/name`) or a required `notify[].name`.
     - State each outcome explicitly. Suggested: windows are fixed, at most one window in flight per entry, a deny or quota drops the window with an event, and messages stay readable.

8. **[major] The reconciler's sweep can delete live data** (§6.1, §6.5)
   - **Problem:** "a sweep at startup … deletes data whose UID no longer exists". If it runs before the informer caches have synced, it deletes every store. The sweep also covers:
     - cursors of "ended" sessions, which needs controller session lookups (O(sessions), §3.4), with "ended" undefined (suspended is not ended);
     - expired `a2a_send_dedupe` rows;
     - stale provenance;
     - orphan object files and temp files from interrupted uploads.

     None of this is assigned.
   - **Suggestion:** gate the sweep on `cache.WaitForCacheSync`, and treat a UID as live if it is either cached or confirmed by a live GET. Define "ended" as the controller reporting the session deleted or not found. List every sweep target with its owner and cadence. Write the reconciler as a controller-runtime `Reconciler` on a manager, not raw informers, so it moves into core's manager through `SetupWithManager` unchanged.

9. **[major] The core-migration mapping is too coarse for storage** (§0.3 row "SQLite and files on a PVC → JetStream, S3")
   - **What the mapping misses.** Half the SQLite tables are control-plane metadata, not data: `a2a_provenance`, `a2a_send_dedupe`, `notify_state`, `object_versions` and arguably `channel_cursors`. In core these belong in Postgres through `ExtraMigrations`, which is Postgres-specific (`pkg/migrations/runner.go:37`: `Schema`, `pgxpool`), not in JetStream or S3. The SQLite DDL will not port as-is.
   - **Where JetStream KV diverges from the memory contract:**
     - `updated_by` has no per-entry metadata slot, so it would need a value envelope.
     - `/`-prefix listing is not a native subject wildcard, since subjects are `.`-delimited, so it would need a key scan or a `/`→`.` mapping.
     - `page_token` pagination has no native equivalent.
     - Deletes leave tombstones, which makes `maxMemoryKeys` counting differ.
   - **Where JetStream streams diverge from the channel contract:**
     - Per-(channel, session) cursors become durable consumers.
     - "Commit the previous batch without `after`" needs proxy-side state.
     - Notify and debounce have no JetStream counterpart. They stay in the access layer and need leader election once there are replicas.
   - **S3 needs an index.** A version visible "only once its row exists" needs a metadata database.
   - **Suggestion:** split the storage interfaces now into `MetaStore` (relational: provenance, jobs, dedupe, notify, cursors, object index) and data backends (`KV`, `Log`, `Blob`). Then expand the §0.3 table into one row per store interface with its core target.

10. **[major] The core mapping omits core features that overlap the proxy's design** (§0.3, §5.4, §7.2)
    - **Evidence:**
      - Core already has an `invoke_agent` MCP tool and the MCP tasks extension `io.modelcontextprotocol/tasks` (`internal/mcp/server.go:102,122`; `internal/mcp/tasks.go:21`).
      - A2A push notifications with signed JWT callbacks exist (`PushConfig` in `PrepareSend`, `interactions.go:146-163`; `pushSigner` and `/.well-known/jwks.json`, `pkg/app/app.go:383,446`).
      - Extension tools receive the verified actor principal: `auth.AuthSessionFrom(ctx)` → `Principal.RuntimeBinding{SessionID, CreatorID}` (`pkg/auth/auth.go:28-47,121`). That replaces identity-resolver steps 1-3, including the owner lookup.
    - **Questions for the mapping:**
      - Does `a2a_send` become `invoke_agent` plus policy?
      - Do `wait_seconds` polling and `a2a_get_task` become MCP tasks?
      - Could the proxy use push callbacks instead of `GetTask` polling? That would also give `a2a.reply` events (finding 11).
    - **Suggestion:** add these three rows to §0.3, and decide whether the prototype polls (simple) or registers a push callback (closer to core).

11. **[major] `a2a.reply` events need a background watcher that nobody owns** (§12.1, §3.1)
    - **Problem:** with `wait_seconds: 0` and a caller that never polls again, nothing observes completion. §3.1 lists "task polling" under the forwarder but only inside a call's budget.
    - **Questions:**
      - Is there a background task watcher?
      - How many goroutines does it run, and does it survive a restart?
    - **Suggestion:** a single watcher goroutine scans `send_jobs` in state `dispatched` every few seconds (or receives push callbacks), records the terminal state and emits `a2a.reply`. That state also serves `a2a_get_task` cheaply.

12. **[major] The live view's data contract is undefined** (§7.6 `/v1/state`, §12.1)
    - **What is missing:**
      - There is no `/v1/state` schema, and the event schema has no version.
      - Event `seq` resets on restart (the ring buffer is lost) with no epoch, so the UI and the test driver cannot detect the reset.
      - There is no SSE `id:`/`Last-Event-ID` resume.
      - The snapshot and the stream have no consistency rule.
      - Browser `EventSource` cannot set an `Authorization` header, so the viewer-token transport is unspecified.
    - **Unclear event model.** §4.4 step 6 says "emit a decision event … then act", but the §12.1 example carries post-action data (`version: 17`). Is it one event per call or two? `unauthenticated` denies have no resolvable subject.
    - **Suggestion:**
      - Version every event: `{"v":1, "epoch":"<boot uuid>", "seq":…}`, with the SSE `id` = `epoch:seq`.
      - `/v1/state` returns `last_seq`. The client applies events with `seq > last_seq` and refetches on an epoch change.
      - Emit one event per tool call after the outcome: `decision`, `outcome` (ok or error code), `rule` and `generation` (rule indexes are positional and change on edit).
      - Pass the token as `?token=` or a cookie set by `/ui`.
      - Publish JSON Schemas for both payloads, which the test driver validates against.

13. **[major] The test harness is not specified as a component with a contract** (§11.0)
    - **Questions for the stub model:**
      - Which OpenAI API subset does it serve (chat completions, streaming, `tool_calls`)?
      - What is the script format? How does the test ID reach the stub?
      - How does a script use values returned by earlier calls, such as the `session_id` and `task_id` that the next `a2a_get_task` needs? This needs templating.
      - How do MCP tool names appear to the model under the kagent harness (prefixing)?
    - **Questions for the driver:**
      - How does it correlate events with a test? Suggest: every session started by a test carries its test ID, and the driver filters by the session tree.
    - **Time and lifecycle controls needed:**
      - The 10 s debounce and `maxAge: 24h` retention need an injectable clock or config overrides per test channel.
      - The "suspended subscriber" check (§11.4) needs a way to force suspension. Core's comment says `Suspend` "has no public Session RPC" (`service/session/workflow.go:100-103`), so the check depends on an idle-timeout setting that has not been identified.
    - **Suggestion:** a §11.0.1 giving the stub's script schema, the driver's API (`StartSession`, `ApplyYAML`, `AwaitEvent(filter, timeout)`, `ToolResults(session)`) and the test-only config knobs.

14. **[minor] Several identity-resolver behaviours are unstated** (§3.1, §4.1, §8.4)
    - No single-flight on a cache miss: N parallel calls from a new session cause N `all_creators` scans.
    - No statement that misses are not negatively cached: a just-created session must resolve on its first call.
    - The cache key and TTL behaviour when the Agent is deleted are undefined.
    - The Agent label lookup comes from the informer and is not cached separately. Say so.

15. **[minor] No schema migration story across phases** (§3.3)
    - Tables arrive per phase on a persistent PVC. State that the proxy embeds versioned migrations (`PRAGMA user_version`) and applies them on start, or that the PVC is wiped between phases.

16. **[minor] Config reload is unstated** (§9.3)
    - `policy.enforce` changes between phases. Say it is read at startup only, so a restart is needed and the `Recreate` downtime applies.

17. **[minor] Retention by age has no trigger on a quiet channel** (§6.2)
    - `maxAge` trims only "on the next publish" (§6.5), so a quiet channel keeps expired messages and `truncated` never fires. Add age trimming to the 5-minute sweep.

18. **[minor] `Ready` means little and is never `False`** (§6.1)
    - `Ready` for memory and channel is "seen". State when it is `False` (for example, the objects directory is not writable) and that status updates go through `Status().Patch` with `observedGeneration`.

19. **[minor, outside lens] Controller-side timeouts collide with the proxy's** (§8.4)
    - `reserveDispatch` waits up to 10 s for a busy session (`interactions.go:217-241`). That is the same as `kagent.requestTimeout`, so a send to a busy session (open question 6) times out on the proxy side with an ambiguous result instead of the clean `KAGENT_SEND_NOT_ACCEPTED`.
    - Set the request timeout above 10 s, or cap it by the budget minus the margin.

## Diagrams: what each placeholder must show

| Placeholder | Must show |
| --- | --- |
| §0.1 four primitives | The four primitives as boxes with who writes and who reads each, one line of semantics each (ordered log + cursors; versioned KV + CAS; immutable versions; session to session), and the proxy as the single access point. |
| §0.3 prototype vs core | Two side-by-side stacks. Prototype: runtime → egress (JWT) → collab proxy → controller (`X-User-Id`) → router → actor. Core: runtime → egress → controller `/mcp` (`MCPExtensions`) → `PrepareSend` with policy → router. Each proxy package is coloured by where it lands: `runtimeauth`, controller service, Postgres `ExtraMigrations`, JetStream/S3, manager reconciler. |
| §3 architecture | **Missing today: an internal component diagram.** Packages as boxes, arrows giving the call direction and interface name, data ownership per store, the event bus as a fan-in, and the external dependencies (IdP/JWKS, kube API, controller gRPC and A2A, PVC). Separately, the deployment view: namespaces, Services, ports, mounts. |
| §4.1 principal resolution | Flow: JWT verify → actor-name check → session lookup (cache, single-flight, controller) → Agent labels (informer). The three reject exits are each labelled `unauthenticated` with the cause logged. Also the channel principal entering from the notify component without a JWT. |
| §4.3 inline rules | One AgentChannel `spec.access` and one Agent annotation, with arrows from each subject to the principals it matches (name versus selector) and the implied resource. |
| §5.4 `a2a_send` sequence | Swimlanes: model/runtime, egress, `mcp`, `identity`, `a2a` service, `policy`, `guard`, `meta` store, job worker, controller, child actor. Mark the transaction boundaries, the point where the call returns `pending`, and the provenance-before-dispatch ordering. |
| §6.2 channel log | A seq line with retention trimming the left edge, per-session cursors (committed and delivered), the notify window opening at the first publish and closing at the debounce, and the `truncated` case. |
| §10.1 / §10.2 scenarios | Agents, sessions (× N), resources, numbered arrows by primitive, and the phase each arrow appears in. |
| §12.2 mock-up | Layout of graph and denials panel, node keys (session ID under its Agent; resource UID), edge styles per event type, and the reconnect/epoch indicator. |
| **New: send-job state machine** | `pending → creating → created → dispatched → terminal \| failed`, with retry edges, restart recovery and dedupe hits. |
| **New: notify sequence and restart** | Publish → window → timer → policy → guard → job → session → first read at `from_seq`, plus what is rebuilt from `notify_state` on startup. |
| **New: object upload** | Temp file → hash → limit check → fsync and rename → index transaction → retention delete, with crash points and their cleanup. |

## Recommended package layout and interfaces

```
cmd/collab-proxy/            main: config, wiring, manager start, graceful shutdown
internal/config/             typed config + validation (incl. test-only knobs)
internal/api/                shared types: Principal, ObjectRef, Verb, ErrorCode, Error
internal/authn/              Verifier: JWT → ActorClaims (JWKS cache, kid refetch)
internal/identity/           Resolver: ActorClaims → api.Principal (cache, single-flight)
internal/kagent/             SessionDirectory + A2AClient over the controller (gRPC/HTTP/JSON-RPC)
internal/kube/               one controller-runtime manager; typed cached readers for Agent + 3 CRDs
internal/policy/             pure: Parse(rules), Engine.Decide/Verbs, open/enforced mode
internal/guard/              loop/fan-out/notify-rate checks over meta store
internal/a2a/                Service (send, get_task, list_sessions) + JobWorker + TaskWatcher
internal/notify/             debounce scheduler; submits jobs as channel principal
internal/memory/ channel/ objects/   domain services: authorize → validate → store → emit
internal/store/              interfaces: MetaStore, KV, Log, Blob (+ storetest conformance suite)
internal/store/sqlite/       SQLite impl, migrations, single writer
internal/store/fsblob/       file-backed Blob
internal/reconcile/          Reconcilers for 3 CRDs (Ready), Sweeper
internal/events/             Bus, Ring, SSE handler, stdout sink, schema v1
internal/server/             HTTP mux: /mcp (stateless), /v1/*, /ui, health
internal/mcptools/           tool schemas → domain service calls; error mapping
internal/clock/              Clock interface (real + fake for tests)
test/stubmodel/  test/driver/  test/e2e/
```

Core interfaces. These are signatures, not prose. Stores are policy-free, the services are the only callers of `policy` and `guard`, and every interface has a fake for unit tests.

```go
type Principal struct { Kind string; Session, Agent, Owner, ActorUID string; AgentLabels map[string]string; Channel *ObjectRef }
type Verifier interface { Verify(ctx context.Context, bearer string) (ActorClaims, error) }
type Resolver interface { Resolve(ctx context.Context, c ActorClaims) (Principal, error) }
type SessionDirectory interface { // kagent controller, as owner where needed
    Lookup(ctx context.Context, sessionID string) (SessionInfo, error)  // owner, agent, state
    Create(ctx context.Context, owner string, agent ObjectRef, requestID string) (SessionInfo, error)
}
type A2AClient interface {
    Send(ctx context.Context, owner string, agent ObjectRef, msg *a2a.Message) (TaskRef, error)
    GetTask(ctx context.Context, owner string, agent ObjectRef, taskID string) (TaskStatus, error)
}
type Request struct { Object ObjectRef; Kind string; Resource string; Verb string }
type Decision struct { Allowed bool; Mode string; RuleIndex int; Generation int64; Reason string }
type Engine interface {
    Decide(ctx context.Context, p Principal, r Request) Decision
    Verbs(ctx context.Context, p Principal, obj ObjectRef) []string   // collab_list
    Explain(subject Subject, r Request) Decision                       // /v1/can-i
}
type Guard interface { ReserveCreate(ctx context.Context, tx MetaTx, parent Lineage) (Lineage, error); AllowNotify(ctx context.Context, entry NotifyKey) error }
type MetaStore interface { // relational control-plane state (→ Postgres in core)
    InTx(ctx context.Context, fn func(MetaTx) error) error
    // provenance, send_jobs, dedupe, notify_state, cursors, object index
}
type KV interface { // (→ JetStream KV)
    Get(ctx context.Context, store, key string) (Entry, error)
    Put(ctx context.Context, store, key string, val []byte, ifVersion *uint64, by string) (uint64, error)
    Delete(ctx context.Context, store, key string, ifVersion *uint64) (uint64, error)
    List(ctx context.Context, store, prefix, pageToken string, limit int) ([]KeyInfo, string, error)
    Drop(ctx context.Context, store string) error
}
type Log interface { // (→ JetStream stream)
    Append(ctx context.Context, ch string, m Message, ret Retention) (seq uint64, err error)
    Read(ctx context.Context, ch string, afterSeq uint64, max int) ([]Message, bool /*truncated*/, error)
    Bounds(ctx context.Context, ch string) (first, last uint64, err error)
    Wait(ctx context.Context, ch string, afterSeq uint64) <-chan struct{}
    Drop(ctx context.Context, ch string) error
}
type Blob interface { // (→ S3)
    Stage(ctx context.Context, store string, r io.Reader, max int64) (Staged, error) // sha256, size
    Commit(ctx context.Context, s Staged) error; Open(ctx context.Context, store, sha string) (io.ReadCloser, error); Remove(ctx context.Context, store, sha string) error
}
type Bus interface { Publish(e Event); Subscribe(ctx context.Context, afterSeq uint64) (<-chan Event, Snapshot) }
type Clock interface { Now() time.Time; AfterFunc(d time.Duration, f func()) Timer }
```

Each store interface ships with a conformance test suite (`store/storetest`). A later JetStream or Postgres implementation passes the same suite, which is what makes the §0.3 migration mechanical rather than aspirational.

## Gaps and question menu

1. Which package or component calls the policy engine, and with what `Request` type? *Suggested:* each domain service, with the type frozen in phase 0.
2. What does `a2a_send` return when session creation outlives the budget? *Suggested:* `{request_id, state: "pending"}`, with `a2a_get_task(request_id)` accepted.
3. Is session creation a separate `CreateSession` call before `SendMessage`? *Suggested:* yes, so provenance is committed before dispatch.
4. Is there a durable send-job table and worker, and is notify a client of it? *Suggested:* yes to both.
5. What happens on restart to pending debounce windows, in-flight notifies, in-flight creates, active long-polls and SSE clients? *Suggested:*
   - Windows are rebuilt from `notify_state`.
   - Jobs resume idempotently through deterministic message IDs.
   - Long-polls return current state on SIGTERM.
   - SSE clients see a new epoch.
6. What are the transaction boundaries per tool (finding 6)? Which SQLite driver and pool settings?
7. Is the debounce window fixed or trailing? What happens to publishes during an in-flight notify? Does a deny or quota drop the window?
8. Are `notify_state` entries keyed by position or by a stable key? *Suggested:* `notify[].agent` ns/name, unique per channel and enforced by CEL.
9. Is the sweep gated on cache sync? What is the full list of sweep targets, with owner and cadence?
10. Is there a background task watcher for `a2a.reply`, polling or push? *Suggested:* polling in the prototype, with push noted as the core path.
11. Is `/mcp` stateful or stateless? *Suggested:* stateless, matching core (`internal/mcp/server.go:141`).
12. What are the `/v1/state` JSON schema, the event schema version, the epoch and resume rules, and the viewer-token transport for `EventSource`?
13. Is it one event per call (after the outcome) or a decision event plus an action event?
14. What is the stub model's API subset and script format, including templating of prior results? What is the driver's API? What are the test-only config knobs (clock, debounce, retention, forced suspension)?
15. How are migrations versioned across phases on a persistent PVC?
16. Does `a2a_send` with `session_id` verify that the session belongs to `target_agent`? *Suggested:* yes, from provenance, before any controller call.
17. Is a dedupe hit re-authorized?
18. Does `collab_list` need `Engine.Verbs` (an inverse query)? §14.6 defers "what can X reach", but `collab_list` already is one per object. Say so.
19. Does the §0.3 mapping get one row per store interface (metadata → Postgres `ExtraMigrations`; KV → JetStream KV; Log → JetStream stream plus proxy-side commit state; Blob → S3 plus a Postgres index)?
20. Does §0.3 say how `a2a_*` relates to core's `invoke_agent` and the MCP tasks extension?
21. Graceful shutdown: what `terminationGracePeriodSeconds` value, and what drain order?
22. Is config hot-reloaded? *Suggested:* no, restart only.

## Likely tensions with other roles

- **Demo/sales expert:** the async send-job and `pending` state add a tool-contract concept and demo latency, against a simpler "send and wait". The cold-start reality (finding 2) forces it either way.
- **Agent developer:** a `request_id`-based `a2a_get_task` and a stateless MCP server change tool ergonomics. Agent developers may want fewer, richer tools, or MCP tasks.
- **Infrastructure specialist and tester/k8s-admin:**
  - Grace periods, PVC migration and a manager with leader election off.
  - The tester will want test-only knobs (fake clock, short debounce) that the infrastructure specialist may not want in the production config shape.
- **kagent expert:** may push to build in-tree via `MCPExtensions` from day one, which would make the SQLite layer moot. My interface split keeps both paths open.
- **UI designer:** wants a rich `/v1/state`, possibly with history. I want a minimal, versioned contract that the test driver can also validate.
- **Kubernetes API-conventions expert:** may object to the positional `notify[]` and rule indexes, and push for named entries. That agrees with finding 7.
- **Substrate expert:** owns open questions 1-3 and 12, which gate phase 0 regardless of the internal design.
