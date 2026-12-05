// Package a2a is the A2A forwarder (ai/architecture/a2a.md): the
// per-session inbound queue, the caller envelope, provenance, the loop
// guard, the task watcher and automatic replies, and the external entry POST
// /agents/{namespace}/{name}, which enqueues through the forwarder
// (Entry.Submit, also called in-process by the demo controls).
//
// A request through the external entry is a root of the proxy's own: its
// SERVER span has no parent in the proxy (only an incoming traceparent), and
// its trace ID goes to the live view's recent traces.
package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/reconciler"
	"kagent-collab/proxy/internal/telemetry"
)

// Route is the external entry's pattern on the proxy's mux.
const Route = "POST /agents/{namespace}/{name}"

// Span names (glossary "Telemetry names").
const (
	SpanEnqueue = "a2a.enqueue"
	SpanDeliver = "a2a.deliver"
	SpanWatch   = "a2a.watch"
	// EventAttempt is the span event on a2a.deliver for each SendMessage.
	EventAttempt = "a2a.attempt"
)

// Log events (observability.md, the event.name table).
const (
	EventSessionCreated = "collab.session.created"
	EventTurnEnded      = "collab.turn.ended"
	EventMessageFailed  = "collab.message.failed"
)

// Attribute keys (glossary "Telemetry names").
const (
	AttrMessageID       = "collab.message_id"
	AttrMessageKind     = "collab.message_kind"
	AttrTargetAgent     = "collab.target_agent"
	AttrTargetSessionID = "collab.target_session_id"
	AttrRootID          = "collab.root_id"
	AttrDepth           = "collab.depth"
	AttrSessionID       = "collab.session_id"
	AttrAgent           = "collab.agent"
	AttrCreatedBy       = "collab.created_by"
	AttrParentSessionID = "collab.parent_session_id"
	AttrSessionName     = "collab.session_name"
	AttrTaskID          = "a2a.task.id"
	AttrTaskState       = "a2a.task.state"
	AttrErrorCode       = "error.code"
	AttrLink            = "collab.link"
	AttrOutcome         = "outcome"
	AttrAttempt         = "attempt"
	LinkSessionPrevious = "session_previous"
)

// a2a.attempt outcomes.
const (
	OutcomeAccepted = "accepted"
	OutcomeBusy     = "busy"
	OutcomeFailed   = "failed"
)

// Response metadata keys on the entry's reply Message (a2a.md "External
// entry").
const (
	MetaMessageID     = "collab.message_id"
	MetaQueued        = "collab.queued"
	MetaQueuePosition = "collab.queue_position"
)

// The one text part of the entry's response Message: AcceptedText when the
// message went out at once, QueuedText when it waits in the session's queue.
const (
	AcceptedText = "accepted"
	QueuedText   = "queued"
)

// maxBodyBytes caps a request body.
const maxBodyBytes = 1 << 20

// Controller is the part of *kagent.Client the entry uses. Every call is made
// as the owner.
type Controller interface {
	CreateSession(ctx context.Context, req kagent.CreateSessionRequest) (*apiv1.Session, error)
	SendMessage(ctx context.Context, namespace, agent string, msg *a2a.Message) (*a2a.Task, error)
	GetTask(ctx context.Context, namespace, agent, taskID string, historyLength *int) (*a2a.Task, error)
}

// SessionLookup is the owner lookup shim (identity.Directory.LookupSession).
type SessionLookup interface {
	LookupSession(ctx context.Context, agent identity.AgentRef, sessionID string) (identity.SessionInfo, error)
}

// AgentLookup is the part of the reconciler cache the entry uses.
type AgentLookup interface {
	GetAgentMeta(ctx context.Context, namespace, name string) (reconciler.Meta, error)
}

// Deps are the entry's collaborators.
type Deps struct {
	Config     config.A2A
	Controller Controller
	Sessions   SessionLookup
	Agents     AgentLookup
	Sink       liveview.Sink
	// Clock drives the queue's retry timer and the watcher's poll. Nil is
	// the wall clock; tests pass a fake.
	Clock Clock
	// Meter makes the forwarder's metrics (collab.queue.depth,
	// collab.a2a.deliveries). Nil is the proxy's meter (telemetry.Meter);
	// tests pass one with a manual reader.
	Meter metric.Meter
	// Policy decides a2a_send's verb send on the target Agent
	// (Forwarder.Send). The external entry never asks it.
	Policy Decider
}

// Entry serves the external entry on top of the forwarder, whose records
// and task watcher it shares.
type Entry struct {
	cfg      config.A2A
	ctrl     Controller
	sessions SessionLookup
	agents   AgentLookup
	sink     liveview.Sink
	fwd      *Forwarder
	records  *Records
	prov     *Provenance
}

// New builds the forwarder and its external entry. ctx bounds deliveries and
// task watches, which outlive the requests that start them; it is the
// proxy's lifetime.
func New(ctx context.Context, d Deps) (*Entry, error) {
	switch {
	case d.Sessions == nil:
		return nil, errors.New("a2a: Sessions is required")
	case d.Agents == nil:
		return nil, errors.New("a2a: Agents is required")
	case d.Config.CreateTimeout <= 0:
		return nil, errors.New("a2a: a2a.createTimeout must be positive")
	}
	fwd, err := NewForwarder(ctx, d)
	if err != nil {
		return nil, err
	}
	return &Entry{
		cfg: d.Config, ctrl: d.Controller, sessions: d.Sessions, agents: d.Agents, sink: d.Sink,
		fwd: fwd, records: fwd.records, prov: fwd.prov,
	}, nil
}

// Forwarder is the forwarder behind the entry.
func (e *Entry) Forwarder() *Forwarder { return e.fwd }

// Records is the forwarder's in-memory state.
func (e *Entry) Records() *Records { return e.records }

// rpcRequest is a JSON-RPC request.
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	ID      json.RawMessage `json:"id"`
}

// ServeHTTP handles POST /agents/{namespace}/{name}.
func (e *Entry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	namespace, name := r.PathValue("namespace"), r.PathValue("name")
	agent := namespace + "/" + name

	// The SERVER span is the root of the proxy's part of the trace. An
	// incoming traceparent (agentgateway's span) is its parent, so the
	// gateway and the proxy share one trace.
	ctx := (propagation.TraceContext{}).Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	spanName := "POST /agents/" + namespace + "/" + name
	start := time.Now()
	ctx, span := telemetry.StartSpan(ctx, spanName, []attribute.KeyValue{
		attribute.String("http.request.method", http.MethodPost),
		attribute.String("http.route", "/agents/{namespace}/{name}"),
		attribute.String("url.path", r.URL.Path),
		attribute.String(AttrTargetAgent, agent),
	}, trace.WithSpanKind(trace.SpanKindServer))
	traceID := span.SpanContext().TraceID().String()
	e.sink.Trace(liveview.RecentTrace{TraceID: traceID, Root: spanName, Start: liveview.At(start)})

	id, result, rerr := e.handle(ctx, r, namespace, name)
	if rerr != nil {
		span.SetAttributes(attribute.String(AttrErrorCode, rerr.collabCode()))
		span.SetStatus(codes.Error, rerr.Message)
		e.sink.Trace(liveview.RecentTrace{TraceID: traceID, Root: spanName, Start: liveview.At(start), Error: true})
	}
	span.End()
	writeRPC(w, id, result, rerr)
}

// handle runs one request and returns the JSON-RPC id and either the result
// or the error.
func (e *Entry) handle(ctx context.Context, r *http.Request, namespace, name string) (json.RawMessage, any, *rpcError) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return nil, nil, &rpcError{Code: codeParseError, Message: "could not read the request body", collab: collabInvalidArgument}
	}
	if len(body) > maxBodyBytes {
		return nil, nil, invalidArgument(fmt.Sprintf("request body larger than %d bytes", maxBodyBytes))
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, nil, &rpcError{Code: codeParseError, Message: "request body is not JSON", collab: collabInvalidArgument}
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		return req.ID, nil, &rpcError{Code: codeInvalidRequest, Message: "not a JSON-RPC 2.0 request", collab: collabInvalidArgument}
	}
	if req.Method != kagent.MethodSendMessage {
		return req.ID, nil, &rpcError{Code: codeUnsupportedOperation, Message: "UnsupportedOperation: only SendMessage is served here; use the controller at /agents on kagent-controller:8083", collab: collabInvalidArgument}
	}
	var params a2a.SendMessageRequest
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return req.ID, nil, invalidArgument("params are not an A2A SendMessage request: " + err.Error())
	}
	if params.Message == nil || len(params.Message.Parts) == 0 {
		return req.ID, nil, invalidArgument("the message needs at least one part")
	}
	if err := keepRequestData(req.Params, params.Message.Parts); err != nil {
		return req.ID, nil, invalidArgument("params are not an A2A SendMessage request: " + err.Error())
	}
	sr := SubmitRequest{Namespace: namespace, Agent: name, SessionID: params.Message.ContextID}
	if text, ok := plainText(params.Message.Parts); ok {
		sr.Body = text
	} else {
		sr.Parts = params.Message.Parts
	}
	res, err := e.Submit(ctx, sr)
	if err != nil {
		return req.ID, nil, toRPC(err)
	}
	text := AcceptedText
	if res.Queued {
		text = QueuedText
	}
	msg := &a2a.Message{
		ID:        a2a.NewMessageID(),
		Role:      a2a.MessageRoleAgent,
		ContextID: res.SessionID,
		Parts:     a2a.ContentParts{a2a.NewTextPart(text)},
		Metadata:  map[string]any{MetaMessageID: res.MessageID, MetaQueued: res.Queued, MetaQueuePosition: res.Position},
	}
	return req.ID, a2a.StreamResponse{Event: msg}, nil
}

// keepRequestData puts back each data part's content exactly as the request
// carried it (json.RawMessage), as the kagent client does for task parts, so
// numbers and keys go out unchanged when the parts are forwarded.
func keepRequestData(params json.RawMessage, parts []*a2a.Part) error {
	var shadow struct {
		Message struct {
			Parts []struct {
				Data json.RawMessage `json:"data"`
			} `json:"parts"`
		} `json:"message"`
	}
	if err := json.Unmarshal(params, &shadow); err != nil {
		return err
	}
	if len(shadow.Message.Parts) != len(parts) {
		return errors.New("part lists don't line up")
	}
	for i, p := range parts {
		if p == nil {
			continue
		}
		if _, ok := p.Content.(a2a.Data); ok {
			p.Content = a2a.Data{Value: shadow.Message.Parts[i].Data}
		}
	}
	return nil
}

// plainText reports whether parts is exactly one plain text part (text
// content, no filename, media type or metadata) and returns its text. Such a
// request becomes the message Body; any other shape is forwarded as its
// parts, unchanged, after the envelope part, so nothing in it is dropped.
func plainText(parts []*a2a.Part) (string, bool) {
	if len(parts) != 1 || parts[0] == nil {
		return "", false
	}
	p := parts[0]
	text, ok := p.Content.(a2a.Text)
	if !ok || text == "" || p.Filename != "" || p.MediaType != "" || len(p.Metadata) != 0 {
		return "", false
	}
	return string(text), true
}

// SubmitRequest is one external message: what a SendMessage request through
// POST /agents/{namespace}/{name} carries, and what the demo controls pass
// in-process (ui.md "Demo-control endpoints").
type SubmitRequest struct {
	// Namespace and Agent name the target Agent.
	Namespace, Agent string
	// SessionID continues that session (the request's contextId). Empty
	// creates a new session.
	SessionID string
	// Name is the readable name of a created session, as the kagent sidebar
	// shows it. Empty is "<agent>-<first 8 characters of the message_id>" (a
	// random UUIDv4; not the session's short_id). The demo controls pass their
	// own, "pr-<repo>-<first 8 characters of the actionId>".
	// Ignored with SessionID.
	Name string
	// Body is the message text after the caller envelope line. Set Body or
	// Parts, not both.
	Body string
	// Parts are forwarded unchanged after the envelope part, for a request
	// that is not exactly one plain text part.
	Parts []*a2a.Part
}

// SubmitResult is what the entry did with a SubmitRequest.
type SubmitResult struct {
	SessionID string // the target session: created, or SubmitRequest.SessionID
	MessageID string // the message_id, the in_reply_to of its automatic reply
	Created   bool   // a new session was created for this message
	Queued    bool   // Position > 0
	Position  int    // 0 = sent at once; else the 1-based place in the session's queue
	TraceID   string // the trace of the span in ctx (the entry's SERVER span, or demo.action/*)
}

// EntryError is a refused SubmitRequest. Code is the proxy error code
// (data.collab_code on the HTTP entry): invalid_argument, not_found,
// failed_precondition, unavailable or internal.
type EntryError struct {
	Code    string
	Message string
}

func (e *EntryError) Error() string { return e.Code + ": " + e.Message }

// Proxy error codes of EntryError (mcp-layer.md "Error object").
const (
	collabInvalidArgument    = "invalid_argument"
	collabNotFound           = "not_found"
	collabFailedPrecondition = "failed_precondition"
	collabUnavailable        = "unavailable"
	collabInternal           = "internal"
)

// Submit runs one external message through the forwarder. The HTTP entry
// calls it for every SendMessage, and the demo controls call it in-process,
// so a button press runs the same code (a2a.md "External entry").
//
// Without SessionID it creates a session as the owner (waiting up to
// a2a.createTimeout), records its provenance (root, depth 0, role external),
// then enqueues. With SessionID it checks the session belongs to the Agent
// (another Agent's or an unknown session is not_found), then enqueues, which
// queues behind a busy session. There is no policy check and no loop guard:
// the sender is External (agent=external session=-), hop 0, and the target
// session is the root. Submit returns once the message is enqueued; the
// automatic reply is recorded later and handed to Forwarder.OnExternalReply.
//
// The span in ctx gets collab.message_id and collab.target_session_id, and
// a2a.enqueue is its child. A refusal is *EntryError.
func (e *Entry) Submit(ctx context.Context, req SubmitRequest) (SubmitResult, error) {
	switch {
	case req.Namespace == "" || req.Agent == "":
		return SubmitResult{}, &EntryError{Code: collabInvalidArgument, Message: "the target Agent needs a namespace and a name"}
	case req.Body == "" && len(req.Parts) == 0:
		return SubmitResult{}, &EntryError{Code: collabInvalidArgument, Message: "the message is empty"}
	case req.Body != "" && len(req.Parts) != 0:
		return SubmitResult{}, &EntryError{Code: collabInvalidArgument, Message: "set Body or Parts, not both"}
	}
	agent := req.Namespace + "/" + req.Agent
	if _, err := e.agents.GetAgentMeta(ctx, req.Namespace, req.Agent); err != nil {
		if errors.Is(err, reconciler.ErrNotFound) {
			return SubmitResult{}, &EntryError{Code: collabNotFound, Message: "agent " + agent + " not found"}
		}
		return SubmitResult{}, &EntryError{Code: collabUnavailable, Message: "agent cache unavailable"}
	}
	messageID := uuid.New()
	span := trace.SpanFromContext(ctx)
	traceID := span.SpanContext().TraceID().String()
	span.SetAttributes(attribute.String(AttrMessageID, messageID.String()))

	res := SubmitResult{SessionID: req.SessionID, MessageID: messageID.String(), TraceID: traceID}
	if res.SessionID == "" {
		name := req.Name
		if name == "" {
			name = req.Agent + "-" + res.MessageID[:8]
		}
		id, err := e.createSession(ctx, req.Namespace, req.Agent, name, res.MessageID, traceID)
		if err != nil {
			return SubmitResult{}, err
		}
		res.SessionID, res.Created = id, true
	} else {
		info, err := e.sessions.LookupSession(ctx, identity.AgentRef{Namespace: req.Namespace, Name: req.Agent}, res.SessionID)
		if err != nil {
			var ie *identity.Error
			if errors.As(err, &ie) && ie.Code == identity.CodeNotFound {
				return SubmitResult{}, &EntryError{Code: collabNotFound, Message: "session " + res.SessionID + " not found for agent " + agent}
			}
			return SubmitResult{}, &EntryError{Code: collabUnavailable, Message: "session lookup unavailable"}
		}
		e.knowSession(ctx, info, traceID)
	}
	span.SetAttributes(attribute.String(AttrTargetSessionID, res.SessionID))

	m := Message{
		ID: messageID, Kind: KindSend, From: External,
		To:   Endpoint{Agent: agent, Session: res.SessionID},
		Body: req.Body, Parts: req.Parts, ReplyTo: External, Hop: 0, Root: res.SessionID,
	}
	pos, err := e.fwd.Enqueue(ctx, m)
	if err != nil {
		return SubmitResult{}, &EntryError{Code: collabInternal, Message: err.Error()}
	}
	res.Position, res.Queued = pos, pos > 0
	return res, nil
}

// createSession creates a session as the owner for an external message,
// waiting up to a2a.createTimeout, then records its provenance (root, depth
// 0, role external) and reports it.
func (e *Entry) createSession(ctx context.Context, namespace, name, readable, messageID, traceID string) (string, error) {
	agent := namespace + "/" + name
	cctx, cancel := context.WithTimeout(ctx, e.cfg.CreateTimeout)
	defer cancel()
	sess, err := e.ctrl.CreateSession(cctx, kagent.CreateSessionRequest{
		Namespace: namespace, Agent: name, RequestID: messageID, Name: readable,
	})
	if err != nil {
		slog.WarnContext(ctx, "a2a: CreateSession failed", "agent", agent, "error", err.Error())
		return "", mapCreateError(cctx, err)
	}
	id := sess.GetId()
	if _, _, err := e.prov.Record(ctx, SessionRecord{
		SessionID: id, Agent: agent, Name: readable, CreatedByProxy: true, Root: id, Depth: 0, Role: RoleExternal,
	}, traceID); err != nil {
		return "", &EntryError{Code: collabInternal, Message: "CreateSession returned no session ID"}
	}
	return id, nil
}

// knowSession records a session the entry first sees as a target (created
// by an earlier request before a proxy restart, or outside the proxy) and
// reports it, so the live view has a node for the edge.
func (e *Entry) knowSession(ctx context.Context, info identity.SessionInfo, traceID string) {
	agent := info.Agent.Namespace + "/" + info.Agent.Name
	// The lookup found the session, so its ID and Agent are set.
	_, _, _ = e.prov.Record(ctx, SessionRecord{
		SessionID: info.ID, Agent: agent, Name: info.Name, Root: info.ID, Role: RoleExternal,
	}, traceID)
}

// JSON-RPC codes of the entry (a2a.md "Errors": HTTP status is always 200;
// invalid_argument -32602, not_found -32001, failed_precondition,
// unavailable and internal -32603, all with data.collab_code).
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeInvalidParams  = -32602
	codeNotFound       = -32001
	codeInternal       = -32603
	// codeUnsupportedOperation is A2A's UnsupportedOperation, the answer to
	// any method other than SendMessage.
	codeUnsupportedOperation = -32004
)

// rpcError is a JSON-RPC error answered by the entry, with collab in
// data.collab_code.
type rpcError struct {
	Code    int
	Message string
	collab  string // the proxy error code: data.collab_code and error.code
}

func (e *rpcError) collabCode() string {
	if e.collab != "" {
		return e.collab
	}
	return collabInternal
}

func invalidArgument(msg string) *rpcError {
	return &rpcError{Code: codeInvalidParams, Message: msg, collab: collabInvalidArgument}
}

// toRPC maps a Submit error to its JSON-RPC error.
func toRPC(err error) *rpcError {
	var se *EntryError
	if !errors.As(err, &se) {
		return &rpcError{Code: codeInternal, Message: err.Error(), collab: collabInternal}
	}
	code := codeInternal
	switch se.Code {
	case collabInvalidArgument:
		code = codeInvalidParams
	case collabNotFound:
		code = codeNotFound
	}
	return &rpcError{Code: code, Message: se.Message, collab: se.Code}
}

// mapCreateError maps a failed CreateSession (a2a.md "Errors"): the Agent gone
// is not_found, not ready failed_precondition, and no answer within
// a2a.createTimeout or anything else unavailable.
func mapCreateError(cctx context.Context, err error) *EntryError {
	if cctx.Err() != nil {
		return &EntryError{Code: collabUnavailable, Message: "CreateSession did not answer within a2a.createTimeout"}
	}
	switch status.Code(err) {
	case grpccodes.NotFound:
		return &EntryError{Code: collabNotFound, Message: "agent not found by the controller"}
	case grpccodes.FailedPrecondition:
		return &EntryError{Code: collabFailedPrecondition, Message: "agent not ready"}
	case grpccodes.InvalidArgument:
		return &EntryError{Code: collabInvalidArgument, Message: "CreateSession refused the request (InvalidArgument)"}
	default:
		return &EntryError{Code: collabUnavailable, Message: "CreateSession unavailable (" + status.Code(err).String() + ")"}
	}
}

// writeRPC writes a JSON-RPC response, always with HTTP 200.
func writeRPC(w http.ResponseWriter, id json.RawMessage, result any, rerr *rpcError) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	resp := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result,omitempty"`
		Error   *rpcErrorBody   `json:"error,omitempty"`
	}{JSONRPC: "2.0", ID: id}
	if rerr != nil {
		body := &rpcErrorBody{Code: rerr.Code, Message: rerr.Message}
		body.Data, _ = json.Marshal(map[string]string{"collab_code": rerr.collabCode()})
		resp.Error = body
	} else {
		resp.Result = result
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

type rpcErrorBody struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}
