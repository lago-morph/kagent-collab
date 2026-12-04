//go:build contract

package admin_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/testkit/fakeclock"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
)

// contract: liveview/messages, for a reply. The real forwarder delivers a
// send from echo-a's session to echo-b's; echo-b's task completes with a tool
// call (text, data, data, text). GET /ui/api/messages/{id} of the automatic
// reply is the envelope line, a blank line, then the text parts the fake
// GetTask returned, joined for display only; the forwarder's stored reply
// keeps every part unchanged: the envelope part, then the four task parts
// byte for byte.
func TestLiveviewMessagesReply(t *testing.T) {
	e := newEnv(t, testUI)
	clk := fakeclock.New(time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC))
	fake := fakecontroller.New(t, fakecontroller.WithClock(clk.Now))
	fake.AddAgent(fakecontroller.Agent{Namespace: "kagent", Name: "echo-a"})
	fake.AddAgent(fakecontroller.Agent{Namespace: "kagent", Name: "echo-b"})
	client, err := kagent.New(kagent.Config{ControllerAddr: fake.Addr(), Owner: staticOwner{token: fake.OwnerToken()}, IdentityTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	fwd, err := a2a.NewForwarder(ctx, a2a.Deps{Config: config.Defaults().A2A, Controller: client, Sink: e.view, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := func(agent string) a2a.Endpoint {
		s := fake.AddSession("kagent", agent, agent+"-test", "")
		if _, _, err := fwd.Provenance().Record(ctx, a2a.SessionRecord{SessionID: s.GetId(), Agent: "kagent/" + agent, Root: s.GetId(), Role: a2a.RoleExternal}, ""); err != nil {
			t.Fatal(err)
		}
		return a2a.Endpoint{Agent: "kagent/" + agent, Session: s.GetId()}
	}
	caller, callee := endpoint("echo-a"), endpoint("echo-b")

	out := fakecontroller.ToolCallReply("c1", "collab_whoami", map[string]any{}, map[string]any{"session_id": callee.Session}, "Checking. ", "You are echo-b.\n")
	fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(time.Second, out)),
		fakecontroller.Accept(fakecontroller.Completes(time.Hour, fakecontroller.TextReply("thanks"))))
	send := a2a.Message{ID: uuid.New(), Kind: a2a.KindSend, From: caller, To: callee, Body: "who are you?", ReplyTo: caller, Hop: 1, Root: caller.Session}
	if _, err := fwd.Enqueue(ctx, send); err != nil {
		t.Fatal(err)
	}
	clk.WaitTimers(t, 1) // the watcher's poll
	clk.Advance(2 * time.Second)

	var replyID string
	deadline := time.Now().Add(10 * time.Second)
	for replyID == "" {
		if rec, _ := fwd.Records().Message(send.ID.String()); rec.ReplyID != "" {
			replyID = rec.ReplyID
		}
		if time.Now().After(deadline) {
			t.Fatal("no automatic reply")
		}
		time.Sleep(5 * time.Millisecond)
	}
	reply, _ := fwd.Records().Message(replyID)
	sendRec, _ := fwd.Records().Message(send.ID.String())
	envelope := a2a.Envelope(a2a.Message{ID: uuid.MustParse(replyID), Kind: a2a.KindReply, From: callee, To: caller,
		InReplyTo: send.ID, TaskID: sendRec.TaskID})

	m := getMessage(t, e, replyID)
	if m.Text != envelope+"\n\nChecking. You are echo-b.\n" || m.TraceID != reply.TraceID || m.TraceID != sendRec.TraceID {
		t.Fatalf("reply message = %+v", m)
	}

	// The stored reply: the envelope part, then the task's four parts as the
	// task watcher read them, none joined, trimmed or dropped.
	if len(reply.Parts) != 5 || reply.Parts[0].Text() != envelope {
		t.Fatalf("stored reply has %d parts", len(reply.Parts))
	}
	for i, p := range sendRec.Result {
		if reply.Parts[i+1] != p {
			got, _ := json.Marshal(reply.Parts[i+1])
			want, _ := json.Marshal(p)
			t.Fatalf("stored part %d is not the task's own part: %s vs %s", i+1, got, want)
		}
	}
	if reply.Parts[2].Text() != "" || reply.Parts[3].Text() != "" {
		t.Fatal("the data parts lost their kind")
	}
}
