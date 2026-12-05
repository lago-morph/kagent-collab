package a2a

import (
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/liveview"
)

// MaxMessages is how many message records the forwarder keeps, newest first
// out (a2a.md "Internal enqueue": newest 2,000).
const MaxMessages = 2000

// MessageRecord is one message the forwarder handled: a send, a channel
// delivery or an automatic reply (an external caller's reply too, which is
// recorded but never delivered). Parts (RecordedParts) and Result are the
// parts as the message carries them and as read from GetTask, never joined,
// trimmed or rewritten: a reply's data parts stay data parts here, though
// Outgoing delivers them as text. Callers get the record's own slices and
// must not change them.
type MessageRecord struct {
	ID        string // collab message_id = the A2A messageId sent to kagent
	Kind      string // liveview.Kind*
	Agent     string // target Agent, "namespace/name" ("external" for a reply to an external caller)
	SessionID string // target session; "" for a reply to an external caller
	// InReplyTo is, on a reply, the message_id it answers.
	InReplyTo string
	// ReplyID is, on a send or channel message, the ID of its automatic
	// reply, once the task watcher has built it.
	ReplyID   string
	Parts     []*a2a.Part
	TaskID    string        // "" until kagent accepts the send
	TaskState a2a.TaskState // the last state the task watcher saw
	// Result is the task's final output, kagent.ResultParts verbatim, set when
	// the task watcher sees the task end. nil until then.
	Result  []*a2a.Part
	Ended   bool
	TraceID string
	At      time.Time
	EndedAt time.Time
}

// Turn is a session's running turn, as the forwarder started it: the message
// whose delivery started it, that message's root and hop (what the loop
// guard inherits for messages sent during the turn), and the a2a.deliver span
// context (what an MCP call without traceparent parents on).
type Turn struct {
	MessageID string
	Root      string
	Hop       int
	Deliver   trace.SpanContext
}

// Records is the forwarder's in-memory state: message records (newest
// MaxMessages), session and root provenance records, and per session its
// running turn and the a2a.deliver span context of its previous delivery. A
// proxy restart loses it all.
type Records struct {
	mu       sync.Mutex
	order    []string
	messages map[string]*MessageRecord
	sessions map[string]*SessionRecord
	roots    map[string]*RootRecord
	running  map[string]Turn
	previous map[string]trace.SpanContext
}

// NewRecords returns empty records.
func NewRecords() *Records {
	return &Records{
		messages: map[string]*MessageRecord{},
		sessions: map[string]*SessionRecord{},
		roots:    map[string]*RootRecord{},
		running:  map[string]Turn{},
		previous: map[string]trace.SpanContext{},
	}
}

// Message returns a copy of one message record.
func (r *Records) Message(id string) (MessageRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.messages[id]
	if !ok {
		return MessageRecord{}, false
	}
	return *m, true
}

// putMessage adds a record, dropping the oldest past MaxMessages.
func (r *Records) putMessage(m MessageRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.messages[m.ID]; !ok {
		r.order = append(r.order, m.ID)
		if len(r.order) > MaxMessages {
			delete(r.messages, r.order[0])
			r.order = r.order[1:]
		}
	}
	r.messages[m.ID] = &m
}

// updateMessage changes a record in place, if it is still kept.
func (r *Records) updateMessage(id string, f func(*MessageRecord)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m, ok := r.messages[id]; ok {
		f(m)
	}
}

// Session returns a copy of one session record.
func (r *Records) Session(id string) (SessionRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return SessionRecord{}, false
	}
	return *s, true
}

// putSessionIfAbsent stores s unless the session is known, and returns the
// stored record and whether s was stored. A root gets its RootRecord.
func (r *Records) putSessionIfAbsent(s SessionRecord) (SessionRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.sessions[s.SessionID]; ok {
		return *old, false
	}
	r.sessions[s.SessionID] = &s
	if s.Root == s.SessionID {
		r.rootLocked(s.Root)
	}
	return s, true
}

// Root returns a copy of one root record.
func (r *Records) Root(id string) (RootRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rr, ok := r.roots[id]
	if !ok {
		return RootRecord{}, false
	}
	return *rr, true
}

// rootLocked returns the root record, creating it. r.mu must be held.
func (r *Records) rootLocked(id string) *RootRecord {
	rr, ok := r.roots[id]
	if !ok {
		rr = &RootRecord{Root: id}
		r.roots[id] = rr
	}
	return rr
}

// updateView changes a session's live-view record and returns the new one.
func (r *Records) updateView(id string, f func(*liveview.Session)) (liveview.Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return liveview.Session{}, false
	}
	f(&s.View)
	return s.View, true
}

// RunningTurn returns the a2a.deliver span context of the session's running
// turn, if the forwarder started one that hasn't ended. It has the shape of
// mcp.TurnContexts.
func (r *Records) RunningTurn(sessionID string) (trace.SpanContext, bool) {
	t, ok := r.Turn(sessionID)
	return t.Deliver, ok
}

// Turn returns the session's running turn, if the forwarder started one that
// hasn't ended.
func (r *Records) Turn(sessionID string) (Turn, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.running[sessionID]
	return t, ok
}

// previousDelivery is the a2a.deliver span context of the session's last
// delivery, for the session_previous link.
func (r *Records) previousDelivery(sessionID string) (trace.SpanContext, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sc, ok := r.previous[sessionID]
	return sc, ok
}

func (r *Records) setPreviousDelivery(sessionID string, sc trace.SpanContext) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.previous[sessionID] = sc
}

// StartTurn records the session's running turn once a delivery is accepted.
func (r *Records) StartTurn(sessionID string, t Turn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.running[sessionID] = t
}

// EndTurn clears the session's running turn, if it is still the one whose
// delivery had the span context deliver.
func (r *Records) EndTurn(sessionID string, deliver trace.SpanContext) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.running[sessionID]; ok && cur.Deliver.Equal(deliver) {
		delete(r.running, sessionID)
	}
}
