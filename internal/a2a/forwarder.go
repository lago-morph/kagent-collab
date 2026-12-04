package a2a

import (
	"context"
	"errors"
	"sync"

	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/liveview"
)

// Forwarder moves messages between sessions (a2a.md): one inbound queue per
// target session (queue.go, deliver.go), the provenance and running-turn
// records, the loop guard, the task watcher (watcher.go) and the automatic
// replies (reply.go). Everything is
// in memory; a proxy restart loses it all.
//
// Callers build a Message, record the target session's provenance (or
// know it, Provenance.Record), and call Enqueue. The queue delivers in order,
// one attempt in flight per session; when an accepted delivery's task ends,
// the task watcher calls TurnEnded, which sends the next held message at
// once.
type Forwarder struct {
	cfg     config.A2A
	ctrl    Controller
	sink    liveview.Sink
	records *Records
	prov    *Provenance
	guard   *LoopGuard
	clock   Clock
	base    context.Context

	// a2a_send's lookups (send.go); nil until set in Deps.
	agents   AgentLookup
	sessions SessionLookup
	policy   Decider

	hooks   replyHooks
	metrics metrics

	mu     sync.Mutex
	queues map[string]*queue
}

// NewForwarder builds the forwarder. ctx bounds deliveries and task watches,
// which outlive the requests that start them; it is the proxy's lifetime.
// Config, Controller and Sink are required; Clock and Meter are optional.
// Agents, Sessions and Policy are what Send (a2a_send) needs; without them
// Send answers internal.
func NewForwarder(ctx context.Context, d Deps) (*Forwarder, error) {
	switch {
	case d.Controller == nil:
		return nil, errors.New("a2a: Controller is required")
	case d.Sink == nil:
		return nil, errors.New("a2a: Sink is required")
	case d.Config.SendTimeout <= 0:
		return nil, errors.New("a2a: a2a.sendTimeout must be positive")
	case d.Config.Queue.RetryInterval <= 0:
		return nil, errors.New("a2a: a2a.queue.retryInterval must be positive")
	case d.Config.Queue.WarnDepth <= 0:
		return nil, errors.New("a2a: a2a.queue.warnDepth must be positive")
	case d.Config.Watch.PollInterval <= 0:
		return nil, errors.New("a2a: a2a.watch.pollInterval must be positive")
	}
	clock := d.Clock
	if clock == nil {
		clock = realClock{}
	}
	records := NewRecords()
	f := &Forwarder{
		cfg: d.Config, ctrl: d.Controller, sink: d.Sink, records: records,
		prov: NewProvenance(records, d.Sink), guard: NewLoopGuard(d.Config.LoopGuard, records),
		clock: clock, base: ctx, queues: map[string]*queue{},
		agents: d.Agents, sessions: d.Sessions, policy: d.Policy,
	}
	m, err := f.newMetrics(d.Meter)
	if err != nil {
		return nil, err
	}
	f.metrics = m
	return f, nil
}

// RunningTurn returns the a2a.deliver span context of the session's running
// turn, if the forwarder started one that hasn't ended. The Forwarder is the
// MCP layer's mcp.TurnContexts: a tool call without traceparent parents on
// it (collab.parent_source=session_turn).
func (f *Forwarder) RunningTurn(sessionID string) (trace.SpanContext, bool) {
	return f.records.RunningTurn(sessionID)
}

// Records is the forwarder's in-memory state.
func (f *Forwarder) Records() *Records { return f.records }

// Provenance writes the forwarder's session records.
func (f *Forwarder) Provenance() *Provenance { return f.prov }

// LoopGuard is the forwarder's loop guard.
func (f *Forwarder) LoopGuard() *LoopGuard { return f.guard }
