# KV store

The shared key-value store behind the `KVStore` CRD. Phase 2 (KV) adds it with open policy; phase 4 (enforcement for A2A, KV and channels) enforces `spec.access`. Names follow the [glossary](../glossary.md).

Related files: `crds.md` (the `KVStore` type and reconciler), `policy.md` (rule matching), `mcp-layer.md` (tool registration and the shared error object), `observability.md` and `ui.md` (the change feed consumers).

## What it is

- One logical store per `KVStore` object. A store holds string values under string keys.
- Every write gets a **version**, and writers can make a write conditional on the version they last read (compare-and-swap, `if_version`).
- Agents namespace their own keys inside a store, usually with a prefix. The store does not enforce any per-agent key ownership.
- Only the current value of a key is kept. There is no history and no watch tool for agents.
- Nothing survives a proxy restart.

## Backend: in-memory

The store is a Go map inside the proxy process, one map per store UID, guarded by one mutex per store.

Why not SQLite:
- Nothing needs to survive a restart (owner decision), so durability buys nothing.
- A map plus a mutex is linearizable per store with no extra work, which is all CAS needs.
- No driver, no CGO, no PVC, no schema migrations, and no file to clean up between demo runs.
- Tests run without a temp database.

The package (`internal/kv`) sits behind an interface, so a later backend (SQLite, JetStream KV) changes no tool contract. Versions and CAS follow JetStream KV semantics (`Create`, `Update(key, value, last)`), which keeps that swap cheap.

```go
type Store interface {
    Get(uid types.UID, key string) (Entry, error)
    List(uid types.UID, prefix string, limit int) ([]KeyInfo, bool /*truncated*/, error)
    Put(uid types.UID, key, value string, ifVersion *int64, by Writer) (Entry, error)
    Delete(uid types.UID, key string, ifVersion *int64, by Writer) (deleted bool, version int64, err error)
    Clear(uid types.UID) (cleared int, revision int64)
    Snapshot(uid types.UID) (revision int64, entries []Entry)
    Drop(uid types.UID)            // called by the reconciler on delete and in the sweep
}
type Entry struct {
    Key       string
    Value     string
    Version   int64
    UpdatedBy Writer    // {Agent "ns/name", SessionID}; admin and seed writes use Agent "collab/admin" or "collab/seed"
    UpdatedAt time.Time
}
```

Data is keyed by the `KVStore` `metadata.uid`, so deleting and recreating a store with the same name starts empty. A store's map is created lazily on first use; the reconciler only calls `Drop(uid)` (see `crds.md`).

## Versions

- Each store has a **revision**: an int64 that starts at 0 and goes up by 1 on every put, delete and clear.
- A key's `version` is the store revision of its last put. The first write in a fresh store gets version 1.
- `if_version: N` succeeds only if the key exists and its version is N.
- `if_version: 0` succeeds only if the key does not exist ("create").
- No `if_version` means an unconditional write.

## Keys and values

| Item | Rule |
| --- | --- |
| Key length | 1 to 256 bytes |
| Key alphabet | `[A-Za-z0-9._/-]` |
| Key shape | `/` separates hierarchy levels. No leading or trailing `/`, no empty segment (`a//b`), no `.` or `..` segment. |
| Value | UTF-8 string, at most 64 KiB. JSON is a convention, not checked. |
| Keys per store | At most 10,000 |
| Prefix listing | `prefix` is a plain byte prefix (not segment-aware), so `ab12cd34/` lists one session's keys and `incident/` lists all incidents. Results are sorted by key. |

Limits live in the proxy config under `limits.kv` (`maxValueBytes`, `maxKeys`, `maxListLimit`).

## Tool contracts

All four tools take `store` as `namespace/name` or a bare `name` (the caller Agent's namespace). Each returns one JSON text block; errors use the shared error object in `mcp-layer.md`.

Policy verbs: `kv_get` and `kv_list` need `read`; `kv_put` and `kv_delete` need `write`. In `open` mode everything is allowed. Policy is checked before the store is touched, and a denied call never reveals whether a key exists.

### kv_get

- Params: `store`, `key`.
- Returns: `{key, value, version, updated_by: {agent, session_id}, updated_at}`.
- A missing key is `not_found` (with `details.key`). That is the normal answer for "nothing here yet"; the tool description says so.

### kv_list

- Params: `store`, `prefix?` (default empty, meaning all keys), `limit?` (1 to 500, default 100).
- Returns: `{keys: [{key, version, updated_at}], truncated}`. `truncated` is true when more keys matched than `limit`. There is no pagination token; callers narrow the prefix instead (demo stores stay small).
- Values are not returned; call `kv_get` per key.
- An empty result is not an error.

### kv_put

- Params: `store`, `key`, `value` (string), `if_version?` (int64, 0 = must not exist).
- Returns: `{key, version, updated_at}` with the new version.
- On CAS mismatch: `conflict` with `details.current_version` (0 when the key does not exist). The caller re-reads and decides.
- Not idempotent. A retried conditional put whose first attempt succeeded returns `conflict`; the tool description tells the agent to re-read.

### kv_delete

- Params: `store`, `key`, `if_version?`.
- Returns: `{deleted, version}`. `version` is the store revision after the call.
- Deleting a missing key without `if_version` returns `{deleted: false}`, not an error.
- With `if_version`, a mismatch (including a missing key) is `conflict` with `details.current_version`.

### Errors

| Code | When |
| --- | --- |
| `invalid_argument` | Bad key (alphabet, length, shape), bad `store` name, `limit` out of range, `if_version` negative, value not UTF-8 |
| `not_found` | Store does not exist or is not `Ready`; `kv_get` on a missing key |
| `permission_denied` | `enforce` mode and no rule grants the verb (`details.verb`, `details.store`) |
| `conflict` | `if_version` mismatch (`details.current_version`) |
| `too_large` | Value over 64 KiB (`details.limit = "value"`); a put of a new key when the store holds 10,000 keys (`details.limit = "keys"`) |
| `unauthenticated` | Identity failures, from `identity.md` |
| `internal` | Proxy bug |

There is no `unavailable` here: the store makes no network calls.

## Put state machine (per call)

```
received
  -> validate args          fail: invalid_argument
  -> resolve store (ns/name -> UID, Ready)   missing: not_found
  -> policy check (write)   deny: permission_denied
  -> lock store
       if_version given?
         key absent and if_version != 0     -> conflict(current_version=0)
         key present and version != if_version -> conflict(current_version=v)
       new key and keys == maxKeys          -> too_large(keys)
       revision++ ; entry = {value, version=revision, by, now}
  -> unlock
  -> emit collab.kv.change (op=put)
  -> return {key, version, updated_at}
```

Delete and clear follow the same shape. The change event is emitted after the lock is released, in revision order (one emitter goroutine per store, fed from inside the lock).

## Seed entries

The PR scenario needs plausible tips already in `pr-tips`. Because the store is in memory, they are re-applied by the proxy itself, not written through a separate API:

- The proxy config has `kv.seeds`, a list of `{store: ns/name, entries: [{key, value}]}`. `make demo-seed` renders it into the proxy ConfigMap from `demo/kv-seeds.yaml`.
- When a store first becomes `Ready` (first use after a proxy start, or after the CRD is created) and after every admin clear, its seed entries are put unconditionally with writer `collab/seed`.
- Seeded keys use the prefix `seed/` (for example `seed/tips/error-handling`), so they never clash with session prefixes.
- `incident-registry` has no seeds.

## Demo stores

| Store | Access (enforced from phase 4) | Keys |
| --- | --- | --- |
| `kagent/pr-tips` | `pr-reviewer`: read, write | `seed/tips/<topic>` (seeded); `<sid8>/tips/<topic>` and `<sid8>/status` per session, where `<sid8>` is the session's `short_id`, the last 8 hex characters of the session UUID |
| `kagent/incident-registry` | `platform-incident-responder`, `edge-incident-responder`: read, write. Specialists: none. | `incident/<incident_id>` |

`incident/<incident_id>` values are JSON: `{incident_id, incident_type, summary, status: "active" | "resolved", owner: {agent, session_id}, dependents: [{alert, from_agent, noted_at}], opened_at}`. The edge responder adds itself to `dependents` with a CAS put (`if_version` = the version it read), which is the one place the demo shows CAS doing real work. Prompts are in `agents-and-harness.md`.

## Admin clear endpoint (demo only)

Used by the "Clear KV store" button (`ui-spec.md`, scenario C) and by `make demo-reset`.

- `POST /v1/admin/kv/{namespace}/{name}/clear`, no body.
- Auth: the same viewer/UI access as the rest of `/v1/*` on the proxy (see `ui.md`); it is not reachable from sessions, because the proxy's MCP origin only serves `/mcp` to actor-JWT callers and this path rejects actor JWTs. Not a security boundary; the demo is not secure.
- Effect: removes every key, bumps the revision once, then re-applies the store's seed entries.
- Response `200 {cleared, revision}`; `404 not_found` for an unknown store.
- Emits one `collab.kv.change` with `op=clear` (and one `op=put` per re-seeded key, writer `collab/seed`).
- Not a policy subject; it is the only non-agent write path besides seeding.

## Change feed for the visualizer

The visualizer shows KV contents live. Telemetry never carries values (they can be large and are demo content), so the feed has two halves:

1. **Change event.** Every successful mutation emits a span event and a structured log line named `collab.kv.change` on the current tool-call span, with attributes:
   `collab.store` (`ns/name`), `collab.key` (empty for clear), `collab.op` (`put` · `delete` · `clear`), `collab.version`, `collab.revision`, `collab.value_bytes`, `collab.session_id`, `collab.agent`, `trace_id` (the tool-call span's trace, for deep links). The KV component also hands the change to the live view directly (`liveview.Sink`, in-process), which refetches the snapshot below and pushes it to browsers over `GET /ui/api/events` (`observability.md`, `ui.md`). The live view never learns about KV changes from telemetry.
2. **Snapshot.** `GET /v1/kv/{namespace}/{name}` returns `{store, revision, entries: [{key, value, version, updated_by: {agent, session_id}, updated_at, trace_id}]}`, sorted by key. `trace_id` is the trace of the last write (empty for seed and admin writes). The live view refetches a store's snapshot whenever it gets a change for that store with a higher revision than it holds, and the UI loads it with the page snapshot. `GET /v1/kv` lists `[{store, revision, keys}]` for all stores.

Browser aliases (same handlers, because the EC2 ALB only routes `/ui/*` to the proxy; the `/v1` paths stay canonical): `GET /ui/api/kv/{namespace}/{name}` and `POST /ui/api/kv/{namespace}/{name}/clear`.

Denied calls are not KV changes; they appear as policy decision events (`policy.md`).

## Integration tests

Run against the real `internal/kv` package and the MCP layer, with identity and policy stubbed (a fixed caller, a table-driven policy stub), plus an informer fake for `KVStore` objects.

Happy paths:
- put then get returns the value, version 1, writer agent and session.
- Second put on the same key returns version = store revision; versions strictly increase across keys.
- `if_version: 0` creates; a second `if_version: 0` on the same key returns `conflict` with `current_version`.
- `if_version` = the read version succeeds; a stale one returns `conflict` and leaves the value unchanged.
- list with prefix returns only matching keys, sorted; `limit` truncation sets `truncated`.
- delete existing key returns `deleted: true`; get afterwards is `not_found`; delete again returns `deleted: false`.
- Two concurrent CAS puts with the same `if_version`: exactly one wins, the other gets `conflict` (run 100 times).

Errors and edges:
- Every key rule: empty, 257 bytes, bad character, leading or trailing `/`, `a//b`, `..` segment → `invalid_argument`.
- Value 64 KiB passes, 64 KiB + 1 → `too_large`; non-UTF-8 → `invalid_argument`.
- Key 10,001 → `too_large` (`limit=keys`); overwriting an existing key at the limit still works.
- Unknown store, store not `Ready`, bare name resolved in the caller's namespace.
- `enforce` mode: read-only subject can get and list but put and delete return `permission_denied`; a subject with no rule gets `permission_denied` for a missing key too (no existence leak).

Admin and feed:
- Clear empties the store, bumps revision once, re-applies seeds, returns the count; unknown store → 404.
- An actor-JWT request to the clear endpoint is rejected.
- Each put, delete and clear emits exactly one `collab.kv.change` with the right attributes and no value; events for one store arrive in revision order.
- Snapshot after a sequence of writes matches the expected entries and revision.

End-to-end (phase 2 (KV) and phase 3 (channels) acceptance, real Haiku): assert key presence and shape under `<sid8>/` after a PR review; after scenario C step 1 an `incident/<id>` key with `status: active`; after step 2 that key's `dependents` has one entry; after the clear, the store is empty; after step 4, a new incident owned by the edge responder. Assert values structurally, never wording. Phase 4 (enforcement) adds: a specialist's `kv_put` on `incident-registry` is `permission_denied` and writes nothing.
