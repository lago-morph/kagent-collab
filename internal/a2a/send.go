package a2a

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/policy"
	"kagent-collab/proxy/internal/reconciler"
)

// MaxSendMessageBytes is a2a_send's message limit: 64 KiB of UTF-8.
const MaxSendMessageBytes = 64 << 10

// Proxy error codes a2a_send returns besides the entry's (glossary "Error
// codes"; the MCP layer turns a *SendError into its error object).
const (
	collabPermissionDenied = "permission_denied"
	collabTooLarge         = "too_large"
)

// Decider is the part of policy.Engine Send uses.
type Decider interface {
	Decide(ctx context.Context, req policy.Request) (policy.Decision, error)
}

// SendRequest is a2a_send's input (a2a.md "a2a_send (MCP tool)"): the
// target Agent ("ns/name", or a bare name in the caller's namespace), an
// optional session of that Agent to continue, and the message, forwarded
// exactly as given.
type SendRequest struct {
	Agent     string
	SessionID string
	Message   string
}

// SendResult is a2a_send's result. SessionID is always set; QueuePosition
// only when Queued.
type SendResult struct {
	MessageID     string `json:"message_id"`
	SessionID     string `json:"session_id"`
	Created       bool   `json:"created"`
	Queued        bool   `json:"queued"`
	QueuePosition int    `json:"queue_position,omitempty"`
}

// SendError is a failed a2a_send with its proxy error code. The MCP layer
// reads Code, Retryable and Details. A loop-guard refusal is a *QuotaError
// instead.
type SendError struct {
	code      string
	message   string
	retryable bool
	details   map[string]any
}

func (e *SendError) Error() string { return e.message }

// Code is the proxy error code.
func (e *SendError) Code() string { return e.code }

// Retryable is the error object's retryable flag.
func (e *SendError) Retryable() bool { return e.retryable }

// Details is the error object's details, or nil.
func (e *SendError) Details() map[string]any { return e.details }

// NewSendError builds a SendError with the usual retryable value for its
// code (internal and unavailable retry; nothing else does).
func NewSendError(code, message string, details map[string]any) *SendError {
	return &SendError{code: code, message: message, details: details, retryable: code == collabUnavailable || code == collabInternal}
}

func sendError(code, message string) *SendError { return NewSendError(code, message, nil) }

// Name rules for agent (mcp-layer.md "Name resolution"): a Kubernetes
// namespace and an object name, lower case.
var (
	namespaceRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	nameRE      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	// canonicalUUID is a session ID as kagent writes it.
	canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// parseAgent resolves agent to namespace and name; a bare name is in the
// caller's namespace.
func parseAgent(agent, callerNamespace string) (namespace, name string, ok bool) {
	namespace, name, found := strings.Cut(agent, "/")
	if !found {
		namespace, name = callerNamespace, agent
	}
	return namespace, name, namespaceRE.MatchString(namespace) && nameRE.MatchString(name)
}

// validateSend is step 2: the arguments.
func validateSend(req SendRequest, callerNamespace string) (namespace, name string, err *SendError) {
	namespace, name, ok := parseAgent(req.Agent, callerNamespace)
	switch {
	case !ok:
		return "", "", sendError(collabInvalidArgument, fmt.Sprintf("agent %q is not namespace/name or a bare name", req.Agent))
	case req.SessionID != "" && !canonicalUUID.MatchString(req.SessionID):
		return "", "", sendError(collabInvalidArgument, fmt.Sprintf("session_id %q is not a canonical lower-case UUID", req.SessionID))
	case req.Message == "":
		return "", "", sendError(collabInvalidArgument, "message is empty")
	case !utf8.ValidString(req.Message):
		return "", "", sendError(collabInvalidArgument, "message is not valid UTF-8")
	case len(req.Message) > MaxSendMessageBytes:
		e := sendError(collabTooLarge, fmt.Sprintf("message is %d bytes, more than the %d-byte limit", len(req.Message), MaxSendMessageBytes))
		e.details = map[string]any{"limit": "message"}
		return "", "", e
	}
	return namespace, name, nil
}

// Send is a2a_send (a2a.md "a2a_send (MCP tool)"): it sends req.Message from
// the caller session p to req.Agent, in a new session or in req.SessionID,
// and returns once the message is enqueued. Any failure stops it and nothing
// is sent. The steps, in order:
//
//  1. the caller is p, already authenticated;
//  2. validate (invalid_argument, too_large);
//  3. the target Agent from the Agent cache (not_found);
//  4. with session_id, LookupSession: unknown or another Agent's session is
//     not_found;
//  5. policy send on the target Agent (permission_denied);
//  6. the loop guard's depth check (quota_exceeded);
//  7. without session_id: reserve the fan-out (quota_exceeded), then
//     CreateSession, waiting up to a2a.createTimeout (unavailable, and the
//     fan-out is released), then provenance, then enqueue; with session_id,
//     enqueue.
//
// ctx carries the mcp.tool/a2a_send span: Send adds collab.message_id,
// collab.target_agent and collab.target_session_id to it, and a2a.enqueue
// is its child. A loop-guard refusal is reported to the live view as a
// refused edge. Errors are *SendError or *QuotaError.
func (f *Forwarder) Send(ctx context.Context, p identity.Principal, req SendRequest) (SendResult, error) {
	if f.agents == nil || f.sessions == nil || f.policy == nil {
		return SendResult{}, sendError(collabInternal, "a2a_send is not wired in this proxy")
	}
	span := trace.SpanFromContext(ctx)
	caller := Endpoint{Agent: p.Agent.Namespace + "/" + p.Agent.Name, Session: p.SessionID}

	namespace, name, verr := validateSend(req, p.Agent.Namespace)
	if verr != nil {
		return SendResult{}, verr
	}
	target := namespace + "/" + name
	messageID := uuid.New()
	span.SetAttributes(attribute.String(AttrMessageID, messageID.String()), attribute.String(AttrTargetAgent, target))

	if _, err := f.agents.GetAgentMeta(ctx, namespace, name); err != nil {
		if errors.Is(err, reconciler.ErrNotFound) {
			return SendResult{}, sendError(collabNotFound, "agent "+target+" not found")
		}
		return SendResult{}, sendError(collabUnavailable, "agent cache unavailable")
	}

	var known *identity.SessionInfo
	if req.SessionID != "" {
		info, err := f.sessions.LookupSession(ctx, identity.AgentRef{Namespace: namespace, Name: name}, req.SessionID)
		if err != nil {
			var ie *identity.Error
			if errors.As(err, &ie) && ie.Code == identity.CodeNotFound {
				return SendResult{}, sendError(collabNotFound, "session "+req.SessionID+" not found for agent "+target)
			}
			return SendResult{}, sendError(collabUnavailable, "session lookup unavailable")
		}
		known = &info
		span.SetAttributes(attribute.String(AttrTargetSessionID, req.SessionID))
	}

	d, err := f.policy.Decide(ctx, policy.Request{
		Subject: policy.Subject{
			SessionID: p.SessionID, Namespace: p.Agent.Namespace, Name: p.Agent.Name, UID: p.Agent.UID, Labels: p.Agent.Labels,
		},
		Primitive: policy.PrimitiveA2A, Kind: reconciler.KindAgent, Namespace: namespace, Name: name, Verb: policy.VerbSend,
	})
	switch {
	case errors.Is(err, policy.ErrNotFound):
		return SendResult{}, sendError(collabNotFound, "agent "+target+" not found")
	case err != nil:
		return SendResult{}, sendError(collabInternal, "policy check failed")
	case !d.Allowed:
		e := sendError(collabPermissionDenied, caller.Agent+" may not send to Agent "+target)
		e.details = map[string]any{"kind": reconciler.KindAgent, "namespace": namespace, "name": name, "verb": policy.VerbSend}
		return SendResult{}, e
	}

	chain := f.guard.Chain(caller)
	m := Message{
		ID: messageID, Kind: KindSend, From: caller, To: Endpoint{Agent: target, Session: req.SessionID},
		Body: req.Message, ReplyTo: caller, Hop: chain.Hop, Root: chain.Root,
	}
	if err := f.guard.CheckDepth(m); err != nil {
		f.refused(ctx, m, err)
		return SendResult{}, err
	}

	traceID := span.SpanContext().TraceID().String()
	created := false
	if req.SessionID == "" {
		release, err := f.guard.ReserveFanout(chain.Root, 1)
		if err != nil {
			f.refused(ctx, m, err)
			return SendResult{}, err
		}
		readable := calleeSessionName(p.Agent.Name, name, messageID)
		id, serr := f.createSession(ctx, namespace, name, messageID, readable)
		if serr != nil {
			release()
			return SendResult{}, serr
		}
		m.To.Session, created = id, true
		span.SetAttributes(attribute.String(AttrTargetSessionID, id))
		f.recordCaller(ctx, caller, traceID)
		if _, _, err := f.prov.Record(ctx, SessionRecord{
			SessionID: id, Agent: target, Name: readable, CreatedByProxy: true,
			Parent: caller.Session, Root: chain.Root, Depth: f.prov.ChildDepth(caller.Session), Role: RoleCallee,
		}, traceID); err != nil {
			return SendResult{}, sendError(collabInternal, "CreateSession returned no session ID")
		}
	} else {
		f.recordCaller(ctx, caller, traceID)
		// A session the proxy first sees as a target is recorded as found,
		// so the live view has its node (a2a.md "Provenance records").
		_, _, _ = f.prov.Record(ctx, SessionRecord{
			SessionID: known.ID, Agent: target, Name: known.Name, Root: known.ID, Role: RoleExternal,
		}, traceID)
	}

	pos, err := f.Enqueue(ctx, m)
	if err != nil {
		return SendResult{}, sendError(collabInternal, "the message could not be enqueued")
	}
	return SendResult{
		MessageID: messageID.String(), SessionID: m.To.Session, Created: created, Queued: pos > 0, QueuePosition: pos,
	}, nil
}

// calleeSessionName is the readable name of a session a2a_send creates
// (a2a.md "Session names"): "collab: <caller-agent> → <agent> <first 8 of
// message_id>", with Agent names without their namespace.
func calleeSessionName(callerAgent, agent string, messageID uuid.UUID) string {
	return "collab: " + callerAgent + " → " + agent + " " + messageID.String()[:8]
}

// createSession creates the callee session as the owner, waiting up to
// a2a.createTimeout (a2a.md "Errors": the Agent gone is not_found, not ready
// failed_precondition, no answer in time or anything else unavailable).
func (f *Forwarder) createSession(ctx context.Context, namespace, name string, messageID uuid.UUID, readable string) (string, *SendError) {
	cctx, cancel := context.WithTimeout(ctx, f.cfg.CreateTimeout)
	defer cancel()
	sess, err := f.ctrl.CreateSession(cctx, kagent.CreateSessionRequest{
		Namespace: namespace, Agent: name, RequestID: messageID.String(), Name: readable,
	})
	if err != nil {
		if cctx.Err() != nil {
			return "", sendError(collabUnavailable, "CreateSession did not answer within a2a.createTimeout")
		}
		switch status.Code(err) {
		case grpccodes.NotFound:
			return "", sendError(collabNotFound, "agent "+namespace+"/"+name+" not found by the controller")
		case grpccodes.FailedPrecondition:
			return "", sendError(collabFailedPrecondition, "agent "+namespace+"/"+name+" is not ready")
		default:
			return "", sendError(collabUnavailable, "CreateSession unavailable ("+status.Code(err).String()+")")
		}
	}
	if sess.GetId() == "" {
		return "", sendError(collabInternal, "CreateSession returned no session ID")
	}
	return sess.GetId(), nil
}

// recordCaller gives a caller session the proxy has never seen (a kagent UI
// chat) its own provenance record, as a root, before its message is
// enqueued: the automatic reply then lands on a session the live view knows.
// A known session is left as it is.
func (f *Forwarder) recordCaller(ctx context.Context, caller Endpoint, traceID string) {
	if _, ok := f.records.Session(caller.Session); ok {
		return
	}
	_, _, _ = f.prov.Record(ctx, SessionRecord{
		SessionID: caller.Session, Agent: caller.Agent, Root: caller.Session, Role: RoleExternal,
	}, traceID)
}

// refused reports a send the loop guard refused to the live view: one edge
// in status refused with the limit, and its text for
// GET /ui/api/messages/{id}. Nothing is enqueued or sent.
func (f *Forwarder) refused(ctx context.Context, m Message, err error) {
	var qe *QuotaError
	if !errors.As(err, &qe) {
		return
	}
	traceID := trace.SpanContextFromContext(ctx).TraceID().String()
	now := f.clock.Now()
	edge := edgeFor(m, liveview.Preview(m.Body), traceID, now)
	edge.Status = liveview.StatusRefused
	edge.LoopGuard = &liveview.LoopGuard{Limit: qe.Limit, Value: qe.Value, Max: qe.Max, RootID: qe.RootID}
	f.sink.Message(liveview.Message{ID: m.ID.String(), Text: Envelope(m) + "\n\n" + m.Body, TraceID: traceID})
	f.sink.Edge(edge)
}
