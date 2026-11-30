//go:build contract

package a2a_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	a2ago "github.com/a2aproject/a2a-go/v2/a2a"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

// contract: a2a/external-entry-sessionless. A request without contextId
// creates one session as the owner, then sends to it once with the owner
// bearer, A2A-Version and traceparent, and returns the session ID and task ID.
func TestExternalEntrySessionless(t *testing.T) {
	e := newEnv(t, nil)
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(200*time.Millisecond, fakecontroller.TextReply("hello back"))))

	reply := e.send("echo-a", "hello", "")

	// The response: an A2A Message (role agent), never a Task.
	if reply.Role != a2ago.MessageRoleAgent || reply.ContextID == "" || string(reply.TaskID) == "" ||
		len(reply.Parts) != 1 || reply.Parts[0].Text() != a2a.AcceptedText {
		t.Fatalf("reply = %+v", reply)
	}
	messageID, _ := reply.Metadata[a2a.MetaMessageID].(string)
	if len(messageID) != 36 || reply.Metadata[a2a.MetaQueued] != false || reply.Metadata[a2a.MetaQueuePosition] != float64(0) {
		t.Fatalf("metadata = %v", reply.Metadata)
	}

	// Calls: exactly one CreateSession, then one SendMessage.
	var methods []string
	for _, r := range e.fake.Requests() {
		methods = append(methods, r.Method)
	}
	if len(methods) != 2 || methods[0] != fakecontroller.MethodCreateSession || methods[1] != fakecontroller.MethodSendMessage {
		t.Fatalf("controller calls = %v, want CreateSession then SendMessage", methods)
	}
	create := e.fake.RequestsFor(fakecontroller.MethodCreateSession)[0]
	if create.Principal != e.fake.OwnerPrincipalID() || len(create.Authorization) != 1 {
		t.Fatalf("CreateSession not made as the owner: %+v", create)
	}
	creq := create.Body.(*apiv1.CreateSessionRequest)
	wantName := "echo-a-" + messageID[:8]
	if creq.GetRequestId() != messageID || creq.GetName() != wantName ||
		creq.GetAgent().GetNamespace() != ns || creq.GetAgent().GetName() != "echo-a" {
		t.Fatalf("CreateSession = %v, want request_id %s, name %s", creq, messageID, wantName)
	}
	if s := e.fake.Session(reply.ContextID); s == nil || s.GetName() != wantName || s.GetCreator() != e.fake.OwnerPrincipalID() {
		t.Fatalf("created session = %v", s)
	}

	send := e.fake.RequestsFor(fakecontroller.MethodSendMessage)[0]
	e.assertOwnerA2A(send)
	root := e.spans.Span(t, "POST /agents/kagent/echo-a")
	if len(send.Traceparent) != 1 || send.Traceparent[0][3:35] != root.SpanContext().TraceID().String() {
		t.Fatalf("SendMessage traceparent = %q, want one in the root's trace", send.Traceparent)
	}
	msg, conf := sentMessage(t, send)
	if conf["returnImmediately"] != true || msg.ID != messageID || msg.ContextID != reply.ContextID ||
		msg.Role != a2ago.MessageRoleUser || len(msg.Parts) != 1 || msg.Parts[0].Text() != "hello" {
		t.Fatalf("sent message = %+v, configuration %v", msg, conf)
	}

	// collab.session.created, in the root span.
	rec := e.spans.LogEvent(t, a2a.EventSessionCreated)
	spanrecorder.AssertLogAttr(t, rec, a2a.AttrSessionID, reply.ContextID)
	spanrecorder.AssertLogAttr(t, rec, a2a.AttrAgent, "kagent/echo-a")
	spanrecorder.AssertLogAttr(t, rec, a2a.AttrCreatedBy, liveview.CreatedByVisualizer)
	spanrecorder.AssertLogAttr(t, rec, a2a.AttrSessionName, wantName)
	spanrecorder.AssertLogAttr(t, rec, a2a.AttrDepth, 0)
	spanrecorder.AssertLogInSpan(t, rec, root)

	// Root SERVER span with no parent; its trace goes to recent traces.
	if root.SpanKind() != trace.SpanKindServer {
		t.Fatalf("root kind = %v", root.SpanKind())
	}
	spanrecorder.AssertRoot(t, root)
	spanrecorder.AssertAttr(t, root, a2a.AttrMessageID, messageID)
	spanrecorder.AssertAttr(t, root, a2a.AttrTargetSessionID, reply.ContextID)
	traceID := root.SpanContext().TraceID().String()
	traces := sinkOf[liveview.RecentTrace](e.sink, "trace")
	if len(traces) != 1 || traces[0].TraceID != traceID || traces[0].Root != "POST /agents/kagent/echo-a" || traces[0].Error {
		t.Fatalf("recent traces = %+v", traces)
	}

	// Live view: session, then the message before its edge, edge queued then
	// delivered from the visualizer, turn start; then the watcher's turn end.
	end := e.waitTurnEnd(string(reply.TaskID))
	if end.State != string(a2ago.TaskStateCompleted) || end.MessageID != messageID || end.Session != reply.ContextID || end.TraceID != traceID {
		t.Fatalf("turn end = %+v", end)
	}
	want := []string{"trace", "session", "message", "edge", "edge", "session", "turn", "turn", "session"}
	if got := e.sink.kinds(); !equalStrings(got, want) {
		t.Fatalf("sink calls = %v, want %v", got, want)
	}
	sessions := sinkOf[liveview.Session](e.sink, "session")
	if s := sessions[0]; s.ID != reply.ContextID || s.Agent != "kagent/echo-a" || s.Name != wantName ||
		s.CreatedBy != liveview.CreatedByVisualizer || s.State != liveview.StateStarting || s.RootID != reply.ContextID || s.LastTraceID != traceID {
		t.Fatalf("session created = %+v", s)
	}
	if sessions[1].State != liveview.StateWorking || sessions[2].State != liveview.StateIdle || sessions[2].Name != wantName {
		t.Fatalf("session states = %s, %s", sessions[1].State, sessions[2].State)
	}
	m := sinkOf[liveview.Message](e.sink, "message")[0]
	if m.ID != messageID || m.Text != "hello" || m.TraceID != traceID {
		t.Fatalf("message = %+v", m)
	}
	edges := sinkOf[liveview.Edge](e.sink, "edge")
	for i, wantStatus := range []string{liveview.StatusQueued, liveview.StatusDelivered} {
		ed := edges[i]
		if ed.ID != messageID || ed.Kind != liveview.KindSend || ed.From.Actor != liveview.ActorVisualizer || ed.From.Session != "" ||
			ed.To.Session != reply.ContextID || ed.To.Agent != "kagent/echo-a" || ed.Status != wantStatus || ed.Preview != "hello" || ed.TraceID != traceID {
			t.Fatalf("edge %d = %+v", i, ed)
		}
	}
	if edges[1].Attempts != 1 || edges[1].DeliveredAt == nil {
		t.Fatalf("delivered edge = %+v", edges[1])
	}
	start := sinkOf[liveview.Turn](e.sink, "turn")[0]
	if start.TaskID != string(reply.TaskID) || start.End != nil || start.State != string(a2ago.TaskStateSubmitted) {
		t.Fatalf("turn start = %+v", start)
	}
}

// contract: a2a/external-entry-session. A request with contextId checks the
// session belongs to the Agent through the owner lookup, then sends with no
// CreateSession. Another Agent's session and an unknown one are not_found
// (-32001), with no send.
func TestExternalEntrySessionBearing(t *testing.T) {
	e := newEnv(t, nil)
	own := e.fake.AddSession(ns, "echo-a", "earlier", "")
	other := e.fake.AddSession(ns, "echo-b", "b's", "")
	e.fake.OnListSessions(fakecontroller.Step{}, fakecontroller.Step{}, fakecontroller.Step{}) // own, other's, unknown
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(100*time.Millisecond, fakecontroller.TextReply("ok"))))

	reply := e.send("echo-a", "again", own.GetId())
	if reply.ContextID != own.GetId() {
		t.Fatalf("contextId = %s, want %s", reply.ContextID, own.GetId())
	}
	if n := len(e.fake.RequestsFor(fakecontroller.MethodCreateSession)); n != 0 {
		t.Fatalf("%d CreateSession calls, want 0", n)
	}
	lists := e.fake.RequestsFor(fakecontroller.MethodListSessions)
	if len(lists) == 0 || lists[0].Principal != e.fake.OwnerPrincipalID() {
		t.Fatalf("ownership not checked as the owner: %+v", lists)
	}
	if lr := lists[0].Body.(*apiv1.ListSessionsRequest); !lr.GetAllCreators() || lr.GetAgent().GetName() != "echo-a" {
		t.Fatalf("lookup = %v", lr)
	}
	sends := e.fake.RequestsFor(fakecontroller.MethodSendMessage)
	if len(sends) != 1 {
		t.Fatalf("%d sends", len(sends))
	}
	e.assertOwnerA2A(sends[0])
	if msg, _ := sentMessage(t, sends[0]); msg.ContextID != own.GetId() {
		t.Fatalf("sent contextId %s", msg.ContextID)
	}
	// The session was first seen here: one session event names it.
	if s := sinkOf[liveview.Session](e.sink, "session")[0]; s.ID != own.GetId() || s.Name != "earlier" {
		t.Fatalf("session = %+v", s)
	}
	e.waitTurnEnd(string(reply.TaskID))

	for _, id := range []string{other.GetId(), "0197a000-0000-7000-8000-000000000000"} {
		code, _, data := e.rpcErr("echo-a", sendBody(t, "x", id))
		if code != -32001 || collabCode(t, data) != "not_found" {
			t.Fatalf("contextId %s: error %d %s, want -32001 not_found", id, code, data)
		}
	}
	if n := len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)); n != 1 {
		t.Fatalf("%d sends after the refused requests, want still 1", n)
	}
}

// contract: a2a/external-entry-busy. Phase 0 has no queue: the controller's
// busy error goes back to the caller unchanged, with no retry, and the edge
// is failed.
func TestExternalEntryBusy(t *testing.T) {
	e := newEnv(t, nil)
	s := e.fake.AddSession(ns, "echo-a", "busy one", "")
	e.fake.OnListSessions(fakecontroller.Step{})
	e.fake.OnSendMessage(fakecontroller.Busy())

	resp := e.post("echo-a", sendBody(t, "are you there", s.GetId()), nil)
	if resp.Error == nil || resp.Error.Code != -32004 || resp.Error.Message != "resource conflict" {
		t.Fatalf("response = %+v, want the busy error", resp.Error)
	}
	if bytes.Contains(resp.Error.Data, []byte("collab_code")) {
		t.Fatalf("busy error data was changed: %s", resp.Error.Data)
	}
	if string(resp.ID) != `"req-1"` {
		t.Fatalf("id = %s", resp.ID)
	}
	// The same error a direct call gets.
	if n := len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)); n != 1 {
		t.Fatalf("%d sends, want 1 (no retry)", n)
	}
	edges := sinkOf[liveview.Edge](e.sink, "edge")
	if len(edges) != 2 || edges[1].Status != liveview.StatusFailed || edges[1].Attempts != 1 {
		t.Fatalf("edges = %+v", edges)
	}
	deliver := e.spans.Span(t, a2a.SpanDeliver)
	ev := spanrecorder.AssertEvent(t, deliver, a2a.EventAttempt)
	if !hasAttr(ev.Attributes, a2a.AttrOutcome, a2a.OutcomeBusy) {
		t.Fatalf("attempt event = %v", ev.Attributes)
	}
	if len(e.spans.LogEvents(a2a.EventMessageFailed)) != 0 {
		t.Fatal("busy is not a failed message")
	}
	if tr := sinkOf[liveview.RecentTrace](e.sink, "trace"); len(tr) != 2 || !tr[1].Error {
		t.Fatalf("traces = %+v, want the root marked failed", tr)
	}
	if turns := sinkOf[liveview.Turn](e.sink, "turn"); len(turns) != 0 {
		t.Fatalf("turns = %+v", turns)
	}
}

// contract: a2a/external-entry-create-timeout. CreateSession slower than
// a2a.createTimeout (20 s by default) is unavailable, and nothing is sent.
func TestExternalEntryCreateTimeout(t *testing.T) {
	e := newEnv(t, nil)
	if e.cfg.A2A.CreateTimeout != 20*time.Second {
		t.Fatalf("a2a.createTimeout default = %v, want 20s", e.cfg.A2A.CreateTimeout)
	}
	e.fake.OnCreateSession(fakecontroller.Step{Delay: 25 * time.Second})

	start := time.Now()
	code, _, data := e.rpcErr("echo-a", sendBody(t, "slow", ""))
	took := time.Since(start)
	if code != -32603 || collabCode(t, data) != "unavailable" {
		t.Fatalf("error %d %s, want -32603 unavailable", code, data)
	}
	if took < 20*time.Second || took > 23*time.Second {
		t.Fatalf("answered after %v, want about 20s", took)
	}
	if n := len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)); n != 0 {
		t.Fatalf("%d sends, want 0", n)
	}
	if len(sinkOf[liveview.Session](e.sink, "session")) != 0 || len(sinkOf[liveview.Edge](e.sink, "edge")) != 0 {
		t.Fatalf("sink got %v", e.sink.kinds())
	}
	root := e.spans.Span(t, "POST /agents/kagent/echo-a")
	spanrecorder.AssertAttr(t, root, a2a.AttrErrorCode, "unavailable")
}

// contract: a2a/external-entry-errors. Unknown Agent, other methods, bad
// bodies.
func TestExternalEntryErrors(t *testing.T) {
	e := newEnv(t, nil)
	cases := []struct {
		name, agent, body string
		code              int
		collab            string
	}{
		{"unknown agent", "nobody", sendBody(t, "hi", ""), -32001, "not_found"},
		{"streaming", "echo-a", `{"jsonrpc":"2.0","id":1,"method":"SendStreamingMessage","params":{}}`, -32004, "invalid_argument"},
		{"get task", "echo-a", `{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"t"}}`, -32004, "invalid_argument"},
		{"no parts", "echo-a", `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m","role":"ROLE_USER","parts":[]}}}`, -32602, "invalid_argument"},
		{"not json", "echo-a", `{`, -32700, "invalid_argument"},
	}
	for _, c := range cases {
		code, _, data := e.rpcErr(c.agent, c.body)
		if code != c.code || collabCode(t, data) != c.collab {
			t.Errorf("%s: %d %s, want %d %s", c.name, code, data, c.code, c.collab)
		}
	}
	if n := len(e.fake.Requests()); n != 0 {
		t.Fatalf("%d controller calls, want 0", n)
	}
}

// contract: a2a/external-entry-watch. The watcher polls GetTask as the owner
// until the task leaves submitted/working, on every terminal state and on
// input-required, then emits collab.turn.ended and ends a2a.watch.
func TestExternalEntryWatcherEnds(t *testing.T) {
	steps := func(end a2ago.TaskState) fakecontroller.TaskScript {
		return fakecontroller.TaskScript{States: []fakecontroller.TaskStateAt{
			{State: a2ago.TaskStateSubmitted},
			{State: a2ago.TaskStateWorking, After: 100 * time.Millisecond},
			{State: end, After: 250 * time.Millisecond},
		}, Final: fakecontroller.StatusMessageReply("the end")}
	}
	cases := []struct {
		state   a2ago.TaskState
		session string
	}{
		{a2ago.TaskStateCompleted, liveview.StateIdle},
		{a2ago.TaskStateInputRequired, liveview.StateIdle},
		{a2ago.TaskStateFailed, liveview.StateFailed},
		{a2ago.TaskStateCanceled, liveview.StateFailed},
		{a2ago.TaskStateRejected, liveview.StateFailed},
	}
	for _, c := range cases {
		t.Run(string(c.state), func(t *testing.T) {
			e := newEnv(t, nil)
			e.fake.OnCreateSession(fakecontroller.Step{})
			e.fake.OnSendMessage(fakecontroller.Accept(steps(c.state)))
			reply := e.send("echo-a", "go", "")
			end := e.waitTurnEnd(string(reply.TaskID))
			if end.State != string(c.state) {
				t.Fatalf("turn end state %s, want %s", end.State, c.state)
			}
			sessions := sinkOf[liveview.Session](e.sink, "session")
			if last := sessions[len(sessions)-1]; last.State != c.session {
				t.Fatalf("session state %s, want %s", last.State, c.session)
			}
			gets := e.fake.RequestsFor(fakecontroller.MethodGetTask)
			if len(gets) < 2 {
				t.Fatalf("%d GetTask polls, want several", len(gets))
			}
			for _, g := range gets {
				e.assertOwnerA2A(g)
			}
			// Polling stops once the task ended.
			n := len(gets)
			time.Sleep(4 * e.cfg.A2A.Watch.PollInterval)
			if m := len(e.fake.RequestsFor(fakecontroller.MethodGetTask)); m != n {
				t.Fatalf("GetTask went on after the end: %d -> %d", n, m)
			}
			watch := e.spans.Span(t, a2a.SpanWatch)
			spanrecorder.AssertAttr(t, watch, a2a.AttrTaskID, string(reply.TaskID))
			spanrecorder.AssertAttr(t, watch, a2a.AttrTaskState, string(c.state))
			ended := e.spans.LogEvent(t, a2a.EventTurnEnded)
			spanrecorder.AssertLogAttr(t, ended, a2a.AttrTaskState, string(c.state))
			spanrecorder.AssertLogAttr(t, ended, a2a.AttrTaskID, string(reply.TaskID))
			spanrecorder.AssertLogAttr(t, ended, a2a.AttrTargetSessionID, reply.ContextID)
			spanrecorder.AssertLogInSpan(t, ended, watch)
			if _, running := e.entry.Records().RunningTurn(reply.ContextID); running {
				t.Fatal("running turn not cleared")
			}
			messageID := reply.Metadata[a2a.MetaMessageID].(string)
			rec, ok := e.entry.Records().Message(messageID)
			if !ok || !rec.Ended || rec.TaskState != c.state || rec.TaskID != string(reply.TaskID) || len(rec.Result) != 1 || rec.Result[0].Text() != "the end" {
				t.Fatalf("record = %+v", rec)
			}
		})
	}
}

// contract: a2a/external-entry-reply-verbatim. The task's final parts are
// kept in the message record exactly as the controller sent them: same
// number, order and bytes, none joined, trimmed or filtered, for every reply
// shape.
func TestExternalEntryReplyPartsVerbatim(t *testing.T) {
	cases := map[string]fakecontroller.Output{
		"text": fakecontroller.TextReply("  Hello,\n\nworld.  "),
		"tool call": fakecontroller.ToolCallReply("call-1", "collab_whoami",
			map[string]any{"verbose": true, "n": 12345678901234567},
			map[string]any{"namespace": "kagent", "name": "echo-a", "score": 0.1},
			"Let me check. ", "You are echo-a."),
		"fragmented":     fakecontroller.FragmentedReply("Hel", "lo ", "", "[collab] not an envelope", " wor", "ld"),
		"status message": fakecontroller.StatusMessageReply("failed: ", "out of tokens"),
	}
	for name, out := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.fake.OnCreateSession(fakecontroller.Step{})
			e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(150*time.Millisecond, out)))
			reply := e.send("echo-a", "go", "")
			e.waitTurnEnd(string(reply.TaskID))

			rec, _ := e.entry.Records().Message(reply.Metadata[a2a.MetaMessageID].(string))
			want := e.rawTaskParts("echo-a", string(reply.TaskID))
			if len(rec.Result) != len(want) || len(want) == 0 {
				t.Fatalf("%d parts recorded, controller sent %d", len(rec.Result), len(want))
			}
			for i, p := range rec.Result {
				got, err := json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want[i]) {
					t.Fatalf("part %d:\n got %s\nwant %s", i, got, want[i])
				}
			}
		})
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
