# Policy

Package: `internal/policy`. It's a pure engine: no network calls, no storage. It reads objects from the informer cache that [crds.md](crds.md) owns.

Policy decides whether a resolved session principal ([identity.md](identity.md)) may perform a verb on a target object. Every primitive uses one Kubernetes-RBAC-shaped rule format. The rules live on the object they protect:

| Primitive | Target object | Where its rules live | Verbs |
| --- | --- | --- | --- |
| A2A | kagent `Agent` (the callee) | annotation `collab.kagent.dev/access` | `create-session`; `send` on resource `caller-sessions` |
| Channel | `Channel` | `spec.writer` and `spec.listeners` (roles, no rule list) | `publish` (writer only) |
| KV | `KVStore` | `spec.access` | `read`, `write` |
| Object | `ObjectStore` | `spec.access` | `read`, `write` (no tool uses `write` in the demo) |

This is not a secure demo: enforcement is advisory against a compromised session. Core fixes this by enforcing at the egress gateway.

## Responsibilities

- Parse and validate the Agent annotation. The CRD fields are validated by the API server.
- Evaluate a request against the rules, in the mode configured for its primitive.
- Report effective verbs per object for `collab_list` and `collab_whoami`.
- Emit one decision record per call, and an invalid-annotation report.

It does **not** resolve identity, compute A2A relationships (the A2A forwarder does that), or know about channel instances (the channels component does).

## Rule format

A rule has the shape of an RBAC `PolicyRule`, with RoleBinding-style `subjects` beside it. The object the rules sit on is the implied resource, so `apiGroups` and `resourceNames` are never written.

```yaml
- verbs: [read, write]            # required, 1..n, exact match, no "*"
  resources: [caller-sessions]    # Agent annotation only; omit elsewhere
  subjects:                       # required, 1..16
  - kind: Agent                   # the only subject kind
    name: pr-reviewer             # either name (+ optional namespace) ...
    namespace: kagent             # defaults to the object's namespace
  - kind: Agent
    selector:                     # ... or a standard LabelSelector
      matchLabels: {collab.kagent.dev/role: specialist}
```

### Agent annotation

kagent's `Agent` can't take a new field, so its rules go in an annotation, as YAML. JSON is also valid YAML. It can't be validated at admission, and that's accepted.

```yaml
apiVersion: kagent.dev/v1alpha3
kind: Agent
metadata:
  name: platform-incident-responder
  namespace: kagent
  annotations:
    collab.kagent.dev/access: |
      - verbs: [create-session]
        subjects:
        - {kind: Agent, name: edge-incident-responder}
      - verbs: [send]
        resources: [caller-sessions]
        subjects:
        - kind: Agent
          selector: {matchLabels: {collab.kagent.dev/role: specialist}}
```

Agent verbs:

| Rule | Grants the subject |
| --- | --- |
| `verbs: [create-session]` (no `resources`) | `a2a_send` without `session_id`: open a new session of this Agent. |
| `verbs: [send]`, `resources: [caller-sessions]` | `a2a_send` with `session_id` to a session T of this Agent that is a **caller session** of the calling session C (pending kc-5yj.12.10). |

**Caller session.** T is a caller session of C when either:

1. T delivered a message to C through the proxy: an `a2a_send`, an auto-reply, or a channel delivery. This is the reply path. For example, a specialist replies to the responder session named in the envelope.
2. The proxy created T for C: C is continuing its own callee.

The A2A forwarder answers this with `a2a.Relations.IsCallerSession(ctx, T, C)` from its in-memory provenance ([a2a.md](a2a.md)). There is no `agent-sessions` scope: sharing sessions belongs to the future "Teams" idea.

Valid combinations: `create-session` with no `resources`; `send` with `resources: [caller-sessions]`. Anything else makes the annotation invalid.

### Channel roles

A `Channel` names one writer Agent and 1..n listener Agents ([crds.md](crds.md)). That is its whole access model; there's no `spec.access`.

- `publish`: allowed if the caller's Agent is `spec.writer`. In open mode anyone may publish, but the call still needs a live channel instance whose writer session is the caller (see [channels.md](channels.md)), otherwise `failed_precondition`.
- Deliveries to listener sessions are proxy-internal, so no check.
- Listeners don't call channel tools. They reply with `a2a_send`, which is checked as A2A `send` on `caller-sessions` against the **writer Agent's** annotation. So each writer Agent grants its listener Agents `send` on `caller-sessions`.

### KVStore and ObjectStore

`spec.access` is a list of rules with verbs `read` and `write` and no `resources`. The API server validates it (enum verbs, exactly one of `name` or `selector`; see [crds.md](crds.md)).

| Tool | Verb |
| --- | --- |
| `kv_get`, `kv_list` | `read` |
| `kv_put`, `kv_delete` | `write` |
| `object_fetch` | `read` (ObjectStore) |

Agents namespace their own keys inside a store, for example with prefixes. Policy is per store, not per key.

## Matching semantics

Matching follows upstream RBAC `RuleAllows` (`plugin/pkg/auth/authorizer/rbac`), with no extensions:

- **Verbs:** exact string match. No `*`.
- **Resources:** a rule without `resources` matches only requests without a resource. A rule with `resources` matches a request whose resource is in the list. No `*`.
- **Subjects** (any one subject matches):
  - `name`: the caller Agent's name equals `name`, and its namespace equals `namespace` (default: the object's namespace).
  - `selector`: the caller Agent is in the **object's** namespace and its live labels match the selector. `selector: {}` matches every Agent in that namespace. `selector` and `namespace` are mutually exclusive. Selectors may hold any verb.
- Rules only add permissions. There are no deny rules. An object with no rules grants nothing in enforce mode.
- Rules on an object govern only that object.
- A name grant names an Agent, not a UID. An Agent created later under that name inherits the grant. Accepted for the demo.

Caller labels come from `ResolveAgentIdentity`, so they're live within the identity cache TTL (60 s).

## Modes

Per primitive, in proxy config:

```yaml
policy:
  mode:
    a2a: open        # open | enforce
    channel: open
    kv: open
    object: open
```

| Mode | Behaviour |
| --- | --- |
| `open` | Every authenticated call is allowed and the rules are ignored. `collab_list` and `collab_whoami` report every verb. The decision record still fires, with `mode: open`. Identity is still required, and the loop guard and size limits still apply. |
| `enforce` | The decision procedure below decides. Anything not granted is `permission_denied`. |

Phases 0 to 3 run everything `open`. Phase 4 sets `a2a`, `channel` and `kv` to `enforce`, and phase 6 adds `object`. Changing modes means restarting the proxy (a config change); there is no live toggle. If the demo needs a live flip, that's a UI-spec question and it would be one admin endpoint.

There is no audit mode.

## Interface

```go
type Primitive string // "a2a" | "channel" | "kv" | "object"

type Request struct {
    Subject   identity.Principal
    Primitive Primitive
    Kind      string // "Agent" | "Channel" | "KVStore" | "ObjectStore"
    Namespace string
    Name      string
    Verb      string // create-session | send | publish | read | write
    Resource  string // "" | "caller-sessions" | "other-sessions" (internal)
}

type Decision struct {
    Allowed   bool
    Mode      string // open | enforce
    RuleIndex int    // -1 when no rule applies (open mode, denial, channel role)
    Reason    string // e.g. "no rule grants write", "not the channel writer", "invalid access annotation"
}

type Engine interface {
    Decide(ctx context.Context, req Request) (Decision, error) // error only for target not found
    Verbs(ctx context.Context, subject identity.Principal, kind, namespace, name string) []string
}
```

`Resource: "other-sessions"` is internal. The A2A forwarder sets it for a send to an existing session that isn't a caller session. No rule can grant it, because the annotation parser rejects it, so it's denied in enforce mode and allowed in open mode. That keeps the engine a plain matcher.

## Decision procedure

```
1. The caller is already a resolved Principal (identity). No principal -> never reaches policy.
2. Look up the target object in the informer cache.
     missing (or deletionTimestamp set) -> ErrNotFound -> tool returns not_found
3. mode = policy.mode[primitive]
     open -> Decision{Allowed: true, Mode: open}; record; done
4. Get the rules:
     Agent:            parsed annotation (cached per resourceVersion). Invalid -> no rules.
     Channel:          the single implied rule {verbs:[publish], subjects:[{kind: Agent, name: spec.writer.name}]}
     KVStore/ObjectStore: spec.access
5. For each rule i in order: if the verb matches, the resource matches, and any subject matches:
     Decision{Allowed: true, Mode: enforce, RuleIndex: i}; record; done
6. Decision{Allowed: false, Mode: enforce, RuleIndex: -1, Reason}; record
     The tool returns permission_denied with details {kind, namespace, name, verb, resource}.
```

A `kubectl apply` of a rule or annotation takes effect on the next call, once the informer has seen it (usually under a second).

**Who is checked, and where:**

| Call | Request built by | Verb / resource |
| --- | --- | --- |
| `a2a_send` without `session_id` | A2A forwarder | `create-session` on the target Agent |
| `a2a_send` with `session_id` | A2A forwarder, after `LookupSession` confirms T belongs to the Agent | `send` on `caller-sessions` if `IsCallerSession(T, C)`, else `send` on `other-sessions` |
| auto-reply delivery, queued retries, channel deliveries, channel setup | proxy-internal | not checked |
| external A2A at `POST /agents/{ns}/{name}` (proxy) | — | not checked: the external caller is the UI user, not a session principal |
| `channel_publish` | channels | `publish` on the caller's Channel |
| `kv_*` | KV | `read` or `write` on the KVStore |
| `object_fetch` | object store | `read` on the ObjectStore |
| `collab_list`, `collab_whoami` | MCP layer | `Verbs()` per object |
| `demo_post_review` | — | not checked (demo-only) |

Permission is per hop. Policy checks only the immediate caller. An agent that may call B can ask B to do whatever B is allowed to do.

## Invalid annotations

The annotation is parsed with a strict YAML decoder (unknown fields are errors) into the same rule type the CRDs use. Then the same checks the CRD schema would apply are run:

- verbs and resources in the allowed combinations above;
- 1..32 rules, 1..16 subjects per rule;
- `kind: Agent`; exactly one of `name` or `selector`; `selector` and `namespace` not both set;
- DNS-1123 names; a valid LabelSelector.

If **any** part is invalid, the **whole** annotation counts as no rules. In enforce mode it grants nothing, which fails closed and is predictable. The proxy then:

- logs `collab.policy.invalid` with Agent, resourceVersion and the first error;
- emits a Kubernetes **Warning Event**, reason `InvalidAccessAnnotation`, on the Agent, once per resourceVersion;
- shows the Agent as having an invalid policy in the live view;
- uses `Reason: "invalid access annotation"` on denials, so `permission_denied` says why.

A missing or empty annotation is valid and means no rules. The proxy never writes to the Agent.

## No can-i endpoint

v0.2's `/v1/can-i` is dropped. `collab_whoami` and `collab_list` already show each agent its effective verbs, the live view shows decisions, and tests call `Engine.Decide` directly. If the UI spec wants a "can X do Y?" control, it would be `GET /v1/policy/can-i?agent=ns/name&kind=&object=ns/name&verb=&resource=`, returning `{allowed, mode, rule_index, reason}`. Not built unless asked.

## Telemetry

Each decision is a log record `collab.policy.decision` with: subject (`ns/name`, session ID), kind, object, verb, resource, allowed, mode, rule_index and reason. It's also set as attributes `collab.decision` and `collab.mode` on the calling `mcp.tool/<name>` span ([observability.md](observability.md)). The live view draws denials from these records.

## Dependencies

- `identity.Principal`, for the subject.
- The informer cache, for Agents (metadata only, for annotations), Channels, KVStores and ObjectStores ([crds.md](crds.md)).
- `a2a.Relations` (indirectly): the forwarder computes the resource before calling.
- Config `policy.mode.*`.

## Integration tests

Most are `unit` (a table-driven engine with in-memory objects). The informer wiring is `contract` with envtest. `e2e` runs in phases 4 and 6.

Matching (`unit: policy/*`):

- name subject: same namespace; explicit other namespace; wrong name; wrong namespace → deny;
- selector: match; no match; `{}` matches every Agent in the namespace; a caller from another namespace never matches a selector;
- `matchExpressions` `In`, `NotIn`, `Exists`;
- verb mismatch; no `*` accepted;
- `create-session` rule doesn't grant `send`; `send`/`caller-sessions` doesn't grant `create-session`;
- `other-sessions` is never granted, even by a rule listing every verb;
- rule index reported is the first matching rule;
- Channel: the writer may publish; a listener or other Agent → deny; open mode → allow;
- open mode allows with no rules and reports every verb in `Verbs()`;
- enforce mode with an empty `spec.access` → deny.

Annotation parsing (`unit: policy/annotation-*`):

- valid YAML; valid JSON; empty string; missing annotation → no rules, no event;
- unknown field, `verbs: ["*"]`, `send` without resources, `create-session` with resources, `resources: [agent-sessions]`, `resources: [other-sessions]`, both `name` and `selector`, `kind: User`, 33 rules, not YAML at all → invalid; whole annotation ignored;
- an invalid annotation in enforce mode → `permission_denied` with reason "invalid access annotation".

Informer wiring (`contract: policy/informer-*`, envtest):

- apply a KVStore grant → the next `Decide` allows; remove it → the next `Decide` denies (within 2 s);
- a deleted target → `ErrNotFound`;
- an invalid annotation creates exactly one Warning Event per resourceVersion; fixing it clears the invalid flag in the live view.

`e2e` phase 4:

- `kv_put` to the incident registry by a specialist → `permission_denied`; a responder → allowed;
- a specialist's reply `a2a_send` to its responder session → allowed (`caller-sessions`); a specialist sending to an unrelated responder session → `permission_denied`;
- `a2a_send` without `session_id` by an Agent with no `create-session` grant → `permission_denied`;
- `channel_publish` by a non-writer → `permission_denied`.

`e2e` phase 6: `object_fetch` by an Agent without `read` → `permission_denied`, with no URL minted.
