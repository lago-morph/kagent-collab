// Package liveview is the live view: the view model behind the visualizer,
// held in the proxy and fed only by the proxy's own components, in-process,
// through Sink (architecture/ui.md "Contracts", observability.md "Live view
// data flow"). It never reads traces, logs or metrics back. The browser gets
// a snapshot (GET /ui/api/snapshot) and then deltas over SSE
// (GET /ui/api/events); internal/admin serves both.
//
// The Go structs in this file are the source of the TypeScript types in
// ui/src/api/types.ts; contract: ui/types keeps them aligned (Go writes
// sample JSON into test/fixtures/ui-types/, Vitest parses it).
package liveview

import (
	"encoding/json"
	"time"
)

// SSE event types on /ui/api/events (glossary "Telemetry names").
const (
	EventSession = "session"
	EventEdge    = "edge"
	EventTurn    = "turn"
	EventKV      = "kv"
	EventObjects = "objects"
	EventReview  = "review"
	EventDenial  = "denial"
	EventCaches  = "caches"
	EventPolicy  = "policy"
	EventWarning = "warning"
	EventTrace   = "trace"
	EventResync  = "resync"
)

// EventTypes lists every SSE event type, resync last.
var EventTypes = []string{
	EventSession, EventEdge, EventTurn, EventKV, EventObjects, EventReview,
	EventDenial, EventCaches, EventPolicy, EventWarning, EventTrace, EventResync,
}

// Session.CreatedBy values.
const (
	CreatedByVisualizer   = "visualizer"
	CreatedByChannelSetup = "channel-setup"
	CreatedByA2ASend      = "a2a_send"
)

// Session.State values (ui.md "State rules").
const (
	StateStarting = "starting"
	StateWorking  = "working"
	StateIdle     = "idle"
	StateFailed   = "failed"
)

// Edge.Kind values (glossary "message kind").
const (
	KindSend    = "send"
	KindReply   = "reply"
	KindChannel = "channel"
)

// Edge.Status values.
const (
	StatusQueued    = "queued"
	StatusDelivered = "delivered"
	StatusFailed    = "failed"
	// StatusRefused is a send the loop guard refused: it was never enqueued
	// or sent, and Edge.LoopGuard says which limit stopped it.
	StatusRefused = "refused"
)

// LoopGuard.Limit values (a2a.md "Loop guard"; the quota_exceeded
// details.limit).
const (
	LimitMaxDepth         = "max_depth"
	LimitMaxFanoutPerRoot = "max_fanout_per_root"
)

// LoopGuard is the loop-guard refusal on a refused edge: the limit, the
// value the send would have reached, the configured maximum and the chain's
// root. The visualizer shows it as a warning-pill row, for example "Loop
// guard: depth 9 > max 8, not sent" (ui-spec §4.2).
type LoopGuard struct {
	Limit  string `json:"limit"`  // LimitMaxDepth | LimitMaxFanoutPerRoot
	Value  int    `json:"value"`  // the hop, or the sessions created under the root, the send would reach
	Max    int    `json:"max"`    // a2a.loopGuard.maxDepth or a2a.loopGuard.maxFanoutPerRoot
	RootID string `json:"rootId"` // the chain's root session
}

// ActorVisualizer is Endpoint.Actor for the external caller (the visualizer,
// or any external-entry request).
const ActorVisualizer = "visualizer"

// Time is a timestamp in JSON as RFC 3339 in UTC with milliseconds, for
// example "2026-11-30T17:04:11.123Z".
type Time time.Time

// TimeLayout is Time's JSON layout.
const TimeLayout = "2006-01-02T15:04:05.000Z07:00"

// At converts a time.Time.
func At(t time.Time) Time { return Time(t) }

// Now is the current time.
func Now() Time { return Time(time.Now()) }

// Ptr returns a pointer to t, for the optional time fields.
func (t Time) Ptr() *Time { return &t }

// MarshalJSON writes the layout in UTC.
func (t Time) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Time(t).UTC().Format(TimeLayout))
}

// UnmarshalJSON reads any RFC 3339 time.
func (t *Time) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return err
	}
	*t = Time(v)
	return nil
}

// Session is one kagent session the proxy knows (event "session", upsert by
// ID). Field names follow ui.md's TypeScript Session.
type Session struct {
	ID                string `json:"id"`        // kagent session UUID = A2A contextId
	Agent             string `json:"agent"`     // "namespace/name"
	Name              string `json:"name"`      // readable name, as in the kagent sidebar
	CreatedBy         string `json:"createdBy"` // CreatedBy*
	ParentSessionID   string `json:"parentSessionId,omitempty"`
	Depth             int    `json:"depth"`
	RootID            string `json:"rootId,omitempty"`
	ChannelInstanceID string `json:"channelInstanceId,omitempty"`
	State             string `json:"state"` // State*
	QueueDepth        int    `json:"queueDepth"`
	Retrying          bool   `json:"retrying"`
	CreatedAt         Time   `json:"createdAt"`
	LastTurnAt        *Time  `json:"lastTurnAt,omitempty"`
	LastTraceID       string `json:"lastTraceId"` // 32 hex, "" when unknown
}

// Endpoint is one end of an Edge. Actor is ActorVisualizer for an external
// caller (from) or a reply to one (to); otherwise Session and Agent are set.
type Endpoint struct {
	Session string `json:"session,omitempty"`
	Agent   string `json:"agent,omitempty"`
	Actor   string `json:"actor,omitempty"`
}

// ChannelRef names a channel instance on a channel edge.
type ChannelRef struct {
	Name       string `json:"name"` // "namespace/name"
	InstanceID string `json:"instanceId"`
}

// Edge is one message that passed through the proxy's forwarder (event
// "edge", upsert by ID; Status moves queued to delivered or failed). A send
// the loop guard refused is one edge in status refused with LoopGuard set:
// it is never queued, and its To has no session when the send would have
// created one.
type Edge struct {
	ID          string      `json:"id"`   // collab message_id
	Kind        string      `json:"kind"` // Kind*
	From        Endpoint    `json:"from"`
	To          Endpoint    `json:"to"`
	InReplyTo   string      `json:"inReplyTo,omitempty"` // replies only
	TaskID      string      `json:"taskId,omitempty"`    // replies only
	Channel     *ChannelRef `json:"channel,omitempty"`
	Status      string      `json:"status"`              // Status*
	LoopGuard   *LoopGuard  `json:"loopGuard,omitempty"` // refused only
	Attempts    int         `json:"attempts"`
	Preview     string      `json:"preview"` // Preview(text)
	At          Time        `json:"at"`
	DeliveredAt *Time       `json:"deliveredAt,omitempty"`
	TraceID     string      `json:"traceId"`
}

// Turn is one task the proxy started (event "turn", upsert by Session and
// TaskID): start = delivery accepted, end = the task watcher saw it end.
type Turn struct {
	Session   string `json:"session"`
	TaskID    string `json:"taskId"`
	MessageID string `json:"messageId"` // the message that started it
	State     string `json:"state"`     // the A2A task state
	Start     Time   `json:"start"`
	End       *Time  `json:"end,omitempty"`
	TraceID   string `json:"traceId"`
}

// QueueItem is one message held in a session's inbound queue: waiting, or
// the head being delivered or retried (Attempts > 0).
type QueueItem struct {
	MessageID  string   `json:"messageId"` // the A2A message ID, as Edge.ID
	Kind       string   `json:"kind"`      // Kind*
	From       Endpoint `json:"from"`
	Preview    string   `json:"preview"` // Preview(text)
	EnqueuedAt Time     `json:"enqueuedAt"`
	Attempts   int      `json:"attempts"`
	TraceID    string   `json:"traceId"`
}

// Queue is GET /ui/api/sessions/{id}/queue: the messages the forwarder holds
// for one session, in delivery order. It reads the forwarder's queue
// directly; it has no SSE event (Session.QueueDepth and Retrying carry the
// changes).
type Queue struct {
	SessionID string      `json:"sessionId"`
	Items     []QueueItem `json:"items"` // [] when empty
}

// Message is the full text of one forwarded message, for
// GET /ui/api/messages/{id}. For a reply, Text is DisplayText of the parts the
// task watcher read from GetTask; the stored message keeps its parts. Message
// has no SSE event.
type Message struct {
	ID      string `json:"id"`
	Text    string `json:"text"`
	TraceID string `json:"traceId"`
}

// KVWriter is who last wrote a KV entry.
type KVWriter struct {
	Agent     string `json:"agent"`
	SessionID string `json:"sessionId"`
}

// KVEntry is one key in a KvStoreView.
type KVEntry struct {
	Key       string    `json:"key"`
	Value     string    `json:"value"`
	Version   int64     `json:"version"`
	UpdatedBy *KVWriter `json:"updatedBy"` // null when seeded
	UpdatedAt Time      `json:"updatedAt"`
	TraceID   string    `json:"traceId"`
}

// KvStoreView is a whole KV store (event "kv", replace by Store). From phase
// 2 (KV).
type KvStoreView struct {
	Store    string    `json:"store"`
	Revision int64     `json:"revision"`
	Entries  []KVEntry `json:"entries"`
}

// ObjectEntry is one loaded or uploaded object (the list is event "objects",
// replaced whole). From phase 5 (objects).
type ObjectEntry struct {
	SessionID string `json:"sessionId"`
	Agent     string `json:"agent"`
	Store     string `json:"store"`
	Object    string `json:"object"`
	Direction string `json:"direction"` // "fetch" | "upload"
	State     string `json:"state"`     // "issued" | "uploaded"
	SHA256    string `json:"sha256,omitempty"`
	Bytes     *int64 `json:"bytes,omitempty"`
	IssuedAt  Time   `json:"issuedAt"`
	TraceID   string `json:"traceId"`
}

// Review is pr-reviewer's automatic reply to a demo PR request (event
// "review", upsert by ID). From phase 1 (A2A).
type Review struct {
	ID        string `json:"id"`   // the reply's message_id
	Repo      string `json:"repo"` // "A" | "B"
	PR        int    `json:"pr"`
	SessionID string `json:"sessionId"`
	Text      string `json:"text"`
	At        Time   `json:"at"`
	TraceID   string `json:"traceId"`
}

// DenialSubject is who was denied.
type DenialSubject struct {
	Agent     string `json:"agent"`
	SessionID string `json:"sessionId"`
}

// Denial is a policy decision with allowed=false (event "denial", upsert by
// ID). From phase 4 (enforcement for A2A, KV and channels).
type Denial struct {
	ID        string        `json:"id"`
	Subject   DenialSubject `json:"subject"`
	Verb      string        `json:"verb"`
	Primitive string        `json:"primitive"` // "a2a" | "channel" | "kv" | "object"
	Object    string        `json:"object"`
	Rule      string        `json:"rule"`
	Reason    string        `json:"reason"`
	At        Time          `json:"at"`
	TraceID   string        `json:"traceId"`
}

// DemoCaches is repo -> session and responder -> session (event "caches").
// A nil value is JSON null: no session cached.
type DemoCaches struct {
	Repos      map[string]*string `json:"repos"`      // keys "A", "B"
	Responders map[string]*string `json:"responders"` // keys "namespace/name"
}

// Policy is the policy mode per primitive, "open" or "enforce" (event
// "policy").
type Policy struct {
	A2A     string `json:"a2a"`
	Channel string `json:"channel"`
	KV      string `json:"kv"`
	Object  string `json:"object"`
}

// Warning is shown in the UI, for example collab.policy.invalid (event
// "warning", appended).
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	At      Time   `json:"at"`
}

// RecentTrace is one of the proxy's own root spans (demo actions,
// external-entry requests): event "trace", upsert by TraceID, so a call at
// the span's end can set Error.
type RecentTrace struct {
	TraceID string `json:"traceId"`
	Root    string `json:"root"` // the root span's name
	Start   Time   `json:"start"`
	Error   bool   `json:"error"`
}

// Resync is the data of event "resync": the client drops its state and
// refetches the snapshot.
type Resync struct {
	Reason string `json:"reason"` // Resync*
}

// Resync reasons.
const (
	// ResyncEpoch: Last-Event-ID names another epoch (the proxy restarted).
	ResyncEpoch = "epoch"
	// ResyncExpired: the requested seq is older than the ring keeps.
	ResyncExpired = "expired"
	// ResyncInvalid: Last-Event-ID or since can't be from this epoch (bad
	// shape, or a seq the server hasn't reached).
	ResyncInvalid = "invalid"
)

// CatalogChannel is one Channel in the catalog. From phase 3 (channels).
type CatalogChannel struct {
	Name      string   `json:"name"`
	Writer    string   `json:"writer"`
	Listeners []string `json:"listeners"`
}

// Catalog is what exists in the cluster, from the reconciler's cache.
type Catalog struct {
	Agents       []string         `json:"agents"`
	Channels     []CatalogChannel `json:"channels"`
	KVStores     []string         `json:"kvStores"`
	ObjectStores []string         `json:"objectStores"`
}

// PRScenario is scenario A's setup. Empty until phase 1 (A2A).
type PRScenario struct {
	Agent       string   `json:"agent"`
	Repos       []string `json:"repos"`
	KVStore     string   `json:"kvStore,omitempty"`
	ObjectStore string   `json:"objectStore,omitempty"`
}

// Alert is one incident alert button.
type Alert struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Responder string `json:"responder"`
}

// IncidentScenario is scenario C's setup. Empty until phase 3 (channels).
type IncidentScenario struct {
	Alerts      []Alert `json:"alerts"`
	KVStore     string  `json:"kvStore,omitempty"`
	ObjectStore string  `json:"objectStore,omitempty"`
}

// Scenarios is both scenarios' setup.
type Scenarios struct {
	PR       PRScenario       `json:"pr"`
	Incident IncidentScenario `json:"incident"`
}

// Rule is the access rules of one object as applied, for the System view's
// rules popovers. From phase 4 (enforcement for A2A, KV and channels).
type Rule struct {
	Kind string `json:"kind"` // "Agent" | "Channel" | "KVStore" | "ObjectStore"
	Name string `json:"name"`
	YAML string `json:"yaml"`
}

// Build is the versions in the footer.
type Build struct {
	Proxy  string `json:"proxy"`
	Kagent string `json:"kagent"`
}

// Snapshot is GET /ui/api/snapshot. The live parts (epoch, seq, sessions to
// recentTraces) come from View.Snapshot in one consistent read; admin fills
// phase, catalog, scenarios, rules and build. Every list is oldest first and
// is [] (never null) when empty.
type Snapshot struct {
	Epoch        string        `json:"epoch"`
	Seq          uint64        `json:"seq"` // last event seq included
	Phase        int           `json:"phase"`
	Policy       Policy        `json:"policy"`
	Catalog      Catalog       `json:"catalog"`
	Scenarios    Scenarios     `json:"scenarios"`
	Sessions     []Session     `json:"sessions"`
	Edges        []Edge        `json:"edges"` // newest 2,000
	Turns        []Turn        `json:"turns"` // newest 2,000
	KV           []KvStoreView `json:"kv"`
	Objects      []ObjectEntry `json:"objects"`
	Reviews      []Review      `json:"reviews"`
	Denials      []Denial      `json:"denials"`
	Caches       DemoCaches    `json:"caches"`
	Warnings     []Warning     `json:"warnings"`
	Rules        []Rule        `json:"rules"`
	RecentTraces []RecentTrace `json:"recentTraces"` // newest 50
	Build        Build         `json:"build"`
}
