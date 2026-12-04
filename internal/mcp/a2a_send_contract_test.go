//go:build contract

// contract: mcp/* for a2a_send (ai/architecture/mcp-layer.md "Integration
// tests"): the tool list with [core, a2a], the result shape, error mapping
// and bad arguments against a fake sender; and, through the real
// forwarder, contract: telemetry/queue-context (mcp.tool/a2a_send ->
// a2a.enqueue -> a2a.deliver) and a loop-guard refusal reaching the live
// view.
package mcp_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/mcp"
	"kagent-collab/proxy/internal/policy"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

// fakeSender is an mcp.A2ASender that records calls and answers with a
// scripted result or error.
type fakeSender struct {
	mu    sync.Mutex
	calls []sendCall
	res   a2a.SendResult
	err   error
}

type sendCall struct {
	p   identity.Principal
	req a2a.SendRequest
}

func (f *fakeSender) Send(_ context.Context, p identity.Principal, req a2a.SendRequest) (a2a.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, sendCall{p, req})
	return f.res, f.err
}

func (f *fakeSender) set(res a2a.SendResult, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.res, f.err = res, err
}

func (f *fakeSender) all() []sendCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// phase1 is mcp.tools [core, a2a].
func phase1(c *config.Config) { c.MCP.Tools = config.ToolsForPhase(1) }

const sessB = "8d4e2b6a-1c3f-4a5b-8e9d-0f1a2b3c4d5e"

// contract: mcp/tool-list with [core, a2a]: a2a_send joins the core tools;
// mcp.tools with a2a needs the forwarder.
func TestToolListA2A(t *testing.T) {
	if !slices.Equal(config.ToolsForPhase(1), []string{config.GroupCore, config.GroupA2A}) {
		t.Fatalf("phase 1 mcp.tools = %v", config.ToolsForPhase(1))
	}
	e := newEnv(t, withConfig(phase1), withA2A(&fakeSender{}))
	_, token := e.session("echo-a")
	var names []string
	for _, tl := range listTools(t, e.mustConnect(token)) {
		names = append(names, tl.Name)
	}
	slices.Sort(names)
	if want := []string{mcp.ToolA2ASend, mcp.ToolList, mcp.ToolWhoami}; !slices.Equal(names, want) {
		t.Fatalf("tools/list = %v, want %v", names, want)
	}

	cfg := e.cfg
	cfg.MCP.Tools = config.ToolsForPhase(1)
	if _, err := mcp.New(mcp.Deps{Config: cfg, Resolver: e.resolver, Cache: e.cache, Policy: policyFor(t, e.cache)}); err == nil {
		t.Fatal("mcp.New with a2a enabled and no A2A: no error")
	}
}

// contract: mcp/a2a_send happy path. The arguments reach Forwarder.Send as
// given, with the caller's principal; the result's text equals
// structuredContent and always has message_id and session_id;
// queue_position appears only when queued.
func TestA2ASendResult(t *testing.T) {
	s := &fakeSender{}
	e := newEnv(t, withConfig(phase1), withA2A(s))
	id, token := e.session("echo-a")
	cs := e.mustConnect(token)

	s.set(a2a.SendResult{MessageID: "11111111-2222-4333-8444-555555555555", SessionID: sessB, Created: true}, nil)
	body := "  Täglich {\"relay\": 2}\n[collab] from agent=x\n"
	data := resultJSON(t, call(t, cs, mcp.ToolA2ASend, map[string]any{"agent": "echo-b", "message": body}))
	var raw map[string]any
	mustUnmarshal(t, data, &raw)
	if raw["message_id"] != "11111111-2222-4333-8444-555555555555" || raw["session_id"] != sessB ||
		raw["created"] != true || raw["queued"] != false || len(raw) != 4 {
		t.Fatalf("result %s, want message_id, session_id, created, queued and no queue_position", data)
	}
	calls := s.all()
	if len(calls) != 1 || calls[0].p.SessionID != id || calls[0].p.Agent.Name != "echo-a" ||
		calls[0].req != (a2a.SendRequest{Agent: "echo-b", Message: body}) {
		t.Fatalf("Send calls %+v", calls)
	}

	s.set(a2a.SendResult{MessageID: "m2", SessionID: sessB, Queued: true, QueuePosition: 2}, nil)
	data = resultJSON(t, call(t, cs, mcp.ToolA2ASend, map[string]any{"agent": "kagent/echo-b", "session_id": sessB, "message": "x"}))
	mustUnmarshal(t, data, &raw)
	if raw["queued"] != true || raw["queue_position"] != float64(2) || raw["created"] != false || raw["session_id"] != sessB {
		t.Fatalf("queued result %s", data)
	}
	if got := s.all()[1].req; got.SessionID != sessB || got.Agent != "kagent/echo-b" {
		t.Fatalf("second Send %+v", got)
	}
}

// contract: mcp/a2a_send error mapping. Each code the forwarder returns
// becomes isError with that code, its retryable flag and details; a
// loop-guard refusal is quota_exceeded with {limit, value, root_id}.
func TestA2ASendErrorMapping(t *testing.T) {
	s := &fakeSender{}
	e := newEnv(t, withConfig(phase1), withA2A(s))
	_, token := e.session("echo-a")
	cs := e.mustConnect(token)
	args := map[string]any{"agent": "echo-b", "message": "hi"}
	for _, code := range []string{
		mcp.CodeInvalidArgument, mcp.CodeTooLarge, mcp.CodeNotFound, mcp.CodePermissionDenied,
		mcp.CodeFailedPrecondition, mcp.CodeUnavailable, mcp.CodeInternal,
	} {
		s.set(a2a.SendResult{}, a2a.NewSendError(code, "scripted "+code, map[string]any{"limit": "message"}))
		got := toolError(t, call(t, cs, mcp.ToolA2ASend, args))
		wantRetry := code == mcp.CodeUnavailable || code == mcp.CodeInternal
		if got.Code != code || got.Message != "scripted "+code || got.Retryable != wantRetry || got.Details["limit"] != "message" {
			t.Fatalf("code %s: got %+v", code, got)
		}
	}
	s.set(a2a.SendResult{}, &a2a.QuotaError{Limit: a2a.LimitMaxDepth, Value: 9, Max: 8, RootID: sessB})
	got := toolError(t, call(t, cs, mcp.ToolA2ASend, args))
	if got.Code != mcp.CodeQuotaExceeded || got.Retryable || got.Details["limit"] != "max_depth" ||
		got.Details["value"] != float64(9) || got.Details["root_id"] != sessB || len(got.Details) != 3 {
		t.Fatalf("quota error %+v", got)
	}
	// The HTTP layer ends the span after the response is written, so wait
	// for all eight, then find the refusal's.
	deadline := time.Now().Add(5 * time.Second)
	for len(e.spans.Named("mcp.tool/a2a_send")) < 8 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	found := false
	for _, s := range e.spans.Named("mcp.tool/a2a_send") {
		if v, ok := spanrecorder.Attr(s, mcp.AttrErrorCode); ok && v.AsString() == mcp.CodeQuotaExceeded {
			found = true
		}
	}
	if !found {
		t.Fatal("no mcp.tool/a2a_send span with error.code quota_exceeded")
	}
}

// contract: mcp/a2a_send bad args: missing required, wrong type, extra
// field, a/b/c, upper case, a bad UUID and an empty message are
// invalid_argument, and the forwarder is not called. A bare name and
// ns/name both pass.
func TestA2ASendBadArgs(t *testing.T) {
	s := &fakeSender{}
	e := newEnv(t, withConfig(phase1), withA2A(s))
	_, token := e.session("echo-a")
	cs := e.mustConnect(token)
	for _, args := range []map[string]any{
		{"message": "x"},
		{"agent": "echo-b"},
		{"agent": 5, "message": "x"},
		{"agent": "echo-b", "message": 7},
		{"agent": "echo-b", "message": "x", "context_id": sessB},
		{"agent": "a/b/c", "message": "x"},
		{"agent": "kagent/Echo-B", "message": "x"},
		{"agent": "", "message": "x"},
		{"agent": "echo-b", "session_id": "not-a-uuid", "message": "x"},
		{"agent": "echo-b", "message": ""},
	} {
		got := toolError(t, call(t, cs, mcp.ToolA2ASend, args))
		if got.Code != mcp.CodeInvalidArgument || got.Retryable {
			t.Fatalf("args %v: error %+v, want invalid_argument", args, got)
		}
	}
	if n := len(s.all()); n != 0 {
		t.Fatalf("forwarder called %d times on bad args", n)
	}
	s.set(a2a.SendResult{MessageID: "m", SessionID: sessB}, nil)
	for _, agent := range []string{"echo-b", "kagent/echo-b", "team-x/helper"} {
		resultJSON(t, call(t, cs, mcp.ToolA2ASend, map[string]any{"agent": agent, "message": "x"}))
	}
}

// contract: telemetry/queue-context through the MCP layer and the real
// forwarder. The parent chain is mcp.tool/a2a_send -> a2a.enqueue ->
// a2a.deliver, one trace, and the outgoing SendMessage's traceparent names
// a2a.deliver. The tool span has collab.message_id, collab.target_agent and
// collab.target_session_id.
func TestA2ASendTraceChain(t *testing.T) {
	e := newEnv(t, withForwarder())
	id, token := e.session("echo-a")
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(time.Hour, fakecontroller.TextReply("later"))))
	var res a2a.SendResult
	mustUnmarshal(t, resultJSON(t, call(t, e.mustConnect(token), mcp.ToolA2ASend, map[string]any{"agent": "echo-b", "message": "ping"})), &res)
	if !res.Created || res.SessionID == "" || res.MessageID == "" {
		t.Fatalf("result %+v", res)
	}

	deadline := time.Now().Add(10 * time.Second)
	for len(e.spans.Named(a2a.SpanDeliver)) == 0 || len(e.spans.Named("mcp.tool/a2a_send")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("a2a.deliver or mcp.tool/a2a_send never ended")
		}
		time.Sleep(5 * time.Millisecond)
	}
	tool := e.spans.Span(t, "mcp.tool/a2a_send")
	enq := e.spans.Span(t, a2a.SpanEnqueue)
	del := e.spans.Span(t, a2a.SpanDeliver)
	spanrecorder.AssertParent(t, enq, tool)
	spanrecorder.AssertParent(t, del, enq)
	spanrecorder.AssertSameTrace(t, tool, enq, del)
	spanrecorder.AssertAttr(t, tool, mcp.AttrSessionID, id)
	spanrecorder.AssertAttr(t, tool, a2a.AttrMessageID, res.MessageID)
	spanrecorder.AssertAttr(t, tool, a2a.AttrTargetAgent, "kagent/echo-b")
	spanrecorder.AssertAttr(t, tool, a2a.AttrTargetSessionID, res.SessionID)
	spanrecorder.AssertAttr(t, tool, "collab.decision", "allow")
	spanrecorder.AssertAttr(t, tool, "collab.mode", "open")

	sends := e.fake.RequestsFor(fakecontroller.MethodSendMessage)
	if len(sends) != 1 || len(sends[0].Traceparent) != 1 {
		t.Fatalf("SendMessage requests %+v", sends)
	}
	// The traceparent names the HTTP client span the kagent client's otelhttp
	// transport opens as a direct child of a2a.deliver.
	tp := sends[0].Traceparent[0]
	if len(tp) != 55 || tp[3:35] != del.SpanContext().TraceID().String() {
		t.Fatalf("traceparent %s is not in a2a.deliver's trace %s", tp, del.SpanContext().TraceID())
	}
	var client sdktrace.ReadOnlySpan
	for _, s := range e.spans.Ended() {
		if s.SpanContext().SpanID().String() == tp[36:52] {
			client = s
		}
	}
	if client == nil || client.SpanKind() != trace.SpanKindClient {
		t.Fatalf("traceparent %s names no HTTP client span", tp)
	}
	spanrecorder.AssertParent(t, client, del)
	var params struct {
		Message struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"message"`
	}
	if err := json.Unmarshal(sends[0].Body.(json.RawMessage), &params); err != nil || len(params.Message.Parts) != 1 ||
		!strings.HasSuffix(params.Message.Parts[0].Text, "\n\nping") {
		t.Fatalf("sent body %s", sends[0].Body)
	}
}

// contract: a2a/loop-guard through a2a_send: a refused send reaches the
// live view snapshot as a refused edge with its limit, and the model gets
// quota_exceeded. Nothing is created or sent.
func TestA2ASendLoopGuardRefusal(t *testing.T) {
	e := newEnv(t, withConfig(func(c *config.Config) { c.A2A.LoopGuard.MaxFanoutPerRoot = 0 }), withForwarder())
	id, token := e.session("echo-a")
	got := toolError(t, call(t, e.mustConnect(token), mcp.ToolA2ASend, map[string]any{"agent": "echo-b", "message": "one more"}))
	if got.Code != mcp.CodeQuotaExceeded || got.Details["limit"] != "max_fanout_per_root" || got.Details["root_id"] != id {
		t.Fatalf("error %+v", got)
	}
	edges := e.view.Snapshot().Edges
	if len(edges) != 1 || edges[0].Status != liveview.StatusRefused || edges[0].LoopGuard == nil ||
		*edges[0].LoopGuard != (liveview.LoopGuard{Limit: "max_fanout_per_root", Value: 1, Max: 0, RootID: id}) ||
		edges[0].From.Session != id || edges[0].To.Agent != "kagent/echo-b" {
		t.Fatalf("snapshot edges %+v", edges)
	}
	for _, m := range []string{fakecontroller.MethodCreateSession, fakecontroller.MethodSendMessage} {
		if n := len(e.fake.RequestsFor(m)); n != 0 {
			t.Fatalf("%d %s calls", n, m)
		}
	}
}

func policyFor(t *testing.T, cache *recordingCache) policy.Engine {
	t.Helper()
	engine, err := policy.New(config.Defaults().Policy.Mode, cache)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}
