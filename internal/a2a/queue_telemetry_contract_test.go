//go:build contract

package a2a_test

import (
	"context"
	"strings"
	"testing"
	"time"

	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

// spanFor is the one ended span with this name whose collab.message_id is id.
func spanFor(t *testing.T, r *spanrecorder.Recorder, name, id string) sdktrace.ReadOnlySpan {
	t.Helper()
	var out []sdktrace.ReadOnlySpan
	for _, s := range r.Named(name) {
		if v, ok := spanrecorder.Attr(s, a2a.AttrMessageID); ok && v.AsString() == id {
			out = append(out, s)
		}
	}
	if len(out) != 1 {
		t.Fatalf("%d %s spans for message %s, want 1", len(out), name, id)
	}
	return out[0]
}

// contract: telemetry/queue-context, the full form (observability.md). A
// message enqueued under a caller span (standing in for mcp.tool/a2a_send),
// refused busy twice, then accepted: a2a.enqueue (PRODUCER) is the caller
// span's child, a2a.deliver (CONSUMER) is a2a.enqueue's child with two
// a2a.attempt busy events and then accepted, every outgoing SendMessage
// carries a traceparent naming an HTTP client span under a2a.deliver, and
// the queue's log events carry the trace context. A second message into the
// same session is delivered with the session_previous link to the first
// delivery.
func TestQueueContextFull(t *testing.T) {
	e := newQueueEnv(t, nil)
	sid := e.session("echo-b")
	caller := a2a.Endpoint{Agent: ns + "/echo-a", Session: e.session("echo-a")}
	// The last step is for m1's automatic reply into the caller's session.
	e.fake.OnSendMessage(fakecontroller.Busy(), fakecontroller.Busy(), shortTask(), longTask, longTask)

	ctx, parent := e.spans.TracerProvider.Tracer("test").Start(context.Background(), "mcp.tool/a2a_send")
	m1 := sendMsg(caller, sid, "first")
	m1.Root, m1.Hop = caller.Session, 1
	e.enqueue(ctx, m1)
	parent.End()
	for i := 1; i <= 2; i++ {
		e.waitSends(i)
		e.clk.WaitTimers(t, 1)
		e.clk.Advance(3 * time.Second)
	}
	e.waitTurnStart(m1.ID.String())
	m2 := sendMsg(a2a.External, sid, "second")
	e.enqueue(context.Background(), m2)
	e.clk.WaitTimers(t, 1)
	e.clk.Advance(2 * time.Second)
	e.waitTurnStart(m2.ID.String())
	e.waitReplyDelivered(caller.Session)

	id1 := m1.ID.String()
	caller1 := e.spans.Span(t, "mcp.tool/a2a_send")
	enq := spanFor(t, e.spans, a2a.SpanEnqueue, id1)
	deliver := spanFor(t, e.spans, a2a.SpanDeliver, id1)
	spanrecorder.AssertParent(t, enq, caller1)
	spanrecorder.AssertParent(t, deliver, enq)
	spanrecorder.AssertSameTrace(t, caller1, enq, deliver)
	if enq.SpanKind() != trace.SpanKindProducer || deliver.SpanKind() != trace.SpanKindConsumer {
		t.Fatalf("kinds: enqueue %v, deliver %v", enq.SpanKind(), deliver.SpanKind())
	}
	for _, s := range []sdktrace.ReadOnlySpan{enq, deliver} {
		spanrecorder.AssertAttr(t, s, a2a.AttrMessageKind, "send")
		spanrecorder.AssertAttr(t, s, a2a.AttrSessionID, caller.Session)
		spanrecorder.AssertAttr(t, s, a2a.AttrTargetAgent, ns+"/echo-b")
		spanrecorder.AssertAttr(t, s, a2a.AttrTargetSessionID, sid)
		spanrecorder.AssertAttr(t, s, a2a.AttrRootID, caller.Session)
		spanrecorder.AssertAttr(t, s, a2a.AttrDepth, 1)
	}
	spanrecorder.AssertAttr(t, enq, a2a.AttrQueueDepth, 1)

	var outcomes []string
	for i, ev := range deliver.Events() {
		if ev.Name != a2a.EventAttempt {
			continue
		}
		for _, a := range ev.Attributes {
			if string(a.Key) == a2a.AttrOutcome {
				outcomes = append(outcomes, a.Value.AsString())
			}
		}
		if !hasAttr(ev.Attributes, a2a.AttrAttempt, string(rune('1'+i))) {
			t.Fatalf("event %d attributes %v", i, ev.Attributes)
		}
	}
	if strings.Join(outcomes, ",") != "busy,busy,accepted" {
		t.Fatalf("a2a.attempt outcomes = %v, want busy,busy,accepted", outcomes)
	}

	// Every attempt's traceparent names its HTTP client span, a child of
	// a2a.deliver, in the caller's trace.
	var reqs []fakecontroller.Request
	for _, r := range e.fake.RequestsFor(fakecontroller.MethodSendMessage) {
		if r.Path == "/agents/"+ns+"/echo-b" { // not m1's reply to echo-a
			reqs = append(reqs, r)
		}
	}
	if len(reqs) != 4 {
		t.Fatalf("%d sends to echo-b, want 4", len(reqs))
	}
	for _, r := range reqs[:3] {
		if len(r.Traceparent) != 1 || len(r.Traceparent[0]) != 55 || r.Traceparent[0][3:35] != deliver.SpanContext().TraceID().String() {
			t.Fatalf("traceparent = %q", r.Traceparent)
		}
		client := spanByID(t, e.spans, r.Traceparent[0][36:52])
		if client.SpanKind() != trace.SpanKindClient {
			t.Fatalf("traceparent names %q (%v), want the HTTP client span", client.Name(), client.SpanKind())
		}
		spanrecorder.AssertParent(t, client, deliver)
	}

	// The second delivery links to the first.
	deliver2 := spanFor(t, e.spans, a2a.SpanDeliver, m2.ID.String())
	links := deliver2.Links()
	if len(links) != 1 || !links[0].SpanContext.Equal(deliver.SpanContext()) || !hasAttr(links[0].Attributes, a2a.AttrLink, a2a.LinkSessionPrevious) {
		t.Fatalf("second delivery links = %+v", links)
	}
	if len(deliver.Links()) != 0 {
		t.Fatalf("the first delivery into the session has links %+v", deliver.Links())
	}

	// collab.queue.changed: in the enqueue span when the count rises, in the
	// delivery span when the retrying flag or the count changes.
	var changed []sdklog.Record
	for _, rec := range e.spans.LogEvents(a2a.EventQueueChanged) {
		if v, _ := spanrecorder.LogAttr(rec, a2a.AttrTargetSessionID); v.AsString() == sid { // not the reply's queue
			changed = append(changed, rec)
		}
	}
	var inEnqueue, inDeliver bool
	for _, rec := range changed {
		if rec.SpanID() == enq.SpanContext().SpanID() {
			inEnqueue = true
			spanrecorder.AssertLogAttr(t, rec, a2a.AttrQueueDepth, 1)
		}
		if rec.SpanID() == deliver.SpanContext().SpanID() {
			inDeliver = true
		}
		spanrecorder.AssertLogAttr(t, rec, a2a.AttrTargetSessionID, sid)
	}
	if !inEnqueue || !inDeliver {
		t.Fatalf("collab.queue.changed in enqueue %v, in deliver %v (%d records)", inEnqueue, inDeliver, len(changed))
	}
	var sawRetrying bool
	for _, rec := range changed {
		if v, ok := spanrecorder.LogAttr(rec, a2a.AttrRetrying); ok && v.AsBool() {
			sawRetrying = true
		}
	}
	if !sawRetrying {
		t.Fatal("no collab.queue.changed with collab.retrying=true")
	}
}

// contract: a2a/owner. Every controller request the forwarder and the entry
// make (CreateSession, ListSessions, SendMessage, GetTask) carries exactly
// the owner's trusted-proxy bearer and authenticates as the owner; none
// carries an actor JWT, even when the incoming request had one.
func TestOwnerOnEveryCall(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.A2A.Queue.RetryInterval = 100 * time.Millisecond })
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnSendMessage(
		fakecontroller.Accept(fakecontroller.Completes(50*time.Millisecond, fakecontroller.TextReply("one"))),
		fakecontroller.Busy(),
		fakecontroller.Accept(fakecontroller.Completes(50*time.Millisecond, fakecontroller.TextReply("two"))),
	)
	first := e.send("echo-a", "first", "")
	e.waitTurnEnd(string(first.TaskID))

	// The queue path, on the same forwarder: a busy refusal, a retry, the watch.
	fwd := e.entry.Forwarder()
	m := sendMsg(a2a.External, first.ContextID, "queued")
	m.To.Agent = ns + "/echo-a"
	if _, err := fwd.Enqueue(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		r, ok := fwd.Records().Message(m.ID.String())
		if ok && r.Ended {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued message never ended: %+v", r)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// An actor JWT on the incoming entry request is never forwarded.
	e.fake.OnListSessions(fakecontroller.Step{})
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(50*time.Millisecond, fakecontroller.TextReply("three"))))
	resp := e.post("echo-a", sendBody(t, "with actor token", first.ContextID), map[string][]string{"Authorization": {"Bearer actor.jwt.token"}})
	if resp.Error != nil {
		t.Fatalf("entry error %+v", resp.Error)
	}

	seen := map[string]bool{}
	for _, r := range e.fake.Requests() {
		seen[r.Method] = true
		if len(r.Authorization) != 1 || r.Authorization[0] != "Bearer "+e.fake.OwnerToken() || r.Principal != e.fake.OwnerPrincipalID() {
			t.Fatalf("%s authorization = %q principal %q, want exactly the owner bearer", r.Method, r.Authorization, r.Principal)
		}
	}
	for _, method := range []string{fakecontroller.MethodCreateSession, fakecontroller.MethodListSessions, fakecontroller.MethodSendMessage, fakecontroller.MethodGetTask} {
		if !seen[method] {
			t.Fatalf("no %s request seen (seen %v)", method, seen)
		}
	}
	if n := len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)); n < 3 {
		t.Fatalf("%d SendMessage requests, want the entry's and two queue attempts", n)
	}
}
