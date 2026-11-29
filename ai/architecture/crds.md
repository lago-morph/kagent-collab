# CRDs and reconciler

Packages: `api/v1alpha1` (Go types, generated CRDs) and `internal/reconciler` (informers, status). Names follow the [glossary](../glossary.md).

The prototype adds three namespaced CRDs in `collab.kagent.dev/v1alpha1`, plus one annotation on kagent's own `Agent` (`api.kagent.dev/v1alpha3`). All of them are **static**: people apply them with `kubectl` or GitOps. Agents can't create, change or delete them, and no tool exists for it.

| Kind | Plural / short name | Phase | Holds | Access |
| --- | --- | --- | --- | --- |
| `Channel` | `channels` / `chan` | 3 (channels) | A static definition; **instances** live only in the proxy | `spec.writer`, `spec.listeners` |
| `KVStore` | `kvstores` / `kvs` | 2 (KV) | Key-value data, in proxy memory | `spec.access` (`read`, `write`) |
| `ObjectStore` | `objectstores` / `ostore` | 5 (objects) | Objects in RustFS, seeded by `make demo-seed` or uploaded with `object_upload` | `spec.access` (`read`, `write`) |
| Annotation `collab.kagent.dev/access` on `Agent` | — | 1 (A2A); enforced from 4 (enforcement for A2A, KV and channels) | Which Agents this Agent accepts A2A messages from | `send` (new and existing sessions) |

Rule: anything that would naturally be a field on an existing kagent CRD goes in an annotation on it. A new CRD is never created just because kagent's CRDs can't take new fields, so there's no AgentAccessPolicy.

Naming follows kagent `v1alpha3` (`/tmp/ref/kagent/go/api/v1alpha3`): plain PascalCase nouns, `categories=kagent` (plus `collab`), short names in kagent's style (`rmcps`, `mc`, `mprov`), `Ready` as the first printer column, `metav1.Condition` lists capped and keyed by `type`, and DNS-1123 patterns copied from `common_types.go` `ObjectReference`. `kubectl get kagent` and `kubectl get collab` both list them.

`channels` is a common plural; Knative also has `channels.messaging.knative.dev`. On a cluster that has both, use `kubectl get channels.collab.kagent.dev` or `chan`. Not an issue on the demo cluster.

## Go type sketches

Based on `ai/reviews/k8s-api.md`, minus the overruled parts: no AgentAccessPolicy, no audit mode, no `AccessEnforced` condition, no selector restriction on write verbs, no channel retention/notify, no `status.usage`.

```go
// groupversion_info.go
// +groupName=collab.kagent.dev
// +kubebuilder:object:generate=true
package v1alpha1

// ---------- shared ----------

// +kubebuilder:validation:Enum=Agent
type SubjectKind string

// Subject selects Agents. Name subjects may name another namespace;
// selector subjects match Agents in the object's own namespace only.
// +kubebuilder:validation:ExactlyOneOf=name;selector
// +kubebuilder:validation:XValidation:rule="!has(self.selector) || !has(self.__namespace__)",message="selector subjects match this object's namespace; unset namespace"
type Subject struct {
	// +required
	Kind SubjectKind `json:"kind"`
	// +optional
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name,omitempty"`
	// Namespace defaults to the object's namespace. Only with name.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Namespace string `json:"namespace,omitempty"`
	// Selector matches Agents by label. {} matches every Agent in the namespace.
	// Allowed for any verb.
	// +optional
	Selector *metav1.LabelSelector `json:"selector,omitempty"`
}

// LocalAgentReference names an Agent (api.kagent.dev) in the same namespace,
// following kagent's "References are local to the Agent's namespace".
type LocalAgentReference struct {
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`
}

const (
	ConditionReady        = "Ready"        // True: StorageReady | False: StorageError, WriterConflict | Unknown: Pending
	ConditionResolvedRefs = "ResolvedRefs" // Channel only. False: AgentNotFound. Does not affect Ready.
)

// CommonStatus is embedded by every collab status.
type CommonStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +optional
	// +listType=map
	// +listMapKey=type
	// +kubebuilder:validation:MaxItems=4
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ---------- KVStore and ObjectStore (same spec) ----------

// +kubebuilder:validation:Enum=read;write
type StoreVerb string

type StoreAccessRule struct {
	// +required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=2
	// +listType=set
	Verbs []StoreVerb `json:"verbs"`
	// +required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +listType=atomic
	Subjects []Subject `json:"subjects"`
}

type StoreSpec struct {
	// Description is shown to models by collab_list. Write it for the model.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Description string `json:"description"`
	// Access is ignored while the primitive's policy mode is open.
	// +optional
	// +kubebuilder:validation:MaxItems=32
	// +listType=atomic
	Access []StoreAccessRule `json:"access,omitempty"`
}

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:resource:path=kvstores,singular=kvstore,shortName=kvs,scope=Namespaced,categories=kagent;collab
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=='Ready')].status`
// +kubebuilder:printcolumn:name="Description",type=string,JSONPath=`.spec.description`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type KVStore struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +required
	Spec StoreSpec `json:"spec"`
	// +optional
	Status CommonStatus `json:"status,omitempty"`
}

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:resource:path=objectstores,singular=objectstore,shortName=ostore,scope=Namespaced,categories=kagent;collab
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=='Ready')].status`
// +kubebuilder:printcolumn:name="Description",type=string,JSONPath=`.spec.description`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type ObjectStore struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +required
	Spec StoreSpec `json:"spec"`
	// +optional
	Status CommonStatus `json:"status,omitempty"`
}

// ---------- Channel ----------

// +kubebuilder:validation:XValidation:rule="self.listeners.all(l, l.name != self.writer.name)",message="the writer cannot also be a listener"
type ChannelSpec struct {
	// Description is shown to the writer by collab_list.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Description string `json:"description"`
	// Writer is the one Agent whose session publishes. A request to it with
	// no session makes the proxy set up a new channel instance.
	// +required
	Writer LocalAgentReference `json:"writer"`
	// Listeners each get one session per channel instance.
	// +required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +listType=map
	// +listMapKey=name
	Listeners []LocalAgentReference `json:"listeners"`
}

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:resource:path=channels,singular=channel,shortName=chan,scope=Namespaced,categories=kagent;collab
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=='Ready')].status`
// +kubebuilder:printcolumn:name="Writer",type=string,JSONPath=`.spec.writer.name`
// +kubebuilder:printcolumn:name="Refs",type=string,JSONPath=`.status.conditions[?(@.type=='ResolvedRefs')].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type Channel struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +required
	Spec ChannelSpec `json:"spec"`
	// +optional
	Status CommonStatus `json:"status,omitempty"`
}
```

In the `Subject` CEL rule, `__namespace__` is the CEL escape for the reserved word `namespace`.

Notes:

- `+listType=atomic` on `access` and `subjects`: a server-side apply from a second field manager replaces the grant list instead of silently merging grants in.
- No `*` in verb enums, and no `resources` field on the store rules.
- No immutable fields. That's a decision: a changed `spec.writer` or `spec.listeners` affects only new channel instances.
- `+kubebuilder:storageversion` now, as kagent does. A later group move (`collab.kagent.dev` → `api.kagent.dev`) is a recreate, not a conversion. Nothing survives a restart anyway.
- CRDs ship in their own directory (`deploy/crds/`), so uninstalling the proxy never deletes CRs.
- CEL unit tests in the style of kagent's `egresspolicy_cel_test.go`.

### Examples

```yaml
apiVersion: collab.kagent.dev/v1alpha1
kind: Channel
metadata: {name: platform-incidents, namespace: kagent}
spec:
  description: Help requests from the platform incident responder. Payload is JSON with incident_type, incident_id, summary.
  writer: {name: platform-incident-responder}
  listeners:
  - {name: kubernetes-specialist}
  - {name: infrastructure-specialist}
  - {name: security-specialist}
---
apiVersion: collab.kagent.dev/v1alpha1
kind: KVStore
metadata: {name: incident-registry, namespace: kagent}
spec:
  description: Active incidents. Key incidents/<incident_id>; value JSON with status, summary, dependent_alerts.
  access:
  - verbs: [read, write]
    subjects:
    - {kind: Agent, name: platform-incident-responder}
    - {kind: Agent, name: edge-incident-responder}
---
apiVersion: collab.kagent.dev/v1alpha1
kind: ObjectStore
metadata: {name: pr-context, namespace: kagent}
spec:
  description: Context for PR reviews. Objects repo-a-snapshot, repo-b-snapshot, coding-standards, repo-a-architecture, repo-b-architecture.
  access:
  - verbs: [read]
    subjects:
    - {kind: Agent, name: pr-reviewer}
---
apiVersion: collab.kagent.dev/v1alpha1
kind: ObjectStore
metadata: {name: incident-reports, namespace: kagent}
spec:
  description: Incident reports written by specialists. Object name <incident_id>-<specialty>; each object is a tar.gz with report.md.
  access:
  - verbs: [write]
    subjects:
    - {kind: Agent, selector: {matchLabels: {collab.kagent.dev/role: specialist}}}
  - verbs: [read]
    subjects:
    - {kind: Agent, selector: {matchLabels: {collab.kagent.dev/role: responder}}}
```

The authoritative scenario objects are in [agents-and-harness.md](agents-and-harness.md).

## The Agent annotation

Key `collab.kagent.dev/access`. It lists which Agents this Agent accepts A2A messages from. The value is a YAML (or JSON) list of rules with the same `Subject` type and one verb, `send`, which covers both opening a new session and sending to an existing one:

```go
// internal/policy: decoded from the annotation, validated in code (see policy.md).
type AgentAccessRule struct {
	Verbs    []string           `json:"verbs"`    // exactly [send]
	Subjects []v1alpha1.Subject `json:"subjects"`
}
```

```yaml
collab.kagent.dev/access: |
  - verbs: [send]
    subjects:
    - kind: Agent
      selector: {matchLabels: {collab.kagent.dev/role: specialist}}
```

Limits and checks are the same as the CRD markers would give: 1..32 rules, 1..16 subjects, `verbs: [send]` and no other field. An invalid annotation grants nothing, produces a Warning Event `InvalidAccessAnnotation` on the Agent, and shows in the live view ([policy.md](policy.md#invalid-annotations)). The proxy never writes to the Agent. kagent's own `UpdateAgent` ignores annotation changes (`go/core/internal/grpcserver/agent.go`), so the annotation is managed with `kubectl` or GitOps only.

## Status and Ready

Status is written with server-side apply, field manager `kagent-collab`, only when a condition changes. There are no per-operation writes and no usage counters: those are in the live view.

| Kind | `Ready` | `ResolvedRefs` |
| --- | --- | --- |
| KVStore | True / `StorageReady` once the reconciler has seen it (in-memory storage is always usable) | — |
| ObjectStore | True / `StorageReady` when RustFS answers a `HeadBucket` for the collab bucket (name in [object-store.md](object-store.md)). False / `StorageError` with the error text otherwise; probed again every 30 s | — |
| Channel | True / `StorageReady` once seen (instances need no storage). False / `WriterConflict` when another Channel names the same writer Agent: set on every Channel sharing that writer, and such Channels set up no instances until fixed | True / `Resolved`; False / `AgentNotFound`, with the message listing missing writer or listener Agents. Doesn't affect `Ready`, as in kagent's `agent_types.go` |

`Unknown` / `Pending` is not written by the proxy. It's what a fresh object shows before the proxy first sees it, because there are no conditions yet. Each condition carries `observedGeneration`.

Access rules aren't reflected in status. While a primitive is in `open` mode its `spec.access` is ignored; `collab_whoami` and the live view show the mode.

## Reconciler behaviour

One controller-runtime manager inside the proxy (no leader election; there's one replica). Informers:

| Watched | How | Used by |
| --- | --- | --- |
| `Channel`, `KVStore`, `ObjectStore` (all namespaces) | full objects | policy, `collab_list`, channels, KV, objects, status |
| `Agent` (`api.kagent.dev/v1alpha3`) | full objects. The proxy reads metadata (annotation, labels, UID) plus `spec.template.inline.description` for `collab_list`; an Agent using `template.ref` shows an empty description | policy (target annotation), `collab_list`, Channel `ResolvedRefs`, invalid-annotation events |

Event handling:

| Event | Effect |
| --- | --- |
| Store or Channel created | Set `Ready`. Channel: compute `ResolvedRefs`. Usable on the next tool call. |
| `spec` changed | Next operation uses the new spec. `access` changes apply to the next call. Channel writer/listener changes apply to **new** instances only. Existing instances keep their sessions. |
| Agent created or deleted | Recompute `ResolvedRefs` for Channels that name it. |
| Channel created, changed or deleted | Recompute `WriterConflict` for all Channels in the namespace. |
| Agent annotation changed | Re-parse it. If invalid, emit the Warning Event once for that resourceVersion. |
| Object deleted | Calls naming it return `not_found` from that moment. Its in-memory data is dropped (below). |

Deleting collab objects or restarting the proxy during a demo is not supported: in-memory state (KV contents, channel instances, queues, provenance) is simply gone, and the demo is started again with `make demo-reset`. There is no recovery logic.

### Data keying

| Data | Key | On delete |
| --- | --- | --- |
| KV contents | KVStore `metadata.uid` | `kv.Store.Drop(uid)` |
| Channel instances | Channel `metadata.uid` | `channels.Registry.Drop(uid)`. Instances are forgotten; later publishes from their writer sessions get `failed_precondition`. Sessions themselves are left to kagent's normal expiry |
| Objects (seeded and uploaded) | RustFS key `objectstores/<ns>/<name>/<object>.tar.gz` in the collab bucket (by name, because `make demo-seed` writes them before the CRD may exist; see [object-store.md](object-store.md)) | Nothing. `objects.Store.Drop` is a no-op, and `make demo-reset` cleans the bucket |

No finalizers and no periodic sweep. Delete handling runs from the informer's delete event.

### State machine: one store or channel object

```
States: UNSEEN, READY, STORAGE_ERROR (ObjectStore only), GONE

UNSEEN --add event--> READY (KVStore, Channel), or probe RustFS (ObjectStore)
    probe ok --> READY;  probe fails --> STORAGE_ERROR
STORAGE_ERROR --probe ok (every 30 s)--> READY
READY --30 s probe fails (ObjectStore)--> STORAGE_ERROR
READY | STORAGE_ERROR --update event--> same state; next operation uses new spec
READY | STORAGE_ERROR --delete event--> GONE: Drop(uid); tool calls return not_found
```

A failed status write is logged; the next change writes status again.

## RBAC for the proxy

ClusterRole `kagent-collab`:

- `collab.kagent.dev`: `channels`, `kvstores`, `objectstores`: get, list, watch; `*/status`: get, patch.
- `api.kagent.dev`: `agents`: get, list, watch. No update or patch: the proxy never writes to an Agent.
- core `events` (and `events.k8s.io`): create, patch.
- Nothing on Secrets cluster-wide. The proxy mounts its own Secrets: `kagent-collab-identity` and the RustFS credentials.

For humans, two aggregated roles: `kagent-collab-view` (aggregate to `view`) and `kagent-collab-edit` (aggregate to `edit` and `admin`). Namespace `edit` therefore means data access, which is accepted.

## Dependencies

- Kubernetes API (informers, status patches, events).
- `kv.Store.Drop`, `channels.Registry.Drop`, `objects.Store.Probe` (by interface).
- Consumers read objects through `reconciler.Cache`: `GetChannel`, `GetKVStore`, `GetObjectStore`, `GetAgentMeta`, `ListAll(kind)`.

## Integration tests

`contract` tests run with envtest (real API server, CRDs installed) and fakes for KV, channels and RustFS. CEL tests are `unit`, using kagent's `*_cel_test.go` pattern.

Schema and CEL (`unit: crds/cel-*`):

- a Subject with both `name` and `selector`, or neither → rejected; `selector` with `namespace` → rejected;
- `verbs: ["*"]`, `verbs: [publish]` on a KVStore → rejected; `resources` on a store rule → rejected (unknown field, pruned or strict);
- an Agent annotation with a verb other than `send`, or with a `resources` field → invalid (whole annotation ignored, see [policy.md](policy.md));
- empty `description`; description over 1024 → rejected;
- Channel with no listeners, 17 listeners, duplicate listener names, or the writer as a listener → rejected;
- name patterns: uppercase or `_` → rejected.

Reconciler (`contract: crds/*`):

- apply a KVStore → `Ready=True/StorageReady` within 2 s, `observedGeneration` set;
- ObjectStore with RustFS down → `Ready=False/StorageError`; RustFS up → `True` within 30 s;
- Channel naming a missing listener → `ResolvedRefs=False/AgentNotFound` and `Ready=True`; create the Agent → `ResolvedRefs=True`;
- two Channels with the same writer → both `Ready=False/WriterConflict`; delete one → the other returns to `Ready=True`;
- no status write when nothing changed (count patch calls);
- delete a KVStore → `Drop(uid)` called once, and its tools return `not_found`;
- an Agent annotation change is visible to `GetAgentMeta` within 2 s; an invalid annotation → exactly one Warning Event per resourceVersion;
- the proxy has no RBAC for Secrets or for Agent update (checked with `kubectl auth can-i` against the ClusterRole).

`e2e`: `kubectl get collab` lists all objects with `Ready=True` after `make demo-up`. This is covered by each phase's setup check.
