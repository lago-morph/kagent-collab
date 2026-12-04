//go:build contract

package mcp_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/mcp"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

// forwarderTurns is the MCP layer's TurnContexts backed by a real A2A
// forwarder built after the env (it needs the env's fake controller).
type forwarderTurns struct{ fwd *a2a.Forwarder }

func (f *forwarderTurns) RunningTurn(sessionID string) (trace.SpanContext, bool) {
	return f.fwd.RunningTurn(sessionID)
}

var _ mcp.TurnContexts = (*a2a.Forwarder)(nil)

// contract: telemetry/parent-source, session_turn through the real
// forwarder. A message the forwarder delivered starts echo-a's turn; a tool
// call from that session without traceparent parents on the turn's
// a2a.deliver span (collab.parent_source=session_turn), in its trace. Once
// the turn has ended, the same call is a root (none).
func TestTelemetryParentSourceForwarder(t *testing.T) {
	turns := &forwarderTurns{}
	e := newEnv(t, withTurns(turns))
	id, token := e.session("echo-a")

	client, err := kagent.New(kagent.Config{ControllerAddr: e.fake.Addr(), Owner: e.owner, IdentityTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cfg := e.cfg.A2A
	cfg.Watch.PollInterval = 50 * time.Millisecond
	turns.fwd, err = a2a.NewForwarder(ctx, a2a.Deps{Config: cfg, Controller: client, Sink: liveview.New(liveview.Options{})})
	if err != nil {
		t.Fatal(err)
	}
	agent := ns + "/echo-a"
	if _, _, err := turns.fwd.Provenance().Record(ctx, a2a.SessionRecord{SessionID: id, Agent: agent, Root: id, Role: a2a.RoleExternal}, ""); err != nil {
		t.Fatal(err)
	}
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(time.Second, fakecontroller.TextReply("ok"))))
	m := a2a.Message{ID: uuid.New(), Kind: a2a.KindSend, From: a2a.External, To: a2a.Endpoint{Agent: agent, Session: id},
		Body: "call collab_whoami", ReplyTo: a2a.External, Root: id}
	if _, err := turns.fwd.Enqueue(ctx, m); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var turn trace.SpanContext
	for {
		var ok bool
		if turn, ok = turns.fwd.RunningTurn(id); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the forwarder never recorded the running turn")
		}
		time.Sleep(5 * time.Millisecond)
	}

	call(t, e.mustConnect(token), mcp.ToolWhoami, nil)
	span := e.spans.WaitSpan(t, "mcp.tool/collab_whoami")
	spanrecorder.AssertAttr(t, span, mcp.AttrParentSource, "session_turn")
	deliver := e.spans.Span(t, a2a.SpanDeliver)
	if deliver.SpanContext().SpanID() != turn.SpanID() {
		t.Fatalf("running turn %s is not the a2a.deliver span %s", turn.SpanID(), deliver.SpanContext().SpanID())
	}
	spanrecorder.AssertParent(t, span, deliver)
	spanrecorder.AssertSameTrace(t, span, deliver, e.spans.Span(t, a2a.SpanEnqueue))

	// The task completes after 1 s; the watcher ends the turn.
	for deadline = time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, ok := turns.fwd.RunningTurn(id); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the turn never ended")
		}
	}
	e.spans.Reset()
	call(t, e.mustConnect(token), mcp.ToolWhoami, nil)
	after := e.spans.WaitSpan(t, "mcp.tool/collab_whoami")
	spanrecorder.AssertAttr(t, after, mcp.AttrParentSource, "none")
	spanrecorder.AssertRoot(t, after)
}
