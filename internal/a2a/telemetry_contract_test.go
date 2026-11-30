//go:build contract

package a2a_test

import (
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

func hasAttr(attrs []attribute.KeyValue, key, want string) bool {
	for _, a := range attrs {
		if string(a.Key) == key && a.Value.Emit() == want {
			return true
		}
	}
	return false
}

func spanByID(t *testing.T, r *spanrecorder.Recorder, id string) sdktrace.ReadOnlySpan {
	t.Helper()
	for _, s := range r.Ended() {
		if s.SpanContext().SpanID().String() == id {
			return s
		}
	}
	t.Fatalf("no ended span with ID %s", id)
	return nil
}

// contract: telemetry/queue-context, the phase-0 part. One external request
// gives one trace: the SERVER root -> a2a.enqueue (PRODUCER) -> a2a.deliver
// (CONSUMER) -> a2a.watch. The outgoing SendMessage traceparent names the
// delivery's HTTP client span, a direct child of a2a.deliver (the kagent
// client's otelhttp transport makes it), so the controller's spans hang
// under a2a.deliver. A second delivery into the same session links to the
// first (collab.link=session_previous).
func TestQueueContext(t *testing.T) {
	e := newEnv(t, nil)
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnSendMessage(
		fakecontroller.Accept(fakecontroller.Completes(100*time.Millisecond, fakecontroller.TextReply("one"))),
		fakecontroller.Accept(fakecontroller.Completes(100*time.Millisecond, fakecontroller.TextReply("two"))),
	)
	first := e.send("echo-a", "first", "")
	e.waitTurnEnd(string(first.TaskID))

	root := e.spans.Span(t, "POST /agents/kagent/echo-a")
	enq := e.spans.Span(t, a2a.SpanEnqueue)
	deliver := e.spans.Span(t, a2a.SpanDeliver)
	watch := e.spans.Span(t, a2a.SpanWatch)
	spanrecorder.AssertRoot(t, root)
	spanrecorder.AssertParent(t, enq, root)
	spanrecorder.AssertParent(t, deliver, enq)
	spanrecorder.AssertParent(t, watch, deliver)
	spanrecorder.AssertSameTrace(t, root, enq, deliver, watch)
	if enq.SpanKind() != trace.SpanKindProducer || deliver.SpanKind() != trace.SpanKindConsumer || watch.SpanKind() != trace.SpanKindInternal {
		t.Fatalf("kinds: enqueue %v, deliver %v, watch %v", enq.SpanKind(), deliver.SpanKind(), watch.SpanKind())
	}
	messageID := first.Metadata[a2a.MetaMessageID].(string)
	for _, s := range []sdktrace.ReadOnlySpan{enq, deliver} {
		spanrecorder.AssertAttr(t, s, a2a.AttrMessageID, messageID)
		spanrecorder.AssertAttr(t, s, a2a.AttrMessageKind, "send")
		spanrecorder.AssertAttr(t, s, a2a.AttrTargetAgent, "kagent/echo-a")
		spanrecorder.AssertAttr(t, s, a2a.AttrTargetSessionID, first.ContextID)
		spanrecorder.AssertAttr(t, s, a2a.AttrRootID, first.ContextID)
		spanrecorder.AssertAttr(t, s, a2a.AttrDepth, 0)
	}
	ev := spanrecorder.AssertEvent(t, deliver, a2a.EventAttempt)
	if !hasAttr(ev.Attributes, a2a.AttrOutcome, a2a.OutcomeAccepted) || !hasAttr(ev.Attributes, a2a.AttrAttempt, "1") {
		t.Fatalf("attempt event = %v", ev.Attributes)
	}

	// The outgoing traceparent: version-traceid-spanid-flags.
	tp := e.fake.RequestsFor(fakecontroller.MethodSendMessage)[0].Traceparent
	if len(tp) != 1 || len(tp[0]) != 55 {
		t.Fatalf("traceparent = %q", tp)
	}
	if tp[0][3:35] != deliver.SpanContext().TraceID().String() {
		t.Fatalf("traceparent %s is not in the delivery's trace", tp[0])
	}
	client := spanByID(t, e.spans, tp[0][36:52])
	if client.SpanKind() != trace.SpanKindClient {
		t.Fatalf("traceparent names %q (%v), want the HTTP client span of the delivery", client.Name(), client.SpanKind())
	}
	spanrecorder.AssertParent(t, client, deliver)
	// CreateSession (gRPC) is in the same trace, under the root.
	for _, s := range e.spans.Ended() {
		if s.SpanKind() == trace.SpanKindClient && s.Name() == "kagent.api.v1.SessionService/CreateSession" {
			spanrecorder.AssertParent(t, s, root)
		}
	}

	// A second request into the same session: a new trace, linked to the
	// first delivery.
	e.spans.Reset()
	e.fake.OnListSessions(fakecontroller.Step{})
	second := e.send("echo-a", "second", first.ContextID)
	e.waitTurnEnd(string(second.TaskID))
	deliver2 := e.spans.Span(t, a2a.SpanDeliver)
	spanrecorder.AssertLinked(t, deliver2, deliver.SpanContext())
	links := deliver2.Links()
	if len(links) != 1 || !hasAttr(links[0].Attributes, a2a.AttrLink, a2a.LinkSessionPrevious) {
		t.Fatalf("links = %+v", links)
	}
	if deliver2.SpanContext().TraceID() == deliver.SpanContext().TraceID() {
		t.Fatal("the second request should be its own trace")
	}
}

// An incoming traceparent (agentgateway's span) parents the entry's SERVER
// span, so gateway and proxy share one trace.
func TestQueueContextIncomingTraceparent(t *testing.T) {
	e := newEnv(t, nil)
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(100*time.Millisecond, fakecontroller.TextReply("ok"))))
	const traceID, parentID = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	resp := e.post("echo-a", sendBody(t, "via gateway", ""), http.Header{"Traceparent": {"00-" + traceID + "-" + parentID + "-01"}})
	if resp.Error != nil {
		t.Fatalf("error %+v", resp.Error)
	}
	root := e.spans.Span(t, "POST /agents/kagent/echo-a")
	if root.SpanContext().TraceID().String() != traceID || root.Parent().SpanID().String() != parentID {
		t.Fatalf("root trace %s parent %s", root.SpanContext().TraceID(), root.Parent().SpanID())
	}
}
