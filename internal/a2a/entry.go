// Package a2a is the A2A forwarder (ai/architecture/a2a.md). Phase 0
// (foundations) builds only its smallest part (plans/phase-0.md T10, owner
// decision 4): the external entry POST /agents/{namespace}/{name} and the task
// watcher, with no inbound queue, caller envelope, loop guard or automatic
// replies. Phase 1 (A2A) grows it into the full forwarder.
//
// A request through the external entry is the phase-0 demo action (owner
// decision 8): its SERVER span is a root of the proxy's own, and its trace ID
// goes to the live view's recent traces.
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

// AcceptedText is the one text part of the entry's response Message.
const AcceptedText = "accepted"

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
	if _, err := e.agents.GetAgentMeta(ctx, namespace, name); err != nil {
		if errors.Is(err, reconciler.ErrNotFound) {
			return req.ID, nil, notFound("agent " + namespace + "/" + name + " not found")
		}
		return req.ID, nil, unavailable("agent cache unavailable")
	}
	msg, rerr := e.send(ctx, namespace, name, params.Message)
	if rerr != nil {
		return req.ID, nil, rerr
	}
	return req.ID, a2a.StreamResponse{Event: msg}, nil
}

// send is the phase-0 forwarder path for one external message: find or
// create the session, enqueue (record and report), deliver once, start the
// watch. It returns the response Message.
func (e *Entry) send(ctx context.Context, namespace, name string, in *a2a.Message) (*a2a.Message, *rpcError) {
	agent := namespace + "/" + name
	messageID := uuid.NewString()
	traceID := trace.SpanContextFromContext(ctx).TraceID().String()
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.String(AttrMessageID, messageID))

	sessionID := in.ContextID
	if sessionID == "" {
		var rerr *rpcError
		if sessionID, rerr = e.createSession(ctx, namespace, name, messageID, traceID); rerr != nil {
			return nil, rerr
		}
	} else {
		info, err := e.sessions.LookupSession(ctx, identity.AgentRef{Namespace: namespace, Name: name}, sessionID)
		if err != nil {
			var ie *identity.Error
			if errors.As(err, &ie) && ie.Code == identity.CodeNotFound {
				return nil, notFound("session " + sessionID + " not found for agent " + agent)
			}
			return nil, unavailable("session lookup unavailable")
		}
		e.knowSession(ctx, info, traceID)
	}
	span.SetAttributes(attribute.String(AttrTargetSessionID, sessionID))

	// a2a.enqueue: phase 0 has no queue, so the message is delivered at once,
	// but the span pair is kept so phase 1 (A2A) only adds the queue between.
	_, enq := telemetry.StartSpan(ctx, SpanEnqueue, append(messageAttrs(messageID, agent, sessionID),
		attribute.String(AttrRootID, sessionID),
		attribute.Int(AttrDepth, 0),
	), trace.WithSpanKind(trace.SpanKindProducer))
	enqSC := enq.SpanContext()
	enq.End()

	now := time.Now()
	e.records.putMessage(MessageRecord{
		ID: messageID, Kind: liveview.KindSend, Agent: agent, SessionID: sessionID,
		Parts: in.Parts, TraceID: traceID, At: now,
	})
	text := liveview.DisplayText(in.Parts)
	e.sink.Message(liveview.Message{ID: messageID, Text: text, TraceID: traceID})
	edge := liveview.Edge{
		ID: messageID, Kind: liveview.KindSend,
		From:    liveview.Endpoint{Actor: liveview.ActorVisualizer},
		To:      liveview.Endpoint{Session: sessionID, Agent: agent},
		Status:  liveview.StatusQueued,
		Preview: liveview.Preview(text), At: liveview.At(now), TraceID: traceID,
	}
	e.sink.Edge(edge)

	task, rerr := e.deliver(ctx, enqSC, namespace, name, sessionID, messageID, in, &edge)
	if rerr != nil {
		return nil, rerr
	}
	reply := &a2a.Message{
		ID:        a2a.NewMessageID(),
		Role:      a2a.MessageRoleAgent,
		ContextID: sessionID,
		TaskID:    task.ID,
		Parts:     a2a.ContentParts{a2a.NewTextPart(AcceptedText)},
		Metadata:  map[string]any{MetaMessageID: messageID, MetaQueued: false, MetaQueuePosition: 0},
	}
	return reply, nil
}

func messageAttrs(messageID, agent, sessionID string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String(AttrMessageID, messageID),
		attribute.String(AttrMessageKind, liveview.KindSend),
		attribute.String(AttrTargetAgent, agent),
		attribute.String(AttrTargetSessionID, sessionID),
	}
}

// createSession creates a session as the owner for an external message,
// waiting up to a2a.createTimeout, then records and reports it.
func (e *Entry) createSession(ctx context.Context, namespace, name, messageID, traceID string) (string, *rpcError) {
	agent := namespace + "/" + name
	readable := name + "-" + messageID[:8]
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
		return "", &rpcError{Code: codeInternal, Message: "CreateSession returned no session ID", collab: collabInternal}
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

// deliver makes the one SendMessage of a message under a2a.deliver, a child
// of the a2a.enqueue span. Phase 0 has no queue: a busy session's -32004 goes
// back to the caller unchanged, and is not retried.
func (e *Entry) deliver(ctx context.Context, enqSC trace.SpanContext, namespace, name, sessionID, messageID string, in *a2a.Message, edge *liveview.Edge) (*a2a.Task, *rpcError) {
	agent := namespace + "/" + name
	opts := []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindConsumer)}
	if prev, ok := e.records.previousDelivery(sessionID); ok {
		opts = append(opts, trace.WithLinks(trace.Link{SpanContext: prev, Attributes: []attribute.KeyValue{attribute.String(AttrLink, LinkSessionPrevious)}}))
	}
	dctx, span := telemetry.StartSpan(trace.ContextWithSpanContext(ctx, enqSC), SpanDeliver,
		append(messageAttrs(messageID, agent, sessionID), attribute.String(AttrRootID, sessionID), attribute.Int(AttrDepth, 0)), opts...)
	deliverSC := span.SpanContext()
	e.records.setPreviousDelivery(sessionID, deliverSC)

	out := &a2a.Message{
		ID:        messageID,
		Role:      a2a.MessageRoleUser,
		ContextID: sessionID,
		Parts:     in.Parts,
		Metadata:  in.Metadata,
	}
	edge.Attempts = 1
	task, err := e.ctrl.SendMessage(dctx, namespace, name, out)
	if err != nil {
		outcome := OutcomeFailed
		if errors.Is(err, kagent.ErrBusy) {
			outcome = OutcomeBusy
		}
		span.AddEvent(EventAttempt, trace.WithAttributes(attribute.String(AttrOutcome, outcome), attribute.Int(AttrAttempt, 1)))
		rerr := mapSendError(err)
		span.SetAttributes(attribute.String(AttrErrorCode, rerr.collabCode()))
		if outcome == OutcomeFailed {
			telemetry.Event(dctx, EventMessageFailed,
				slog.String(AttrMessageID, messageID),
				slog.String(AttrTargetAgent, agent),
				slog.String(AttrTargetSessionID, sessionID),
				slog.String(AttrErrorCode, rerr.collabCode()),
				slog.String("error", err.Error()),
			)
		}
		telemetry.EndSpan(span, err)
		edge.Status = liveview.StatusFailed
		e.sink.Edge(*edge)
		return nil, rerr
	}
	span.AddEvent(EventAttempt, trace.WithAttributes(attribute.String(AttrOutcome, OutcomeAccepted), attribute.Int(AttrAttempt, 1)))
	span.SetAttributes(attribute.String(AttrTaskID, string(task.ID)))
	span.End()

	now := time.Now()
	traceID := edge.TraceID
	edge.Status = liveview.StatusDelivered
	edge.DeliveredAt = liveview.At(now).Ptr()
	e.sink.Edge(*edge)
	taskID := string(task.ID)
	e.records.updateMessage(messageID, func(m *MessageRecord) {
		m.TaskID, m.TaskState = taskID, task.Status.State
	})
	e.records.StartTurn(sessionID, Turn{MessageID: messageID, Root: sessionID, Hop: 0, Deliver: deliverSC})
	if view, ok := e.records.updateView(sessionID, func(s *liveview.Session) {
		s.State = liveview.StateWorking
		s.LastTurnAt = liveview.At(now).Ptr()
		s.LastTraceID = traceID
	}); ok {
		e.sink.Session(view)
	}
	turn := liveview.Turn{
		Session: sessionID, TaskID: taskID, MessageID: messageID,
		State: string(task.Status.State), Start: liveview.At(now), TraceID: traceID,
	}
	e.sink.Turn(turn)
	go e.fwd.watch(watchedTurn{agent: agent, deliver: deliverSC, turn: turn})
	return task, nil
}

// JSON-RPC and proxy error codes of the entry (a2a.md "Errors": HTTP status
// is always 200; invalid_argument -32602, not_found -32001,
// failed_precondition and unavailable -32603, with data.collab_code).
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeInvalidParams  = -32602
	codeNotFound       = -32001
	codeInternal       = -32603
	// codeUnsupportedOperation is A2A's UnsupportedOperation, the answer to
	// any method other than SendMessage.
	codeUnsupportedOperation = -32004

	collabInvalidArgument    = "invalid_argument"
	collabNotFound           = "not_found"
	collabFailedPrecondition = "failed_precondition"
	collabUnavailable        = "unavailable"
	collabConflict           = "conflict"
	collabInternal           = "internal"
)

// rpcError is a JSON-RPC error answered by the entry. A controller error
// (passthrough) goes out exactly as received: code, message and data. The
// entry's own errors carry collab in data.collab_code.
type rpcError struct {
	Code        int
	Message     string
	Data        json.RawMessage
	collab      string // the proxy error code: data.collab_code and error.code
	passthrough bool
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

func notFound(msg string) *rpcError {
	return &rpcError{Code: codeNotFound, Message: msg, collab: collabNotFound}
}

func unavailable(msg string) *rpcError {
	return &rpcError{Code: codeInternal, Message: msg, collab: collabUnavailable}
}

// mapCreateError maps a failed CreateSession (a2a.md "Errors"): the Agent gone
// is not_found, not ready failed_precondition, and no answer within
// a2a.createTimeout or anything else unavailable.
func mapCreateError(cctx context.Context, err error) *rpcError {
	if cctx.Err() != nil {
		return unavailable("CreateSession did not answer within a2a.createTimeout")
	}
	switch status.Code(err) {
	case grpccodes.NotFound:
		return notFound("agent not found by the controller")
	case grpccodes.FailedPrecondition:
		return &rpcError{Code: codeInternal, Message: "agent not ready", collab: collabFailedPrecondition}
	case grpccodes.InvalidArgument:
		return invalidArgument("CreateSession refused the request (InvalidArgument)")
	default:
		return unavailable("CreateSession unavailable (" + status.Code(err).String() + ")")
	}
}

// mapSendError maps a failed SendMessage. A JSON-RPC error from the
// controller, the busy signal included, goes back unchanged: code, message
// and data. Anything else (HTTP status, transport) is unavailable.
func mapSendError(err error) *rpcError {
	var re *kagent.RPCError
	if errors.As(err, &re) {
		out := &rpcError{Code: re.Code, Message: re.Message, Data: re.Data, passthrough: true}
		if re.Code == kagent.CodeBusy {
			out.collab = collabConflict
		}
		return out
	}
	return unavailable("SendMessage to the controller failed")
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
		body := &rpcErrorBody{Code: rerr.Code, Message: rerr.Message, Data: rerr.Data}
		if !rerr.passthrough && rerr.collab != "" {
			body.Data, _ = json.Marshal(map[string]string{"collab_code": rerr.collab})
		}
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
