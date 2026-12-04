package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/telemetry"
)

// Span and attribute names (glossary "Telemetry names").
const (
	SpanToolPrefix     = "mcp.tool/"
	AttrSessionID      = "collab.session_id"
	AttrAgent          = "collab.agent"
	AttrTool           = "collab.tool"
	AttrConversationID = "gen_ai.conversation.id"
	AttrAgentID        = "gen_ai.agent.id"
	AttrParentSource   = "collab.parent_source"
	AttrErrorCode      = "error.code"
	ParentSourceHeader = "header"
	ParentSourceTurn   = "session_turn"
	ParentSourceNone   = "none"
	methodToolsCall    = "tools/call"
)

// TurnContexts finds the running turn of a session, so a tool call that
// arrives without traceparent can parent on it (observability.md, trace
// continuity step 5; a2a.md). The A2A forwarder implements it from phase 1
// (A2A); until then the MCP layer gets nil and such calls are root spans
// (collab.parent_source=none).
type TurnContexts interface {
	// RunningTurn returns the span context of the session's running turn
	// (its a2a.deliver span), if there is one.
	RunningTurn(sessionID string) (trace.SpanContext, bool)
}

type principalKey struct{}

// callSpanKey marks the request's mcp.tool span, opened by the HTTP layer,
// with the tool it was opened for.
type callSpanKey struct{}

func principalFrom(ctx context.Context) (identity.Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(identity.Principal)
	return p, ok
}

// serveHTTP is the RECEIVED -> AUTHENTICATED part of the request state
// machine (mcp-layer.md): method, body size, identity. Only then does the
// go-sdk handler see the request, with the Principal in its context.
func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, s.maxRequestBytes+1))
	_ = r.Body.Close()
	if err != nil {
		http.Error(w, "cannot read request body", http.StatusBadRequest)
		return
	}
	if int64(len(body)) > s.maxRequestBytes {
		writeHTTPError(w, NewError(CodeTooLarge, msgTooLarge))
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))

	ctx := r.Context()
	var span trace.Span
	tool := s.peekToolCall(body)
	var p identity.Principal
	if tool != "" {
		ctx, span, p, err = s.resolveInToolSpan(ctx, r, tool)
		defer span.End()
	} else {
		p, err = identity.ResolveRequest(ctx, s.resolver, r)
	}
	if err != nil {
		e := toError(err)
		if span != nil {
			markFailed(span, e)
		}
		writeHTTPError(w, e)
		return
	}
	ctx = context.WithValue(ctx, principalKey{}, p)
	s.sdk.ServeHTTP(w, r.WithContext(ctx))
}

// resolveInToolSpan opens the mcp.tool/<name> span of a tools/call request
// and resolves the caller. The parent is the incoming traceparent (header);
// without one it is the caller session's running turn (session_turn), else
// the span is a new root (none). The session is only known once the token is
// resolved, so without traceparent Resolve runs before the span opens; with
// it, identity.resolve is the span's child.
func (s *Server) resolveInToolSpan(ctx context.Context, r *http.Request, tool string) (context.Context, trace.Span, identity.Principal, error) {
	var (
		p      identity.Principal
		err    error
		source string
		parent context.Context
	)
	if remote := (propagation.TraceContext{}).Extract(ctx, propagation.HeaderCarrier(r.Header)); trace.SpanContextFromContext(remote).IsValid() {
		source, parent = ParentSourceHeader, remote
	} else {
		p, err = identity.ResolveRequest(ctx, s.resolver, r)
		source, parent = ParentSourceNone, ctx
		if err == nil && s.turns != nil {
			if sc, ok := s.turns.RunningTurn(p.SessionID); ok && sc.IsValid() {
				source, parent = ParentSourceTurn, trace.ContextWithRemoteSpanContext(ctx, sc)
			}
		}
	}
	opts := []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindServer)}
	if source == ParentSourceNone {
		opts = append(opts, trace.WithNewRoot())
	}
	ctx, span := telemetry.StartSpan(parent, SpanToolPrefix+tool, []attribute.KeyValue{
		attribute.String(AttrTool, tool),
		attribute.String(AttrParentSource, source),
	}, opts...)
	ctx = context.WithValue(ctx, callSpanKey{}, tool)
	if source == ParentSourceHeader {
		p, err = identity.ResolveRequest(ctx, s.resolver, r)
	}
	if err == nil {
		agent := p.Agent.Namespace + "/" + p.Agent.Name
		span.SetAttributes(
			attribute.String(AttrSessionID, p.SessionID),
			attribute.String(AttrAgent, agent),
			attribute.String(AttrConversationID, p.SessionID),
			attribute.String(AttrAgentID, agent),
		)
	}
	return ctx, span, p, err
}

// peekToolCall returns the tool name if body is one JSON-RPC tools/call
// request for a registered tool, else "". Anything else (initialize,
// tools/list, a batch, malformed JSON, an unknown tool) is left to go-sdk.
func (s *Server) peekToolCall(body []byte) string {
	var msg struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if json.Unmarshal(body, &msg) != nil || msg.Method != methodToolsCall {
		return ""
	}
	if _, ok := s.tools[msg.Params.Name]; !ok {
		return ""
	}
	return msg.Params.Name
}

// markFailed records an error object on a span: error.code, and the status
// with the error's message (which is safe to export).
func markFailed(span trace.Span, e *Error) {
	span.SetAttributes(attribute.String(AttrErrorCode, e.Code))
	span.SetStatus(codes.Error, e.Message)
}
