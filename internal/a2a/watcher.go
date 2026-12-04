package a2a

import (
	"log/slog"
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

// watch is the task watcher for one task the entry started. Under a2a.watch,
// a child of the delivery, it polls GetTask as the owner every
// a2a.watch.pollInterval until the task has ended (kagent.TaskEnded: a
// terminal state, input-required or auth-required). Then it keeps the task's
// result parts verbatim in the message record, emits collab.turn.ended, and
// reports the turn's end and the session's new state. A GetTask error is
// logged and polling goes on: the watch has no age limit. It stops early only
// when the proxy shuts down.
func (e *Entry) watch(deliverSC trace.SpanContext, namespace, name string, turn liveview.Turn) {
	agent := namespace + "/" + name
	ctx, span := telemetry.StartSpan(trace.ContextWithSpanContext(e.base, deliverSC), SpanWatch, []attribute.KeyValue{
		attribute.String(AttrTaskID, turn.TaskID),
		attribute.String(AttrMessageID, turn.MessageID),
		attribute.String(AttrTargetAgent, agent),
		attribute.String(AttrTargetSessionID, turn.Session),
	})
	defer e.records.EndTurn(turn.Session, deliverSC)

	ticker := time.NewTicker(e.cfg.Watch.PollInterval)
	defer ticker.Stop()
	var task *a2a.Task
	for {
		select {
		case <-ctx.Done():
			telemetry.EndSpan(span, ctx.Err())
			return
		case <-ticker.C:
		}
		t, err := e.ctrl.GetTask(ctx, namespace, name, turn.TaskID, &watchHistoryLength)
		if err != nil {
			slog.WarnContext(ctx, "a2a: GetTask failed; polling again", "task_id", turn.TaskID, "error", err.Error())
			continue
		}
		if kagent.TaskEnded(t.Status.State) {
			task = t
			break
		}
	}

	now := time.Now()
	state := task.Status.State
	result := kagent.ResultParts(task)
	e.records.updateMessage(turn.MessageID, func(m *MessageRecord) {
		m.TaskState, m.Result, m.Ended, m.EndedAt = state, result, true, now
	})
	span.SetAttributes(attribute.String(AttrTaskState, string(state)))
	telemetry.Event(ctx, EventTurnEnded,
		slog.String(AttrTaskID, turn.TaskID),
		slog.String(AttrTaskState, string(state)),
		slog.String(AttrMessageID, turn.MessageID),
		slog.String(AttrTargetAgent, agent),
		slog.String(AttrTargetSessionID, turn.Session),
	)
	span.End()

	// Clear the running turn before the live view hears the turn ended.
	e.records.EndTurn(turn.Session, deliverSC)
	turn.State = string(state)
	turn.End = liveview.At(now).Ptr()
	e.sink.Turn(turn)
	if view, ok := e.records.updateView(turn.Session, func(s *liveview.Session) {
		s.State = sessionStateAfter(state)
		s.LastTurnAt = liveview.At(now).Ptr()
	}); ok {
		e.sink.Session(view)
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
