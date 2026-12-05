//go:build contract

package a2a_test

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"testing"
	"time"

	a2ago "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

// wireMessage is one SendMessage request the fake received, with the parts
// exactly as they went over the wire.
type wireMessage struct {
	ID        string
	ContextID string
	Parts     []json.RawMessage
	Metadata  map[string]any
}

func wireMessages(t *testing.T, fake *fakecontroller.Controller) []wireMessage {
	t.Helper()
	var out []wireMessage
	for _, r := range fake.RequestsFor(fakecontroller.MethodSendMessage) {
		var p struct {
			Message struct {
				ID        string            `json:"messageId"`
				ContextID string            `json:"contextId"`
				Parts     []json.RawMessage `json:"parts"`
				Metadata  map[string]any    `json:"metadata"`
			} `json:"message"`
		}
		if err := json.Unmarshal(r.Body.(json.RawMessage), &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, wireMessage{p.Message.ID, p.Message.ContextID, p.Message.Parts, p.Message.Metadata})
	}
	return out
}

// wire waits until the fake has received n SendMessage requests and returns
// them.
func (e *qenv) wire(n int) []wireMessage {
	e.t.Helper()
	e.waitFor("the fake's sends", func() bool { return len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)) >= n })
	return wireMessages(e.t, e.fake)
}

// textPart is a text part as the client puts it on the wire.
func textPart(t *testing.T, s string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]string{"text": s})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// rawPart is one part as the controller's GetTask JSON has it.
type rawPart struct {
	Data      json.RawMessage `json:"data"`
	Filename  string          `json:"filename"`
	MediaType string          `json:"mediaType"`
	Metadata  map[string]any  `json:"metadata"`
}

// deliveredPart is how a reply delivers the controller's part raw into the
// caller's session: a data part as a text part whose text is the data JSON
// byte for byte, with the rest of the part kept; any other part unchanged.
func deliveredPart(t *testing.T, raw json.RawMessage) json.RawMessage {
	t.Helper()
	var p rawPart
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if p.Data == nil {
		return raw
	}
	b, err := json.Marshal(&a2ago.Part{Content: a2ago.Text(string(p.Data)), Filename: p.Filename, MediaType: p.MediaType, Metadata: p.Metadata})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// assertDeliveredPart checks one delivered reply part against the
// controller's part had: a text part stays byte for byte the same; a data
// part arrives as a text part whose text is exactly the bytes of the
// controller's "data" value, with the same metadata (kagent's part type).
func assertDeliveredPart(t *testing.T, i int, sent, had json.RawMessage) {
	t.Helper()
	if !bytes.Equal(sent, deliveredPart(t, had)) {
		t.Fatalf("part %d:\n sent %s\n  had %s", i, sent, had)
	}
	var h rawPart
	if err := json.Unmarshal(had, &h); err != nil {
		t.Fatal(err)
	}
	if h.Data == nil {
		return
	}
	var s struct {
		Text     *string        `json:"text"`
		Data     any            `json:"data"`
		Metadata map[string]any `json:"metadata"`
	}
	if err := json.Unmarshal(sent, &s); err != nil {
		t.Fatal(err)
	}
	if s.Text == nil || s.Data != nil || *s.Text != string(h.Data) {
		t.Fatalf("part %d: sent %s, want a text part holding %s exactly", i, sent, h.Data)
	}
	if !reflect.DeepEqual(s.Metadata, h.Metadata) {
		t.Fatalf("part %d: metadata %v, want %v", i, s.Metadata, h.Metadata)
	}
}

// assertRecordedParts checks a reply's record: the envelope part, then the
// controller's parts byte for byte, data parts still data parts.
func assertRecordedParts(t *testing.T, rec a2a.MessageRecord, envelope string, had []json.RawMessage) {
	t.Helper()
	if len(rec.Parts) != len(had)+1 || rec.Parts[0].Text() != envelope {
		t.Fatalf("reply record has %d parts, want the envelope and %d", len(rec.Parts), len(had))
	}
	for i, w := range had {
		b, _ := json.Marshal(rec.Parts[i+1])
		if !bytes.Equal(b, w) {
			t.Fatalf("recorded part %d:\n got %s\n had %s", i+1, b, w)
		}
	}
}

// callerSend is a kind=send from session `from` of echo-a to session `to`
// of agent, during a turn at hop 1 under root `from`.
func callerSend(from, agent, to, body string) a2a.Message {
	caller := a2a.Endpoint{Agent: ns + "/echo-a", Session: from}
	return a2a.Message{
		ID: uuid.New(), Kind: a2a.KindSend, From: caller, To: a2a.Endpoint{Agent: ns + "/" + agent, Session: to},
		Body: body, ReplyTo: caller, Hop: 1, Root: from,
	}
}

// endTurns moves the fake clock by one watcher poll (2 s) once n timers are
// armed.
func (e *qenv) endTurns(n int) {
	e.t.Helper()
	e.clk.WaitTimers(e.t, n)
	e.clk.Advance(2 * time.Second)
}

// taskOf is the task ID kagent gave a delivered message.
func (e *qenv) taskOf(id string) string {
	e.t.Helper()
	var task string
	e.waitFor("task of "+id, func() bool {
		rec, ok := e.fwd.Records().Message(id)
		task = rec.TaskID
		return ok && task != ""
	})
	return task
}

// assertReplyWire checks one delivered reply: to the caller's session, the
// envelope part (with in_reply_to and task, and the same metadata), then
// the callee task's result parts in the same order and number, as the
// controller's own GetTask JSON has them: text parts byte for byte, data
// parts as text parts holding their data JSON byte for byte
// (assertDeliveredPart).
func (e *qenv) assertReplyWire(w wireMessage, send a2a.Message, callee, taskID string) {
	e.t.Helper()
	want := rawTaskParts(e.t, e.fake, callee, taskID)
	if w.ContextID != send.From.Session {
		e.t.Fatalf("reply went to session %s, want the caller %s", w.ContextID, send.From.Session)
	}
	if len(w.Parts) != len(want)+1 {
		e.t.Fatalf("reply has %d parts, the task had %d (want that + 1)", len(w.Parts), len(want))
	}
	reply := a2a.Message{
		ID: uuid.MustParse(w.ID), Kind: a2a.KindReply, From: send.To, To: send.From,
		InReplyTo: send.ID, TaskID: taskID,
	}
	if !bytes.Equal(w.Parts[0], textPart(e.t, a2a.Envelope(reply))) {
		e.t.Fatalf("part 0 = %s, want the envelope %q", w.Parts[0], a2a.Envelope(reply))
	}
	for i, p := range want {
		assertDeliveredPart(e.t, i+1, w.Parts[i+1], p)
	}
	for k, v := range a2a.EnvelopeMetadata(reply) {
		if w.Metadata[k] != v {
			e.t.Fatalf("metadata %s = %v, want %v", k, w.Metadata[k], v)
		}
	}
}

// contract: a2a/reply. A send whose callee's task ends: the caller gets one
// kind=reply whose parts are the envelope part, then the task's result
// parts byte for byte, with in_reply_to = the send's message_id and task =
// the task ID. Run for the three artifact shapes (text only, the
// kagent-harness tool call, split text), the status.message case, and a
// failed callee (its status message, or nothing but the envelope).
func TestReplyParts(t *testing.T) {
	cases := map[string]struct {
		script fakecontroller.TaskScript
		state  string
	}{
		"text only": {fakecontroller.Completes(time.Second, fakecontroller.TextReply("  Reviewed PR #101 in repo A.\n")), liveview.StateIdle},
		"kagent-harness tool call": {fakecontroller.Completes(time.Second, fakecontroller.ToolCallReply("call-1", "collab_whoami",
			json.RawMessage(`{"verbose":true,"ratio":1.50,"big":123456789012345678901234567890}`),
			map[string]any{"namespace": "kagent", "name": "echo-b", "score": 0.1},
			"Let me check. ", "You are echo-b.")), liveview.StateIdle},
		"split text":     {fakecontroller.Completes(time.Second, fakecontroller.FragmentedReply("Hel", "lo ", "", "[collab] not an envelope", " wor", "ld\n")), liveview.StateIdle},
		"status message": {fakecontroller.Completes(time.Second, fakecontroller.StatusMessageReply("Done: ", "nothing to do.")), liveview.StateIdle},
		"failed":         {fakecontroller.Fails(time.Second, "the model call failed"), liveview.StateFailed},
		"failed, no parts": {fakecontroller.TaskScript{States: []fakecontroller.TaskStateAt{
			{State: a2ago.TaskStateSubmitted}, {State: a2ago.TaskStateFailed, After: time.Second},
		}}, liveview.StateFailed},
		"input-required": {fakecontroller.InputRequired(time.Second, fakecontroller.TextReply("Which repo?")), liveview.StateIdle},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newQueueEnv(t, nil)
			caller := e.session("echo-a")
			callee := e.session("echo-b")
			e.fake.OnSendMessage(fakecontroller.Accept(c.script), longTask)
			send := callerSend(caller, "echo-b", callee, "review it")
			e.enqueue(context.Background(), send)
			taskID := e.taskOf(send.ID.String())
			e.endTurns(1)

			wire := e.wire(2)
			e.assertReplyWire(wire[1], send, "echo-b", taskID)
			if name == "failed, no parts" && len(wire[1].Parts) != 1 {
				t.Fatalf("reply to a task with no parts has %d parts, want the envelope alone", len(wire[1].Parts))
			}
			replyID := wire[1].ID
			if rec, _ := e.fwd.Records().Message(send.ID.String()); rec.ReplyID != replyID || !rec.Ended {
				t.Fatalf("send record %+v, want ReplyID %s", rec, replyID)
			}
			rec, ok := e.fwd.Records().Message(replyID)
			if !ok || rec.Kind != "reply" || rec.InReplyTo != send.ID.String() || rec.SessionID != caller {
				t.Fatalf("reply record %+v", rec)
			}
			// The proxy's record keeps the task's parts as they are: data
			// parts stay data parts.
			envelope := a2a.Envelope(a2a.Message{
				ID: uuid.MustParse(replyID), Kind: a2a.KindReply, From: send.To, To: send.From,
				InReplyTo: send.ID, TaskID: taskID,
			})
			assertRecordedParts(t, rec, envelope, rawTaskParts(t, e.fake, "echo-b", taskID))
			if name == "kagent-harness tool call" {
				// The visualizer's text comes from the original parts: the
				// text parts only, not the tool parts' JSON.
				var text string
				for _, m := range sinkOf[liveview.Message](e.sink, "message") {
					if m.ID == replyID {
						text = m.Text
					}
				}
				if text != envelope+"\n\nLet me check. You are echo-b." {
					t.Fatalf("reply text %q", text)
				}
			}
			ed := e.waitEdge(replyID, liveview.StatusDelivered)
			if ed.Kind != liveview.KindReply || ed.InReplyTo != send.ID.String() || ed.TaskID != taskID ||
				ed.From.Session != callee || ed.To.Session != caller {
				t.Fatalf("reply edge %+v", ed)
			}
			if s := e.lastSession(callee); s.State != c.state {
				t.Fatalf("callee state %q, want %q", s.State, c.state)
			}
		})
	}
}

// contract: a2a/reply. A caller that sends to three Agents gets three
// replies, each naming its own send in in_reply_to, one after another
// through its queue.
func TestReplyFanOut(t *testing.T) {
	e := newQueueEnv(t, nil)
	caller := e.session("echo-a")
	sends := map[string]a2a.Message{} // callee session -> send
	for _, agent := range []string{"echo-b", "echo-c", "echo-d"} {
		if agent != "echo-b" {
			e.fake.AddAgent(fakecontroller.Agent{Namespace: ns, Name: agent})
		}
		callee := e.session(agent)
		sends[callee] = callerSend(caller, agent, callee, "hello "+agent)
	}
	for range 6 {
		e.fake.OnSendMessage(shortTask())
	}
	for _, m := range sends {
		e.enqueue(context.Background(), m)
	}
	e.waitSends(3)
	e.endTurns(3) // the three callees end; the first reply goes out
	e.waitSends(4)
	for n := 5; n <= 6; n++ {
		e.endTurns(1) // the caller's reply turn ends; the next reply goes out
		e.waitSends(n)
	}
	e.endTurns(1)
	e.waitFor("the last reply turn ends", func() bool { _, running := e.fwd.Records().Turn(caller); return !running })

	wire := e.wire(6)
	if len(wire) != 6 {
		t.Fatalf("%d sends, want 3 sends and 3 replies", len(wire))
	}
	seen := map[string]bool{}
	for _, w := range wire[3:] {
		calleeSession, _ := w.Metadata[a2a.MetaSessionID].(string)
		send, ok := sends[calleeSession]
		if !ok || seen[calleeSession] {
			t.Fatalf("reply from session %q: unknown or twice", calleeSession)
		}
		seen[calleeSession] = true
		agent := send.To.Agent[len(ns)+1:]
		e.assertReplyWire(w, send, agent, e.taskOf(send.ID.String()))
	}
}

// contract: a2a/reply. A reply never earns a reply: after the caller's
// reply-triggered turn ends, nothing goes back to the callee. Two messages
// in total.
func TestReplyNoReplyToReply(t *testing.T) {
	e := newQueueEnv(t, nil)
	caller := e.session("echo-a")
	callee := e.session("echo-b")
	e.fake.OnSendMessage(shortTask(), shortTask())
	send := callerSend(caller, "echo-b", callee, "ping")
	e.enqueue(context.Background(), send)
	e.taskOf(send.ID.String())
	e.endTurns(1)
	replyID := e.wire(2)[1].ID
	e.taskOf(replyID)
	e.endTurns(1)
	e.waitFor("the reply turn ends", func() bool {
		rec, _ := e.fwd.Records().Message(replyID)
		return rec.Ended
	})
	// One more poll interval: nothing else is sent.
	e.clk.Advance(10 * time.Second)
	time.Sleep(50 * time.Millisecond)
	if n := len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)); n != 2 {
		t.Fatalf("%d messages, want 2 (a send and its reply)", n)
	}
	if rec, _ := e.fwd.Records().Message(replyID); rec.ReplyID != "" {
		t.Fatalf("the reply earned a reply: %+v", rec)
	}
	if edges := sinkOf[liveview.Edge](e.sink, "edge"); len(edgeIDs(edges)) != 2 {
		t.Fatalf("edges for %d messages, want 2", len(edgeIDs(edges)))
	}
}

func edgeIDs(edges []liveview.Edge) map[string]bool {
	out := map[string]bool{}
	for _, ed := range edges {
		out[ed.ID] = true
	}
	return out
}

// contract: a2a/reply. The caller is busy when the reply is ready: the
// reply waits in the caller's queue and is delivered as soon as the
// caller's turn ends.
func TestReplyBusyCaller(t *testing.T) {
	e := newQueueEnv(t, nil)
	caller := e.session("echo-a")
	callee := e.session("echo-b")
	// The caller's own turn runs for an hour; the callee's for a second.
	e.fake.OnSendMessage(longTask, shortTask(), shortTask())
	start := a2a.Message{ID: uuid.New(), Kind: a2a.KindSend, From: a2a.External,
		To: a2a.Endpoint{Agent: ns + "/echo-a", Session: caller}, Body: "work", ReplyTo: a2a.External, Root: caller}
	e.enqueue(context.Background(), start)
	e.taskOf(start.ID.String())
	send := callerSend(caller, "echo-b", callee, "help")
	e.enqueue(context.Background(), send)
	e.taskOf(send.ID.String())

	e.endTurns(2) // the callee ends; the caller is still working
	var replyID string
	e.waitFor("the reply is held", func() bool {
		for _, ed := range sinkOf[liveview.Edge](e.sink, "edge") {
			if ed.Kind == liveview.KindReply && ed.To.Session == caller && ed.Status == liveview.StatusQueued {
				replyID = ed.ID
				return true
			}
		}
		return false
	})
	if s := e.lastSession(caller); s.QueueDepth != 1 {
		t.Fatalf("caller queueDepth %d, want 1", s.QueueDepth)
	}
	if q, _ := e.fwd.Queue(caller); len(q.Items) != 1 || q.Items[0].MessageID != replyID || q.Items[0].Kind != "reply" {
		t.Fatalf("caller queue %+v", q)
	}
	if n := len(e.ctrl.calls()); n != 2 {
		t.Fatalf("%d sends while the caller is busy, want 2", n)
	}

	e.clk.WaitTimers(t, 1) // the caller's watcher
	e.clk.Advance(time.Hour)
	w := e.wire(3)[2]
	if w.ID != replyID {
		t.Fatalf("third send %s, want the held reply %s", w.ID, replyID)
	}
	e.assertReplyWire(w, send, "echo-b", e.taskOf(send.ID.String()))
	if calls := e.ctrl.calls(); !calls[2].At.Equal(t0.Add(time.Hour + 2*time.Second)) {
		t.Fatalf("reply delivered at %v, want at the caller's turn end", calls[2].At)
	}
}

// contract: a2a/reply. An external-entry send: the reply is recorded in the
// proxy against the send's message_id and reported to the sink (a reply
// edge to the visualizer, its text) and to the OnExternalReply hooks;
// nothing is sent to any session.
func TestReplyExternal(t *testing.T) {
	e := newQueueEnv(t, nil)
	callee := e.session("echo-b")
	var (
		mu  sync.Mutex
		got []a2a.ExternalReply
	)
	e.fwd.OnExternalReply(func(_ context.Context, r a2a.ExternalReply) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, r)
	})
	out := fakecontroller.ToolCallReply("c1", "collab_whoami", map[string]any{}, map[string]any{"session_id": callee}, "Checking. ", "Reviewed.\n")
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(time.Second, out)))
	send := sendMsg(a2a.External, callee, "review PR #101")
	e.enqueue(context.Background(), send)
	taskID := e.taskOf(send.ID.String())
	e.endTurns(1)
	e.waitFor("the external reply", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 1 })

	r := got[0]
	if r.Reply.Kind != a2a.KindReply || r.Reply.InReplyTo != send.ID || r.Reply.TaskID != taskID ||
		r.Reply.From != send.To || !r.Reply.To.IsExternal() || r.TaskState != a2ago.TaskStateCompleted {
		t.Fatalf("external reply %+v", r)
	}
	want := rawTaskParts(t, e.fake, "echo-b", taskID)
	if len(r.Reply.Parts) != len(want) {
		t.Fatalf("%d parts, the task had %d", len(r.Reply.Parts), len(want))
	}
	for i, p := range r.Reply.Parts {
		b, _ := json.Marshal(p)
		if !bytes.Equal(b, want[i]) {
			t.Fatalf("part %d:\n got %s\n had %s", i, b, want[i])
		}
	}

	replyID := r.Reply.ID.String()
	if rec, _ := e.fwd.Records().Message(send.ID.String()); rec.ReplyID != replyID || rec.TraceID != r.TraceID {
		t.Fatalf("send record ReplyID %q trace %s, want %s in trace %s", rec.ReplyID, rec.TraceID, replyID, r.TraceID)
	}
	rec, ok := e.fwd.Records().Message(replyID)
	if !ok || rec.InReplyTo != send.ID.String() || rec.SessionID != "" {
		t.Fatalf("reply record %+v", rec)
	}
	assertRecordedParts(t, rec, a2a.Envelope(r.Reply), want)
	ed, _ := e.lastEdge(replyID)
	if ed.Kind != liveview.KindReply || ed.Status != liveview.StatusDelivered || ed.DeliveredAt == nil ||
		ed.From.Session != callee || ed.To.Actor != liveview.ActorVisualizer || ed.InReplyTo != send.ID.String() || ed.TaskID != taskID {
		t.Fatalf("reply edge %+v", ed)
	}
	var text string
	for _, m := range sinkOf[liveview.Message](e.sink, "message") {
		if m.ID == replyID {
			text = m.Text
		}
	}
	if text != a2a.Envelope(r.Reply)+"\n\nChecking. Reviewed.\n" {
		t.Fatalf("reply text %q", text)
	}
	if n := len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)); n != 1 {
		t.Fatalf("%d sends, want only the original", n)
	}
	if q, _ := e.fwd.Queue(callee); len(q.Items) != 0 {
		t.Fatalf("callee queue %+v", q)
	}
	for _, sp := range e.spans.Named(a2a.SpanEnqueue) {
		if v, _ := spanrecorder.Attr(sp, a2a.AttrMessageID); v.AsString() == replyID {
			t.Fatal("an external reply is recorded, not enqueued, but it has an a2a.enqueue span")
		}
	}
}

// The task watcher: a GetTask error keeps polling (no age limit), and the
// turn ends only when the task leaves submitted/working.
func TestWatcherKeepsPolling(t *testing.T) {
	e := newQueueEnv(t, nil)
	callee := e.session("echo-b")
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(5*time.Second, fakecontroller.TextReply("ok"))))
	e.fake.OnGetTask(fakecontroller.Step{Err: a2ago.ErrInternalError}, fakecontroller.Step{HTTPStatus: 503})
	send := sendMsg(a2a.External, callee, "go")
	e.enqueue(context.Background(), send)
	e.taskOf(send.ID.String())
	for i := 0; i < 3; i++ { // 2 s: error; 4 s: 503; 6 s: completed
		e.endTurns(1)
		if i < 2 {
			e.waitFor("the next poll", func() bool { return len(e.fake.RequestsFor(fakecontroller.MethodGetTask)) >= i+1 })
			if _, running := e.fwd.Records().Turn(callee); !running {
				t.Fatalf("turn ended after GetTask failure %d", i+1)
			}
		}
	}
	e.waitFor("the turn ends", func() bool { _, running := e.fwd.Records().Turn(callee); return !running })
	if n := len(e.fake.RequestsFor(fakecontroller.MethodGetTask)); n != 3 {
		t.Fatalf("%d GetTask calls, want 3", n)
	}
	e.spans.LogEvent(t, a2a.EventTurnEnded)
}

// The forwarder's metrics: collab.a2a.deliveries counts attempts by kind and
// outcome, and collab.queue.depth is every held message, with no session
// label.
func TestForwarderMetrics(t *testing.T) {
	e := newQueueEnv(t, nil)
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var err error
	e.fwd, err = a2a.NewForwarder(ctx, a2a.Deps{Config: e.cfg.A2A, Controller: e.ctrl, Sink: e.sink, Clock: e.clk, Meter: mp.Meter("test")})
	if err != nil {
		t.Fatal(err)
	}
	caller := e.session("echo-a")
	callee := e.session("echo-b")
	e.fake.OnSendMessage(fakecontroller.Busy(), shortTask(), longTask, longTask)
	send := callerSend(caller, "echo-b", callee, "ping")
	e.enqueue(context.Background(), send)
	e.waitSends(1)
	e.clk.WaitTimers(t, 1)
	e.clk.Advance(3 * time.Second)
	e.taskOf(send.ID.String())
	held := sendMsg(a2a.External, callee, "held")
	e.enqueue(context.Background(), held)
	held2 := sendMsg(a2a.External, callee, "held too")
	e.enqueue(context.Background(), held2)
	e.endTurns(1) // the callee ends: the reply goes to the caller, the next held send goes out
	e.waitEdge(held.ID.String(), liveview.StatusDelivered)
	e.waitEdge(e.wire(4)[2].ID, liveview.StatusDelivered)
	e.waitEdge(e.wire(4)[3].ID, liveview.StatusDelivered)

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	var depth int64 = -1
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch m.Name {
			case a2a.MetricDeliveries:
				for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
					kind, _ := dp.Attributes.Value(a2a.AttrMessageKind)
					outcome, _ := dp.Attributes.Value(a2a.AttrOutcome)
					counts[kind.AsString()+"/"+outcome.AsString()] += dp.Value
				}
			case a2a.MetricQueueDepth:
				dps := m.Data.(metricdata.Gauge[int64]).DataPoints
				if len(dps) != 1 || dps[0].Attributes.Len() != 0 {
					t.Fatalf("%s data points %+v, want one with no labels", m.Name, dps)
				}
				depth = dps[0].Value
			}
		}
	}
	// The first send: busy, then accepted; its reply and the first held
	// send: accepted.
	if len(counts) != 3 || counts["send/busy"] != 1 || counts["send/accepted"] != 2 || counts["reply/accepted"] != 1 {
		t.Fatalf("deliveries %v", counts)
	}
	if depth != 1 {
		t.Fatalf("%s = %d, want 1 (held2 waits)", a2a.MetricQueueDepth, depth)
	}
}

// contract: telemetry/automatic-reply. When the callee's task completes,
// a2a.watch (a child of the send's a2a.deliver) ends with collab.turn.ended
// in it, and the reply's a2a.enqueue is a2a.watch's child, with
// collab.message_kind reply and collab.in_reply_to set, in the same trace as
// the original send. The reply's a2a.deliver is a child of its a2a.enqueue.
func TestTelemetryAutomaticReply(t *testing.T) {
	e := newQueueEnv(t, nil)
	caller := e.session("echo-a")
	callee := e.session("echo-b")
	e.fake.OnSendMessage(shortTask(), longTask)
	ctx, parent := e.spans.TracerProvider.Tracer("test").Start(context.Background(), "mcp.tool/a2a_send")
	send := callerSend(caller, "echo-b", callee, "ping")
	e.enqueue(ctx, send)
	parent.End()
	taskID := e.taskOf(send.ID.String())
	e.endTurns(1)
	replyID := e.wire(2)[1].ID
	e.taskOf(replyID)

	id := send.ID.String()
	root := e.spans.Span(t, "mcp.tool/a2a_send")
	deliver := spanFor(t, e.spans, a2a.SpanDeliver, id)
	watch := spanFor(t, e.spans, a2a.SpanWatch, id)
	replyEnq := spanFor(t, e.spans, a2a.SpanEnqueue, replyID)
	replyDeliver := spanFor(t, e.spans, a2a.SpanDeliver, replyID)
	spanrecorder.AssertParent(t, watch, deliver)
	spanrecorder.AssertParent(t, replyEnq, watch)
	spanrecorder.AssertParent(t, replyDeliver, replyEnq)
	spanrecorder.AssertSameTrace(t, root, deliver, watch, replyEnq, replyDeliver)
	spanrecorder.AssertAttr(t, watch, a2a.AttrTaskID, taskID)
	spanrecorder.AssertAttr(t, watch, a2a.AttrTaskState, string(a2ago.TaskStateCompleted))
	spanrecorder.AssertAttr(t, replyEnq, a2a.AttrMessageKind, "reply")
	spanrecorder.AssertAttr(t, replyEnq, a2a.AttrInReplyTo, id)
	spanrecorder.AssertAttr(t, replyEnq, a2a.AttrSessionID, callee)
	spanrecorder.AssertAttr(t, replyEnq, a2a.AttrTargetSessionID, caller)
	spanrecorder.AssertAttr(t, replyEnq, a2a.AttrRootID, caller)
	spanrecorder.AssertAttr(t, replyEnq, a2a.AttrDepth, 1)
	if replyEnq.StartTime().After(watch.EndTime()) {
		t.Fatal("the reply's a2a.enqueue starts after a2a.watch ended")
	}

	var ended []string
	for _, rec := range e.spans.LogEvents(a2a.EventTurnEnded) {
		v, _ := spanrecorder.LogAttr(rec, a2a.AttrMessageID)
		ended = append(ended, v.AsString())
		if v.AsString() == id {
			spanrecorder.AssertLogInSpan(t, rec, watch)
			spanrecorder.AssertLogAttr(t, rec, a2a.AttrTaskState, string(a2ago.TaskStateCompleted))
		}
	}
	if len(ended) != 1 || ended[0] != id {
		t.Fatalf("collab.turn.ended for %v, want only the send's turn", ended)
	}
}
