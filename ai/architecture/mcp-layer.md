# Proxy MCP layer

Package: `internal/mcp`. It's the only way agents reach the collab primitives: an MCP server at `POST /mcp` on Service `kagent-collab.kagent:8090`.

Names follow [../glossary.md](../glossary.md).

The MCP layer owns tool schemas, argument parsing, name resolution, result shaping and error mapping. It makes **no** access decisions itself. Each tool authenticates through [identity](identity.md), asks [policy](policy.md) through the owning component, and dispatches to that component.

## Responsibilities

- Serve MCP over streamable HTTP, stateless.
- Authenticate every HTTP request with the injected actor JWT.
- Register the tools enabled by config, with JSON schemas and model-facing descriptions.
- Validate arguments against the schemas, and resolve `ns/name` or bare names.
- Call the owning component, and shape its result or error into the MCP result.
- Bound each call's time so it returns inside the harness's MCP timeout. The kagent harness uses the RemoteMCPServer's `timeout` (30 s, [agents-and-harness.md](agents-and-harness.md)) as its MCP client timeout (`adkconfig/mcp.go:36-38`), so `mcp.callTimeout` (25 s) stays below it.
- Open the `mcp.tool/<name>` span for each call.

## Transport

| Rule | Detail | Source |
| --- | --- | --- |
| Library | `github.com/modelcontextprotocol/go-sdk` v1.8.0, as kagent | `kagent/go/go.mod` |
| Streamable HTTP, **stateless** | `mcp.NewStreamableHTTPHandler(..., &mcp.StreamableHTTPOptions{Stateless: true})`, exactly like core `/mcp`. No `Mcp-Session-Id` is issued or honoured. A request carrying one is processed normally, and the ID has no effect on identity | `kagent/go/core/internal/mcp/server.go` |
| Methods | `POST /mcp` only. `GET /mcp` (server-initiated stream) and `DELETE /mcp` return 405 | — |
| Auth | Every HTTP request, including `initialize` and `tools/list`, must carry the actor JWT. An RMCPS with `actorJwt` skips controller tool discovery, so every request comes from inside an actor | `kagent/go/core/internal/controller/remotemcpserver/reconciler.go` |
| Auth failure | HTTP 401 with the error object body (`code: unauthenticated`). No JSON-RPC processing | — |
| Dependency down during auth | HTTP 503, `code: unavailable`, `retryable: true` | — |
| Call budget | Each `tools/call` runs under a 25 s deadline (`mcp.callTimeout`), below the RemoteMCPServer default timeout of 30 s | `kagent/go/api/v1alpha3/remotemcpserver_types.go` |
| Request body | At most 1 MiB (`mcp.maxRequestBytes`), so the per-field limits (64 KiB) apply first | — |

Why stateless: the harness may start a new MCP client after each cold boot, the proxy may restart, and the JWT on every request already proves who is calling. Nothing is gained by binding an MCP session.

## Tool results

- On success: one text content block holding the result JSON, plus the same object as `structuredContent` (go-sdk typed output). `isError: false`.
- On error: `isError: true`, and one text content block holding the [error object](#error-object). JSON-RPC errors are used only for protocol faults: unknown tool, malformed JSON-RPC.
- Parameter names are snake_case. All IDs are strings. Times are RFC 3339 UTC.

**Name resolution.** Every parameter naming an Agent, Channel or store (`agent`, `store`) accepts `namespace/name`, or a bare `name` meaning the caller Agent's namespace. Anything else (two slashes, uppercase, empty) is `invalid_argument`.

## Error object

```json
{
  "code": "permission_denied",
  "message": "kagent/kubernetes-specialist may not write KVStore kagent/incident-registry",
  "retryable": false,
  "details": {"kind": "KVStore", "namespace": "kagent", "name": "incident-registry", "verb": "write"}
}
```

| `code` | HTTP (non-MCP endpoints) | Retryable | When |
| --- | --- | --- | --- |
| `invalid_argument` | 400 | no | Schema violation; bad name, key or UUID; empty message; non-UTF-8 value; payload not a JSON object |
| `unauthenticated` | 401 | no | Missing, invalid or expired actor JWT; not a session actor; session not active; Agent deleted or recreated ([identity.md](identity.md#error-mapping)) |
| `permission_denied` | 403 | no | Policy in `enforce` mode grants nothing ([policy.md](policy.md)). `details`: kind, namespace, name, verb, resource |
| `not_found` | 404 | no | Unknown Agent, Channel, store, key or object. A session that doesn't exist or belongs to another Agent (one code on purpose) |
| `conflict` | 409 | no | KV `if_version` mismatch. `details.current_version` (0 if the key is absent) |
| `failed_precondition` | 412 | no | `channel_publish` from a session that isn't the writer session of a live channel instance. `CreateSession` says the Agent isn't ready |
| `too_large` | 413 | no | Message, payload or value over 64 KiB. KV store at 10,000 keys. `details.limit` = `message` \| `payload` \| `value` \| `keys` |
| `quota_exceeded` | 429 | no | Loop guard. `details.limit` = `max_depth` \| `max_fanout_per_root` |
| `internal` | 500 | yes | Proxy bug |
| `unavailable` | 503 | yes (unless `retryable: false` says otherwise) | Controller, Kubernetes API, IdP or RustFS unreachable or timing out. `CreateSession` not done within `a2a.createTimeout`. Owner credential rejected (`retryable: false`). Call deadline hit |

`retryable` is per instance; the table gives the usual value. The `message` is plain English for the model. It never contains tokens or other sessions' data. Busy target sessions are **not** an error: the message is queued ([a2a.md](a2a.md)).

## Tools

Tools appear in `tools/list` as their phase lands. Config `mcp.tools` lists the enabled groups (`core`, `a2a`, `kv`, `channel`, `object`). A call to a disabled tool is a JSON-RPC "unknown tool" error.

| Tool | Phase | Group | Owning component | Policy request |
| --- | --- | --- | --- | --- |
| `collab_whoami` | 0 | core | identity + policy | none (reports modes) |
| `collab_list` | 0 (kinds appear by phase) | core | reconciler cache + policy `Verbs()` | per object |
| `a2a_send` | 1 | a2a | [a2a.md](a2a.md) | `send` on the target Agent |
| `kv_get`, `kv_list` | 2 | kv | [kv-store.md](kv-store.md) | `read` on the KVStore |
| `kv_put`, `kv_delete` | 2 | kv | [kv-store.md](kv-store.md) | `write` on the KVStore |
| `channel_publish` | 3 | channel | [channels.md](channels.md) | `publish` on the Channel |
| `object_fetch` | 5 | object | [object-store.md](object-store.md) | `read` on the ObjectStore |
| `object_upload` | 5 | object | [object-store.md](object-store.md) | `write` on the ObjectStore |

Phase numbers: 0 foundations, 1 A2A, 2 KV, 3 channels, 5 objects. There is no demo-only tool: the PR review reaches the visualizer as `pr-reviewer`'s automatic reply ([a2a.md](a2a.md#how-replies-work)).

The component files are authoritative for behaviour. The schemas below are the wire contract and must match them.

### collab_whoami

"Who am I, and which collab modes are on?" No parameters.

```json
{
  "session_id": "6f1c...-...",
  "agent": {"namespace": "kagent", "name": "pr-reviewer", "uid": "9b0e...", "labels": {"app": "demo"}},
  "short_id": "6f1c2a9e",
  "modes": {"a2a": "open", "channel": "open", "kv": "open", "object": "open"},
  "writer_of": {"channel": "kagent/platform-incidents", "instance_id": "ci-3f2a"}
}
```

- `short_id` is the last 8 hex characters of the session UUID (kagent session IDs are UUIDv7, so the first 8 are a timestamp that sessions created close together share). Scenario A uses it as the session's KV key prefix.
- `writer_of` appears only on a writer session of a live channel instance. Listener sessions are told nothing about channels.
- Errors: `unauthenticated`, `unavailable`.

### collab_list

"What can I use?" Parameters: `kind?`, one of `Agent`, `Channel`, `KVStore`, `ObjectStore`. Default: all enabled kinds.

```json
{"items": [
  {"kind": "Agent", "name": "kagent/platform-incident-responder", "description": "...", "verbs": ["send"]},
  {"kind": "KVStore", "name": "kagent/incident-registry", "description": "...", "verbs": ["read", "write"]},
  {"kind": "ObjectStore", "name": "kagent/pr-context", "description": "...", "verbs": ["read"],
   "objects": [{"object": "repo-a-snapshot", "bytes": 48213}]},
  {"kind": "Channel", "name": "kagent/platform-incidents", "description": "...", "verbs": ["publish"]}
]}
```

- Lists objects in all namespaces where the caller holds at least one verb (`Engine.Verbs`). In `open` mode that's every object, with every verb.
- Agent `description` is `spec.template.inline.description` (empty for `template.ref` Agents). `send` is listed when the Agent's annotation accepts the caller; it covers new and existing sessions. The caller's own Agent is omitted.
- Channels: only the Channel(s) where the caller Agent is `spec.writer` are listed, in both modes. Listeners never see channels.
- ObjectStore `objects` come from `objects.Store.List` (a RustFS `ListObjectsV2`), only with `read`. On a RustFS error, `objects` is omitted and `objects_error: "unavailable"` is added. The rest of the list still returns.
- Errors: `invalid_argument` (bad kind), `unauthenticated`.

### a2a_send

"Send a message to another agent. Its answer arrives later as a new message whose envelope says `in_reply_to=<message_id>`." Authoritative contract: [a2a.md](a2a.md#a2a_send-mcp-tool).

| Param | Type | Rules |
| --- | --- | --- |
| `agent` | string | required; `ns/name` or `name` |
| `session_id` | string | optional; canonical UUID; continues that session |
| `message` | string | required; non-empty; ≤ 64 KiB UTF-8 |

Result: `{message_id, session_id, created, queued, queue_position?}`. Without `session_id`, the call waits for `CreateSession` (up to `a2a.createTimeout`, 20 s) and returns `unavailable` on timeout. `message_id` is what the automatic reply names in `in_reply_to`.

Errors: `invalid_argument`, `too_large`, `not_found`, `permission_denied`, `quota_exceeded`, `failed_precondition`, `unavailable`, `internal`.

The golden `inputSchema` (`internal/mcp/testdata/a2a_send.input_schema.json`) requires `agent` and `message`, allows no other field, and carries the name and UUID rules as `pattern`s and `message` as `minLength: 1`, so a bad name, a bad UUID or an empty message is `invalid_argument` before the forwarder is called. The 64 KiB limit (`too_large`, `details.limit: message`) and the bare-name resolution are the forwarder's, which checks the arguments again as its step 2.

Dispatch: `a2a.Forwarder.Send(ctx, principal, SendRequest)` (`mcp.Deps.A2A`; `mcp.New` refuses a config whose `mcp.tools` has `a2a` without it). The forwarder's errors carry their own code (`a2a.SendError`, `a2a.QuotaError`), which the MCP layer copies into the error object with `retryable` and `details`.

### channel_publish

"Publish a JSON message to your channel's listeners." Authoritative contract: [channels.md](channels.md).

| Param | Type | Rules |
| --- | --- | --- |
| `payload` | object | required; a JSON object; ≤ 64 KiB serialized. The demo schema is defined in channels.md (scenario C: `incident_type`, `incident_id`, `summary`) |

There's no channel parameter: the caller session is the writer session of exactly one channel instance.

Result: `{message_id, channel: "ns/name", instance_id, delivered_to, queued}`. Each listener's automatic reply carries `in_reply_to=<message_id>`.

Errors: `invalid_argument`, `too_large`, `failed_precondition` (not a writer session of a live instance), `permission_denied` (enforce: caller Agent isn't `spec.writer`), `quota_exceeded`, `unavailable`, `internal`.

Dispatch: `channels.Publisher.Publish(ctx, principal, payload)`.

### kv_get, kv_list, kv_put, kv_delete

Authoritative contract: [kv-store.md](kv-store.md). Keys are 1..256 bytes of `[A-Za-z0-9._/-]`, with no leading or trailing `/` and no empty segment. Values are UTF-8 strings ≤ 64 KiB. Versions are per-store monotonic int64 revisions, starting at 1.

| Tool | Params | Result |
| --- | --- | --- |
| `kv_get` | `store`, `key` | `{key, value, version, updated_by: {agent, session_id}, updated_at}` |
| `kv_list` | `store`, `prefix?` (default all), `limit?` (1..500, default 100) | `{keys: [{key, version, updated_at}], truncated}` (no values) |
| `kv_put` | `store`, `key`, `value`, `if_version?` (0 = must not exist) | `{key, version, updated_at}` |
| `kv_delete` | `store`, `key`, `if_version?` | `{deleted, version}`. A missing key without `if_version` is `{deleted: false}`, not an error |

Errors: `invalid_argument`, `not_found` (store; `kv_get` on a missing key, with `details.key`), `permission_denied`, `conflict`, `too_large`, `internal`. A denied call never reveals whether a key exists.

`updated_by` is filled from the caller's verified Principal, never from arguments.

Dispatch: `kv.Service.{Get, List, Put, Delete}(ctx, principal, storeRef, ...)`.

### object_fetch

"Get a short-lived download URL and a ready-to-run command for an object." Authoritative contract: [object-store.md](object-store.md#object_fetch).

| Param | Type | Rules |
| --- | --- | --- |
| `store` | string | required; `ns/name` or `name` |
| `object` | string | required; object name as seeded |

Result: `{url, expires_at, bytes, sha256, target_dir, command}`. `url` is a presigned RustFS GET valid for about 5 minutes (the claim check). `command` is one busybox shell line that downloads, verifies and expands the object into `target_dir`.

Errors: `invalid_argument`, `not_found` (store or object), `permission_denied` (enforce, phase 6; no URL is minted), `unavailable` (RustFS), `internal`.

Dispatch: `objects.Service.Fetch(ctx, principal, storeRef, object)`. The fetch is recorded, so the proxy knows which objects each session has loaded.

### object_upload

"Get a short-lived upload URL and a ready-to-run command that packs your upload directory and uploads it as an object." Authoritative contract: [object-store.md](object-store.md#object_upload).

| Param | Type | Rules |
| --- | --- | --- |
| `store` | string | required; `ns/name` or `name` |
| `object` | string | required; object name, same rules as seeded names |

Result: `{url, expires_at, source_dir, max_bytes, command}`. `url` is a single-use claim URL on the proxy, valid for about 5 minutes (the upload claim check). `source_dir` is the upload directory `/data/workspace/upload/<store>/<object>/`, which the session fills before it runs `command`. `command` is one busybox shell line that packs `source_dir`, base64-encodes the tarball (busybox `wget --post-file` truncates binary at the first NUL byte) and posts it: `tar -czf f.tgz -C <dir> . && base64 f.tgz > f.b64 && wget -q --post-file=f.b64 --header='Content-Type: application/base64' -O- <claim-url>`. The proxy's claim endpoint base64-decodes the body, checks its size, computes its sha256 and writes it to RustFS ([object-store.md](object-store.md#object_upload)).

Errors: `invalid_argument`, `not_found` (store), `permission_denied` (enforce, phase 6 (enforcement for object stores); no URL is minted), `unavailable` (RustFS), `internal`.

Dispatch: `objects.Service.Upload(ctx, principal, storeRef, object)`. The claim is recorded, so the proxy knows which objects each session has uploaded.

## Request path for one tool call

```
agent runtime --(MCP POST, placeholder Authorization)--> Substrate egress gateway
  --(Authorization: Bearer <actor JWT, aud [kagent-collab, kagent-agent-info]>)--> kagent-collab:8090/mcp
  internal/mcp: span mcp.tool/<name>; size check
  identity.Resolver.Resolve -> Principal         (fail: HTTP 401 / 503)
  JSON-RPC decode; tools/call; schema validation  (fail: invalid_argument)
  name resolution (ns/name)                       (fail: invalid_argument)
  component.Method(ctx with 25 s deadline, principal, args)
      component -> reconciler cache (target object; not_found)
      component -> policy.Engine.Decide            (permission_denied)
      component -> its own work (queue, KV, RustFS presign, ...)
  shape result or error object; set span attrs; return
```

### State machine: one HTTP request

```
States: RECEIVED, AUTHENTICATED, DISPATCHED, DONE

RECEIVED --method != POST--> DONE(405)
RECEIVED --body > 1 MiB--> DONE(413, too_large)
RECEIVED --Resolve ok--> AUTHENTICATED
RECEIVED --Resolve unauthenticated--> DONE(401)
RECEIVED --Resolve unavailable--> DONE(503)
AUTHENTICATED --initialize | tools/list | ping--> DONE(200, handled by go-sdk; tools filtered by mcp.tools)
AUTHENTICATED --tools/call unknown or disabled tool--> DONE(200, JSON-RPC error -32602)
AUTHENTICATED --tools/call, args invalid--> DONE(200, isError, invalid_argument)
AUTHENTICATED --tools/call, args valid--> DISPATCHED
DISPATCHED --component returns result--> DONE(200, result)
DISPATCHED --component returns typed error--> DONE(200, isError, its code)
DISPATCHED --deadline (25 s)--> DONE(200, isError, unavailable "call timed out"); the component cancels via ctx
DISPATCHED --panic--> DONE(200, isError, internal); logged with stack
```

## Telemetry

The span `mcp.tool/<name>` (kind SERVER) carries these attributes:

- `collab.session_id`, `collab.agent` (`ns/name`), `collab.tool`;
- `gen_ai.conversation.id` (= caller session ID) and `gen_ai.agent.id` (= `ns/name`), so TraceQL joins the proxy's spans with kagent's;
- `collab.decision`, `collab.mode` (when policy ran);
- `collab.parent_source` (`header`, `session_turn` or `none`);
- `error.code` on failure, including an auth failure of a `tools/call` request (401/503).

It's a child of the incoming `traceparent`, if the harness sends one (`header`). Without one it parents on the caller session's running turn (`session_turn`, from `mcp.TurnContexts`, which the A2A forwarder provides from phase 1 (A2A); until then such calls are roots), else it is a new root (`none`). The HTTP layer opens the span for a single `tools/call` request of an enabled tool, so it covers authentication: with `traceparent`, `identity.resolve` is its child. Without `traceparent` the session must be known to find its turn, so `identity.resolve` runs before the span opens and is not its child. Arguments and results aren't put on spans (payloads can be large). Components log their own events. See [observability.md](observability.md).

## Dependencies (by interface)

- `identity.Resolver`
- `policy.Engine` (`Verbs` for `collab_list`)
- `reconciler.Cache`
- `a2a.Forwarder`, `channels.Publisher`, `kv.Service`, `objects.Service`
- `liveview.Sink` (indirectly, through the components; the core tools emit no live events)
- `mcp.TurnContexts` (optional; the running turn of a session, for `collab.parent_source=session_turn`)
- `telemetry.Tracer`

## Integration tests

`contract` tests run the real `internal/mcp` handler with a go-sdk MCP client over HTTP, plus fakejwks, fakecontroller and fake components that record calls and return scripted results or errors. Test IDs: `contract: mcp/<case>`.

Transport:

- `initialize`, `tools/list` and `tools/call` without `Authorization` → 401 with `code: unauthenticated`, and the component is not called;
- identity returns `unavailable` → 503;
- `GET /mcp` and `DELETE /mcp` → 405;
- the response has no `Mcp-Session-Id`. Requests with a made-up `Mcp-Session-Id` work, and two requests from different sessions with the same `Mcp-Session-Id` resolve to their own principals;
- a 1 MiB + 1 body → 413;
- a client that re-initializes on every call works (cold-boot pattern);
- proxy restart between two calls: the second call succeeds without re-initialize.

Tool list:

- `mcp.tools: [core]` lists only `collab_whoami` and `collab_list`; adding `a2a` adds `a2a_send`; a call to a disabled tool gives a JSON-RPC error.
- Every tool's `inputSchema` matches this file (golden JSON).

Per tool, against fake components:

- happy path: result JSON in text content equals `structuredContent`, and the schema matches the golden file;
- each error code the component returns becomes `isError: true` with that code, `retryable` and `details` passed through;
- bad args: missing required, wrong type, extra field, bare name vs `ns/name`, `a/b/c` → `invalid_argument`, and the component is not called;
- a component that blocks → the call returns `unavailable` after 25 s, and the component's ctx is cancelled;
- a component that panics → `internal`, and the server keeps serving.

Specific:

- `collab_whoami` returns the principal from fakecontroller, `short_id` = last 8 hex chars, the modes from config, and `writer_of` only for a fake writer session;
- `collab_list`: open mode lists everything with all verbs; enforce lists only objects with grants; a listener sees no Channels; RustFS down → `objects_error` and the rest still returned; `kind: Foo` → `invalid_argument`;
- `kv_put` ignores any `updated_by` in arguments (extra field → `invalid_argument`) and records the principal;
- `a2a_send` and `channel_publish` results carry `message_id`; `a2a_send` always returns `session_id`;
- `object_upload` returns `source_dir` under `/data/workspace/upload/` and a `command` that names it.

`e2e` (phase 0, foundations): a demo agent with the proxy's RemoteMCPServer calls `collab_whoami` through the real egress and reports its own Agent name. Asserted from the proxy's span, not from the model's text.
