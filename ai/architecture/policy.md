# Policy

Package: `internal/policy`. It's a pure engine: no network calls, no storage. It reads objects from the informer cache that [crds.md](crds.md) owns. Names follow [../glossary.md](../glossary.md).

Policy decides whether a resolved session principal ([identity.md](identity.md)) may perform a verb on a target object. Every primitive uses one Kubernetes-RBAC-shaped rule format. The rules live on the object they protect:

| Primitive | Target object | Where its rules live | Verbs |
| --- | --- | --- | --- |
| A2A | kagent `Agent` (the callee) | annotation `collab.kagent.dev/access` | `send` (new or existing session) |
| Channel | `Channel` | `spec.writer` and `spec.listeners` (roles, no rule list) | `publish` (writer only) |
| KV | `KVStore` | `spec.access` | `read`, `write` |
| Object | `ObjectStore` | `spec.access` | `read` (`object_fetch`), `write` (`object_upload`) |

This is not a secure demo: enforcement is advisory against a compromised session. Core fixes this by enforcing at the egress gateway.

## Responsibilities

- Parse and validate the Agent annotation. The CRD fields are validated by the API server.
- Evaluate a request against the rules, in the mode configured for its primitive.
- Report effective verbs per object for `collab_list` and `collab_whoami`.
- Emit one decision record per call, and an invalid-annotation report.

It does **not** resolve identity or know about channel instances (the channels component does).

## Rule format

A rule has the shape of an RBAC `PolicyRule`, with RoleBinding-style `subjects` beside it. The object the rules sit on is the implied resource, so `apiGroups`, `resources` and `resourceNames` are never written.

```yaml
- verbs: [read, write]            # required, 1..n, exact match, no "*"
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

The annotation is **one list**: which Agents this Agent accepts A2A messages from. Its only verb is `send`, and a grant covers both opening a new session of this Agent (`a2a_send` without `session_id`) and sending to an existing session of it (`a2a_send` with `session_id`).

```yaml
apiVersion: api.kagent.dev/v1alpha3
kind: Agent
metadata:
  name: platform-incident-responder
  namespace: kagent
  annotations:
    collab.kagent.dev/access: |
      - verbs: [send]
        subjects:
        - kind: Agent
          selector: {matchLabels: {collab.kagent.dev/role: specialist}}
```

What is **not** checked against the annotation:
- automatic replies: the reply answers a message the caller itself sent ([a2a.md](a2a.md#how-replies-work));
- channel deliveries: the `Channel` is their access model;
- requests through the external entry: the caller is the UI user, not a session principal.

So in the demo the two responders accept `send` from their specialist Agents (role `specialist`), which would cover a specialist sending a follow-up by `a2a_send`; their replies to channel deliveries are automatic and need no grant. `pr-reviewer` receives PR requests only through the external entry (the visualizer playing the webhook handler), so it lists no Agents; an Agent that sent PR requests itself would be added to its list. Specialists list no Agents either. See [agents-and-harness.md](agents-and-harness.md).

Separate permissions for opening a new session and for sending to an existing one were dropped on purpose; the spec lists the split as a maintainer discussion point. There is no `agent-sessions` scope: sharing sessions belongs to the future "Teams" idea.

### Channel roles

A `Channel` names one writer Agent and 1..n listener Agents ([crds.md](crds.md)). That is its whole access model; there's no `spec.access`.

- `publish`: allowed if the caller's Agent is `spec.writer`. In open mode anyone may publish, but the call still needs a live channel instance whose writer session is the caller (see [channels.md](channels.md)), otherwise `failed_precondition`.
- Deliveries to listener sessions are proxy-internal, so no check.
- Listeners don't call channel tools. Their turn output is automatically replied to the writer session, which is not checked.

### KVStore and ObjectStore

`spec.access` is a list of rules with verbs `read` and `write` and no `resources`. The API server validates it (enum verbs, exactly one of `name` or `selector`; see [crds.md](crds.md)).

| Tool | Verb |
| --- | --- |
| `kv_get`, `kv_list` | `read` |
| `kv_put`, `kv_delete` | `write` |
| `object_fetch` | `read` (ObjectStore) |
| `object_upload` | `write` (ObjectStore) |

Agents namespace their own keys inside a store, for example with prefixes. Policy is per store, not per key.

## Matching semantics

Matching follows upstream RBAC `RuleAllows` (`plugin/pkg/auth/authorizer/rbac`), with no extensions:

- **Verbs:** exact string match. No `*`.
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

Phases 0 to 3 (foundations, A2A, KV, channels) run everything `open`. Phase 4 (enforcement for A2A, KV and channels) sets `a2a`, `channel` and `kv` to `enforce`, and phase 6 (enforcement for object stores) adds `object`. Both enforcement phases are fully built and tested; only showing a denial on screen is optional ([../spec.md](../spec.md)). Changing modes means restarting the proxy (a config change); there is no live toggle.

There is no audit mode.

## Interface

```go
type Primitive string // "a2a" | "channel" | "kv" | "object"

// Subject is the parts of identity.Principal policy uses. The MCP layer and
// the A2A forwarder build it from the resolved Principal.
type Subject struct {
    SessionID string
    Namespace string            // Principal.Agent.Namespace
    Name      string            // Principal.Agent.Name
    UID       string            // Principal.Agent.UID
    Labels    map[string]string // Principal.Agent.Labels
}

type Request struct {
    Subject   Subject
    Primitive Primitive
    Kind      string // "Agent" | "Channel" | "KVStore" | "ObjectStore"
    Namespace string
    Name      string
    Verb      string // send | publish | read | write
}

type Decision struct {
    Allowed   bool
    Mode      string // open | enforce
    RuleIndex int    // -1 when no rule applies (open mode, denial, channel role)
    Reason    string // e.g. "no rule grants write", "not the channel writer", "invalid access annotation"
}

type Engine interface {
    Decide(ctx context.Context, req Request) (Decision, error) // error only for target not found
    Verbs(ctx context.Context, subject Subject, kind, namespace, name string) []string
}
```

## Decision procedure

```
1. The caller is already a resolved Principal (identity), mapped to a Subject. No principal -> never reaches policy.
2. Look up the target object in the informer cache.
     missing (or deletionTimestamp set) -> ErrNotFound -> tool returns not_found
3. mode = policy.mode[primitive]
     open -> Decision{Allowed: true, Mode: open}; record; done
4. Get the rules:
     Agent:            parsed annotation (cached per resourceVersion). Invalid -> no rules.
     Channel:          the single implied rule {verbs:[publish], subjects:[{kind: Agent, name: spec.writer.name}]}
     KVStore/ObjectStore: spec.access
5. For each rule i in order: if the verb matches and any subject matches:
     Decision{Allowed: true, Mode: enforce, RuleIndex: i}; record; done
6. Decision{Allowed: false, Mode: enforce, RuleIndex: -1, Reason}; record
     The tool returns permission_denied with details {kind, namespace, name, verb}.
```

A `kubectl apply` of a rule or annotation takes effect on the next call, once the informer has seen it (usually under a second).

**Who is checked, and where:**

| Call | Request built by | Verb |
| --- | --- | --- |
| `a2a_send`, with or without `session_id` | A2A forwarder (after `LookupSession` confirms an existing session belongs to the Agent) | `send` on the target Agent |
| automatic replies, queued retries, channel deliveries, channel setup | proxy-internal | not checked |
| external A2A at `POST /agents/{ns}/{name}` (proxy) | — | not checked: the external caller is the UI user, not a session principal |
| `channel_publish` | channels | `publish` on the caller's Channel |
| `kv_*` | KV | `read` or `write` on the KVStore |
| `object_fetch` | object store | `read` on the ObjectStore |
| `object_upload` | object store | `write` on the ObjectStore |
| `collab_list`, `collab_whoami` | MCP layer | `Verbs()` per object |

Permission is per hop. Policy checks only the immediate caller. An agent that may call B can ask B to do whatever B is allowed to do.

## Invalid annotations

The annotation is parsed with a strict YAML decoder (unknown fields are errors) into the same rule type the CRDs use. Then the same checks the CRD schema would apply are run:

- Agent annotation: verbs exactly `[send]`, no `resources` field; KVStore and ObjectStore: `read`, `write`;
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

v0.2's `/v1/can-i` is dropped. `collab_whoami` and `collab_list` already show each agent its effective verbs, the live view shows decisions, and tests call `Engine.Decide` directly.

## Telemetry

Each decision is reported to the live view in-process (`liveview.Sink`), which draws denials from it. It is also logged as `collab.policy.decision` with: subject (`ns/name`, session ID), kind, object, verb, allowed, mode, rule_index and reason, and set as attributes `collab.decision` and `collab.mode` on the calling `mcp.tool/<name>` span, for Grafana ([observability.md](observability.md)).

## Dependencies

- `identity.Principal`, for the subject: callers map it to `policy.Subject` (session ID and the Agent's namespace, name, UID and labels).
- The informer cache, for Agents (metadata only, for annotations), Channels, KVStores and ObjectStores ([crds.md](crds.md)).
- Config `policy.mode.*`.

## Integration tests

Most are `unit` (a table-driven engine with in-memory objects). The informer wiring is `contract` with envtest. `e2e` runs in phases 4 and 6.

Matching (`unit: policy/*`):

- name subject: same namespace; explicit other namespace; wrong name; wrong namespace → deny;
- selector: match; no match; `{}` matches every Agent in the namespace; a caller from another namespace never matches a selector;
- `matchExpressions` `In`, `NotIn`, `Exists`;
- verb mismatch; no `*` accepted;
- a `send` rule grants both a new-session and an existing-session `a2a_send` (one request shape);
- rule index reported is the first matching rule;
- Channel: the writer may publish; a listener or other Agent → deny; open mode → allow;
- open mode allows with no rules and reports every verb in `Verbs()`;
- enforce mode with an empty `spec.access` → deny.

Annotation parsing (`unit: policy/annotation-*`):

- valid YAML; valid JSON; empty string; missing annotation → no rules, no event;
- unknown field (including `resources`), `verbs: ["*"]`, `verbs: [open]`, `verbs: [read]`, both `name` and `selector`, `kind: User`, 33 rules, not YAML at all → invalid; whole annotation ignored;
- an invalid annotation in enforce mode → `permission_denied` with reason "invalid access annotation".

Informer wiring (`contract: policy/informer-*`, envtest):

- apply a KVStore grant → the next `Decide` allows; remove it → the next `Decide` denies (within 2 s);
- a deleted target → `ErrNotFound`;
- an invalid annotation creates exactly one Warning Event per resourceVersion; fixing it clears the invalid flag in the live view.

`e2e` phase 4 (enforcement for A2A, KV and channels), asserted from proxy records, not on screen:

- `kv_put` to the incident registry by a specialist → `permission_denied`; a responder → allowed;
- `a2a_send` from a specialist (test prompt) to `pr-reviewer` → `permission_denied`; a responder `a2a_send` to a specialist → `permission_denied`;
- `echo-a` → `echo-b` allowed only while `echo-b`'s annotation lists `echo-a`, both with and without `session_id`;
- automatic replies from specialists to their responder still arrive (not checked);
- `channel_publish` by a non-writer → `permission_denied`.

`e2e` phase 6 (enforcement for object stores): `object_fetch` by an Agent without `read` → `permission_denied`, with no URL minted; `object_upload` to `incident-reports` by a responder (no `write`) → `permission_denied`; a specialist's upload → allowed.
