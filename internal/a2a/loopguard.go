package a2a

import (
	"fmt"

	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/liveview"
)

// Loop-guard limits, the quota_exceeded details.limit values (a2a.md "Loop
// guard", mcp-layer.md "Error object").
const (
	LimitMaxDepth         = liveview.LimitMaxDepth
	LimitMaxFanoutPerRoot = liveview.LimitMaxFanoutPerRoot
)

// CodeQuotaExceeded is the proxy error code of a loop-guard refusal.
const CodeQuotaExceeded = "quota_exceeded"

// QuotaError is a loop-guard refusal. The MCP layer turns it into
// quota_exceeded with Details.
type QuotaError struct {
	Limit  string // LimitMaxDepth or LimitMaxFanoutPerRoot
	Value  int    // the hop, or the sessions created under the root, the request would reach
	Max    int    // the configured limit
	RootID string
}

func (e *QuotaError) Error() string {
	if e.Limit == LimitMaxDepth {
		return fmt.Sprintf("loop guard: hop %d is over a2a.loopGuard.maxDepth %d (root %s)", e.Value, e.Max, e.RootID)
	}
	return fmt.Sprintf("loop guard: %d sessions under root %s is over a2a.loopGuard.maxFanoutPerRoot %d", e.Value, e.RootID, e.Max)
}

// Code is the proxy error code, quota_exceeded.
func (e *QuotaError) Code() string { return CodeQuotaExceeded }

// Details is the error object's details: {limit, value, root_id}.
func (e *QuotaError) Details() map[string]any {
	return map[string]any{"limit": e.Limit, "value": e.Value, "root_id": e.RootID}
}

// Chain is where a new message sits: its root session and its hop.
type Chain struct {
	Root string
	Hop  int
}

// LoopGuard caps spend (glossary "loop guard"): the hop of send and channel
// messages (a2a.loopGuard.maxDepth) and the sessions the proxy creates under
// one root (a2a.loopGuard.maxFanoutPerRoot). Its config is read once at
// start. With a2a.loopGuard.enabled false it refuses nothing, but it still
// counts, so the provenance records stay true. Replies are never checked.
type LoopGuard struct {
	cfg     config.LoopGuard
	records *Records
}

// NewLoopGuard returns the loop guard over the forwarder's records.
func NewLoopGuard(cfg config.LoopGuard, records *Records) *LoopGuard {
	return &LoopGuard{cfg: cfg, records: records}
}

// Chain is the root and hop of a message sent by from (glossary "hop"):
//   - the external entry: hop 0 and no root yet; the target session becomes
//     the root, so the caller sets Root once it knows the session;
//   - a session whose running turn the forwarder started: that turn's root,
//     and its hop + 1;
//   - a session with no running turn tracked (a kagent UI chat): base 0, so
//     hop 1, and the sender becomes the root.
func (g *LoopGuard) Chain(from Endpoint) Chain {
	if from.IsExternal() {
		return Chain{}
	}
	if t, ok := g.records.Turn(from.Session); ok {
		return Chain{Root: t.Root, Hop: t.Hop + 1}
	}
	return Chain{Root: from.Session, Hop: 1}
}

// CheckDepth refuses a send or channel message whose hop is over maxDepth,
// so a chain stops at maxDepth + 1. It never refuses a reply, and refuses
// nothing when the guard is off.
func (g *LoopGuard) CheckDepth(m Message) error {
	if !g.cfg.Enabled || m.Kind == KindReply || m.Hop <= g.cfg.MaxDepth {
		return nil
	}
	return &QuotaError{Limit: LimitMaxDepth, Value: m.Hop, Max: g.cfg.MaxDepth, RootID: m.Root}
}

// ReserveFanout counts n sessions about to be created under root, before
// CreateSession (channel setup reserves all its sessions at once). Over
// maxFanoutPerRoot it counts nothing and refuses, unless the guard is off.
// If a create then fails, call release to give the count back; release is
// safe to call more than once. Sends to existing sessions reserve nothing.
func (g *LoopGuard) ReserveFanout(root string, n int) (release func(), err error) {
	if n < 1 {
		return func() {}, nil
	}
	r := g.records
	r.mu.Lock()
	rr := r.rootLocked(root)
	if g.cfg.Enabled && rr.SessionsCreated+n > g.cfg.MaxFanoutPerRoot {
		value := rr.SessionsCreated + n
		r.mu.Unlock()
		return nil, &QuotaError{Limit: LimitMaxFanoutPerRoot, Value: value, Max: g.cfg.MaxFanoutPerRoot, RootID: root}
	}
	rr.SessionsCreated += n
	r.mu.Unlock()
	released := false
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if !released {
			released = true
			rr.SessionsCreated -= n
		}
	}, nil
}
