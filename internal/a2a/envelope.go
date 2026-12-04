package a2a

import (
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// EnvelopePrefix starts every caller envelope line.
const EnvelopePrefix = "[collab]"

// Caller-envelope metadata keys: the envelope's fields again, in the A2A
// message metadata, with the same values as in the line (a2a.md "Caller
// envelope", glossary "caller envelope").
const (
	MetaAgent       = "collab.agent"        // agent=
	MetaSessionID   = "collab.session_id"   // session=
	MetaMessageKind = "collab.message_kind" // kind=
	// MetaMessageID (message=) is the entry's response key too.
	MetaChannel   = "collab.channel"     // channel=, kind=channel only
	MetaInReplyTo = "collab.in_reply_to" // in_reply_to=, kind=reply only
	MetaTaskID    = "collab.task_id"     // task=, kind=reply only
)

// noSession is the envelope's session= for the external caller.
const noSession = "-"

// envelopeFields are the envelope's fields in line order. Envelope and
// EnvelopeMetadata both come from it, so the line and the metadata can't
// disagree.
func envelopeFields(m Message) [][2]string {
	session := m.From.Session
	if m.From.IsExternal() {
		session = noSession
	}
	fields := [][2]string{
		{"agent", m.From.Agent},
		{"session", session},
		{"kind", string(m.Kind)},
		{"message", m.MessageID().String()},
	}
	if m.Kind == KindChannel && m.Channel != nil {
		fields = append(fields, [2]string{"channel", m.Channel.Name})
	}
	if m.Kind == KindReply {
		fields = append(fields, [2]string{"in_reply_to", m.InReplyTo.String()}, [2]string{"task", m.TaskID})
	}
	return fields
}

var metaKeys = map[string]string{
	"agent": MetaAgent, "session": MetaSessionID, "kind": MetaMessageKind, "message": MetaMessageID,
	"channel": MetaChannel, "in_reply_to": MetaInReplyTo, "task": MetaTaskID,
}

// Envelope is the caller envelope line of m, without a newline:
//
//	[collab] from agent=<ns>/<name> session=<uuid> kind=<send|reply|channel> message=<message_id>[ channel=<ns>/<name>][ in_reply_to=<message_id> task=<task_id>]
//
// The external caller is "agent=external session=-".
func Envelope(m Message) string {
	var b strings.Builder
	b.WriteString(EnvelopePrefix)
	b.WriteString(" from")
	for _, f := range envelopeFields(m) {
		b.WriteString(" ")
		b.WriteString(f[0])
		b.WriteString("=")
		b.WriteString(f[1])
	}
	return b.String()
}

// EnvelopeMetadata is the envelope's fields as A2A message metadata, under
// the Meta* keys, with the line's values.
func EnvelopeMetadata(m Message) map[string]any {
	out := map[string]any{}
	for _, f := range envelopeFields(m) {
		out[metaKeys[f[0]]] = f[1]
	}
	return out
}

// Outgoing is the A2A message the forwarder sends to kagent for m, on every
// attempt (role user, messageId = m.ID, contextId = the target session, the
// envelope metadata):
//   - send and channel: one text part, the envelope line, a blank line, then
//     m.Body exactly as given;
//   - reply, and an external-entry send with Parts (a request that was not
//     exactly one plain text part): the envelope line as a text part of its
//     own, then m.Parts unchanged (the same parts, in the same order, with
//     the same content; data parts keep the JSON they arrived with). N parts
//     go out as N+1 parts.
//
// Nothing model-written is joined, trimmed or filtered, even when it starts
// with its own "[collab]" line: the envelope part is the only addition.
func Outgoing(m Message) *a2a.Message {
	line := Envelope(m)
	var parts a2a.ContentParts
	if m.Kind == KindReply || m.Parts != nil {
		parts = make(a2a.ContentParts, 0, len(m.Parts)+1)
		parts = append(parts, a2a.NewTextPart(line))
		parts = append(parts, m.Parts...)
	} else {
		parts = a2a.ContentParts{a2a.NewTextPart(line + "\n\n" + m.Body)}
	}
	return &a2a.Message{
		ID:        m.ID.String(),
		Role:      a2a.MessageRoleUser,
		ContextID: m.To.Session,
		Parts:     parts,
		Metadata:  EnvelopeMetadata(m),
	}
}
