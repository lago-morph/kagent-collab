//go:build contract

package a2a_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	a2ago "github.com/a2aproject/a2a-go/v2/a2a"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/telemetry"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

// assertAcceptedForm checks the entry's response Message: role agent,
// contextId the session, one text part (accepted or queued), the metadata
// collab.message_id, collab.queued and collab.queue_position, and no taskId.
func assertAcceptedForm(t *testing.T, resp *a2ago.Message, session string, position int) {
	t.Helper()
	text := a2a.AcceptedText
	if position > 0 {
		text = a2a.QueuedText
	}
	if resp.Role != a2ago.MessageRoleAgent || resp.ContextID != session || string(resp.TaskID) != "" ||
		len(resp.Parts) != 1 || resp.Parts[0].Text() != text {
		t.Fatalf("response = %+v, want role agent, contextId %s, one part %q, no taskId", resp, session, text)
	}
	messageIDOf(t, resp)
	if resp.Metadata[a2a.MetaQueued] != (position > 0) || resp.Metadata[a2a.MetaQueuePosition] != float64(position) {
		t.Fatalf("metadata = %v, want queued %v position %d", resp.Metadata, position > 0, position)
	}
}

// contract: a2a/external-entry-sessionless and a2a/external (no contextId).
// A request without contextId creates one session as the owner, records its
// provenance (root, depth 0, role external), then enqueues: one SendMessage
// with the owner bearer, A2A-Version and traceparent, whose one text part is
// the caller envelope (agent=external session=-), a blank line and the
// request text. The response is the accepted Message.
func TestExternalEntrySessionless(t *testing.T) {
	e := newEnv(t, nil)
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(200*time.Millisecond, fakecontroller.TextReply("hello back"))))

	resp := e.send("echo-a", "hello", "")
	session := resp.ContextID
	if session == "" {
		t.Fatalf("response has no contextId: %+v", resp)
	}
	assertAcceptedForm(t, resp, session, 0)
	messageID := messageIDOf(t, resp)

	end := e.waitTurnEnd(resp)

	// Calls: exactly one CreateSession, then one SendMessage, then the
	// watcher's GetTask polls.
	var methods []string
	for _, r := range e.fake.Requests() {
		if r.Method != fakecontroller.MethodGetTask {
			methods = append(methods, r.Method)
		}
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
	if s := e.fake.Session(session); s == nil || s.GetName() != wantName || s.GetCreator() != e.fake.OwnerPrincipalID() {
		t.Fatalf("created session = %v", s)
	}

	// Provenance: a root at depth 0, role external.
	rec, ok := e.entry.Records().Session(session)
	if !ok || rec.Root != session || rec.Depth != 0 || rec.Parent != "" || rec.Role != a2a.RoleExternal || !rec.CreatedByProxy || rec.Name != wantName {
		t.Fatalf("provenance = %+v", rec)
	}

	send := e.fake.RequestsFor(fakecontroller.MethodSendMessage)[0]
	e.assertOwnerA2A(send)
	root := e.spans.Span(t, "POST /agents/kagent/echo-a")
	if len(send.Traceparent) != 1 || send.Traceparent[0][3:35] != root.SpanContext().TraceID().String() {
		t.Fatalf("SendMessage traceparent = %q, want one in the root's trace", send.Traceparent)
	}
	msg, conf := sentMessage(t, send)
	envelope := "[collab] from agent=external session=- kind=send message=" + messageID
	if conf["returnImmediately"] != true || msg.ID != messageID || msg.ContextID != session ||
		msg.Role != a2ago.MessageRoleUser || len(msg.Parts) != 1 || msg.Parts[0].Text() != envelope+"\n\nhello" {
		t.Fatalf("sent message = %+v, configuration %v", msg, conf)
	}
	if msg.Metadata[a2a.MetaAgent] != "external" || msg.Metadata[a2a.MetaSessionID] != "-" ||
		msg.Metadata[a2a.MetaMessageKind] != "send" || msg.Metadata[a2a.MetaMessageID] != messageID {
		t.Fatalf("sent metadata = %v", msg.Metadata)
	}

	// collab.session.created, in the root span.
	logRec := e.spans.LogEvent(t, a2a.EventSessionCreated)
	spanrecorder.AssertLogAttr(t, logRec, a2a.AttrSessionID, session)
	spanrecorder.AssertLogAttr(t, logRec, a2a.AttrAgent, "kagent/echo-a")
	spanrecorder.AssertLogAttr(t, logRec, a2a.AttrCreatedBy, liveview.CreatedByVisualizer)
	spanrecorder.AssertLogAttr(t, logRec, a2a.AttrSessionName, wantName)
	spanrecorder.AssertLogAttr(t, logRec, a2a.AttrDepth, 0)
	spanrecorder.AssertLogInSpan(t, logRec, root)

	// Root SERVER span with no parent; a2a.enqueue is its child; its trace
	// goes to recent traces.
	if root.SpanKind() != trace.SpanKindServer {
		t.Fatalf("root kind = %v", root.SpanKind())
	}
	spanrecorder.AssertRoot(t, root)
	spanrecorder.AssertParent(t, e.spans.Span(t, a2a.SpanEnqueue), root)
	spanrecorder.AssertAttr(t, root, a2a.AttrMessageID, messageID)
	spanrecorder.AssertAttr(t, root, a2a.AttrTargetSessionID, session)
	traceID := root.SpanContext().TraceID().String()
	traces := sinkOf[liveview.RecentTrace](e.sink, "trace")
	if len(traces) != 1 || traces[0].TraceID != traceID || traces[0].Root != "POST /agents/kagent/echo-a" || traces[0].Error {
		t.Fatalf("recent traces = %+v", traces)
	}

	if end.State != string(a2ago.TaskStateCompleted) || end.Session != session || end.TraceID != traceID {
		t.Fatalf("turn end = %+v", end)
	}
	// Live view: the session (starting), the message before its edge, the
	// edge queued then delivered from the visualizer, the turn's start and
	// end, the session idle at the end.
	sessions := sinkOf[liveview.Session](e.sink, "session")
	if s := sessions[0]; s.ID != session || s.Agent != "kagent/echo-a" || s.Name != wantName ||
		s.CreatedBy != liveview.CreatedByVisualizer || s.State != liveview.StateStarting || s.RootID != session || s.LastTraceID != traceID {
		t.Fatalf("session created = %+v", s)
	}
	if last := sessions[len(sessions)-1]; last.State != liveview.StateIdle || last.QueueDepth != 0 || last.Name != wantName {
		t.Fatalf("last session = %+v", last)
	}
	m := sinkOf[liveview.Message](e.sink, "message")[0]
	if m.ID != messageID || m.Text != envelope+"\n\nhello" || m.TraceID != traceID {
		t.Fatalf("message = %+v", m)
	}
	edges := sinkOf[liveview.Edge](e.sink, "edge")
	for i, wantStatus := range []string{liveview.StatusQueued, liveview.StatusDelivered} {
		ed := edges[i]
		if ed.ID != messageID || ed.Kind != liveview.KindSend || ed.From.Actor != liveview.ActorVisualizer || ed.From.Session != "" ||
			ed.To.Session != session || ed.To.Agent != "kagent/echo-a" || ed.Status != wantStatus || ed.Preview != "hello" || ed.TraceID != traceID {
			t.Fatalf("edge %d = %+v", i, ed)
		}
	}
	if edges[1].Attempts != 1 || edges[1].DeliveredAt == nil {
		t.Fatalf("delivered edge = %+v", edges[1])
	}
	start := sinkOf[liveview.Turn](e.sink, "turn")[0]
	if start.MessageID != messageID || start.TaskID != end.TaskID || start.End != nil || start.State != string(a2ago.TaskStateSubmitted) {
		t.Fatalf("turn start = %+v", start)
	}
}

// contract: a2a/external-entry-session and a2a/external (another Agent's
// contextId). A request with contextId checks the session belongs to the
// Agent through the owner lookup, then enqueues with no CreateSession.
// Another Agent's session and an unknown one are not_found (-32001), with no
// send.
func TestExternalEntrySessionBearing(t *testing.T) {
	e := newEnv(t, nil)
	own := e.fake.AddSession(ns, "echo-a", "earlier", "")
	other := e.fake.AddSession(ns, "echo-b", "b's", "")
	e.fake.OnListSessions(fakecontroller.Step{}, fakecontroller.Step{}, fakecontroller.Step{}) // own, other's, unknown
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(100*time.Millisecond, fakecontroller.TextReply("ok"))))

	resp := e.send("echo-a", "again", own.GetId())
	assertAcceptedForm(t, resp, own.GetId(), 0)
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
	e.waitTurnEnd(resp)
	sends := e.fake.RequestsFor(fakecontroller.MethodSendMessage)
	if len(sends) != 1 {
		t.Fatalf("%d sends", len(sends))
	}
	e.assertOwnerA2A(sends[0])
	if msg, _ := sentMessage(t, sends[0]); msg.ContextID != own.GetId() {
		t.Fatalf("sent contextId %s", msg.ContextID)
	}
	// The session was first seen here: one session event names it, a root.
	if s := sinkOf[liveview.Session](e.sink, "session")[0]; s.ID != own.GetId() || s.Name != "earlier" || s.RootID != own.GetId() {
		t.Fatalf("session = %+v", s)
	}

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

// contract: a2a/external (contextId behind a busy session). While the
// session runs a turn the proxy started, requests with its contextId are
// queued: the response says "queued", collab.queued true and positions 1,
// 2. When the turn ends, they are delivered in order, one at a time.
func TestExternalEntryQueuedBehindBusySession(t *testing.T) {
	e := newEnv(t, nil)
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnSendMessage(
		fakecontroller.Accept(fakecontroller.Completes(time.Second, fakecontroller.TextReply("one"))),
		fakecontroller.Accept(fakecontroller.Completes(200*time.Millisecond, fakecontroller.TextReply("two"))),
		fakecontroller.Accept(fakecontroller.Completes(200*time.Millisecond, fakecontroller.TextReply("three"))),
	)
	first := e.send("echo-a", "first", "")
	session := first.ContextID
	// Wait until the first delivery is accepted: the session is busy.
	deadline := time.Now().Add(5 * time.Second)
	for len(sinkOf[liveview.Turn](e.sink, "turn")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the first delivery was never accepted")
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.fake.OnListSessions(fakecontroller.Step{}) // the second lookup is cached or unscripted
	second := e.send("echo-a", "second", session)
	third := e.send("echo-a", "third", session)
	assertAcceptedForm(t, second, session, 1)
	assertAcceptedForm(t, third, session, 2)
	if n := len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)); n != 1 {
		t.Fatalf("%d sends while the session is busy, want 1", n)
	}

	e.waitTurnEnd(third)
	var order []string
	for _, r := range e.fake.RequestsFor(fakecontroller.MethodSendMessage) {
		msg, _ := sentMessage(t, r)
		order = append(order, msg.ID)
	}
	want := []string{messageIDOf(t, first), messageIDOf(t, second), messageIDOf(t, third)}
	if !slices.Equal(order, want) {
		t.Fatalf("delivery order %v, want %v", order, want)
	}
	// Each message earned its own recorded reply.
	for _, r := range []*a2ago.Message{first, second, third} {
		waitReplyID(t, e, messageIDOf(t, r))
	}
}

// contract: a2a/external (a turn the proxy did not start). kagent refuses
// the delivery as busy (a kagent UI chat holds the session): the caller
// still gets the accepted response at once, with no error, and the queue
// retries until kagent accepts, with the same message ID.
func TestExternalEntryKagentBusyRetried(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.A2A.Queue.RetryInterval = 100 * time.Millisecond })
	s := e.fake.AddSession(ns, "echo-a", "busy one", "")
	e.fake.OnListSessions(fakecontroller.Step{})
	e.fake.OnSendMessage(fakecontroller.Busy(), fakecontroller.Busy(),
		fakecontroller.Accept(fakecontroller.Completes(100*time.Millisecond, fakecontroller.TextReply("now free"))))

	resp := e.send("echo-a", "are you there", s.GetId())
	assertAcceptedForm(t, resp, s.GetId(), 0)
	e.waitTurnEnd(resp)

	sends := e.fake.RequestsFor(fakecontroller.MethodSendMessage)
	if len(sends) != 3 {
		t.Fatalf("%d sends, want 3 (busy, busy, accepted)", len(sends))
	}
	for _, r := range sends {
		if msg, _ := sentMessage(t, r); msg.ID != messageIDOf(t, resp) {
			t.Fatalf("attempt with message ID %s, want %s every time", msg.ID, messageIDOf(t, resp))
		}
	}
	edges := sinkOf[liveview.Edge](e.sink, "edge")
	var delivered *liveview.Edge
	for i := range edges {
		if edges[i].ID == messageIDOf(t, resp) && edges[i].Status == liveview.StatusDelivered {
			delivered = &edges[i]
		}
	}
	if delivered == nil || delivered.Attempts != 3 {
		t.Fatalf("delivered edge = %+v", delivered)
	}
	if tr := sinkOf[liveview.RecentTrace](e.sink, "trace"); len(tr) != 1 || tr[0].Error {
		t.Fatalf("traces = %+v, want one, not failed", tr)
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
	if tr := sinkOf[liveview.RecentTrace](e.sink, "trace"); len(tr) != 2 || !tr[1].Error {
		t.Fatalf("traces = %+v, want the root marked failed", tr)
	}
}

// contract: a2a/external-entry-errors and a2a/external (a streaming
// method). Unknown Agent, other methods, bad bodies: every error is HTTP 200
// with data.collab_code, and nothing reaches the controller.
func TestExternalEntryErrors(t *testing.T) {
	e := newEnv(t, nil)
	const useController = "use the controller at /agents on kagent-controller:8083"
	cases := []struct {
		name, agent, body string
		code              int
		collab, message   string
	}{
		{"unknown agent", "nobody", sendBody(t, "hi", ""), -32001, "not_found", ""},
		{"streaming", "echo-a", `{"jsonrpc":"2.0","id":1,"method":"SendStreamingMessage","params":{}}`, -32004, "invalid_argument", useController},
		{"get task", "echo-a", `{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"t"}}`, -32004, "invalid_argument", useController},
		{"no parts", "echo-a", `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m","role":"ROLE_USER","parts":[]}}}`, -32602, "invalid_argument", ""},
		{"not json", "echo-a", `{`, -32700, "invalid_argument", ""},
	}
	for _, c := range cases {
		code, msg, data := e.rpcErr(c.agent, c.body)
		if code != c.code || collabCode(t, data) != c.collab || !strings.Contains(msg, c.message) {
			t.Errorf("%s: %d %q %s, want %d %s %q", c.name, code, msg, data, c.code, c.collab, c.message)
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
			resp := e.send("echo-a", "go", "")
			end := e.waitTurnEnd(resp)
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
			spanrecorder.AssertAttr(t, watch, a2a.AttrTaskID, end.TaskID)
			spanrecorder.AssertAttr(t, watch, a2a.AttrTaskState, string(c.state))
			ended := e.spans.LogEvent(t, a2a.EventTurnEnded)
			spanrecorder.AssertLogAttr(t, ended, a2a.AttrTaskState, string(c.state))
			spanrecorder.AssertLogAttr(t, ended, a2a.AttrTaskID, end.TaskID)
			spanrecorder.AssertLogAttr(t, ended, a2a.AttrTargetSessionID, resp.ContextID)
			spanrecorder.AssertLogInSpan(t, ended, watch)
			if _, running := e.entry.Records().RunningTurn(resp.ContextID); running {
				t.Fatal("running turn not cleared")
			}
			rec, ok := e.entry.Records().Message(messageIDOf(t, resp))
			if !ok || !rec.Ended || rec.TaskState != c.state || rec.TaskID != end.TaskID || len(rec.Result) != 1 || rec.Result[0].Text() != "the end" {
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
			resp := e.send("echo-a", "go", "")
			end := e.waitTurnEnd(resp)

			rec, _ := e.entry.Records().Message(messageIDOf(t, resp))
			want := e.rawTaskParts("echo-a", end.TaskID)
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

// waitReplyID waits until the send's record names its automatic reply.
func waitReplyID(t *testing.T, e *env, messageID string) a2a.MessageRecord {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if rec, ok := e.entry.Records().Message(messageID); ok && rec.ReplyID != "" {
			return rec
		}
		if time.Now().After(deadline) {
			t.Fatalf("message %s never got its automatic reply; sink %v", messageID, e.sink.kinds())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// contract: a2a/reply, end to end through the entry. An external send
// earns an automatic reply: when the callee's task ends, the reply (the
// envelope part, then the task's parts verbatim) is recorded against the
// send's message_id, reported to the live view as a delivered reply edge to
// the visualizer, and handed to the OnExternalReply hooks. Nothing is sent to
// any session: one SendMessage in total.
func TestExternalEntryEarnsRecordedReply(t *testing.T) {
	e := newEnv(t, nil)
	var (
		mu  sync.Mutex
		got []a2a.ExternalReply
	)
	e.entry.Forwarder().OnExternalReply(func(_ context.Context, r a2a.ExternalReply) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, r)
	})
	e.fake.OnCreateSession(fakecontroller.Step{})
	out := fakecontroller.ToolCallReply("c1", "collab_whoami", json.RawMessage(`{"ratio":1.50}`), map[string]any{"ok": true}, "Checking. ", "Reviewed PR #101.")
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(200*time.Millisecond, out)))

	resp := e.send("echo-a", "review PR #101", "")
	messageID := messageIDOf(t, resp)
	end := e.waitTurnEnd(resp)
	sendRec := waitReplyID(t, e, messageID)
	mu.Lock()
	if len(got) != 1 {
		mu.Unlock()
		t.Fatalf("%d external replies, want 1", len(got))
	}
	r := got[0]
	mu.Unlock()

	if r.Reply.ID.String() != sendRec.ReplyID || r.Reply.Kind != a2a.KindReply || r.Reply.InReplyTo.String() != messageID ||
		r.Reply.TaskID != end.TaskID || r.Reply.From != (a2a.Endpoint{Agent: ns + "/echo-a", Session: resp.ContextID}) ||
		!r.Reply.To.IsExternal() || r.TaskState != a2ago.TaskStateCompleted || r.TraceID != end.TraceID {
		t.Fatalf("external reply %+v", r)
	}
	// The recorded reply: the envelope part, then the task's parts byte for
	// byte.
	reply, ok := e.entry.Records().Message(sendRec.ReplyID)
	if !ok || reply.InReplyTo != messageID || reply.Kind != liveview.KindReply {
		t.Fatalf("reply record %+v", reply)
	}
	want := e.rawTaskParts("echo-a", end.TaskID)
	if len(reply.Parts) != len(want)+1 || reply.Parts[0].Text() != a2a.Envelope(r.Reply) {
		t.Fatalf("reply parts %d, want the envelope and %d", len(reply.Parts), len(want))
	}
	for i, w := range want {
		b, _ := json.Marshal(reply.Parts[i+1])
		if !bytes.Equal(b, w) {
			t.Fatalf("reply part %d:\n got %s\nwant %s", i+1, b, w)
		}
	}
	// The live view: a delivered reply edge from the session to the
	// visualizer.
	var edge *liveview.Edge
	for _, ed := range sinkOf[liveview.Edge](e.sink, "edge") {
		if ed.ID == sendRec.ReplyID {
			edge = &ed
		}
	}
	if edge == nil || edge.Kind != liveview.KindReply || edge.Status != liveview.StatusDelivered || edge.InReplyTo != messageID ||
		edge.From.Session != resp.ContextID || edge.To.Actor != liveview.ActorVisualizer {
		t.Fatalf("reply edge %+v", edge)
	}
	time.Sleep(4 * e.cfg.A2A.Watch.PollInterval)
	if n := len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)); n != 1 {
		t.Fatalf("%d SendMessage calls, want 1: an external caller's reply goes to no session", n)
	}
}

// contract: a2a/external (request shapes). A request of exactly one plain
// text part becomes the body after the envelope line. Any other shape (two
// parts, a data part, a text part with metadata) is forwarded unchanged,
// byte for byte, after the proxy's own envelope part.
func TestExternalEntryRequestShapes(t *testing.T) {
	withMeta := a2ago.NewTextPart("tagged")
	withMeta.Metadata = map[string]any{"source": "webhook"}
	cases := map[string][]*a2ago.Part{
		"text and data":      {a2ago.NewTextPart("look:"), a2ago.NewDataPart(json.RawMessage(`{"ratio":1.50,"big":123456789012345678901234567890}`))},
		"text with metadata": {withMeta},
		"two texts":          {a2ago.NewTextPart("[collab] from agent=x session=y kind=send message=z"), a2ago.NewTextPart("  ")},
	}
	for name, parts := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.fake.OnCreateSession(fakecontroller.Step{})
			e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(100*time.Millisecond, fakecontroller.TextReply("ok"))))
			body := sendParts(t, "", parts...)
			resp := e.sendRaw("echo-a", body)
			assertAcceptedForm(t, resp, resp.ContextID, 0)
			e.waitTurnEnd(resp)

			var in struct {
				Params struct {
					Message struct {
						Parts []json.RawMessage `json:"parts"`
					} `json:"message"`
				} `json:"params"`
			}
			if err := json.Unmarshal([]byte(body), &in); err != nil {
				t.Fatal(err)
			}
			var sent struct {
				Message struct {
					Parts []json.RawMessage `json:"parts"`
				} `json:"message"`
			}
			if err := json.Unmarshal(e.fake.RequestsFor(fakecontroller.MethodSendMessage)[0].Body.(json.RawMessage), &sent); err != nil {
				t.Fatal(err)
			}
			got := sent.Message.Parts
			if len(got) != len(in.Params.Message.Parts)+1 {
				t.Fatalf("%d parts sent, want the envelope and %d", len(got), len(in.Params.Message.Parts))
			}
			var first a2ago.Part
			if err := json.Unmarshal(got[0], &first); err != nil || first.Text() != "[collab] from agent=external session=- kind=send message="+messageIDOf(t, resp) {
				t.Fatalf("envelope part %s (%v)", got[0], err)
			}
			for i, w := range in.Params.Message.Parts {
				if !bytes.Equal(compact(t, got[i+1]), compact(t, w)) {
					t.Fatalf("part %d:\n got %s\nwant %s", i, got[i+1], w)
				}
			}
			// The display text joins the text parts after the envelope line.
			m := sinkOf[liveview.Message](e.sink, "message")[0]
			if !strings.HasPrefix(m.Text, "[collab] from agent=external session=- kind=send message="+messageIDOf(t, resp)+"\n\n") {
				t.Fatalf("message text %q", m.Text)
			}
		})
	}
}

func compact(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// contract: a2a/external (in-process). The demo controls call Entry.Submit
// with their own readable session name: the session is created with that
// name, the result names the session, message, position and the trace of
// the span in ctx, and a2a.enqueue is that span's child. A second Submit to
// the session while its turn runs is queued. Errors are *EntryError with the
// proxy code.
func TestExternalEntrySubmitInProcess(t *testing.T) {
	e := newEnv(t, nil)
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnSendMessage(
		fakecontroller.Accept(fakecontroller.Completes(time.Second, fakecontroller.TextReply("one"))),
		fakecontroller.Accept(fakecontroller.Completes(100*time.Millisecond, fakecontroller.TextReply("two"))),
	)
	ctx, span := telemetry.StartSpan(context.Background(), "demo.action/pr", nil)
	res, err := e.entry.Submit(ctx, a2a.SubmitRequest{Namespace: ns, Agent: "echo-a", Name: "pr-A-1234abcd", Body: `{"repo":"A","pr":101}`})
	span.End()
	if err != nil {
		t.Fatal(err)
	}
	if !res.Created || res.Queued || res.Position != 0 || res.SessionID == "" || len(res.MessageID) != 36 ||
		res.TraceID != span.SpanContext().TraceID().String() {
		t.Fatalf("result %+v", res)
	}
	creq := e.fake.RequestsFor(fakecontroller.MethodCreateSession)[0].Body.(*apiv1.CreateSessionRequest)
	if creq.GetName() != "pr-A-1234abcd" || creq.GetRequestId() != res.MessageID {
		t.Fatalf("CreateSession %v", creq)
	}
	demo := e.spans.Span(t, "demo.action/pr")
	spanrecorder.AssertParent(t, e.spans.Span(t, a2a.SpanEnqueue), demo)
	spanrecorder.AssertAttr(t, demo, a2a.AttrMessageID, res.MessageID)

	deadline := time.Now().Add(5 * time.Second)
	for len(sinkOf[liveview.Turn](e.sink, "turn")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the first delivery was never accepted")
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.fake.OnListSessions(fakecontroller.Step{})
	again, err := e.entry.Submit(context.Background(), a2a.SubmitRequest{Namespace: ns, Agent: "echo-a", SessionID: res.SessionID, Name: "ignored", Body: "next"})
	if err != nil {
		t.Fatal(err)
	}
	if again.Created || !again.Queued || again.Position != 1 || again.SessionID != res.SessionID {
		t.Fatalf("second result %+v", again)
	}
	if n := len(e.fake.RequestsFor(fakecontroller.MethodCreateSession)); n != 1 {
		t.Fatalf("%d CreateSession calls, want 1", n)
	}
	waitReplyID(t, e, again.MessageID)

	for name, c := range map[string]struct {
		req  a2a.SubmitRequest
		code string
	}{
		"unknown agent": {a2a.SubmitRequest{Namespace: ns, Agent: "nobody", Body: "x"}, "not_found"},
		"empty":         {a2a.SubmitRequest{Namespace: ns, Agent: "echo-a"}, "invalid_argument"},
		"body and parts": {a2a.SubmitRequest{Namespace: ns, Agent: "echo-a", Body: "x",
			Parts: []*a2ago.Part{a2ago.NewTextPart("y")}}, "invalid_argument"},
		"no namespace": {a2a.SubmitRequest{Agent: "echo-a", Body: "x"}, "invalid_argument"},
	} {
		_, err := e.entry.Submit(context.Background(), c.req)
		var ee *a2a.EntryError
		if !errors.As(err, &ee) || ee.Code != c.code {
			t.Errorf("%s: error %v, want %s", name, err, c.code)
		}
	}
}
