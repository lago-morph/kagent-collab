package a2a

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/telemetry"
)

// Queue log events and attributes (observability.md, the event.name table;
// glossary "Telemetry names").
const (
	// EventQueueChanged is logged when a session's queue count or retrying
	// flag changes.
	EventQueueChanged = "collab.queue.changed"
	// EventQueueDeep is the WARN log, and the live-view warning code, when a
	// session's queue grows past a2a.queue.warnDepth. Nothing is dropped.
	EventQueueDeep = "collab.queue.deep"

	AttrQueueDepth = "collab.queue_depth"
	AttrRetrying   = "collab.retrying"
	AttrInReplyTo  = "collab.in_reply_to"
)

// queueState is the per-session queue state (a2a.md "Queue state machine").
type queueState int

const (
	// stateIdle: nothing held and no turn the proxy started is running.
	stateIdle queueState = iota
	// stateDelivering: an attempt on the head is in flight.
	stateDelivering
	// stateWaitRetry: the head was refused as busy; the retry timer runs.
	stateWaitRetry
	// stateWaitTurn: a delivery was accepted and its task has not ended.
	stateWaitTurn
)

func (s queueState) String() string {
	return [...]string{"IDLE", "DELIVERING", "WAIT_RETRY", "WAIT_TURN"}[s]
}

// queue is one target session's inbound FIFO. Its fields are guarded by
// Forwarder.mu. In DELIVERING and WAIT_RETRY, items[0] is the head being
// delivered; in WAIT_TURN every item waits for the running turn to end.
type queue struct {
	session string
	agent   string // "namespace/name"
	state   queueState
	items   []*item
	// turn is the a2a.deliver span context of the running turn (WAIT_TURN).
	turn trace.SpanContext
	// retrying is set while the head has had a busy refusal and is not yet
	// accepted or failed.
	retrying bool
	// last reported count and flag, so collab.queue.changed fires on change.
	shownDepth    int
	shownRetrying bool
	warned        bool
}

// item is one held message. attempts is guarded by Forwarder.mu; the rest is
// set at enqueue or used only by the goroutine delivering the item.
type item struct {
	msg        Message
	out        *a2a.Message // Outgoing(msg), the same on every attempt
	enqueuedAt time.Time
	traceID    string
	preview    string
	attempts   int
	edge       liveview.Edge
	dctx       context.Context // the a2a.deliver span's context
	span       trace.Span      // a2a.deliver, open from attempt 1 until accepted or failed
}

// Enqueue puts m at the back of its target session's queue and returns its
// position: 0 when it is delivered at once (nothing held and no turn
// running), else its 1-based place among the messages waiting behind the
// delivery or turn in progress. Validate is checked first; nothing else can
// fail. It starts a2a.enqueue (PRODUCER) as a child of the span in ctx and
// stores its context in m.TraceParent; the delivery is a child of it.
//
// Record the target session (Provenance.Record) before the first Enqueue, so
// the live view has its node and queue count. Enqueue never changes m's Body
// or Parts: every attempt sends Outgoing(m).
func (f *Forwarder) Enqueue(ctx context.Context, m Message) (position int, err error) {
	if err := m.Validate(); err != nil {
		return 0, err
	}
	ectx, span := telemetry.StartSpan(ctx, SpanEnqueue, messageSpanAttrs(m), trace.WithSpanKind(trace.SpanKindProducer))
	m.TraceParent = span.SpanContext()
	traceID := m.TraceParent.TraceID().String()
	now := f.clock.Now()

	out := Outgoing(m)
	it := &item{msg: m, out: out, enqueuedAt: now, traceID: traceID, preview: liveview.Preview(bodyText(m))}
	it.edge = edgeFor(m, it.preview, traceID, now)

	// The record and the edge exist before the item can be delivered. The
	// record keeps a reply's parts as they are; only out turns its data parts
	// into text.
	rec := MessageRecord{
		ID: m.ID.String(), Kind: string(m.Kind), Agent: m.To.Agent, SessionID: m.To.Session,
		Parts: RecordedParts(m), TraceID: traceID, At: now,
	}
	if m.Kind == KindReply {
		rec.InReplyTo = m.InReplyTo.String()
	}
	f.records.putMessage(rec)
	f.sink.Message(liveview.Message{ID: m.ID.String(), Text: displayText(m, out), TraceID: traceID})
	f.sink.Edge(it.edge)

	f.mu.Lock()
	q, ok := f.queues[m.To.Session]
	if !ok {
		q = &queue{session: m.To.Session, agent: m.To.Agent}
		f.queues[m.To.Session] = q
	}
	q.items = append(q.items, it)
	start := false
	switch q.state {
	case stateIdle:
		q.state, start = stateDelivering, true
	case stateWaitTurn:
		position = len(q.items)
	default: // the head is being delivered or retried
		position = len(q.items) - 1
	}
	span.SetAttributes(attribute.Int(AttrQueueDepth, len(q.items)))
	f.queueChangedLocked(ectx, q)
	f.mu.Unlock()
	span.End()

	if start {
		go f.attempt(q, it)
	}
	return position, nil
}

// TurnEnded is the queue's turn-end signal: the task watcher calls it when
// the task started by the delivery whose a2a.deliver span context is deliver
// has ended. It clears the session's running turn (Records.EndTurn) and, if
// the queue is waiting for that turn, sends the next held message at once,
// or goes idle. A stale or unknown turn changes nothing.
func (f *Forwarder) TurnEnded(sessionID string, deliver trace.SpanContext) {
	f.records.EndTurn(sessionID, deliver)
	f.mu.Lock()
	q, ok := f.queues[sessionID]
	if !ok || q.state != stateWaitTurn || !q.turn.Equal(deliver) {
		f.mu.Unlock()
		return
	}
	q.turn = trace.SpanContext{}
	if len(q.items) == 0 {
		q.state = stateIdle
		f.mu.Unlock()
		return
	}
	q.state = stateDelivering
	next := q.items[0]
	f.mu.Unlock()
	go f.attempt(q, next)
}

// Queue is GET /ui/api/sessions/{id}/queue: the messages held for a session,
// head first. ok is false for a session the forwarder doesn't know.
func (f *Forwarder) Queue(sessionID string) (liveview.Queue, bool) {
	out := liveview.Queue{SessionID: sessionID, Items: []liveview.QueueItem{}}
	f.mu.Lock()
	q, held := f.queues[sessionID]
	if held {
		for _, it := range q.items {
			out.Items = append(out.Items, liveview.QueueItem{
				MessageID: it.msg.ID.String(), Kind: string(it.msg.Kind), From: viewEndpoint(it.msg.From),
				Preview: it.preview, EnqueuedAt: liveview.At(it.enqueuedAt), Attempts: it.attempts, TraceID: it.traceID,
			})
		}
	}
	f.mu.Unlock()
	if !held {
		if _, known := f.records.Session(sessionID); !known {
			return liveview.Queue{}, false
		}
	}
	return out, true
}

// queueChangedLocked reports the queue count and retrying flag, if either
// changed since the last report: the session upsert to the live view and
// collab.queue.changed in ctx's span. Past a2a.queue.warnDepth it warns once
// (log and live-view warning) until the queue drains below it again.
// f.mu must be held.
func (f *Forwarder) queueChangedLocked(ctx context.Context, q *queue) {
	depth, retrying := len(q.items), q.retrying
	if depth == q.shownDepth && retrying == q.shownRetrying {
		return
	}
	q.shownDepth, q.shownRetrying = depth, retrying
	if view, ok := f.records.updateView(q.session, func(s *liveview.Session) {
		s.QueueDepth, s.Retrying = depth, retrying
	}); ok {
		f.sink.Session(view)
	}
	telemetry.Event(ctx, EventQueueChanged,
		slog.String(AttrTargetSessionID, q.session),
		slog.String(AttrTargetAgent, q.agent),
		slog.Int(AttrQueueDepth, depth),
		slog.Bool(AttrRetrying, retrying),
	)
	warnDepth := f.cfg.Queue.WarnDepth
	switch {
	case depth > warnDepth && !q.warned:
		q.warned = true
		msg := fmt.Sprintf("session %s holds %d queued messages, more than a2a.queue.warnDepth %d", q.session, depth, warnDepth)
		slog.Default().LogAttrs(ctx, slog.LevelWarn, EventQueueDeep,
			slog.String(telemetry.EventNameKey, EventQueueDeep),
			slog.String(AttrTargetSessionID, q.session),
			slog.String(AttrTargetAgent, q.agent),
			slog.Int(AttrQueueDepth, depth),
		)
		f.sink.Warning(liveview.Warning{Code: EventQueueDeep, Message: msg, At: liveview.At(f.clock.Now())})
	case depth <= warnDepth:
		q.warned = false
	}
}

// messageSpanAttrs are the attributes of a2a.enqueue and a2a.deliver
// (observability.md "Spans the proxy adds").
func messageSpanAttrs(m Message) []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		attribute.String(AttrMessageID, m.MessageID().String()),
		attribute.String(AttrMessageKind, string(m.Kind)),
		attribute.String(AttrTargetAgent, m.To.Agent),
		attribute.String(AttrTargetSessionID, m.To.Session),
		attribute.String(AttrRootID, m.Root),
		attribute.Int(AttrDepth, m.Hop),
	}
	if !m.From.IsExternal() {
		attrs = append(attrs, attribute.String(AttrSessionID, m.From.Session))
	}
	if m.Kind == KindReply {
		attrs = append(attrs, attribute.String(AttrInReplyTo, m.InReplyTo.String()))
	}
	return attrs
}

// bodyText is the model- or caller-written text of m, for the edge preview:
// the body of a send or channel message, the text parts of a reply (or of an
// external-entry send with Parts) joined for display.
func bodyText(m Message) string {
	if m.Parts != nil {
		return liveview.DisplayText(m.Parts)
	}
	return m.Body
}

// displayText is the message's full text for GET /ui/api/messages/{id}: the
// caller envelope line, a blank line, then the body (for a reply, its text
// parts joined in order with no separator; the same for an external-entry
// send with Parts). Display only, and from m.Parts as they are: a reply's
// data parts, which out delivers as text, are not in it.
func displayText(m Message, out *a2a.Message) string {
	if m.Parts != nil {
		return Envelope(m) + "\n\n" + liveview.DisplayText(m.Parts)
	}
	return liveview.DisplayText(out.Parts)
}

// viewEndpoint is a message end as the live view draws it.
func viewEndpoint(e Endpoint) liveview.Endpoint {
	if e.IsExternal() {
		return liveview.Endpoint{Actor: liveview.ActorVisualizer}
	}
	return liveview.Endpoint{Session: e.Session, Agent: e.Agent}
}

// edgeFor is m's edge in state queued.
func edgeFor(m Message, preview, traceID string, at time.Time) liveview.Edge {
	e := liveview.Edge{
		ID: m.ID.String(), Kind: string(m.Kind), From: viewEndpoint(m.From), To: viewEndpoint(m.To),
		Status: liveview.StatusQueued, Preview: preview, At: liveview.At(at), TraceID: traceID,
	}
	if m.Kind == KindReply {
		e.InReplyTo, e.TaskID = m.InReplyTo.String(), m.TaskID
	}
	if m.Channel != nil {
		e.Channel = &liveview.ChannelRef{Name: m.Channel.Name, InstanceID: m.Channel.InstanceID}
	}
	return e
}
