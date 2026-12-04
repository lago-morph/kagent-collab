//go:build contract

package a2a_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	a2ago "github.com/a2aproject/a2a-go/v2/a2a"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

// longTask is a turn that ends only when the test moves the clock an hour on.
var longTask = fakecontroller.Accept(fakecontroller.Completes(time.Hour, fakecontroller.TextReply("done")))

// shortTask ends one second after it is accepted, before the watcher's next
// poll (a2a.watch.pollInterval, 2 s).
func shortTask() fakecontroller.SendStep {
	return fakecontroller.Accept(fakecontroller.Completes(time.Second, fakecontroller.TextReply("done")))
}

// contract: a2a/queue. A busy session refused twice, then accepted: three
// attempts, a2a.queue.retryInterval (3 s) apart on the fake clock, each the
// same A2A message (same ID) with returnImmediately. Run for both messages
// of the busy signal: "resource conflict" and "input was not accepted"
// (owner decision 1a).
func TestQueueBusyRetry(t *testing.T) {
	for name, busy := range map[string]func() error{
		"resource conflict":      fakecontroller.BusyError,
		"input was not accepted": fakecontroller.NotAcceptedError,
	} {
		t.Run(name, func(t *testing.T) {
			e := newQueueEnv(t, nil)
			sid := e.session("echo-b")
			e.fake.OnSendMessage(fakecontroller.SendStep{Err: busy()}, fakecontroller.SendStep{Err: busy()}, longTask)
			m := sendMsg(a2a.External, sid, "hello")
			if pos := e.enqueue(context.Background(), m); pos != 0 {
				t.Fatalf("position = %d, want 0 (idle queue)", pos)
			}
			id := m.ID.String()
			for i := 1; i <= 2; i++ {
				e.waitSends(i)
				e.clk.WaitTimers(t, 1) // the retry timer
				if s := e.lastSession(sid); !s.Retrying || s.QueueDepth != 1 {
					t.Fatalf("after busy %d: session retrying=%v queueDepth=%d", i, s.Retrying, s.QueueDepth)
				}
				if ed, _ := e.lastEdge(id); ed.Status != liveview.StatusQueued || ed.Attempts != i {
					t.Fatalf("after busy %d: edge %+v", i, ed)
				}
				e.clk.Advance(2999 * time.Millisecond)
				if got := len(e.ctrl.calls()); got != i {
					t.Fatalf("attempt %d made before a2a.queue.retryInterval", got)
				}
				e.clk.Advance(time.Millisecond)
			}
			ed := e.waitEdge(id, liveview.StatusDelivered)
			if ed.Attempts != 3 {
				t.Fatalf("delivered edge attempts = %d, want 3", ed.Attempts)
			}
			calls := e.ctrl.calls()
			if len(calls) != 3 {
				t.Fatalf("%d attempts, want 3", len(calls))
			}
			for i, c := range calls {
				if want := t0.Add(time.Duration(i) * 3 * time.Second); !c.At.Equal(want) {
					t.Fatalf("attempt %d at %v, want %v", i+1, c.At, want)
				}
				if c.ID != id {
					t.Fatalf("attempt %d message ID %s, want %s", i+1, c.ID, id)
				}
			}
			reqs := e.fake.RequestsFor(fakecontroller.MethodSendMessage)
			for _, r := range reqs {
				msg, conf := sentMessage(t, r)
				if msg.ID != id || msg.ContextID != sid || conf["returnImmediately"] != true {
					t.Fatalf("request: message %s context %s configuration %v", msg.ID, msg.ContextID, conf)
				}
				if len(msg.Parts) != 1 || msg.Parts[0].Text() != a2a.Envelope(m)+"\n\nhello" {
					t.Fatalf("outgoing parts = %+v", msg.Parts)
				}
			}
			e.waitTurnStart(id)
			if s := e.lastSession(sid); s.Retrying || s.QueueDepth != 0 || s.State != liveview.StateWorking {
				t.Fatalf("after accept: session %+v", s)
			}
			if turn, ok := e.fwd.Records().Turn(sid); !ok || turn.MessageID != id || turn.Root != sid || turn.Hop != 0 {
				t.Fatalf("running turn = %+v %v", turn, ok)
			}
		})
	}
}

// contract: a2a/queue. Every A2A request the fake receives carries
// A2A-Version: 1.0 (and the owner bearer). The fake answers -32009 without
// the header, as the real controller does; a -32009 reaching the queue is
// not the busy signal, so the message fails at once and is not retried.
func TestQueueA2AVersion(t *testing.T) {
	e := newQueueEnv(t, nil)
	sid := e.session("echo-b")
	e.fake.OnSendMessage(fakecontroller.Busy(), shortTask())
	m := sendMsg(a2a.External, sid, "versioned")
	e.enqueue(context.Background(), m)
	e.waitSends(1)
	e.clk.WaitTimers(t, 1)
	e.clk.Advance(3 * time.Second)
	e.waitTurnStart(m.ID.String())
	e.clk.WaitTimers(t, 1) // the watcher's poll
	e.clk.Advance(2 * time.Second)
	e.waitFor("turn end", func() bool { _, running := e.fwd.Records().Turn(sid); return !running })
	reqs := e.fake.Requests()
	var a2aCalls int
	for _, r := range reqs {
		if r.Method == fakecontroller.MethodSendMessage || r.Method == fakecontroller.MethodGetTask {
			a2aCalls++
			if len(r.A2AVersion) != 1 || r.A2AVersion[0] != kagent.A2AVersion {
				t.Fatalf("%s A2A-Version = %q", r.Method, r.A2AVersion)
			}
		}
	}
	if a2aCalls < 3 {
		t.Fatalf("%d A2A requests, want two sends and a GetTask", a2aCalls)
	}

	// -32009: the answer to a request without the header.
	f := newQueueEnv(t, nil)
	sid = f.session("echo-b")
	f.fake.OnSendMessage(fakecontroller.SendStep{Err: a2ago.NewError(a2ago.ErrVersionNotSupported, "requested 0.3")})
	m = sendMsg(a2a.External, sid, "no version")
	f.enqueue(context.Background(), m)
	f.waitEdge(m.ID.String(), liveview.StatusFailed)
	time.Sleep(50 * time.Millisecond)
	if n := len(f.ctrl.calls()); n != 1 || f.clk.Timers() != 0 {
		t.Fatalf("-32009: %d attempts and %d timers, want 1 and none (no retry)", n, f.clk.Timers())
	}
}

// contract: a2a/queue. Three messages from two senders (another session and
// the external entry) to a session whose turn is running are held, reported
// at queue_position 1, 2, 3, and delivered in enqueue order, one attempt in
// flight at a time, each as soon as the previous turn ends.
func TestQueueOrder(t *testing.T) {
	e := newQueueEnv(t, nil)
	sid := e.session("echo-b")
	caller := a2a.Endpoint{Agent: ns + "/echo-a", Session: e.session("echo-a")}
	// Four deliveries to echo-b, and the automatic reply to "one" into the
	// caller's session ("three"'s turn doesn't end in this test).
	e.fake.OnSendMessage(shortTask(), shortTask(), shortTask(), shortTask(), shortTask())
	m0 := sendMsg(a2a.External, sid, "first")
	e.enqueue(context.Background(), m0)
	e.waitTurnStart(m0.ID.String())

	msgs := []a2a.Message{sendMsg(caller, sid, "one"), sendMsg(a2a.External, sid, "two"), sendMsg(caller, sid, "three")}
	for i, m := range msgs {
		if pos := e.enqueue(context.Background(), m); pos != i+1 {
			t.Fatalf("message %d queue position = %d, want %d", i+1, pos, i+1)
		}
	}
	if s := e.lastSession(sid); s.QueueDepth != 3 {
		t.Fatalf("queueDepth = %d, want 3", s.QueueDepth)
	}
	for i := range msgs {
		polls := 1 // the running turn's poll
		if i == 2 {
			polls = 2 // and the caller's turn for the reply to "one"
		}
		e.clk.WaitTimers(t, polls)
		e.clk.Advance(2 * time.Second)
		e.waitTurnStart(msgs[i].ID.String())
		if i == 1 {
			e.waitReplyDelivered(caller.Session)
		}
	}
	want := []string{m0.ID.String(), msgs[0].ID.String(), msgs[1].ID.String(), msgs[2].ID.String()}
	got := e.sentIDs()
	if len(got) != len(want) {
		t.Fatalf("sent %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("delivery %d is %s, want %s (enqueue order)", i, got[i], want[i])
		}
	}
	if e.ctrl.maxInflight != 1 {
		t.Fatalf("%d attempts in flight at once, want 1", e.ctrl.maxInflight)
	}
	if s := e.lastSession(sid); s.QueueDepth != 0 {
		t.Fatalf("queueDepth = %d after draining", s.QueueDepth)
	}
}

// contract: a2a/queue. When the watcher sees the running task end while a
// message waits, the next message is attempted at once, at the turn's end,
// not a2a.queue.retryInterval later, and with no busy attempt.
func TestQueueTurnEndSendsNext(t *testing.T) {
	e := newQueueEnv(t, nil)
	sid := e.session("echo-b")
	e.fake.OnSendMessage(shortTask(), longTask)
	m0, m1 := sendMsg(a2a.External, sid, "first"), sendMsg(a2a.External, sid, "second")
	e.enqueue(context.Background(), m0)
	e.waitTurnStart(m0.ID.String())
	if pos := e.enqueue(context.Background(), m1); pos != 1 {
		t.Fatalf("position = %d, want 1", pos)
	}
	e.clk.WaitTimers(t, 1)
	e.clk.Advance(2 * time.Second) // the first poll sees the task completed
	e.waitTurnStart(m1.ID.String())
	calls := e.ctrl.calls()
	if len(calls) != 2 || !calls[1].At.Equal(t0.Add(2*time.Second)) {
		t.Fatalf("calls = %+v, want the second at the turn end (t0+2s)", calls)
	}
	if ed, _ := e.lastEdge(m1.ID.String()); ed.Attempts != 1 {
		t.Fatalf("second message attempts = %d, want 1", ed.Attempts)
	}
}

// contract: a2a/queue. A turn the proxy did not start (a kagent UI chat):
// the fake answers busy on its own while that task runs, and the forwarder
// has no watch for it, so it retries every 3 s until the task has ended.
func TestQueueTurnNotStartedByProxy(t *testing.T) {
	e := newQueueEnv(t, nil)
	sid := e.session("echo-b")
	// The "UI chat" turn, sent straight to the fake, ends at t0+7s.
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(7*time.Second, fakecontroller.TextReply("chat"))))
	chat := a2ago.NewMessage(a2ago.MessageRoleUser, a2ago.NewTextPart("hi from the kagent UI"))
	chat.ContextID = sid
	if _, err := e.client.SendMessage(context.Background(), ns, "echo-b", chat); err != nil {
		t.Fatal(err)
	}
	e.fake.OnSendMessage(longTask)
	m := sendMsg(a2a.External, sid, "queued behind the chat")
	e.enqueue(context.Background(), m)
	for i := 1; i <= 3; i++ {
		e.waitSends(i)
		e.clk.WaitTimers(t, 1)
		e.clk.Advance(3 * time.Second)
	}
	ed := e.waitEdge(m.ID.String(), liveview.StatusDelivered)
	calls := e.ctrl.calls()
	if ed.Attempts != 4 || len(calls) != 4 || !calls[3].At.Equal(t0.Add(9*time.Second)) {
		t.Fatalf("attempts %d, calls %+v; want 4, the last at t0+9s", ed.Attempts, calls)
	}
}

// contract: a2a/queue. A refusal that is not the busy signal makes the head
// a failed message: collab.message.failed, a failed edge, a2a.deliver ended
// with an error, no retry and no reply; the next message is delivered.
// Cases: InvalidParams (a2a.md's case), the other -32004 messages, an HTTP
// failure, and no answer within a2a.sendTimeout.
func TestQueueFailedMessage(t *testing.T) {
	cases := map[string]struct {
		step fakecontroller.SendStep
		code string
	}{
		"invalid params":     {fakecontroller.SendStep{Err: a2ago.NewError(a2ago.ErrInvalidParams, "bad message"), Delay: 200 * time.Millisecond}, "failed_precondition"},
		"-32004 lifecycle":   {fakecontroller.SendStep{Err: fakecontroller.LifecycleError(), Delay: 200 * time.Millisecond}, "failed_precondition"},
		"-32004 no revision": {fakecontroller.SendStep{Err: fakecontroller.NoRevisionError(), Delay: 200 * time.Millisecond}, "failed_precondition"},
		"http 503":           {fakecontroller.SendStep{HTTPStatus: 503, Delay: 200 * time.Millisecond}, "unavailable"},
		"a2a.sendTimeout":    {fakecontroller.SendStep{Delay: 5 * time.Second, Task: &fakecontroller.TaskScript{}}, "unavailable"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := newQueueEnv(t, func(c *config.Config) { c.A2A.SendTimeout = time.Second })
			sid := e.session("echo-b")
			e.fake.OnSendMessage(tc.step, longTask)
			bad, next := sendMsg(a2a.External, sid, "refused"), sendMsg(a2a.External, sid, "next")
			e.enqueue(context.Background(), bad)
			e.waitSends(1)
			if pos := e.enqueue(context.Background(), next); pos != 1 {
				t.Fatalf("next position = %d, want 1 (behind the delivery in flight)", pos)
			}
			ed := e.waitEdge(bad.ID.String(), liveview.StatusFailed)
			if ed.Attempts != 1 {
				t.Fatalf("failed edge attempts = %d", ed.Attempts)
			}
			e.waitTurnStart(next.ID.String())
			if ids := e.sentIDs(); len(ids) != 2 || ids[1] != next.ID.String() {
				t.Fatalf("sent %v, want the failed message once, then the next", ids)
			}
			rec := e.spans.LogEvent(t, a2a.EventMessageFailed)
			spanrecorder.AssertLogAttr(t, rec, a2a.AttrMessageID, bad.ID.String())
			spanrecorder.AssertLogAttr(t, rec, a2a.AttrTargetSessionID, sid)
			spanrecorder.AssertLogAttr(t, rec, a2a.AttrErrorCode, tc.code)
			var deliver = failedDeliver(t, e, bad.ID.String())
			if deliver.Status().Code != codes.Error {
				t.Fatalf("a2a.deliver status = %v", deliver.Status())
			}
			ev := spanrecorder.AssertEvent(t, deliver, a2a.EventAttempt)
			if !hasAttr(ev.Attributes, a2a.AttrOutcome, a2a.OutcomeFailed) {
				t.Fatalf("attempt event = %v", ev.Attributes)
			}
			spanrecorder.AssertLogInSpan(t, rec, deliver)
			// No reply: the message record has no task, and nothing else was sent.
			if r, ok := e.fwd.Records().Message(bad.ID.String()); !ok || r.TaskID != "" {
				t.Fatalf("failed message record = %+v", r)
			}
		})
	}
}

func failedDeliver(t *testing.T, e *qenv, id string) sdktrace.ReadOnlySpan {
	t.Helper()
	for _, s := range e.spans.Named(a2a.SpanDeliver) {
		if v, ok := spanrecorder.Attr(s, a2a.AttrMessageID); ok && v.AsString() == id {
			return s
		}
	}
	t.Fatalf("no a2a.deliver for %s", id)
	return nil
}

// contract: a2a/queue. 25 messages held behind a running turn: none dropped,
// all delivered in order, and one warning (log collab.queue.deep and a
// live-view warning) when the queue passes a2a.queue.warnDepth (20), at 21.
func TestQueueNoCapWarning(t *testing.T) {
	e := newQueueEnv(t, nil)
	sid := e.session("echo-b")
	steps := make([]fakecontroller.SendStep, 26)
	for i := range steps {
		steps[i] = shortTask()
	}
	e.fake.OnSendMessage(steps...)
	first := sendMsg(a2a.External, sid, "first")
	e.enqueue(context.Background(), first)
	e.waitTurnStart(first.ID.String())
	want := []string{first.ID.String()}
	for i := 1; i <= 25; i++ {
		m := sendMsg(a2a.External, sid, "item "+strconv.Itoa(i))
		if pos := e.enqueue(context.Background(), m); pos != i {
			t.Fatalf("item %d position %d", i, pos)
		}
		want = append(want, m.ID.String())
		warnings := sinkOf[liveview.Warning](e.sink, "warning")
		switch {
		case i <= 20 && len(warnings) != 0:
			t.Fatalf("warning at depth %d: %+v", i, warnings)
		case i >= 21 && len(warnings) != 1:
			t.Fatalf("%d warnings at depth %d, want exactly 1", len(warnings), i)
		}
	}
	w := sinkOf[liveview.Warning](e.sink, "warning")[0]
	if w.Code != a2a.EventQueueDeep {
		t.Fatalf("warning = %+v", w)
	}
	rec := e.spans.LogEvent(t, a2a.EventQueueDeep)
	spanrecorder.AssertLogAttr(t, rec, a2a.AttrQueueDepth, 21)
	spanrecorder.AssertLogAttr(t, rec, a2a.AttrTargetSessionID, sid)

	for i := 1; i <= 25; i++ {
		e.clk.WaitTimers(t, 1)
		e.clk.Advance(2 * time.Second)
		e.waitSends(i + 1)
	}
	e.waitTurnStart(want[25])
	got := e.sentIDs()
	if len(got) != 26 {
		t.Fatalf("%d delivered, want 26", len(got))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("delivery %d out of order", i)
		}
	}
	if s := e.lastSession(sid); s.QueueDepth != 0 {
		t.Fatalf("queueDepth %d after draining", s.QueueDepth)
	}
}

// Enqueue checks the message first: an invalid one is refused, nothing is
// recorded or sent.
func TestQueueEnqueueValidates(t *testing.T) {
	e := newQueueEnv(t, nil)
	m := sendMsg(a2a.External, "", "no target session")
	if _, err := e.fwd.Enqueue(context.Background(), m); err == nil {
		t.Fatal("Enqueue accepted a message with no target session")
	}
	if len(e.sink.all()) != 0 || len(e.ctrl.calls()) != 0 {
		t.Fatalf("an invalid message reached the sink or the controller: %v", e.sink.kinds())
	}
}
