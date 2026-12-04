package mcp

import (
	"context"
	"encoding/json"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/identity"
)

// ToolA2ASend is the a2a group's one tool (mcp-layer.md "a2a_send").
const ToolA2ASend = "a2a_send"

// A2ASender is the A2A forwarder's a2a_send (a2a.Forwarder.Send). Its errors
// are *a2a.SendError or *a2a.QuotaError, which toError maps by their codes.
type A2ASender interface {
	Send(ctx context.Context, p identity.Principal, req a2a.SendRequest) (a2a.SendResult, error)
}

var _ A2ASender = (*a2a.Forwarder)(nil)

const (
	descA2ASend = "Send a message to another agent. Its answer arrives later as a new message whose envelope " +
		"says in_reply_to=<message_id>; do not wait or poll for it. agent is namespace/name, or a bare name in " +
		"your namespace. Without session_id a new session of that agent is created; with session_id the " +
		"message continues that session of that agent. Returns message_id, session_id, created, queued and, " +
		"when queued, queue_position."

	schemaA2ASend = `{"type":"object","properties":{` +
		`"agent":{"type":"string","pattern":"^([a-z0-9]([-a-z0-9]*[a-z0-9])?/)?[a-z0-9]([-a-z0-9.]*[a-z0-9])?$",` +
		`"description":"The target Agent: namespace/name, or a bare name in your namespace."},` +
		`"session_id":{"type":"string","pattern":"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",` +
		`"description":"Optional. A session of that Agent (a UUID) to continue. Without it a new session is created."},` +
		`"message":{"type":"string","minLength":1,"description":"The message text, at most 64 KiB. It is delivered exactly as written."}` +
		`},"required":["agent","message"],"additionalProperties":false}`
)

func (s *Server) a2aTools() []*tool {
	return []*tool{
		{name: ToolA2ASend, group: config.GroupA2A, description: descA2ASend, schema: mustSchema(schemaA2ASend), run: s.a2aSend},
	}
}

type a2aSendArgs struct {
	Agent     string `json:"agent"`
	SessionID string `json:"session_id"`
	Message   string `json:"message"`
}

// a2aSend dispatches to a2a.Forwarder.Send, which validates, resolves the
// name and runs the step order of a2a.md; the message goes on as written.
func (s *Server) a2aSend(ctx context.Context, p identity.Principal, raw json.RawMessage) (any, error) {
	var args a2aSendArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidArgument("invalid arguments")
	}
	return s.a2a.Send(ctx, p, a2a.SendRequest{Agent: args.Agent, SessionID: args.SessionID, Message: args.Message})
}
