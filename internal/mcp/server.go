// Package mcp is the proxy's MCP layer (architecture/mcp-layer.md): the only
// way agents reach the collab primitives. It serves MCP at POST /mcp over
// stateless streamable HTTP with the go-sdk kagent v1.0.1 uses for its own
// core /mcp, authenticates every HTTP request through identity, and owns tool
// schemas, argument checks, result shaping and error mapping. It makes no
// access decisions itself.
//
// Phase 0 (foundations) has the core group: collab_whoami and collab_list.
// Later phases add their tool groups to tools() behind mcp.tools.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/policy"
	"kagent-collab/proxy/internal/reconciler"
	"kagent-collab/proxy/internal/telemetry"
)

// Path is the MCP endpoint (Service kagent-collab.kagent:8090).
const Path = "/mcp"

// ServerName is the MCP implementation name in the initialize result.
const ServerName = "kagent-collab"

// Deps is what the MCP layer needs (mcp-layer.md "Dependencies").
type Deps struct {
	// Config gives mcp.* (tools, callTimeout, maxRequestBytes) and
	// policy.mode (reported by collab_whoami).
	Config   config.Config
	Resolver identity.Resolver
	Cache    reconciler.Cache
	Policy   policy.Engine
	// Turns is the A2A forwarder (a2a.Forwarder.RunningTurn) from phase 1
	// (A2A): a call without traceparent parents on the caller session's
	// running turn (collab.parent_source=session_turn). Nil makes such calls
	// root spans (none).
	Turns TurnContexts
	// A2A is the forwarder's a2a_send (a2a.Forwarder.Send), required when
	// mcp.tools has a2a.
	A2A A2ASender
}

// Server is the MCP endpoint. It is an http.Handler for Path.
type Server struct {
	resolver        identity.Resolver
	cache           reconciler.Cache
	policy          policy.Engine
	modes           config.Modes
	turns           TurnContexts
	a2a             A2ASender
	callTimeout     time.Duration
	maxRequestBytes int64
	tools           map[string]*tool
	sdk             http.Handler
}

// tool is one registered tool.
type tool struct {
	name, group, description string
	schema                   *jsonschema.Schema
	resolved                 *jsonschema.Resolved
	// run does the work with validated arguments (a JSON object). It returns
	// the result object or an error (an *Error, or one toError maps).
	run func(ctx context.Context, p identity.Principal, args json.RawMessage) (any, error)
}

// New builds the MCP server with the tool groups mcp.tools enables. A tool
// of a disabled group is not registered, so a call to it is go-sdk's
// JSON-RPC "unknown tool" error.
func New(d Deps) (*Server, error) {
	if d.Resolver == nil || d.Cache == nil || d.Policy == nil {
		return nil, errors.New("mcp: Resolver, Cache and Policy are required")
	}
	if d.Config.ToolEnabled(config.GroupA2A) && d.A2A == nil {
		return nil, errors.New("mcp: mcp.tools has a2a, so A2A is required")
	}
	if d.Config.MCP.CallTimeout <= 0 || d.Config.MCP.MaxRequestBytes <= 0 {
		return nil, errors.New("mcp: mcp.callTimeout and mcp.maxRequestBytes must be positive")
	}
	s := &Server{
		resolver:        d.Resolver,
		cache:           d.Cache,
		policy:          d.Policy,
		modes:           d.Config.Policy.Mode,
		turns:           d.Turns,
		a2a:             d.A2A,
		callTimeout:     d.Config.MCP.CallTimeout,
		maxRequestBytes: d.Config.MCP.MaxRequestBytes,
		tools:           map[string]*tool{},
	}
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: ServerName, Version: telemetry.Version}, nil)
	for _, t := range s.allTools() {
		if !d.Config.ToolEnabled(t.group) {
			continue
		}
		resolved, err := t.schema.Resolve(nil)
		if err != nil {
			return nil, fmt.Errorf("mcp: tool %s: schema: %w", t.name, err)
		}
		t.resolved = resolved
		s.tools[t.name] = t
		srv.AddTool(&mcpsdk.Tool{Name: t.name, Description: t.description, InputSchema: t.schema}, s.handler(t))
	}
	// Stateless, exactly like kagent's core /mcp: no Mcp-Session-Id is issued
	// or read, and every request gets a temporary session.
	s.sdk = mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv },
		&mcpsdk.StreamableHTTPOptions{Stateless: true})
	return s, nil
}

// ServeHTTP serves Path for every method (non-POST is 405 here).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.serveHTTP(w, r) }

// ToolNames lists the registered tools.
func (s *Server) ToolNames() []string {
	names := make([]string, 0, len(s.tools))
	for _, t := range s.allTools() {
		if _, ok := s.tools[t.name]; ok {
			names = append(names, t.name)
		}
	}
	return names
}

// allTools is every tool the proxy has built, in tools/list order.
func (s *Server) allTools() []*tool {
	return append(s.coreTools(), s.a2aTools()...)
}

// mustSchema parses a tool's input schema; the schemas are constants.
func mustSchema(js string) *jsonschema.Schema {
	var sc jsonschema.Schema
	if err := json.Unmarshal([]byte(js), &sc); err != nil {
		panic(fmt.Sprintf("mcp: bad schema: %v", err))
	}
	return &sc
}

type outcome struct {
	result any
	err    error
}

// handler is the DISPATCHED part of the state machine: the span, argument
// validation, the call deadline, panic recovery and result shaping.
func (s *Server) handler(t *tool) mcpsdk.ToolHandler {
	return func(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
		p, ok := principalFrom(ctx)
		if !ok { // serveHTTP always sets it
			return errorResult(NewError(CodeInternal, msgInternal)), nil
		}
		span := trace.SpanFromContext(ctx)
		if name, _ := ctx.Value(callSpanKey{}).(string); name != t.name {
			// A batch or otherwise unpeeked call: open the span here.
			ctx, span = s.startUnpeekedSpan(ctx, t.name, p)
			defer span.End()
		}
		res, err := s.call(ctx, t, p, req.Params.Arguments)
		if err != nil {
			e := toError(err)
			markFailed(span, e)
			return errorResult(e), nil
		}
		data, err := json.Marshal(res)
		if err != nil {
			e := NewError(CodeInternal, msgInternal)
			markFailed(span, e)
			slog.ErrorContext(ctx, "mcp: result does not marshal", "tool", t.name, "error", err.Error())
			return errorResult(e), nil
		}
		return &mcpsdk.CallToolResult{
			Content:           []mcpsdk.Content{&mcpsdk.TextContent{Text: string(data)}},
			StructuredContent: json.RawMessage(data),
		}, nil
	}
}

// call validates the arguments and runs the tool under mcp.callTimeout. On
// the deadline it returns "call timed out" at once; the tool sees its ctx
// cancelled. A panic becomes internal and is logged with its stack.
func (s *Server) call(ctx context.Context, t *tool, p identity.Principal, raw json.RawMessage) (any, error) {
	args, err := validateArgs(t, raw)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.callTimeout)
	defer cancel()
	done := make(chan outcome, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, "mcp: tool panicked", "tool", t.name, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
				done <- outcome{err: NewError(CodeInternal, msgInternal)}
			}
		}()
		res, err := t.run(ctx, p, args)
		done <- outcome{res, err}
	}()
	select {
	case o := <-done:
		return o.result, o.err
	case <-ctx.Done():
		return nil, NewError(CodeUnavailable, msgCallTimedOut)
	}
}

// validateArgs checks the arguments against the tool's schema and returns
// them as a JSON object (absent arguments are {}).
func validateArgs(t *tool, raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, invalidArgument("arguments are not valid JSON")
	}
	if _, ok := v.(map[string]any); !ok {
		return nil, invalidArgument("arguments must be a JSON object")
	}
	if err := t.resolved.Validate(v); err != nil {
		return nil, invalidArgument("invalid arguments: " + err.Error())
	}
	return raw, nil
}

func (s *Server) startUnpeekedSpan(ctx context.Context, name string, p identity.Principal) (context.Context, trace.Span) {
	agent := p.Agent.Namespace + "/" + p.Agent.Name
	return telemetry.StartSpan(ctx, SpanToolPrefix+name, []attribute.KeyValue{
		attribute.String(AttrTool, name),
		attribute.String(AttrParentSource, ParentSourceNone),
		attribute.String(AttrSessionID, p.SessionID),
		attribute.String(AttrAgent, agent),
		attribute.String(AttrConversationID, p.SessionID),
		attribute.String(AttrAgentID, agent),
	}, trace.WithSpanKind(trace.SpanKindServer), trace.WithNewRoot())
}

// errorResult is an isError tool result holding the error object as text.
func errorResult(e *Error) *mcpsdk.CallToolResult {
	data, _ := json.Marshal(e)
	return &mcpsdk.CallToolResult{
		Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: string(data)}},
		IsError: true,
	}
}

// subjectOf maps the resolved Principal to the policy Subject.
func subjectOf(p identity.Principal) policy.Subject {
	return policy.Subject{
		SessionID: p.SessionID,
		Namespace: p.Agent.Namespace,
		Name:      p.Agent.Name,
		UID:       p.Agent.UID,
		Labels:    p.Agent.Labels,
	}
}
