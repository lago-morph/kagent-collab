package a2a

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/telemetry"
)

// Role values of a SessionRecord (a2a.md "Provenance records").
const (
	// RoleCallee: created by a2a_send.
	RoleCallee = "callee"
	// RoleExternal: the target of an external-entry request (a root).
	RoleExternal = "external"
	// RoleWriter, RoleListener: created by channel setup (phase 3, channels).
	RoleWriter   = "writer"
	RoleListener = "listener"
)

// SessionRecord is the provenance of one session (glossary "provenance
// record"), for sessions the proxy creates and sessions it first sees as a
// delivery target. It is written before the first send, so the session's
// first turn always finds it. View is the live-view record the forwarder
// resends whole on every change.
type SessionRecord struct {
	SessionID       string
	Agent           string // "namespace/name"
	Name            string // readable name, as in the kagent sidebar
	CreatedByProxy  bool
	Parent          string // the caller session; "" for the external entry or unknown
	Root            string // root session ID; itself for a root
	Depth           int    // the parent's depth + 1; 0 for a root
	Role            string // Role*
	ChannelInstance string // writer and listener roles only
	CreatedAt       time.Time
	View            liveview.Session
}

// RootRecord counts the sessions the proxy created under one root, for
// a2a.loopGuard.maxFanoutPerRoot. The root session itself is not counted.
type RootRecord struct {
	Root            string
	SessionsCreated int
}

// createdBy is the live view's Session.createdBy for a role.
func createdBy(role string) string {
	switch role {
	case RoleCallee:
		return liveview.CreatedByA2ASend
	case RoleWriter, RoleListener:
		return liveview.CreatedByChannelSetup
	default:
		return liveview.CreatedByVisualizer
	}
}

// Provenance writes session records and reports them to the live view.
type Provenance struct {
	records *Records
	sink    liveview.Sink
}

// NewProvenance returns the provenance writer over records.
func NewProvenance(records *Records, sink liveview.Sink) *Provenance {
	return &Provenance{records: records, sink: sink}
}

// Record stores rec unless its session is already known, and returns the
// stored record and whether rec was stored. A new record is reported to the
// live view (state starting for a session the proxy created, idle for one it
// only saw), and a proxy-created one is logged as collab.session.created. A
// root (Root == SessionID) gets its RootRecord. traceID is the session's
// last trace in the live view.
func (p *Provenance) Record(ctx context.Context, rec SessionRecord, traceID string) (SessionRecord, bool, error) {
	switch {
	case rec.SessionID == "" || rec.Agent == "" || rec.Root == "":
		return SessionRecord{}, false, errors.New("a2a: a session record needs SessionID, Agent and Root")
	case rec.Depth < 0:
		return SessionRecord{}, false, errors.New("a2a: a session record's Depth is negative")
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now()
	}
	state := liveview.StateIdle
	if rec.CreatedByProxy {
		state = liveview.StateStarting
	}
	rec.View = liveview.Session{
		ID: rec.SessionID, Agent: rec.Agent, Name: rec.Name, CreatedBy: createdBy(rec.Role),
		ParentSessionID: rec.Parent, Depth: rec.Depth, RootID: rec.Root, ChannelInstanceID: rec.ChannelInstance,
		State: state, CreatedAt: liveview.At(rec.CreatedAt), LastTraceID: traceID,
	}
	stored, added := p.records.putSessionIfAbsent(rec)
	if !added {
		return stored, false, nil
	}
	p.sink.Session(stored.View)
	if stored.CreatedByProxy {
		telemetry.Event(ctx, EventSessionCreated,
			slog.String(AttrSessionID, stored.SessionID),
			slog.String(AttrAgent, stored.Agent),
			slog.String(AttrCreatedBy, stored.View.CreatedBy),
			slog.String(AttrParentSessionID, stored.Parent),
			slog.Int(AttrDepth, stored.Depth),
			slog.String(AttrSessionName, stored.Name),
		)
	}
	return stored, true, nil
}

// ChildDepth is the Depth of a session created by a message from sender: the
// sender's depth + 1, or 1 when the sender has no record.
func (p *Provenance) ChildDepth(sender string) int {
	if rec, ok := p.records.Session(sender); ok {
		return rec.Depth + 1
	}
	return 1
}
