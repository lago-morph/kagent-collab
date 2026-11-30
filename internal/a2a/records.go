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

// Role values of a SessionRecord (a2a.md "Provenance records"). Phase 0
// (foundations) only has external-entry roots.
const RoleExternal = "external"

// MessageRecord is one message the forwarder handled. In phase 0 every record
// is a kind=send from the external entry. Parts and Result are the parts as
// sent and as read from GetTask, never joined, trimmed or rewritten; callers
// get the record's own slices and must not change them.
type MessageRecord struct {
	ID        string // collab message_id = the A2A messageId sent to kagent
	Kind      string // liveview.Kind*
	Agent     string // target Agent, "namespace/name"
	SessionID string // target session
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

// SessionRecord is the provenance of one session (a2a.md "Provenance
// records"), with the live-view record the forwarder resends whole on every
// change.
type SessionRecord struct {
	SessionID      string
	Agent          string // "namespace/name"
	CreatedByProxy bool
	Parent         string // "" for the external entry
	Root           string
	Depth          int
	Role           string
	CreatedAt      time.Time
	View           liveview.Session
}

// Records is the forwarder's in-memory state: message records (newest
// MaxMessages), session records, and per session the a2a.deliver span
// context of its running turn and of its previous delivery. A proxy restart
// loses it all.
type Records struct {
	mu       sync.Mutex
	order    []string
	messages map[string]*MessageRecord
	sessions map[string]*SessionRecord
	running  map[string]trace.SpanContext
	previous map[string]trace.SpanContext
}

// NewRecords returns empty records.
func NewRecords() *Records {
	return &Records{
		messages: map[string]*MessageRecord{},
		sessions: map[string]*SessionRecord{},
		running:  map[string]trace.SpanContext{},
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
// stored record and whether s was stored.
func (r *Records) putSessionIfAbsent(s SessionRecord) (SessionRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if old, ok := r.sessions[s.SessionID]; ok {
		return *old, false
	}
	r.sessions[s.SessionID] = &s
	return s, true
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
	r.mu.Lock()
	defer r.mu.Unlock()
	sc, ok := r.running[sessionID]
	return sc, ok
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

func (r *Records) startTurn(sessionID string, sc trace.SpanContext) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.running[sessionID] = sc
}

func (r *Records) endTurn(sessionID string, sc trace.SpanContext) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.running[sessionID]; ok && cur.Equal(sc) {
		delete(r.running, sessionID)
	}
}
