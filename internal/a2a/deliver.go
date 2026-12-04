package a2a

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/telemetry"
)

// error.code values of a failed message (collab.message.failed, a2a.deliver).
const (
	// a JSON-RPC refusal other than the busy signal
	failedRefused = "failed_precondition"
	// no answer within a2a.sendTimeout, or an HTTP or transport failure
	failedUnavailable = "unavailable"
)

// attempt makes one SendMessage for the head item it, as the owner, with
// returnImmediately, A2A-Version: 1.0, the same message ID every time and
// the traceparent of a2a.deliver (the kagent client's otelhttp transport
// injects it). The first attempt opens a2a.deliver (CONSUMER), a child of
// the stored a2a.enqueue context, linked to the session's previous delivery
// (collab.link=session_previous). The attempt waits at most a2a.sendTimeout.
// Then: accepted, busy (the busy signal, kagent.ErrBusy, the only retry
// signal), or failed (anything else, a timeout included).
func (f *Forwarder) attempt(q *queue, it *item) {
	m := it.msg
	if it.span == nil {
		opts := []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindConsumer)}
		if prev, ok := f.records.previousDelivery(q.session); ok {
			opts = append(opts, trace.WithLinks(trace.Link{SpanContext: prev, Attributes: []attribute.KeyValue{attribute.String(AttrLink, LinkSessionPrevious)}}))
		}
		it.dctx, it.span = telemetry.StartSpan(trace.ContextWithSpanContext(f.base, m.TraceParent), SpanDeliver, messageSpanAttrs(m), opts...)
		f.records.setPreviousDelivery(q.session, it.span.SpanContext())
	}
	f.mu.Lock()
	it.attempts++
	n := it.attempts
	f.mu.Unlock()

	namespace, name := m.To.AgentRef()
	sctx, cancel := context.WithTimeout(it.dctx, f.cfg.SendTimeout)
	task, err := f.ctrl.SendMessage(sctx, namespace, name, it.out)
	timedOut := errors.Is(sctx.Err(), context.DeadlineExceeded)
	cancel()
	switch {
	case err == nil:
		f.delivered(it.dctx, m, OutcomeAccepted)
		f.accepted(q, it, n, task)
	case errors.Is(err, kagent.ErrBusy):
		f.delivered(it.dctx, m, OutcomeBusy)
		f.busy(q, it, n)
	default:
		f.delivered(it.dctx, m, OutcomeFailed)
		if timedOut {
			err = fmt.Errorf("no answer within a2a.sendTimeout (%s): %w", f.cfg.SendTimeout, err)
		}
		f.failed(q, it, n, err, timedOut)
	}
}

// accepted: DELIVERING -> WAIT_TURN. Pop the head, end a2a.deliver, record
// the running turn (message, root, hop, deliver span context), report the
// delivered edge, the session working and the turn's start, and start the
// task watch.
func (f *Forwarder) accepted(q *queue, it *item, n int, task *a2a.Task) {
	m := it.msg
	taskID := string(task.ID)
	it.span.AddEvent(EventAttempt, trace.WithAttributes(attribute.String(AttrOutcome, OutcomeAccepted), attribute.Int(AttrAttempt, n)))
	it.span.SetAttributes(attribute.String(AttrTaskID, taskID))
	deliverSC := it.span.SpanContext()
	it.span.End()

	now := f.clock.Now()
	f.records.updateMessage(m.ID.String(), func(r *MessageRecord) {
		r.TaskID, r.TaskState = taskID, task.Status.State
	})
	f.records.StartTurn(q.session, Turn{MessageID: m.ID.String(), Root: m.Root, Hop: m.Hop, Deliver: deliverSC})
	it.edge.Status, it.edge.Attempts, it.edge.DeliveredAt = liveview.StatusDelivered, n, liveview.At(now).Ptr()
	f.sink.Edge(it.edge)
	turn := liveview.Turn{
		Session: q.session, TaskID: taskID, MessageID: m.ID.String(),
		State: string(task.Status.State), Start: liveview.At(now), TraceID: it.traceID,
	}

	f.mu.Lock()
	q.items = q.items[1:]
	q.state, q.turn, q.retrying = stateWaitTurn, deliverSC, false
	if view, ok := f.records.updateView(q.session, func(s *liveview.Session) {
		s.State = liveview.StateWorking
		s.LastTurnAt = liveview.At(now).Ptr()
		s.LastTraceID = it.traceID
	}); ok {
		f.sink.Session(view)
	}
	f.queueChangedLocked(it.dctx, q)
	f.mu.Unlock()

	f.sink.Turn(turn)
	go f.watch(watchedTurn{msg: m, agent: q.agent, deliver: deliverSC, turn: turn})
}

// busy: DELIVERING -> WAIT_RETRY. The a2a.attempt busy event, the edge's
// attempt count, the session's retrying flag, and the retry timer
// (a2a.queue.retryInterval, from the end of this attempt). The next attempt
// is the same head with the same message ID.
func (f *Forwarder) busy(q *queue, it *item, n int) {
	it.span.AddEvent(EventAttempt, trace.WithAttributes(attribute.String(AttrOutcome, OutcomeBusy), attribute.Int(AttrAttempt, n)))
	it.edge.Attempts = n
	f.sink.Edge(it.edge)

	f.mu.Lock()
	q.state, q.retrying = stateWaitRetry, true
	f.queueChangedLocked(it.dctx, q)
	f.mu.Unlock()

	f.clock.AfterFunc(f.cfg.Queue.RetryInterval, func() {
		f.mu.Lock()
		q.state = stateDelivering
		f.mu.Unlock()
		f.attempt(q, it)
	})
}

// failed: the head is a failed message (glossary). Log
// collab.message.failed, end a2a.deliver with the error, report the failed
// edge, and go on with the next held message (DELIVERING) or IDLE. No reply,
// no notice, no retry: the demo is broken at this point.
func (f *Forwarder) failed(q *queue, it *item, n int, err error, timedOut bool) {
	m := it.msg
	code := failedUnavailable
	var re *kagent.RPCError
	if !timedOut && errors.As(err, &re) {
		code = failedRefused
	}
	it.span.AddEvent(EventAttempt, trace.WithAttributes(attribute.String(AttrOutcome, OutcomeFailed), attribute.Int(AttrAttempt, n)))
	it.span.SetAttributes(attribute.String(AttrErrorCode, code))
	telemetry.Event(it.dctx, EventMessageFailed,
		slog.String(AttrMessageID, m.MessageID().String()),
		slog.String(AttrMessageKind, string(m.Kind)),
		slog.String(AttrTargetAgent, m.To.Agent),
		slog.String(AttrTargetSessionID, m.To.Session),
		slog.Int(AttrAttempt, n),
		slog.String(AttrErrorCode, code),
		slog.String("error", err.Error()),
	)
	slog.WarnContext(it.dctx, "a2a: failed message; the next queued message goes on", "message_id", m.ID.String(), "session", q.session, "error", err.Error())
	telemetry.EndSpan(it.span, err)
	it.edge.Status, it.edge.Attempts = liveview.StatusFailed, n
	f.sink.Edge(it.edge)

	f.mu.Lock()
	q.items = q.items[1:]
	q.retrying = false
	var next *item
	if len(q.items) > 0 {
		q.state, next = stateDelivering, q.items[0]
	} else {
		q.state = stateIdle
	}
	f.queueChangedLocked(it.dctx, q)
	f.mu.Unlock()

	if next != nil {
		go f.attempt(q, next)
	}
}
