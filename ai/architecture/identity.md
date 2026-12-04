# Identity

Package: `internal/authn` (the ported verifier) and `internal/identity` (resolver, owner lookup, owner credentials). Names follow the [glossary](../glossary.md).

The identity component answers one question for every agent request: **which session, of which Agent, is calling?** It also supplies the one credential the proxy uses for its own calls to the kagent controller (the "owner" identity, which is the kagent UI user).

Nothing the caller puts in the request body or in other headers (`X-User-Id`, `Mcp-Session-Id`, `X-Agent-Name`) contributes to identity. Only the actor JWT that the Substrate egress gateway injects counts.

## Responsibilities

- Verify the Substrate actor JWT on every `/mcp` request (including `object_fetch` and `object_upload`, which are MCP tools).
- Resolve the verified actor to a session and an Agent through kagent's `AgentIdentityService/ResolveAgentIdentity`.
- Look up any session by ID and Agent (the owner lookup shim), for the A2A forwarder's "this session belongs to `agent`" check.
- Attach the owner credential to every controller call the proxy makes for itself (CreateSession, A2A SendMessage, ListSessions).
- Cache resolutions, and map every failure to the proxy error codes in [mcp-layer.md](mcp-layer.md#error-object).

It does **not** decide access (that's [policy.md](policy.md)) and it doesn't track provenance (that's [a2a.md](a2a.md)).

## Platform facts this relies on

| Fact | Source (kagent v1.0.1 unless noted) |
| --- | --- |
| Verifier rules: issuer discovery over verified TLS, no redirects, fixed 1-minute JWKS refresh, `kid` required, key `alg` = token `alg`, key `use=sig`, methods ES256/RS256/RS384/RS512, `exp` required, `iat` checked, `nbf` required, 30 s leeway, audience match, `kagent-runtime` audience rejected for any other audience, `sub` = `actor/<atespace>/<actorName>`, no `/` in atespace or actorName | `go/core/internal/substrate/actor_jwt.go` |
| `SessionID()`: actorName is `session-<canonical lowercase UUID>`, atespace and actorUID non-empty | same file |
| `ResolveAgentIdentity` takes an empty request plus `authorization: Bearer <actor JWT>` metadata. It needs `kagent-agent-info` in `aud`, rejects `kagent-runtime`, needs exactly one bearer, and caps the token at 131072 bytes | `docs/architecture/agent-identity-lookup.md`, `go/core/internal/service/agentidentity/service.go` |
| Resolve checks the session's current actor UID and A2A authority, the pinned revision's Agent UID against the live Agent UID, and that the Agent isn't being deleted. Labels and annotations are live | `agentidentity/service.go` |
| Resolve errors: `Unauthenticated` (bad credential), `PermissionDenied` (not a session actor, no active session for this actor UID, authority mismatch), `NotFound` (Agent deleted or recreated), `Internal` | same file |
| The gRPC interceptor routes `ResolveAgentIdentity` to the metadata verifier only; it never falls back to user auth | `go/core/internal/grpcserver/interceptors.go` |
| Controller gRPC and HTTP share `kagent-controller.kagent:8083`, gRPC over h2c | `go/core/internal/grpcserver/server.go` (T3 consensus) |
| `ListSessions{all_creators, page, agent}`: page limit 1..100, ascending ID order, page token = base64url(last ID). `all_creators` needs `list SessionAllCreators`, which `NoopAuthorizer` allows | `proto/kagent/api/v1/sessions.proto`, `go/core/internal/service/session/service.go` |
| Trusted-proxy auth: exactly one `Authorization: Bearer <JWT>`, **signature not verified**, user from `userIdClaim` (default `sub`), `exp` checked if present, principal ID = `PrincipalID("trusted-proxy:"+iss, user)` | `go/core/internal/httpserver/auth/proxy_authn.go`, `go/core/pkg/auth/credential.go` |
| A bearer whose claims have `kubernetes.io` or `sub` starting `system:serviceaccount:` is routed to TokenReview instead | `go/core/internal/httpserver/auth/serviceaccount.go` |
| An RMCPS with `actorJwt` skips controller tool discovery, so every `/mcp` request (including `initialize` and `tools/list`) comes from inside an actor and carries a JWT | `go/core/internal/controller/remotemcpserver/reconciler.go` |
| The egress gateway caches actor JWTs by actor name (stale `actorUID` after a recreate) | agent-substrate/substrate#2208 |

## Wiring

The proxy's `RemoteMCPServer` (owned by [agents-and-harness.md](agents-and-harness.md)) must have:

```yaml
spec:
  actorJwt:
    audiences: [kagent-collab, kagent-agent-info]
    expirationSeconds: 900
```

The proxy verifies `kagent-collab` locally. It then forwards **the same request's** token to the controller, which verifies `kagent-agent-info`. A token with only one of the two audiences fails one side or the other.

## Interfaces

```go
// internal/authn: ported from kagent go/core/internal/substrate/actor_jwt.go @ 558e3d7.
type ActorIdentity struct{ Atespace, ActorName, ActorUID string }

type Verifier interface {
    // Verify checks signature, issuer, audience "kagent-collab", time claims and actor claims.
    Verify(ctx context.Context, rawToken string) (ActorIdentity, error)
}
func (a ActorIdentity) SessionID() (string, error) // ported as is
func NewActorJWTVerifier(ctx context.Context, issuer, caFile, audience string, leeway time.Duration) (*ActorJWTVerifier, error)

// Header handling and the whole local check. Every failure is a *CredentialError:
// Error() is the fixed "invalid actor credential", errors.Is(err, ErrInvalidCredential)
// holds, and Cause() (for fault logs) never contains the token.
func BearerToken(authz []string) (string, error)
func Authenticate(ctx context.Context, v Verifier, authz []string) (id ActorIdentity, sessionID, token string, err error)

// internal/identity
type AgentRef struct{ Namespace, Name string }

type Agent struct {
    AgentRef
    UID    string
    Labels map[string]string
}

type Principal struct {
    SessionID       string
    ActorUID        string
    Atespace        string
    Agent           Agent
    RuntimeRevision string
}

type Resolver interface {
    // Resolve takes the raw Authorization header values of one request.
    Resolve(ctx context.Context, authz []string) (Principal, error)
}

// Directory is the port to the controller, so tests can fake it.
type Directory interface {
    ResolveAgentIdentity(ctx context.Context, bearer string) (Principal, error) // forwards this request's token only
    LookupSession(ctx context.Context, agent AgentRef, sessionID string) (SessionInfo, error)
}

type SessionInfo struct {
    ID      string
    Agent   AgentRef
    AgentUID string
    Creator string // opaque kagent principal ID
    State   string // RUNTIME_STATE_*
    Name    string
}

// OwnerAuth adds the owner (UI user) credential to a controller call.
type OwnerAuth interface {
    HTTP(req *http.Request) error             // A2A JSON-RPC calls
    GRPC(ctx context.Context) (context.Context, error) // outgoing metadata
    PrincipalID() string                       // what kagent stores as Session.creator
}
```

Owner credentials are separate from the A2A protocol header: the A2A client in `internal/kagent` also sets `A2A-Version: 1.0` on every A2A JSON-RPC call, because the controller answers `-32009 VERSION_NOT_SUPPORTED` without it (phase-0 spike, [a2a.md](a2a.md)).

Errors are typed: `ErrUnauthenticated`, `ErrNotFound`, `ErrUpstream`. Every error is an `*identity.Error` that matches one of them with `errors.Is` and already carries the proxy `Code` (`unauthenticated`, `not_found`, `unavailable`), `Retryable` and a plain-English `Message` with no token in it; the MCP layer copies them into the error object.

`identity.ResolveRequest(ctx, resolver, r)` resolves an HTTP request from its `Authorization` values alone. `identity.Setup(ctx, cfg, gate)` wires the whole component in `cmd/collab-proxy` (token-file owner, kagent client, verifier, directory, resolver) and registers both readiness inputs.

## Verifier (ported `actor_jwt.go`)

Copy `Verify`, `SessionID`, `NewActorJWTVerifier` and `validateIssuerURL` into `internal/authn`. They can't be imported, because the package is `internal/`. The header comment names the upstream path and commit `558e3d7`. Only two changes:

1. The audience is fixed to `kagent-collab`, from config (`identity.audience`).
2. The leeway is a config value, `identity.clockLeeway`: default 30 s as upstream, 60 s on the WSL laptop, where sleep causes clock skew.

Everything else stays as upstream. That includes the fixed 1-minute JWKS refresh: upstream deliberately does **not** refetch on an unknown `kid` ("instead of allowing untrusted token kids to trigger network requests"). The T3 consensus suggestion of a kid-triggered refetch is not adopted, because it would diverge from the source.

Header handling, before `Verify`. These are the same rules as kagent's `agentidentity.Authenticate`:

- exactly one `Authorization` value;
- scheme `Bearer` (case-insensitive), non-empty token, at most 131072 bytes.

Any failure is `unauthenticated`. The message is fixed text ("invalid actor credential"). The token is never logged, echoed in errors, put in spans or events, or stored.

Then `SessionID()` must succeed. A `worker-for-actor` token or a non-session actor fails here or in `Verify`.

Issuer and CA come from config: `identity.issuer` (chart default `https://idp.ate-system.svc`) and `identity.caFile`, which mounts the `servicedns.podcert.ate.dev/identity` ClusterTrustBundle.

## ResolveAgentIdentity (dual audience)

After local verification, `Directory.ResolveAgentIdentity` calls `kagent.api.v1.AgentIdentityService/ResolveAgentIdentity` on `kagent-controller.kagent:8083` (gRPC, h2c) with:

- metadata `authorization: Bearer <the same token>`;
- an empty request;
- a deadline of `identity.controllerTimeout` (default 5 s).

This client is used **only** for this RPC. No other client sends the actor JWT anywhere. A2A and session clients use `OwnerAuth` and never send the actor's token.

The proxy then checks the response for consistency:

- `response.session_id` equals `SessionID()` from the token;
- `response.agent.namespace` equals the token's atespace (kagent sets atespace = Agent namespace);
- `agent.uid`, `agent.name` and `agent.namespace` are non-empty.

A mismatch is `unauthenticated` and is logged as a fault. kagent already enforces the UID and authority binding; these checks are defence in depth.

The resulting `Principal` carries the Agent's live labels. Policy uses them for selector subjects. Annotations from the response are ignored: policy reads the `collab.kagent.dev/access` annotation of the *target* Agent from the proxy's own informer, not the caller's.

### State machine: resolving one request

```
States: START, VERIFIED, CACHED, RESOLVED, FAILED

START --one Bearer, <=128 KiB--> (verify)
START --zero/multiple/oversized/non-Bearer--> FAILED(unauthenticated)
(verify) --Verify ok and SessionID ok--> VERIFIED
(verify) --any verifier error--> FAILED(unauthenticated)
VERIFIED --cache hit (session_id, actorUID), not expired--> RESOLVED
VERIFIED --cache miss--> (single-flight ResolveAgentIdentity)
  --OK, consistency checks pass--> store in cache; RESOLVED
  --OK, consistency check fails--> FAILED(unauthenticated), log fault
  --Unauthenticated | PermissionDenied | NotFound | InvalidArgument--> FAILED(unauthenticated); nothing cached
  --Unavailable | DeadlineExceeded | Internal | transport error--> FAILED(unavailable, retryable); nothing cached
```

## Owner lookup shim

`Directory.LookupSession(agent, sessionID)` answers "does session `sessionID` exist, and does it belong to `agent`?". The A2A forwarder calls it when `a2a_send` names a `session_id`. The proxy doesn't track sessions it didn't create, such as the visualizer's or a human's.

Procedure:

1. Call `SessionService.ListSessions{all_creators: true, agent: {namespace, name}, page: {limit: 100}}` with `OwnerAuth`.
2. Scan for `id == sessionID`. Follow `next_page_token` until it's found or the pages run out. At demo scale this is one or two pages.
3. Found and state not `DELETING`/`DELETED`: return `SessionInfo`. Otherwise return `ErrNotFound`.

Faster variant, used only if paging is too slow: set `page_token` = base64url(the UUID just before `sessionID`, in string order) with `limit: 1`, because pages are in ascending ID order after the token. This is a shim on a shim, and it's labelled as such in code.

In core this lookup becomes "owner **or allowed by policy**" on the normal session lookup, so the whole shim goes away. That's one of the core changes listed in the spec.

`creator` is kept as an opaque kagent principal ID. Since everyone shares one identity, the proxy doesn't use it for decisions. It's shown in the live view, and a mismatch with `OwnerAuth.PrincipalID()` is logged as a warning, because it means someone created the session as a different user.

## Owner credentials: trusted-proxy only

The proxy acts as **the same user the kagent UI uses**, so proxy-created sessions appear in the UI's sidebar and the UI user can open them. There are no tenants. The controller runs in `trusted-proxy` mode everywhere; there is no insecure fallback (owner decision, 2026-11-30, bead `kc-ef8.2`).

| | `trusted-proxy` |
| --- | --- |
| Controller config | `server.auth.mode: trusted-proxy`, `userIdClaim` (default `sub`) |
| What the proxy sends on gRPC and A2A HTTP | `Authorization: Bearer <owner JWT>`. This is the **same** shared unsigned JWT that the `kagent-front` nginx injects on UI requests (`iss: kagent-collab-demo`, `sub: admin@kagent.dev`). It's read from Secret `kagent-collab-identity`, key `token`, mounted at `owner.tokenFile` and re-read when the file changes. kagent never verifies its signature, and checks `exp` only if present (`httpserver/auth/authn.go` `jwtExpiration`), so a token without `exp` is fine |
| Session `creator` kagent stores | `PrincipalID("trusted-proxy:"+iss, user)` of that token = base64url(authority) + `.` + base64url(user) |
| Must match the UI | Guaranteed by sharing one Secret between `kagent-front` and the proxy. A different token would make the sessions belong to a different principal, and they wouldn't show in the UI |
| Forbidden claims | No `kubernetes.io` claim, and `sub` must not start with `system:serviceaccount:`, or kagent routes the token to TokenReview and rejects it |
| `ResolveAgentIdentity` | Unchanged: uses the actor's own token, never the owner JWT |
| `ListSessions{all_creators}` | Allowed by `NoopAuthorizer` |
| Exposure | Anyone who can reach the controller can forge this owner JWT, because the signature is unchecked |

The `iss` value `kagent-collab-demo` is only the token's issuer claim, not a cluster name. At startup the proxy makes one `ListSessions{limit: 1}` call as the owner. If that returns `Unauthenticated`, the proxy logs "owner token rejected by the controller; it must run in trusted-proxy mode" and stays not-ready.

The front that injects the UI's JWT (`kagent-front`, laptop and EC2) is in [deployment-spec.md](../deployment-spec.md). It is not a login: the EC2 demo has no login front at all.

## Caching

| Cache | Key | TTL | Notes |
| --- | --- | --- | --- |
| Resolution | `(session_id, actorUID)` | min(`identity.cacheTTL`, default 60 s; token `exp`) | Single-flight on misses. Failures are never cached, so a session created a moment ago resolves on its first call. Label edits on the caller's Agent take effect within the TTL |
| Session lookup | `(agent ns/name, session_id)` | 10 s, positive results only | So a burst of sends to one session costs one scan |
| JWKS | issuer discovery `jwks_uri` (measured: `https://idp.ate-system.svc/openid/v1/jwks`; `/.well-known/jwks.json` is 404) | fixed 1 min refresh (upstream) | Rotation: Substrate publishes new keys at least a minute ahead |
| Owner JWT | file | re-read on change | trusted-proxy only |

The token itself is not a cache key and is not stored. Each request is verified locally first, so a cache hit never skips signature and expiry checks.

## Error mapping

| Condition | Proxy code | Retryable |
| --- | --- | --- |
| Missing, duplicate, oversized or non-Bearer `Authorization` | `unauthenticated` | no |
| Signature, issuer, audience, time or actor-claim failure; `kagent-runtime` in `aud`; not a `session-<uuid>` actor | `unauthenticated` | no |
| `ResolveAgentIdentity` → `Unauthenticated`, `PermissionDenied`, `NotFound`, `InvalidArgument` | `unauthenticated` (message names the gRPC code, e.g. "session not active") | no |
| Response consistency check fails | `unauthenticated` | no |
| Controller unreachable, `Unavailable`, `DeadlineExceeded`, `Internal` | `unavailable` | yes |
| `LookupSession`: not found, wrong Agent, deleting or deleted | `not_found` (returned by the A2A tool) | no |
| `LookupSession` or owner call returns `Unauthenticated` | `unavailable`, `retryable: false`, logged as "owner token rejected" | no |
| JWKS refresh fails after startup | none: cached keys keep verifying. Logged, and shown as degraded in the live view | — |

Known limitation (Substrate #2208): after an actor is recreated under the same name, the gateway may inject a token with the old `actorUID` for up to 2/3 of its lifetime (600 s at 900 s). `ResolveAgentIdentity` then returns `PermissionDenied`, so calls fail `unauthenticated` during that window. The rule is: never recreate an actor under the same name.

## Readiness

`/readyz` turns true once, after all of these:

- the first JWKS load succeeds;
- one owner `ListSessions{limit: 1}` call succeeds (if the controller can't be reached yet, the probe asks again every 2 s; `Unauthenticated` ends it with the log line above and the proxy stays not ready);
- the informers have synced ([crds.md](crds.md)).

Later outages don't flip readiness. They show as degraded in the live view, and the calls they affect fail with `unavailable`. `/healthz` is liveness only.

## Dependencies

- Controller gRPC `kagent-controller.kagent:8083`: `AgentIdentityService`, `SessionService`.
- Substrate IdP (discovery and JWKS) over TLS.
- Config: `identity.{issuer, caFile, audience, clockLeeway, cacheTTL, controllerTimeout}`, `owner.tokenFile`, Secret `kagent-collab-identity`, `kagent.controllerAddr`.
- Telemetry: span `identity.resolve` with attribute `collab.identity.cache` = `hit|miss`, and the error code on failure ([observability.md](observability.md)).

## Integration tests

Tiers follow [test-strategy.md](test-strategy.md): `unit` (no I/O), `contract` (build tag `contract`, `make test-contract`) and `e2e` (kind, real Haiku, `make e2e PHASE=n`). Contract tests use **fakejwks** (a test CA, with discovery and JWKS served by `httptest` and a test-signed key) and **fakecontroller** (an in-process gRPC server on h2c implementing `AgentIdentityService` and `SessionService`). Test IDs are `contract: identity/<case>`. The e2e tests run on kind through the real egress.

Verifier (`unit`, test-signed tokens; IDs `unit: identity/verify-*`):

- valid ES256 and RS256 tokens pass; HS256 and `none` fail;
- missing `kid`, unknown `kid`, key `alg` mismatch, key `use` ≠ `sig` fail;
- expired; `nbf` in the future; missing `exp`, `nbf` or `iat`; ±leeway passes, ±(leeway + 1 s) fails;
- wrong issuer; `aud` without `kagent-collab`; `aud` = `[kagent-agent-info]` only; `aud` containing `kagent-runtime`;
- `sub` ≠ `actor/<atespace>/<actorName>`; `/` in atespace; empty actorUID;
- actorName `session-` + uppercase UUID, `session-` + non-UUID, or `worker-for-actor` claims: all fail;
- discovery `issuer` mismatch, redirect, or non-HTTPS `jwks_uri`: the verifier fails to start;
- JWKS rotation: a new key published ahead is picked up within 1 min, and old tokens fail after the old key is removed.

Header handling: no header, two headers, `Basic` scheme, empty token, 131073-byte token → `unauthenticated`. A forged `X-User-Id`, `Mcp-Session-Id` or `X-Agent-Name` next to a valid token doesn't change the principal.

Resolver (`contract: identity/resolve-*`):

- happy path returns the Principal with labels, and the fake receives exactly the request's token;
- the fake returns `PermissionDenied`, `NotFound` or `Unauthenticated` → `unauthenticated`, and the next call hits the fake again (no negative caching);
- the fake returns `Unavailable`, or times out → `unavailable`, retryable;
- the fake returns a different `session_id`, or a namespace ≠ atespace → `unauthenticated`;
- 50 parallel first calls for one session → exactly 1 RPC (single-flight);
- a cached entry expires at min(TTL, token `exp`); a label change on the fake is seen after the TTL;
- the token never appears in logs, spans or error bodies (scan captured output).

Owner lookup (`contract: identity/lookup-*`):

- found on page 1; found on page 2; not found; found but belongs to another Agent; state `DELETED` → `not_found`;
- the fake gets `all_creators: true` and the `agent` filter;
- the fake returns `Unauthenticated` → `unavailable`, non-retryable.

Owner credentials (`contract: identity/owner-*`):

- the fake sees exactly the bearer from `owner.tokenFile`. Rewriting the file switches the token without a restart. A token file containing a `kubernetes.io` claim or a `system:serviceaccount:` subject is refused at startup;
- the computed `PrincipalID()` equals kagent's `auth.PrincipalID("trusted-proxy:"+iss, user)` for the token's claims (golden value);
- the fake rejects the owner token at startup → not ready, with the log line.

`e2e` phase 0 (foundations and spikes) acceptance:

- a demo agent calls `collab_whoami` and gets its own session ID, Agent name and UID;
- a second `RemoteMCPServer` pointing at the proxy with only `aud: [kagent-collab]` → `unauthenticated` (the controller rejects it);
- trusted-proxy spike: a session the proxy creates shows in the kagent UI sidebar for the UI user.
