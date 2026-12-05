//go:build contract

// contract: mcp/* per-tool cases for the core group, and
// contract: telemetry/parent-source (ai/architecture/mcp-layer.md and
// observability.md "Integration tests").
package mcp_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/mcp"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

// contract: mcp/collab_whoami. The principal from the fakecontroller,
// short_id = the last 8 hex characters, the modes from config, no
// writer_of; the text content equals structuredContent.
func TestWhoami(t *testing.T) {
	e := newEnv(t)
	id, token := e.session("echo-a")
	cs := e.mustConnect(token)
	data := resultJSON(t, call(t, cs, mcp.ToolWhoami, nil))

	var raw map[string]any
	mustUnmarshal(t, data, &raw)
	for _, k := range []string{"session_id", "agent", "short_id", "modes"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("result has no %q", k)
		}
	}
	if _, ok := raw["writer_of"]; ok || len(raw) != 4 {
		t.Errorf("result keys %v, want exactly session_id, agent, short_id, modes", raw)
	}

	var who mcp.WhoamiResult
	mustUnmarshal(t, data, &who)
	want := mcp.WhoamiResult{
		SessionID: id,
		Agent:     mcp.WhoamiAgent{Namespace: ns, Name: "echo-a", UID: e.uidA, Labels: map[string]string{"team": "a"}},
		ShortID:   id[len(id)-8:],
		Modes:     mcp.Modes{A2A: "open", Channel: "open", KV: "open", Object: "open"},
	}
	if who.SessionID != want.SessionID || who.ShortID != want.ShortID || who.Modes != want.Modes ||
		who.Agent.Namespace != want.Agent.Namespace || who.Agent.Name != want.Agent.Name ||
		who.Agent.UID != want.Agent.UID || who.Agent.Labels["team"] != "a" || len(who.Agent.Labels) != 1 {
		t.Fatalf("whoami = %+v\nwant %+v", who, want)
	}
	if who.ShortID != id[len(id)-8:] {
		t.Fatalf("short_id %s, want %s", who.ShortID, id[len(id)-8:])
	}

	// An Agent without labels reports labels {}, not null.
	_, tokenB := e.session("echo-b")
	mustUnmarshal(t, resultJSON(t, call(t, e.mustConnect(tokenB), mcp.ToolWhoami, nil)), &raw)
	if labels, ok := raw["agent"].(map[string]any)["labels"].(map[string]any); !ok || len(labels) != 0 {
		t.Fatalf("echo-b labels = %v, want {}", raw["agent"])
	}
}

func TestShortID(t *testing.T) {
	if got := mcp.ShortID("6f1c2a9e-1234-4abc-8def-0123456789ab"); got != "456789ab" {
		t.Fatalf("ShortID = %s", got)
	}
}

// Two UUIDv7 session IDs created in the same minute share their first 8 hex
// characters (the timestamp) but get different short_ids (kc-dtf.21).
func TestShortIDUUIDv7SameMinute(t *testing.T) {
	a, b := "01a243a6-1f20-7c3e-9a51-3b7e0c4d2f19", "01a243a6-9b04-7d81-b2c6-e85f17a90c63"
	if a[:8] != b[:8] {
		t.Fatalf("test IDs must share their first 8 hex characters")
	}
	if sa, sb := mcp.ShortID(a), mcp.ShortID(b); sa == sb || sa != "0c4d2f19" || sb != "17a90c63" {
		t.Fatalf("ShortID(%s) = %s, ShortID(%s) = %s; want 0c4d2f19 and 17a90c63", a, sa, b, sb)
	}
}

// contract: mcp/collab_whoami bad args. An extra field is invalid_argument.
func TestWhoamiBadArgs(t *testing.T) {
	e := newEnv(t)
	_, token := e.session("echo-a")
	got := toolError(t, call(t, e.mustConnect(token), mcp.ToolWhoami, map[string]any{"session_id": "x"}))
	if got.Code != mcp.CodeInvalidArgument || got.Retryable {
		t.Fatalf("error %+v, want invalid_argument", got)
	}
}

// contract: mcp/collab_list open mode. Every Agent but the caller's own, in
// all namespaces, with verb send and its description.
func TestListOpenMode(t *testing.T) {
	e := newEnv(t)
	_, token := e.session("echo-a")
	cs := e.mustConnect(token)
	for _, args := range []map[string]any{nil, {"kind": "Agent"}} {
		var got mcp.ListResult
		mustUnmarshal(t, resultJSON(t, call(t, cs, mcp.ToolList, args)), &got)
		want := []mcp.ListItem{
			{Kind: "Agent", Name: "kagent/echo-b", Description: "Echo B", Verbs: []string{"send"}},
			{Kind: "Agent", Name: "team-x/helper", Description: "", Verbs: []string{"send"}},
		}
		if !slices.EqualFunc(got.Items, want, func(a, b mcp.ListItem) bool {
			return a.Kind == b.Kind && a.Name == b.Name && a.Description == b.Description && slices.Equal(a.Verbs, b.Verbs)
		}) {
			t.Fatalf("collab_list %v = %+v\nwant %+v", args, got.Items, want)
		}
	}
	// Kinds whose CRD doesn't exist yet are accepted and list nothing.
	for _, kind := range []string{"Channel", "KVStore", "ObjectStore"} {
		data := resultJSON(t, call(t, cs, mcp.ToolList, map[string]any{"kind": kind}))
		if string(data) != `{"items":[]}` {
			t.Fatalf("kind %s: %s, want {\"items\":[]}", kind, data)
		}
	}
}

// contract: mcp/collab_list bad args. kind Foo, a wrong type and an extra
// field are invalid_argument, and the component is not called.
func TestListBadArgs(t *testing.T) {
	e := newEnv(t)
	_, token := e.session("echo-a")
	cs := e.mustConnect(token)
	for _, args := range []map[string]any{
		{"kind": "Foo"}, {"kind": "agent"}, {"kind": 5}, {"kind": "Agent", "verbs": []string{"send"}},
	} {
		got := toolError(t, call(t, cs, mcp.ToolList, args))
		if got.Code != mcp.CodeInvalidArgument || got.Retryable {
			t.Fatalf("args %v: error %+v, want invalid_argument", args, got)
		}
	}
	if n := e.cache.calls.Load(); n != 0 {
		t.Fatalf("component called %d times on bad args", n)
	}
}

// contract: mcp/error-mapping. Each error code a component returns becomes
// isError with that code, retryable and details passed through; an unknown
// kind from the cache is invalid_argument; an untyped error is internal and
// its text is not shown.
func TestErrorMapping(t *testing.T) {
	e := newEnv(t)
	_, token := e.session("echo-a")
	cs := e.mustConnect(token)
	codes := []string{
		mcp.CodeInvalidArgument, mcp.CodeUnauthenticated, mcp.CodePermissionDenied, mcp.CodeNotFound,
		mcp.CodeConflict, mcp.CodeFailedPrecondition, mcp.CodeTooLarge, mcp.CodeQuotaExceeded,
		mcp.CodeInternal, mcp.CodeUnavailable,
	}
	for i, code := range codes {
		want := &mcp.Error{Code: code, Message: "scripted " + code, Retryable: i%2 == 0,
			Details: map[string]any{"kind": "Agent", "n": float64(i)}}
		e.cache.set(func(c *recordingCache) { c.err = want })
		got := toolError(t, call(t, cs, mcp.ToolList, nil))
		if got.Code != want.Code || got.Message != want.Message || got.Retryable != want.Retryable ||
			got.Details["kind"] != "Agent" || got.Details["n"] != float64(i) {
			t.Fatalf("code %s: got %+v, want %+v", code, got, want)
		}
	}

	e.cache.set(func(c *recordingCache) {
		c.err = &identity.Error{Code: identity.CodeUnavailable, Message: "identity lookup unavailable", Retryable: true}
	})
	if got := toolError(t, call(t, cs, mcp.ToolList, nil)); got.Code != mcp.CodeUnavailable || !got.Retryable {
		t.Fatalf("identity error: %+v", got)
	}

	// The HTTP layer ends mcp.tool/<name> after the response is written:
	// wait for the earlier calls' spans, so the next one ends last.
	e.spans.WaitNamed(t, "mcp.tool/collab_list", len(codes)+1)
	e.cache.set(func(c *recordingCache) { c.err = errors.New("secret internals: token=abc") })
	got := toolError(t, call(t, cs, mcp.ToolList, nil))
	if got.Code != mcp.CodeInternal || !got.Retryable || strings.Contains(got.Message, "secret") {
		t.Fatalf("untyped error: %+v", got)
	}
	span := e.spans.WaitNamed(t, "mcp.tool/collab_list", len(codes)+2)
	spanrecorder.AssertAttr(t, span[len(span)-1], mcp.AttrErrorCode, mcp.CodeInternal)
}

// contract: mcp/deadline. mcp.callTimeout defaults to 25 s and bounds the
// component's ctx; a component that blocks gets unavailable "call timed
// out" back after the deadline, and its ctx is cancelled.
func TestCallDeadline(t *testing.T) {
	t.Run("default 25s on the component ctx", func(t *testing.T) {
		e := newEnv(t)
		if e.cfg.MCP.CallTimeout != 25*time.Second {
			t.Fatalf("mcp.callTimeout default %s, want 25s", e.cfg.MCP.CallTimeout)
		}
		left := make(chan time.Duration, 1)
		e.cache.set(func(c *recordingCache) { c.deadline = left })
		_, token := e.session("echo-a")
		resultJSON(t, call(t, e.mustConnect(token), mcp.ToolList, map[string]any{"kind": "Agent"}))
		if d := <-left; d <= 24*time.Second || d > 25*time.Second {
			t.Fatalf("component ctx deadline in %s, want just under 25s", d)
		}
	})
	t.Run("blocking component", func(t *testing.T) {
		const timeout = 500 * time.Millisecond
		e := newEnv(t, withConfig(func(c *config.Config) { c.MCP.CallTimeout = timeout }))
		ctxDone := make(chan error, 1)
		e.cache.set(func(c *recordingCache) { c.block, c.ctxDone = true, ctxDone })
		_, token := e.session("echo-a")
		cs := e.mustConnect(token)
		start := time.Now()
		got := toolError(t, call(t, cs, mcp.ToolList, nil))
		if took := time.Since(start); took < timeout || took > timeout+5*time.Second {
			t.Fatalf("call returned after %s, want about %s", took, timeout)
		}
		if got.Code != mcp.CodeUnavailable || got.Message != "call timed out" || !got.Retryable {
			t.Fatalf("error %+v, want unavailable \"call timed out\"", got)
		}
		select {
		case err := <-ctxDone:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("component ctx ended with %v, want deadline exceeded", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("component ctx was not cancelled")
		}
		span := e.spans.WaitSpan(t, "mcp.tool/collab_list")
		spanrecorder.AssertAttr(t, span, mcp.AttrErrorCode, mcp.CodeUnavailable)
	})
}

// contract: mcp/panic. A component that panics gives internal, and the
// server keeps serving.
func TestPanicRecovery(t *testing.T) {
	e := newEnv(t)
	_, token := e.session("echo-a")
	cs := e.mustConnect(token)
	e.cache.set(func(c *recordingCache) { c.panicMsg = "boom" })
	got := toolError(t, call(t, cs, mcp.ToolList, nil))
	if got.Code != mcp.CodeInternal || !got.Retryable || strings.Contains(got.Message, "boom") {
		t.Fatalf("error %+v, want internal", got)
	}
	e.cache.set(func(c *recordingCache) { c.panicMsg = "" })
	resultJSON(t, call(t, cs, mcp.ToolList, nil))
	resultJSON(t, call(t, e.mustConnect(token), mcp.ToolWhoami, nil))
}

// contract: mcp/span. mcp.tool/<name> is a SERVER span with the caller's
// attributes, identity.resolve as its child (with traceparent), and no
// arguments or results.
func TestToolSpanAttributes(t *testing.T) {
	e := newEnv(t)
	id, token := e.session("echo-a")
	parent := remoteParent()
	h := bearer(token)
	propagation.TraceContext{}.Inject(trace.ContextWithRemoteSpanContext(t.Context(), parent), propagation.HeaderCarrier(h))
	cs, err := e.connect(h)
	if err != nil {
		t.Fatal(err)
	}
	call(t, cs, mcp.ToolList, map[string]any{"kind": "Agent"})

	span := e.spans.WaitSpan(t, "mcp.tool/collab_list")
	if span.SpanKind() != trace.SpanKindServer {
		t.Fatalf("span kind %s, want SERVER", span.SpanKind())
	}
	wantAttrs := map[string]string{
		mcp.AttrSessionID: id, mcp.AttrAgent: "kagent/echo-a", mcp.AttrTool: "collab_list",
		mcp.AttrConversationID: id, mcp.AttrAgentID: "kagent/echo-a", mcp.AttrParentSource: "header",
	}
	for k, v := range wantAttrs {
		spanrecorder.AssertAttr(t, span, k, v)
	}
	for _, kv := range span.Attributes() {
		if _, ok := wantAttrs[string(kv.Key)]; !ok {
			t.Errorf("unexpected span attribute %s=%s (no arguments or results on spans)", kv.Key, kv.Value.Emit())
		}
	}
	spanrecorder.AssertNoAttr(t, span, mcp.AttrErrorCode)
	resolves := e.spans.Named(identity.SpanResolve)
	var child sdktrace.ReadOnlySpan
	for _, r := range resolves {
		if r.Parent().SpanID() == span.SpanContext().SpanID() {
			child = r
		}
	}
	if child == nil {
		t.Fatal("no identity.resolve span under mcp.tool/collab_list")
	}
}

// contract: telemetry/parent-source. With traceparent the tool span parents
// on it (header); without it, during a recorded turn, on the turn
// (session_turn); with neither it is a root span (none).
func TestTelemetryParentSource(t *testing.T) {
	t.Run("header", func(t *testing.T) {
		e := newEnv(t)
		_, token := e.session("echo-a")
		parent := remoteParent()
		h := bearer(token)
		propagation.TraceContext{}.Inject(trace.ContextWithRemoteSpanContext(t.Context(), parent), propagation.HeaderCarrier(h))
		cs, err := e.connect(h)
		if err != nil {
			t.Fatal(err)
		}
		call(t, cs, mcp.ToolWhoami, nil)
		span := e.spans.WaitSpan(t, "mcp.tool/collab_whoami")
		spanrecorder.AssertAttr(t, span, mcp.AttrParentSource, "header")
		assertParent(t, span, parent)
	})
	t.Run("session_turn", func(t *testing.T) {
		turn := remoteParent()
		turns := fakeTurns{}
		e := newEnv(t, withTurns(turns))
		id, token := e.session("echo-a")
		turns[id] = turn
		call(t, e.mustConnect(token), mcp.ToolWhoami, nil)
		span := e.spans.WaitSpan(t, "mcp.tool/collab_whoami")
		spanrecorder.AssertAttr(t, span, mcp.AttrParentSource, "session_turn")
		assertParent(t, span, turn)
	})
	t.Run("none", func(t *testing.T) {
		turns := fakeTurns{}
		e := newEnv(t, withTurns(turns))
		turns["some-other-session"] = remoteParent()
		_, token := e.session("echo-a")
		call(t, e.mustConnect(token), mcp.ToolWhoami, nil)
		span := e.spans.WaitSpan(t, "mcp.tool/collab_whoami")
		spanrecorder.AssertAttr(t, span, mcp.AttrParentSource, "none")
		spanrecorder.AssertRoot(t, span)
	})
	t.Run("none without a turn source", func(t *testing.T) {
		e := newEnv(t)
		_, token := e.session("echo-a")
		call(t, e.mustConnect(token), mcp.ToolWhoami, nil)
		span := e.spans.WaitSpan(t, "mcp.tool/collab_whoami")
		spanrecorder.AssertAttr(t, span, mcp.AttrParentSource, "none")
		spanrecorder.AssertRoot(t, span)
	})
}

func remoteParent() trace.SpanContext {
	tid, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	sid, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	return trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled, Remote: true})
}

func assertParent(t *testing.T, s sdktrace.ReadOnlySpan, parent trace.SpanContext) {
	t.Helper()
	if s.SpanContext().TraceID() != parent.TraceID() || s.Parent().SpanID() != parent.SpanID() {
		t.Fatalf("span %s parent %s/%s, want %s/%s", s.Name(), s.SpanContext().TraceID(), s.Parent().SpanID(),
			parent.TraceID(), parent.SpanID())
	}
}
