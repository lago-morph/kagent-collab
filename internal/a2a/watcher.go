package a2a

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/telemetry"
)

// watchHistoryLength is GetTask's historyLength: the watcher needs the
// state and the result parts, not the history (a2a.md "How replies work").
var watchHistoryLength = 1

// watchedTurn is one task the forwarder started: the message whose
// delivery started it (zero for the phase-0 external entry, which delivers
// without the queue until T4), the target Agent "namespace/name", the
// delivery's a2a.deliver span context, and the live-view turn as started.
type watchedTurn struct {
	msg     Message
	agent   string
	deliver trace.SpanContext
	turn    liveview.Turn
}

// watch is the task watcher for one task the forwarder started. Under
// a2a.watch, a child of the delivery, it polls GetTask as the owner every
// a2a.watch.pollInterval (on the forwarder's clock) until the task has ended
// (kagent.TaskEnded: a terminal state, input-required or auth-required),
// then runs turnEnded. A GetTask error is logged and polling goes on: the
// watch has no age limit. It stops early only when the proxy shuts down.
func (f *Forwarder) watch(w watchedTurn) {
	namespace, name, _ := strings.Cut(w.agent, "/")
	ctx, span := telemetry.StartSpan(trace.ContextWithSpanContext(f.base, w.deliver), SpanWatch, []attribute.KeyValue{
		attribute.String(AttrTaskID, w.turn.TaskID),
		attribute.String(AttrMessageID, w.turn.MessageID),
		attribute.String(AttrTargetAgent, w.agent),
		attribute.String(AttrTargetSessionID, w.turn.Session),
	})
	var task *a2a.Task
	for task == nil {
		if err := f.sleep(ctx, f.cfg.Watch.PollInterval); err != nil {
			telemetry.EndSpan(span, err)
			f.records.EndTurn(w.turn.Session, w.deliver)
			return
		}
		t, err := f.ctrl.GetTask(ctx, namespace, name, w.turn.TaskID, &watchHistoryLength)
		if err != nil {
			slog.WarnContext(ctx, "a2a: GetTask failed; polling again", "task_id", w.turn.TaskID, "error", err.Error())
			continue
		}
		if kagent.TaskEnded(t.Status.State) {
			task = t
		}
	}
	f.turnEnded(ctx, span, w, task)
}

// turnEnded is the watcher's turn-end path, inside a2a.watch: keep the
// task's result parts verbatim in the message record, emit
// collab.turn.ended, end a2a.watch, report the turn's end and the session's
// new state, then signal the queue (TurnEnded), which sends the next held
// message at once.
//
// T3 (automatic replies) adds the reply here, before TurnEnded: for a send
// or channel message (w.msg.EarnsReply), NewReply(w.msg, taskID, result),
// enqueued into the caller's queue as a child of a2a.watch, or recorded for
// an external caller.
func (f *Forwarder) turnEnded(ctx context.Context, span trace.Span, w watchedTurn, task *a2a.Task) {
	now := f.clock.Now()
	state := task.Status.State
	result := kagent.ResultParts(task)
	f.records.updateMessage(w.turn.MessageID, func(m *MessageRecord) {
		m.TaskState, m.Result, m.Ended, m.EndedAt = state, result, true, now
	})
	span.SetAttributes(attribute.String(AttrTaskState, string(state)))
	telemetry.Event(ctx, EventTurnEnded,
		slog.String(AttrTaskID, w.turn.TaskID),
		slog.String(AttrTaskState, string(state)),
		slog.String(AttrMessageID, w.turn.MessageID),
		slog.String(AttrTargetAgent, w.agent),
		slog.String(AttrTargetSessionID, w.turn.Session),
	)
	span.End()

	// Clear the running turn before the live view hears the turn ended.
	f.records.EndTurn(w.turn.Session, w.deliver)
	turn := w.turn
	turn.State = string(state)
	turn.End = liveview.At(now).Ptr()
	f.sink.Turn(turn)
	if view, ok := f.records.updateView(turn.Session, func(s *liveview.Session) {
		s.State = sessionStateAfter(state)
		s.LastTurnAt = liveview.At(now).Ptr()
	}); ok {
		f.sink.Session(view)
	}
	f.TurnEnded(w.turn.Session, w.deliver)
}

// sleep waits d on the forwarder's clock, or until ctx ends.
func (f *Forwarder) sleep(ctx context.Context, d time.Duration) error {
	done := make(chan struct{})
	stop := f.clock.AfterFunc(d, func() { close(done) })
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		stop()
		return ctx.Err()
	}
}

// sessionStateAfter is the session's state once its turn ended (ui.md
// "State rules"): idle after completed or input-required (and
// auth-required), failed after failed, canceled or rejected.
func sessionStateAfter(state a2a.TaskState) string {
	switch state {
	case a2a.TaskStateFailed, a2a.TaskStateCanceled, a2a.TaskStateRejected:
		return liveview.StateFailed
	default:
		return liveview.StateIdle
	}
}
