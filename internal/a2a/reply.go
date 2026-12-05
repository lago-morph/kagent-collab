package a2a

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/liveview"
)

// ExternalReply is an automatic reply whose caller is external (the
// visualizer, the demo controls or an agentgateway client): it has no caller
// session, so the proxy records it instead of enqueueing it (a2a.md "How
// replies work").
type ExternalReply struct {
	// Reply is the kind=reply message: From the callee, To External,
	// InReplyTo the external-entry send's message_id, TaskID the callee's
	// task. Reply.Parts are the callee's result parts (kagent.ResultParts)
	// exactly as GetTask returned them; never change them.
	Reply Message
	// TaskState is the task's final state.
	TaskState a2a.TaskState
	// TraceID is the trace of the send and of the callee's turn.
	TraceID string
	// At is when the task watcher saw the task end.
	At time.Time
}

// replyHooks are the functions OnExternalReply registered.
type replyHooks struct {
	mu  sync.Mutex
	fns []func(context.Context, ExternalReply)
}

// OnExternalReply registers fn, called once for every automatic reply to an
// external-entry send, after the reply is recorded (Records.Message of
// r.Reply.ID, and the original's MessageRecord.ReplyID) and reported to the
// live view as a reply edge to the visualizer. ctx carries the callee's
// a2a.watch span. fn runs on the task watcher's goroutine, before the
// callee's queue hears the turn ended, so it should return quickly. The demo
// controls use it to turn pr-reviewer's reply into a review (phase 1 (A2A),
// T6).
func (f *Forwarder) OnExternalReply(fn func(ctx context.Context, r ExternalReply)) {
	f.hooks.mu.Lock()
	defer f.hooks.mu.Unlock()
	f.hooks.fns = append(f.hooks.fns, fn)
}

// reply sends the automatic reply for a turn that has ended, inside the
// callee's a2a.watch (ctx): for a send or channel message only, never for a
// reply. The reply is NewReply's: the envelope part, then result verbatim
// (Outgoing delivers its data parts as text; the record keeps them as they
// are). A session caller gets it through its own queue (Enqueue, so
// a2a.enqueue is a child of a2a.watch); an external caller's reply is
// recorded and reported.
func (f *Forwarder) reply(ctx context.Context, w watchedTurn, task *a2a.Task, result []*a2a.Part, at time.Time) {
	if !w.msg.EarnsReply() {
		return
	}
	r, err := NewReply(w.msg, w.turn.TaskID, result)
	if err != nil {
		return
	}
	if r.To.IsExternal() {
		f.externalReply(ctx, r, task.Status.State, at)
		return
	}
	if _, err := f.Enqueue(ctx, r); err != nil {
		// Validate refused it: a bug in the message that started the turn.
		slog.ErrorContext(ctx, "a2a: automatic reply not enqueued", "in_reply_to", r.InReplyTo.String(), "error", err.Error())
		return
	}
	f.records.updateMessage(w.turn.MessageID, func(m *MessageRecord) { m.ReplyID = r.ID.String() })
}

// externalReply records r, a reply to an external-entry send, against the
// send's message_id, reports its text and a delivered reply edge to the
// visualizer, and calls the OnExternalReply hooks. Nothing is sent to any
// session.
func (f *Forwarder) externalReply(ctx context.Context, r Message, state a2a.TaskState, at time.Time) {
	traceID := trace.SpanContextFromContext(ctx).TraceID().String()
	out := Outgoing(r)
	f.records.putMessage(MessageRecord{
		ID: r.ID.String(), Kind: string(r.Kind), Agent: r.To.Agent, InReplyTo: r.InReplyTo.String(),
		Parts: RecordedParts(r), TraceID: traceID, At: at,
	})
	f.records.updateMessage(r.InReplyTo.String(), func(m *MessageRecord) { m.ReplyID = r.ID.String() })

	text := displayText(r, out)
	edge := edgeFor(r, liveview.Preview(bodyText(r)), traceID, at)
	edge.Status, edge.DeliveredAt = liveview.StatusDelivered, liveview.At(at).Ptr()
	f.sink.Message(liveview.Message{ID: r.ID.String(), Text: text, TraceID: traceID})
	f.sink.Edge(edge)

	f.hooks.mu.Lock()
	fns := slices.Clone(f.hooks.fns)
	f.hooks.mu.Unlock()
	for _, fn := range fns {
		fn(ctx, ExternalReply{Reply: r, TaskState: state, TraceID: traceID, At: at})
	}
}
