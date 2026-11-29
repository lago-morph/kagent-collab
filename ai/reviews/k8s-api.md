# Kubernetes API-conventions review of spec v0.2

## Verdict

I would build the three CRDs from this spec with the type-level changes below. The core choices hold up: a separate `collab.kagent.dev` group, namespaced objects, a status subresource with a `Ready` condition, data keyed by UID, and no finalizer. What the spec does not yet pin down is the API shape itself (Go types, defaults, list semantics, condition reasons, status contents). The Agent annotation is the one part I would not build as written; it should become a small policy CRD. I am highly confident in the CRD findings and moderately confident in the escalation analysis, which partly depends on kagent's management API (verified, cited below).

## Strengths

- A separate API group from kagent's `api.kagent.dev` (`go/api/v1alpha3/groupversion_info.go:30`). This keeps ownership clear and lets the prototype be uninstalled cleanly.
- The rule shape (`verbs` / `resources` / `subjects`) is familiar to anyone who knows RBAC, rules are additive only, and there are no deny rules. That makes the policy easy to reason about and the matcher can be tested exhaustively.
- Session owners are set in proxy config, never on objects (§5.2). This closes the obvious escalation where a CRD editor makes sessions run as an arbitrary user.
- Data is keyed by UID with "recreate = empty" semantics, and the spec says so explicitly (§3.3, §6.5).
- No finalizer, so namespace deletion is never blocked by a dead proxy. This is the right call for a prototype.
- Proxy RBAC is read-only on spec and writes only `/status` (§9.2). That is least privilege.

## Findings

1. **[major] The Agent annotation is an unvalidated, unowned policy channel. Replace it with an `AgentAccessPolicy` CRD.** (§4.3, §5.1, §10.2)
   - Problem: YAML inside an annotation gets no schema, no CEL, no defaulting and no status, and it fails open-to-nothing silently: an invalid annotation is visible only in `/v1/state` and as a `policy_invalid` event. Kubernetes CEL (CRD rules or ValidatingAdmissionPolicy) has no JSON or YAML decode function, so admission cannot validate it without a webhook. The annotation also lives on an object owned by another controller. The proxy must not write Agent status: the kagent controller owns the Agent conditions, and `agent_types.go:111-119` caps the list at `MaxItems=5`. Without that, there is no place to report "invalid rule" on the Agent itself. It also couples "who may grant A2A to this Agent" to "who may update the Agent".
   - Evidence: kagent's own `UpdateAgent` replaces `Spec` and `Labels` and silently ignores incoming annotation changes (`go/core/internal/grpcserver/agent.go:87-89`). Annotations survive UI edits, but they cannot be managed through kagent's API, only through kubectl or GitOps.
   - Suggestion: add a fourth CRD, `AgentAccessPolicy` (sketch below), in the Gateway API policy-attachment style: `spec.targetRef: {name}` names an Agent in the same namespace, `spec.rules[]` uses the same rule type, and multiple policies per Agent combine as a union. It gets a full schema with enums, `ExactlyOneOf`, CEL, `status.conditions` (`Accepted`, `ResolvedRefs`), printer columns, and separate RBAC, so a platform team can own A2A grants while app teams own Agents. In core it can either stay as is or fold into `Agent.spec.access`, with the same rule type. If you must keep the annotation, require JSON, add a `failurePolicy: Ignore` validating webhook served by the proxy, and emit a Warning `Event` on the Agent (not a status write) for invalid content.

2. **[major] Agents can be relabelled into selector grants, through the kagent API, by anyone who can reach the controller.** (§4.3 "Subjects", §10.2 `incident-notes`, §4.5)
   - Problem: selector subjects are controlled by the subject's labels, not by the object owner. NetworkPolicy has the same property, but there pod labels are guarded by pod RBAC. Here, kagent's management API replaces Agent labels wholesale (`agent.go:89`), and in chart-default `insecure` mode with `NoopAuthorizer` anyone who reaches the controller can do that. Relabelling any Agent with `collab.kagent.dev/team: diag` grants it `read` on `incident-notes` and `subscribe` on `alerts`.
   - Suggestion: state this in §4.5. Prefer `name` subjects for every write-class verb in the scenarios. Consider a CEL rule or documentation guidance that selectors grant only read-class verbs (`read`, `subscribe`) in v1alpha1. Do not use the system prefix `collab.kagent.dev/` for user-defined team labels: that domain should mean "set by the collab system", so a plain `team: diag` is better.

3. **[major] A2A subject resolution keys Agents by name, not UID. A recreated Agent inherits old sessions, and old sessions inherit new grants.** (§4.1 step 4)
   - Problem: the resolver reads "the Agent named by `session.agent.ref`". If Agent `bug-analyst` is deleted and recreated, sessions of the old incarnation resolve to the new object's labels and to name grants meant for the new one.
   - Evidence: kagent's `agentidentity.Service.Resolve` checks exactly this. It compares `session.GetAgent().GetUid()` and the revision's `AgentUID` with the live Agent's UID, and rejects a deleting Agent: "replacing an Agent with the same name does not transfer metadata authority" (`go/core/internal/service/agentidentity/service.go`).
   - Suggestion: in step 4, require `agent.metadata.uid == session.agent.uid` and `deletionTimestamp == nil`, otherwise return `unauthenticated`. Use a metadata-only informer (`PartialObjectMetadata`) for Agents, as kagent does there; the proxy needs only labels and UID, not the spec. Flag to the kagent expert: `AgentIdentityService` (audience `kagent-agent-info`) is a sanctioned, verified session→Agent resolver in 1.0.1. The proxy receives a `kagent-collab` token, so it cannot reuse that path directly, but it is the obvious core replacement for the `all_creators` scan.

4. **[major] The data-deletion and sweep design can destroy data on transient conditions. Add a grace period and guard the sweep.** (§6.1, §6.5)
   - Problem: "delete data when the delete event is seen" plus "sweep every UID that no longer exists" has no undo. The sweep is unsafe if it runs:
     - before the informer cache has synced;
     - after a List that silently returns a subset (proxy watch scope later narrowed to some namespaces, or RBAC lost on a namespace);
     - after the CRD is reinstalled.
     
     An accidental `kubectl delete`, an Argo CD prune or replace, or a Velero restore (new UIDs) also wipes data instantly. The no-finalizer decision itself is sound: if the proxy is down during a delete, the startup sweep catches it. The problem is irreversibility.
   - Suggestion:
     - Keep a `resources` table `(uid, kind, namespace, name, first_seen, deleted_at)`.
     - On a delete event, set `deleted_at` (a tombstone) and purge after `storage.deleteGracePeriod` (default 24h in the demo; 0 allowed).
     - Run the sweep only after `WaitForCacheSync`, and only for kinds whose List succeeded, scoped to watched namespaces. Rows unseen by a successful List are tombstoned, not deleted.
     - Key data by an internal `store_id` mapped from the UID, so a future "adopt data from UID X" operation (group migration, restore) is a single-row update (see finding 12).
     - Emit a Normal `Event` `DataPurged` on purge.
     - Optional per-object `spec.deletionPolicy: Delete|Retain` (Crossplane / PV reclaim style) if anyone asks; I would not add it to v1alpha1.

5. **[major] `notify[]` is keyed by list index, and `notify.agent` can cross namespaces.** (§6.2, §3.3 `notify_state (channel_uid, notify_index)`)
   - Problem: index-keyed state breaks when the list is reordered or an entry is inserted. The debounce window and the rate counter silently transfer to a different Agent. `notify.agent: {name}` does not say whether a `namespace` is allowed. In open mode (phases 1-3) a channel editor can make the proxy open sessions of any Agent, owned by `notify.owner` (admin).
   - Suggestion:
     - Make `notify` a `+listType=map` with a required `name` key, and key `notify_state` by `(channel_uid, notify_name)`.
     - Rename the reference to `agentRef` to match kagent's `harnessRef` / `egressPolicyRefs` naming.
     - Make it same-namespace only, matching kagent's stated rule "References are local to the Agent's namespace" (`agent_types.go:43-45`).
     - Report a missing target Agent as `ResolvedRefs=False, reason=AgentNotFound`.

6. **[major] `Ready` semantics are underspecified, and open mode is invisible on the object.** (§6.1)
   - Problem: "Ready=True once the proxy has seen the object" has no False or Unknown cases, no reasons, and no rule for the effect of dangling subjects or notify targets. A user who writes `spec.access` during phases 1-3 sees `Ready=True` while the rules are ignored. That is a safety trap, and also an obvious demo question.
   - Suggestion: use `metav1.Condition` with per-condition `observedGeneration` and CamelCase reasons, and follow kagent's convention that reference problems do not affect Ready (`agent_types.go:111-114`). Define:
     - `Ready`: True/`StorageReady`; False/`StorageError`; Unknown/`Pending`.
     - `ResolvedRefs`: True/`Resolved`; False/`AgentNotFound` or `ChannelNotFound`, with the message listing the dangling `name` subjects or notify targets. Dangling name grants are also a squatting risk: whoever later creates an Agent with that name inherits the grant.
     - `AccessEnforced`: True/`Enforced`; False/`OpenMode` ("access rules are ignored: collab proxy policy.enforce does not include channel").

     Show `Ready` and `Enforced` as printer columns. Write status only on change, using server-side-apply with field manager `kagent-collab`. Without a heartbeat, a stale `Ready=True` while the proxy is down is acceptable; `/readyz` covers liveness.

7. **[major] Status contents: put coarse usage in status, keep data-plane detail out.** (§6.1, §12)
   - Problem: the spec does not say whether status carries counts. Per-operation status writes (each publish or put) would turn etcd into a write-amplified metrics store. Unbounded lists (objects, keys, cursors) risk the roughly 1.5 MiB object limit.
   - Suggestion: add a `status.usage` summary refreshed at most once per 60 s and only when it has changed. Agents never read it; it is for `kubectl get` and the demo.

     | Kind | Usage fields |
     | --- | --- |
     | Channel | `messages`, `firstSeq`, `lastSeq`, `subscribers` (cursors) |
     | Memory | `keys`, `revision`, `bytes` |
     | Blob | `objects`, `versions`, `bytes` |

     Sizes should be `resource.Quantity`. Never put per-key, per-object, per-cursor or per-session lists in status: those stay in `/v1/state` and `collab_list`. Mark usage as approximate and eventually consistent.

8. **[minor] Kind and short-name naming.** (§1, §6)
   - Problem: `AgentBlob` names a versioned collection of named objects, not one blob. Tools already call both stores a `store` (§7.4, §7.5). `AgentMemory` also collides conceptually with kagent's existing per-agent vector memory (`MemoryService`, `database.Memory{AgentName, Embedding}` in `go/core/internal/database/models.go:35`), which will confuse kagent users.
   - Suggestion: consider `AgentObjectStore` (`agentobjectstores`) and `AgentMemoryStore` (or `SharedMemory`), or at least say in the spec why the current names were chosen. Either way:
     - Join the `kagent` category, as every kagent CRD does (`categories=kagent` in `agent_types.go:27`, `remotemcpserver_types.go:115`), plus a `collab` category, so `kubectl get kagent` and `kubectl get collab` both work.
     - Add short names in kagent's style (`rmcps`, `mc`, `mprov`): `achan`, `amem`, `ablob` (or `aos`).
     - Use explicit `path=` and `singular=` markers. The plural `agentmemories` is right; controller-gen produces it, but pin it.

9. **[minor] Verb and resource vocabulary on Agent, and the matcher "extension".** (§4.3 table)
   - Problem: `create-session` is a hyphenated compound verb next to `send` on two resources. The "agent-sessions covers caller-sessions" extension breaks the claim of matching like upstream `RuleAllows`.
   - Suggestion: keep the matcher pure. The proxy builds the request as `send` on `caller-sessions` when provenance says the same caller session created the target, and otherwise as `send` on `agent-sessions`. For a same-caller session it checks `caller-sessions` and then `agent-sessions`. That is an authorizer fallback, not a matcher change. Optionally rename the verb to `create` on resource `sessions` (`{verbs:[create], resources:[sessions]}`), which reads as RBAC. Either way, enforce the valid pairs with CEL (sketch).
   - Drop `*` from the v1alpha1 verb enums. Wildcards silently grant verbs added later, which is the classic RBAC footgun; each CRD has only two verbs anyway.

10. **[minor] Validation the spec asserts but does not specify.** (§4.3 "Validation", §6.1-6.4)
    - Spell out each of the following:
      - **Separate rule types per CRD.** Verb enums differ, and controller-gen has no generics, so define `ChannelAccessRule`, `StoreAccessRule` and `AgentAccessRule` around a shared `Subject`.
      - **No `resources` field on the three collab CRDs.** The table says "(omit)", so it should not exist in their schema at all.
      - **Subject `ExactlyOneOf=name;selector`.** kagent already uses this marker with controller-tools v0.22 (`agent_types.go:69`, `egresspolicy_types.go:41`, `go/go.mod:499`).
      - **Subject CEL rules.** `selector` only with `kind: Agent`, and `selector` and `namespace` mutually exclusive, since §4.3 says selectors match only in the object's namespace.
      - **Name patterns.** DNS-1123 subdomain and label patterns, copied from kagent's `ObjectReference` (`common_types.go:29-36`).
      - **List bounds.** `MaxItems` on `access` (32), `subjects` (16), `verbs` (2) and `notify` (4). This also bounds CEL cost estimation for list-traversing rules.
      - **List types.** `+listType=set` for verbs and `+listType=atomic` for `access` and `subjects`. With atomic lists, a server-side apply from a second field manager replaces the grant list rather than merging grants in silently.
      - **`description`.** `MinLength=1`, `MaxLength=1024`. It is model-facing text, so bound the token cost.
      - **Durations and defaults.** `retention.maxAge` and `notify.debounce` should be `*metav1.Duration` with CEL range checks, as kagent does (`remotemcpserver_types.go:67-71`). Specify defaults for an omitted `retention`; the spec is currently silent. Remember that nested `+kubebuilder:default` values only apply if the parent is present, so the parent needs `+kubebuilder:default={}`.
      - **`retention.maxMessages`.** `int32`, 1 to 1,000,000.
      - **Empty selector.** State whether `selector: {}` (matches every Agent in the namespace, NetworkPolicy semantics) is allowed. I suggest allowing it but documenting it loudly, or forbidding it with CEL for write verbs.
      - **Immutability.** State that v1alpha1 has no immutable fields on the three CRDs, so that is a decision rather than an omission. `AgentAccessPolicy.spec.targetRef` should be immutable (`self == oldSelf`) to keep the proxy's index simple.
    - Add CEL unit tests in the style of kagent's `*_cel_test.go` (`go/api/v1alpha3/egresspolicy_cel_test.go`) to the phase 4 checks.

11. **[minor] RBAC for the proxy and for humans is incomplete.** (§9.2)
    - The proxy also needs:
      - `events` create/patch, for `policy_invalid`, `DataPurged` and `ResolvedRefs` warnings;
      - `agents` get/list/watch, metadata only;
      - nothing on Secrets;
      - no `update` on the main resources (keep it that way; adding a finalizer later would require it).
    - Offer a namespaced mode that mirrors kagent's `rbacNamespaces` (a Role per namespace, `helm/kagent/templates/rbac/management-role.yaml`), with the watch scope and sweep scope matching it (see finding 4).
    - Humans: kagent ships no aggregated user roles (no `aggregate-to-*` anywhere in `helm/`). Add three:
      - `kagent-collab-view`: `rbac.authorization.k8s.io/aggregate-to-view: "true"`, get/list/watch on the four CRDs.
      - `kagent-collab-edit`: aggregate to `edit` and `admin`, create/update/patch/delete/deletecollection.
      - `kagent-collab-policy-admin`: not aggregated, for `agentaccesspolicies`, if A2A grants should be narrower than namespace `edit`.
    - Document the consequence that namespace `edit` = data access. Anyone with `edit` can grant an Agent they control read access to every store in the namespace. This is the same as NetworkPolicy being in `edit`, but it should be stated.

12. **[minor] Version and group evolution.** (§1 "Decisions fixed", §0.3)
    - Mark v1alpha1 `+kubebuilder:storageversion` now, as kagent does for its storage versions (`remotemcpserver_types.go:114`).
    - Plan v1beta1 as "served both, storage v1beta1, conversion `None`" if the schema is unchanged, or a conversion webhook in the controller manager if fields are renamed. The rule and subject shape is the most likely churn. Either way, run storage-version migration and prune `status.storedVersions` before dropping v1alpha1.
    - A **group** change (`collab.kagent.dev` → `api.kagent.dev`) is not a conversion. Objects must be recreated, UIDs change, and with UID keying all data is swept. Decide now:
      - keep `collab.kagent.dev` in core (kagent already had a second group, `mcp.kagent.dev`, referenced in `go/core/internal/grpcserver/tool.go:20`); or
      - accept migration through the `store_id` adoption path in finding 4.
    - Ship the CRDs in a separate chart or `crds/` dir, as kagent does with `helm/kagent-crds`, so that `helm uninstall` of the proxy never deletes CRs and therefore never deletes data.

13. **[minor] `/v1/can-i` and audit identifiers.** (§4.4, §7.6, §12.1)
    - Decision events cite a rule *index*, which shifts on every edit. Add an optional `name` per rule (`MaxLength=63`) and report `{objectGeneration, ruleIndex, ruleName}`.
    - Shape the `/v1/can-i` body like `SubjectAccessReview.spec` (`resourceAttributes{namespace, group, resource, name, subresource, verb}`, plus a subject) so `kubectl auth can-i` users recognise it.

## Recommended Go type sketches (`collab.kagent.dev/v1alpha1`)

```go
// groupversion_info.go
// +groupName=collab.kagent.dev
// +kubebuilder:object:generate=true
package v1alpha1

// ---------- shared ----------

// +kubebuilder:validation:Enum=Agent;AgentChannel
type SubjectKind string

// Subject selects principals. Name subjects may name another namespace;
// selector subjects match Agents in the object's own namespace only.
// +kubebuilder:validation:ExactlyOneOf=name;selector
// +kubebuilder:validation:XValidation:rule="!has(self.selector) || self.kind == 'Agent'",message="selector is only valid for kind Agent"
// +kubebuilder:validation:XValidation:rule="!has(self.selector) || !has(self.namespace)",message="selector subjects match this object's namespace; unset namespace"
type Subject struct {
	// +required
	Kind SubjectKind `json:"kind"`
	// +optional
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name,omitempty"`
	// Namespace defaults to the object's namespace.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Namespace string `json:"namespace,omitempty"`
	// Selector matches Agents by label. {} matches every Agent in the namespace.
	// +optional
	Selector *metav1.LabelSelector `json:"selector,omitempty"`
}

// RuleMeta is embedded in every rule type.
type RuleMeta struct {
	// Name labels the rule in decision events; optional.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name,omitempty"`
	// +required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +listType=atomic
	Subjects []Subject `json:"subjects"`
}

// LocalAgentReference names an Agent (api.kagent.dev) in the same namespace.
type LocalAgentReference struct {
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`
}

const (
	ConditionReady          = "Ready"          // True: StorageReady; False: StorageError; Unknown: Pending
	ConditionResolvedRefs   = "ResolvedRefs"   // False: AgentNotFound | ChannelNotFound (does not affect Ready)
	ConditionAccessEnforced = "AccessEnforced" // True: Enforced; False: OpenMode
	ConditionAccepted       = "Accepted"       // AgentAccessPolicy only: False: TargetNotFound | Conflict
)

// CommonStatus is embedded by every collab status.
type CommonStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +optional
	// +listType=map
	// +listMapKey=type
	// +kubebuilder:validation:MaxItems=8
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ---------- AgentChannel ----------

// +kubebuilder:validation:Enum=publish;subscribe
type ChannelVerb string

type ChannelAccessRule struct {
	RuleMeta `json:",inline"`
	// +required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=2
	// +listType=set
	Verbs []ChannelVerb `json:"verbs"`
}

type ChannelRetention struct {
	// +optional
	// +kubebuilder:default=1000
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000000
	MaxMessages *int32 `json:"maxMessages,omitempty"`
	// +optional
	// +kubebuilder:default="168h"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m') && duration(self) <= duration('8760h')",message="maxAge must be between 1m and 8760h"
	MaxAge *metav1.Duration `json:"maxAge,omitempty"`
}

type ChannelNotify struct {
	// Name keys this entry's debounce and rate-limit state.
	// +required
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`
	// +required
	AgentRef LocalAgentReference `json:"agentRef"`
	// +optional
	// +kubebuilder:default="10s"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s') && duration(self) <= duration('1h')",message="debounce must be between 1s and 1h"
	Debounce *metav1.Duration `json:"debounce,omitempty"`
}

type AgentChannelSpec struct {
	// Description is shown to models by collab_list.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Description string `json:"description"`
	// +optional
	// +kubebuilder:default={}
	Retention *ChannelRetention `json:"retention,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxItems=4
	// +listType=map
	// +listMapKey=name
	Notify []ChannelNotify `json:"notify,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxItems=32
	// +listType=atomic
	Access []ChannelAccessRule `json:"access,omitempty"`
}

// ChannelUsage is refreshed at most once a minute; approximate.
type ChannelUsage struct {
	Messages    int64             `json:"messages"`
	FirstSeq    int64             `json:"firstSeq,omitempty"`
	LastSeq     int64             `json:"lastSeq,omitempty"`
	Subscribers int32             `json:"subscribers"`
	Bytes       resource.Quantity `json:"bytes"`
}

type AgentChannelStatus struct {
	CommonStatus `json:",inline"`
	// +optional
	Usage *ChannelUsage `json:"usage,omitempty"`
}

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:resource:path=agentchannels,singular=agentchannel,shortName=achan,scope=Namespaced,categories=kagent;collab
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=='Ready')].status`
// +kubebuilder:printcolumn:name="Enforced",type=string,JSONPath=`.status.conditions[?(@.type=='AccessEnforced')].status`
// +kubebuilder:printcolumn:name="Last Seq",type=integer,JSONPath=`.status.usage.lastSeq`
// +kubebuilder:printcolumn:name="Description",type=string,JSONPath=`.spec.description`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type AgentChannel struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +required
	Spec AgentChannelSpec `json:"spec"`
	// +optional
	Status AgentChannelStatus `json:"status,omitempty"`
}

// ---------- AgentMemory and AgentBlob (same rule type) ----------

// +kubebuilder:validation:Enum=read;write
type StoreVerb string

type StoreAccessRule struct {
	RuleMeta `json:",inline"`
	// +required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=2
	// +listType=set
	Verbs []StoreVerb `json:"verbs"`
}

type StoreSpec struct {
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Description string `json:"description"`
	// +optional
	// +kubebuilder:validation:MaxItems=32
	// +listType=atomic
	Access []StoreAccessRule `json:"access,omitempty"`
}

type MemoryUsage struct {
	Keys     int64             `json:"keys"`
	Revision int64             `json:"revision"`
	Bytes    resource.Quantity `json:"bytes"`
}

type AgentMemoryStatus struct {
	CommonStatus `json:",inline"`
	// +optional
	Usage *MemoryUsage `json:"usage,omitempty"`
}

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:resource:path=agentmemories,singular=agentmemory,shortName=amem,scope=Namespaced,categories=kagent;collab
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=='Ready')].status`
// +kubebuilder:printcolumn:name="Enforced",type=string,JSONPath=`.status.conditions[?(@.type=='AccessEnforced')].status`
// +kubebuilder:printcolumn:name="Keys",type=integer,JSONPath=`.status.usage.keys`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type AgentMemory struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +required
	Spec StoreSpec `json:"spec"`
	// +optional
	Status AgentMemoryStatus `json:"status,omitempty"`
}

type BlobUsage struct {
	Objects  int32             `json:"objects"`
	Versions int32             `json:"versions"`
	Bytes    resource.Quantity `json:"bytes"`
}

type AgentBlobStatus struct {
	CommonStatus `json:",inline"`
	// +optional
	Usage *BlobUsage `json:"usage,omitempty"`
}

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:resource:path=agentblobs,singular=agentblob,shortName=ablob,scope=Namespaced,categories=kagent;collab
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=='Ready')].status`
// +kubebuilder:printcolumn:name="Enforced",type=string,JSONPath=`.status.conditions[?(@.type=='AccessEnforced')].status`
// +kubebuilder:printcolumn:name="Objects",type=integer,JSONPath=`.status.usage.objects`
// +kubebuilder:printcolumn:name="Size",type=string,JSONPath=`.status.usage.bytes`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type AgentBlob struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +required
	Spec StoreSpec `json:"spec"`
	// +optional
	Status AgentBlobStatus `json:"status,omitempty"`
}

// ---------- AgentAccessPolicy (replaces the collab.kagent.dev/access annotation) ----------

// +kubebuilder:validation:Enum=create-session;send
type AgentVerb string

// +kubebuilder:validation:Enum=caller-sessions;agent-sessions
type AgentResource string

// +kubebuilder:validation:XValidation:rule="has(self.resources) ? self.verbs.all(v, v == 'send') : self.verbs.all(v, v == 'create-session')",message="create-session takes no resources; send requires caller-sessions or agent-sessions"
type AgentAccessRule struct {
	RuleMeta `json:",inline"`
	// +required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=2
	// +listType=set
	Verbs []AgentVerb `json:"verbs"`
	// +optional
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=2
	// +listType=set
	Resources []AgentResource `json:"resources,omitempty"`
}

type AgentAccessPolicySpec struct {
	// TargetRef is the Agent, in this namespace, whose sessions these rules open.
	// Several policies may target one Agent; their rules are unioned.
	// +required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="targetRef is immutable"
	TargetRef LocalAgentReference `json:"targetRef"`
	// +required
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=32
	// +listType=atomic
	Rules []AgentAccessRule `json:"rules"`
}

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:storageversion
// +kubebuilder:resource:path=agentaccesspolicies,singular=agentaccesspolicy,shortName=aap,scope=Namespaced,categories=kagent;collab
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Target",type=string,JSONPath=`.spec.targetRef.name`
// +kubebuilder:printcolumn:name="Accepted",type=string,JSONPath=`.status.conditions[?(@.type=='Accepted')].status`
// +kubebuilder:printcolumn:name="Enforced",type=string,JSONPath=`.status.conditions[?(@.type=='AccessEnforced')].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type AgentAccessPolicy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +required
	Spec AgentAccessPolicySpec `json:"spec"`
	// +optional
	Status CommonStatus `json:"status,omitempty"`
}
```

Notes on the sketch:
- Memory and Blob share `StoreSpec`, which keeps rule semantics identical.
- `AgentAccessPolicy` is Accepted=False/`TargetNotFound` if the Agent is missing, and the proxy's index is keyed by target UID.
- If the "4th CRD" breaks the 3-CRD target, the honest trade is: one more Kind, minus one unvalidated YAML-in-annotation surface and one webhook.

## Inline rules vs. a separate binding: assessment

| Model | Where consent lives | Who can grant | Fit here |
| --- | --- | --- | --- |
| K8s RBAC Role + RoleBinding | Separate objects; `bind` / `escalate` checks | Holders of `bind` or a superset | Overkill: humans hold no data-plane permissions, so there is nothing to escalate *from* |
| NetworkPolicy | Inline on a policy object, selector-attached to targets | Namespace `edit` | Closest analogue; same label-edit caveat (finding 2) |
| Istio AuthorizationPolicy | Separate object, selector or `targetRef` to workloads, union with deny precedence | Policy editors, separable from workload editors | Matches `AgentAccessPolicy` |
| Gateway API ReferenceGrant | In the *target* namespace; target-owner consent for cross-namespace refs | Target namespace owner | Inline rules already are target-owner consent; cross-namespace name subjects need no subject-side consent because a grant is benign to the grantee |

Conclusion:
- Inline `spec.access` on the three collab CRDs is sound. The object owner is the data owner, the rule is co-located, `kubectl get -o yaml` shows the full policy, and there is no discovery problem.
- Keep the door open for an additive `AccessBinding` later (union semantics, so it is non-breaking) if grantor and owner become different personas.
- For Agent, which is owned by another controller and another API, use a separate attached policy.

## Gaps and question menu

1. What is the default `retention` when it is omitted? Suggested: `maxMessages: 1000`, `maxAge: 168h`, applied via defaulting so it is visible in `kubectl get -o yaml`.
2. Can a subject `namespace` differ from the object's for `AgentChannel` subjects, and for notify? Suggested: name subjects may cross namespaces; notify `agentRef` and selectors may not.
3. Is `selector: {}` (all Agents in the namespace) intentional, and is it allowed for `write` / `publish`? Suggested: allowed for read-class verbs only in v1alpha1.
4. Which conditions exist, with which reasons, and which of them affect `Ready`? Suggested: the table in finding 6.
5. What goes in status, and how often is it written? Suggested: conditions plus a ≤1/min usage summary; no lists.
6. What happens to data when an object is deleted by mistake? Suggested: a 24h tombstone grace period, with a sweep that runs only after cache sync and a successful List.
7. Is the API group permanent? Suggested: yes, `collab.kagent.dev` survives into core. Otherwise define the UID-adoption migration now.
8. How is the Agent access policy represented? Suggested: `AgentAccessPolicy` CRD with `targetRef`.
9. Do subjects carry an `apiGroup` like RBAC `Subject`? Suggested: not in v1alpha1 (closed `kind` enum). Add it when `User`, `ServiceAccount` or `Sandbox` subjects arrive (§14.6); adding an optional field is non-breaking.
10. How is a dangling name grant surfaced, given the squatting risk? Suggested: `ResolvedRefs=False` with the names in the message, and a Warning Event.
11. Which user-facing ClusterRoles ship, and does namespace `edit` include the right to grant A2A? Suggested: view and edit aggregated; `agentaccesspolicies` in a separate, non-aggregated policy-admin role.
12. Does the proxy watch all namespaces or a list? Suggested: configurable, mirroring kagent's `rbacNamespaces`, with the sweep scoped to the same set.
13. Are the CRDs shipped separately from the proxy deployment? Suggested: yes (a `crds/` chart), so uninstalling the proxy never cascades to data.
14. How is the session→Agent binding checked on Agent recreate? Suggested: a UID equality check (finding 3).
15. What does `observedGeneration` mean when a spec change is applied lazily ("applies to the next operation")? Suggested: the reconciler bumps it as soon as it has parsed the new spec into its index; there is no wait for a data operation.

## Likely tensions with other roles

- **Architect / demo:** a 4th CRD (`AgentAccessPolicy`) against the "3 CRDs" target. Rebuttal: it removes the annotation's silent failure, a demo hazard during the "live rule flip".
- **Infrastructure / tester:** the tombstone grace period complicates "delete and recreate starts empty" (§11.3 check). Recreate still starts empty (new UID); only purge timing changes, so tests assert on the tombstone, not on disk.
- **kagent expert:** UID checks and metadata-only informers for Agents; whether `AgentIdentityService` can replace the `all_creators` scan; whether label edits through kagent's API should be restricted.
- **Agent developer:** `notify` entries now need a `name`; removing `*` verbs; selector grants limited to read-class verbs.
- **UI designer:** status `usage` and conditions give the live view and `kubectl get` the same source of truth, but update at most once a minute, so the page should not read them for live counts.
- **Substrate expert:** none in this lens.
