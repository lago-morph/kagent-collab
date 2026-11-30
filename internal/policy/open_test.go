// unit: policy/open-mode (plans/phase-0.md T7, policy.md "Integration
// tests"): open mode allows with no rules and reports every verb in Verbs().
package policy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"

	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/reconciler"
	"kagent-collab/proxy/internal/telemetry"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

var caller = Subject{SessionID: "s-1", Namespace: "kagent", Name: "echo-a", UID: "uid-a",
	Labels: map[string]string{"collab.kagent.dev/role": "specialist"}}

func openModes() config.Modes { return config.Defaults().Policy.Mode }

func newOpen(t *testing.T) Engine {
	t.Helper()
	// echo-b has no access annotation at all: no rules.
	cache := reconciler.NewStaticCache(reconciler.Meta{Namespace: "kagent", Name: "echo-b", UID: "uid-b"})
	e, err := New(openModes(), cache)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestOpenModeAllowsWithNoRules(t *testing.T) {
	rec := spanrecorder.New(t)
	rec.Install(t)
	prev := slog.Default()
	slog.SetDefault(telemetry.NewLogger(rec.LoggerProvider, io.Discard))
	t.Cleanup(func() { slog.SetDefault(prev) })

	e := newOpen(t)
	ctx, span := telemetry.StartSpan(context.Background(), "mcp.tool/test", nil)
	d, err := e.Decide(ctx, Request{Subject: caller, Primitive: PrimitiveA2A, Kind: reconciler.KindAgent,
		Namespace: "kagent", Name: "echo-b", Verb: VerbSend})
	span.End()
	if err != nil {
		t.Fatal(err)
	}
	want := Decision{Allowed: true, Mode: config.ModeOpen, RuleIndex: -1, Reason: ReasonOpen}
	if d != want {
		t.Fatalf("Decide = %+v, want %+v", d, want)
	}

	s := rec.Span(t, "mcp.tool/test")
	spanrecorder.AssertAttr(t, s, AttrDecision, "allow")
	spanrecorder.AssertAttr(t, s, AttrMode, "open")

	r := rec.LogEvent(t, EventDecision)
	spanrecorder.AssertLogInSpan(t, r, s)
	for k, v := range map[string]any{
		"subject": "kagent/echo-a", "session_id": "s-1", "kind": "Agent", "object": "kagent/echo-b",
		"verb": "send", "allowed": true, "mode": "open", "rule_index": int64(-1), "reason": ReasonOpen,
	} {
		spanrecorder.AssertLogAttr(t, r, k, v)
	}
}

func TestOpenModeVerbs(t *testing.T) {
	e := newOpen(t)
	for kind, want := range map[string][]string{
		reconciler.KindAgent:       {"send"},
		reconciler.KindChannel:     {"publish"},
		reconciler.KindKVStore:     {"read", "write"},
		reconciler.KindObjectStore: {"read", "write"},
		"Foo":                      nil,
	} {
		if got := e.Verbs(context.Background(), caller, kind, "kagent", "x"); !slices.Equal(got, want) {
			t.Errorf("Verbs(%s) = %v, want %v", kind, got, want)
		}
	}
}

func TestOpenModeNotFound(t *testing.T) {
	e := newOpen(t)
	for _, req := range []Request{
		{Subject: caller, Primitive: PrimitiveA2A, Kind: reconciler.KindAgent, Namespace: "kagent", Name: "missing", Verb: VerbSend},
		// No collab CRDs before phase 2 (KV).
		{Subject: caller, Primitive: PrimitiveKV, Kind: reconciler.KindKVStore, Namespace: "kagent", Name: "incident-registry", Verb: VerbWrite},
	} {
		if _, err := e.Decide(context.Background(), req); !errors.Is(err, ErrNotFound) {
			t.Errorf("Decide(%s %s/%s): %v, want ErrNotFound", req.Kind, req.Namespace, req.Name, err)
		}
	}
}

func TestBadRequest(t *testing.T) {
	e := newOpen(t)
	for _, req := range []Request{
		{Primitive: PrimitiveA2A, Kind: "Foo", Namespace: "kagent", Name: "echo-b", Verb: VerbSend},
		{Primitive: PrimitiveKV, Kind: reconciler.KindAgent, Namespace: "kagent", Name: "echo-b", Verb: VerbSend},
		{Primitive: PrimitiveA2A, Kind: reconciler.KindAgent, Namespace: "kagent", Name: "echo-b", Verb: VerbWrite},
		{Primitive: PrimitiveA2A, Kind: reconciler.KindAgent, Namespace: "kagent", Name: "echo-b", Verb: "*"},
	} {
		req.Subject = caller
		if _, err := e.Decide(context.Background(), req); !errors.Is(err, ErrBadRequest) {
			t.Errorf("Decide(%+v): %v, want ErrBadRequest", req, err)
		}
	}
}

func TestEnforceRefusedBeforePhase4(t *testing.T) {
	for _, set := range []func(*config.Modes){
		func(m *config.Modes) { m.A2A = config.ModeEnforce },
		func(m *config.Modes) { m.Channel = config.ModeEnforce },
		func(m *config.Modes) { m.KV = config.ModeEnforce },
		func(m *config.Modes) { m.Object = config.ModeEnforce },
	} {
		m := openModes()
		set(&m)
		if _, err := New(m, reconciler.NewStaticCache()); err == nil {
			t.Errorf("New(%+v) succeeded, want an error", m)
		}
	}
}
