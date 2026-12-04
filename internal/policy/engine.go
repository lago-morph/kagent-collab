// Package policy decides whether a session principal may perform a verb on a
// target object (architecture/policy.md). It is a pure engine: it reads
// objects from the reconciler's cache and makes no network calls.
//
// Phase 0 (foundations) has open mode only: every request on an existing
// target is allowed and every verb is reported. The annotation parser and
// enforce mode come in phase 4 (enforcement for A2A, KV and channels); until
// then New refuses a config that sets any primitive to enforce.
package policy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/reconciler"
	"kagent-collab/proxy/internal/telemetry"
)

// Primitive is a collab primitive; each has its own policy mode.
type Primitive string

// The primitives (glossary "policy mode").
const (
	PrimitiveA2A     Primitive = "a2a"
	PrimitiveChannel Primitive = "channel"
	PrimitiveKV      Primitive = "kv"
	PrimitiveObject  Primitive = "object"
)

// Verbs (policy.md, the primitives table).
const (
	VerbSend    = "send"
	VerbPublish = "publish"
	VerbRead    = "read"
	VerbWrite   = "write"
)

// Log event and span attribute names (glossary, telemetry names).
const (
	EventDecision = "collab.policy.decision"
	AttrDecision  = "collab.decision" // allow | deny
	AttrMode      = "collab.mode"     // open | enforce
)

// ReasonOpen is Decision.Reason in open mode.
const ReasonOpen = "open mode"

// ErrNotFound is returned by Decide when the target is missing or being
// deleted. It is reconciler.ErrNotFound, so errors.Is works with either.
var ErrNotFound = reconciler.ErrNotFound

// ErrBadRequest is returned by Decide for a request no caller should build:
// an unknown kind, a primitive that isn't the kind's, or a verb the kind
// doesn't have. It is a programming error, not a denial.
var ErrBadRequest = errors.New("policy: bad request")

// Subject is the caller: the parts of identity.Principal (identity.md) that
// policy uses. The MCP layer and the A2A forwarder build it from the resolved
// Principal: SessionID, Agent.Namespace, Agent.Name, Agent.UID, Agent.Labels.
type Subject struct {
	SessionID string
	Namespace string
	Name      string
	UID       string
	Labels    map[string]string
}

// Request is one check (policy.md "Interface").
type Request struct {
	Subject   Subject
	Primitive Primitive
	Kind      string // reconciler.KindAgent | KindChannel | KindKVStore | KindObjectStore
	Namespace string
	Name      string
	Verb      string // send | publish | read | write
}

// Decision is the result of Decide.
type Decision struct {
	Allowed   bool
	Mode      string // config.ModeOpen | config.ModeEnforce
	RuleIndex int    // -1 when no rule applies (open mode, denial, channel role)
	Reason    string
}

// Engine is the policy interface.
type Engine interface {
	// Decide checks one request and records the decision (the
	// collab.policy.decision log event, and collab.decision and collab.mode
	// on the span in ctx). The error is ErrNotFound for a missing target, or
	// ErrBadRequest for a malformed request; a denial is not an error.
	Decide(ctx context.Context, req Request) (Decision, error)
	// Verbs lists the verbs subject may use on the object, for collab_list
	// and collab_whoami. Nil for an unknown kind.
	Verbs(ctx context.Context, subject Subject, kind, namespace, name string) []string
}

type kindInfo struct {
	primitive Primitive
	verbs     []string
}

var kinds = map[string]kindInfo{
	reconciler.KindAgent:       {PrimitiveA2A, []string{VerbSend}},
	reconciler.KindChannel:     {PrimitiveChannel, []string{VerbPublish}},
	reconciler.KindKVStore:     {PrimitiveKV, []string{VerbRead, VerbWrite}},
	reconciler.KindObjectStore: {PrimitiveObject, []string{VerbRead, VerbWrite}},
}

// KindPrimitive returns the primitive whose mode governs a kind.
func KindPrimitive(kind string) (Primitive, bool) {
	k, ok := kinds[kind]
	return k.primitive, ok
}

// KindVerbs returns every verb of a kind (a new slice), or nil.
func KindVerbs(kind string) []string {
	return slices.Clone(kinds[kind].verbs)
}

// New returns the engine for these modes, reading targets from cache. In
// phase 0 (foundations) every mode must be open.
func New(modes config.Modes, cache reconciler.Cache) (Engine, error) {
	for p, m := range map[Primitive]string{
		PrimitiveA2A: modes.A2A, PrimitiveChannel: modes.Channel, PrimitiveKV: modes.KV, PrimitiveObject: modes.Object,
	} {
		if m != config.ModeOpen {
			return nil, fmt.Errorf("policy: policy.mode.%s is %q, but only %q exists before phase 4 (enforcement for A2A, KV and channels)", p, m, config.ModeOpen)
		}
	}
	return &openEngine{cache: cache}, nil
}

// check validates a request and returns the kind's info.
func check(req Request) (kindInfo, error) {
	k, ok := kinds[req.Kind]
	switch {
	case !ok:
		return k, fmt.Errorf("%w: unknown kind %q", ErrBadRequest, req.Kind)
	case req.Primitive != k.primitive:
		return k, fmt.Errorf("%w: primitive %q for kind %s, want %q", ErrBadRequest, req.Primitive, req.Kind, k.primitive)
	case !slices.Contains(k.verbs, req.Verb):
		return k, fmt.Errorf("%w: verb %q on kind %s", ErrBadRequest, req.Verb, req.Kind)
	}
	return k, nil
}

// record reports one decision (policy.md "Telemetry"). The live-view Sink
// call joins in phase 4, when there are denials to draw.
func record(ctx context.Context, req Request, d Decision) {
	decision := "deny"
	if d.Allowed {
		decision = "allow"
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.String(AttrDecision, decision),
		attribute.String(AttrMode, d.Mode),
	)
	telemetry.Event(ctx, EventDecision,
		slog.String("subject", req.Subject.Namespace+"/"+req.Subject.Name),
		slog.String("session_id", req.Subject.SessionID),
		slog.String("kind", req.Kind),
		slog.String("object", req.Namespace+"/"+req.Name),
		slog.String("verb", req.Verb),
		slog.Bool("allowed", d.Allowed),
		slog.String("mode", d.Mode),
		slog.Int("rule_index", d.RuleIndex),
		slog.String("reason", d.Reason),
	)
}
