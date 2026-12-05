package a2a

import (
	"errors"
	"fmt"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/liveview"
)

// Kind is a message kind (glossary "message kind").
type Kind string

// The three message kinds. The values are the live view's edge kinds.
const (
	// KindSend is an a2a_send, or a request through the external entry.
	KindSend Kind = liveview.KindSend
	// KindReply is an automatic reply. It never earns a reply.
	KindReply Kind = liveview.KindReply
	// KindChannel is a channel delivery (phase 3, channels).
	KindChannel Kind = liveview.KindChannel
)

// ExternalAgent is the sender Agent the caller envelope names for the
// external entry: "agent=external session=-".
const ExternalAgent = "external"

// Endpoint is one end of a message: an Agent ("namespace/name") and one of
// its sessions. External is the external entry's caller, which has no
// session.
type Endpoint struct {
	Agent   string // "namespace/name", or ExternalAgent
	Session string // session ID; "" for External
}

// External is the sender (and reply target) of external-entry messages: the
// visualizer, the demo controls or an agentgateway client.
var External = Endpoint{Agent: ExternalAgent}

// IsExternal reports whether e is the external caller.
func (e Endpoint) IsExternal() bool { return e.Agent == ExternalAgent }

// AgentRef splits Agent into namespace and name.
func (e Endpoint) AgentRef() (namespace, name string) {
	namespace, name, _ = strings.Cut(e.Agent, "/")
	return namespace, name
}

func (e Endpoint) validSession() bool {
	ns, name := e.AgentRef()
	return ns != "" && name != "" && e.Session != ""
}

// ChannelRef names the channel instance of a kind=channel message (phase 3,
// channels).
type ChannelRef struct {
	Name       string    // the Channel, "namespace/name"
	InstanceID string    // the channel instance
	PublishID  uuid.UUID // the channel_publish message_id, named by the envelope's message= and by every reply's in_reply_to
}

// Message is one message the forwarder delivers (a2a.md "Internal enqueue").
// Build it, check it with Validate, and turn it into the A2A message kagent
// gets with Outgoing.
type Message struct {
	// ID is the A2A message ID, the same on every delivery attempt. For send
	// and reply it is also the message_id; a channel delivery has its own
	// ID, and its message_id is Channel.PublishID (see MessageID).
	ID uuid.UUID
	// Kind is send, reply or channel.
	Kind Kind
	// From is the sender: the calling session, External for the external
	// entry, the callee for a reply, the writer for a channel delivery.
	From Endpoint
	// To is the target session. It always names a session.
	To Endpoint
	// Body is the text after the envelope line, for send and channel. It is
	// model-written or caller-written and is forwarded exactly as given.
	Body string
	// Parts are forwarded verbatim after the envelope part: for kind=reply
	// the callee's result parts (kagent.ResultParts); for an external-entry
	// send whose request was not exactly one plain text part, the request's
	// parts (then Body is empty). A reply's data parts go out as text parts
	// holding their JSON exactly (Outgoing, DeliveredPart); Parts itself is
	// never changed, and the record keeps it as it is.
	Parts []*a2a.Part
	// InReplyTo is, for kind=reply only, the message_id this answers (the
	// publish ID for a channel delivery's reply).
	InReplyTo uuid.UUID
	// TaskID is, for kind=reply only, the callee's task.
	TaskID string
	// ReplyTo is where the automatic reply to this message goes: the sender,
	// or the channel writer. Replies have none; they never earn a reply.
	ReplyTo Endpoint
	// Channel is set on kind=channel only.
	Channel *ChannelRef
	// Hop is the message's position in its chain (glossary "hop"): 0 for the
	// external entry; for a reply, the hop of the message it answers.
	Hop int
	// Root is the root session ID of the chain.
	Root string
	// TraceParent is the a2a.enqueue span context; a2a.deliver is its child.
	TraceParent trace.SpanContext
}

// MessageID is the message_id the envelope names in message=: the ID, or for
// a channel delivery the publish's message_id.
func (m Message) MessageID() uuid.UUID {
	if m.Kind == KindChannel && m.Channel != nil {
		return m.Channel.PublishID
	}
	return m.ID
}

// EarnsReply reports whether the callee's turn output goes back as an
// automatic reply: send and channel messages do, a reply never does.
func (m Message) EarnsReply() bool { return m.Kind == KindSend || m.Kind == KindChannel }

// Validate checks that the fields fit the kind. It never looks at Body or
// Parts content: those are forwarded as they are.
func (m Message) Validate() error {
	var errs []error
	if m.ID == uuid.Nil {
		errs = append(errs, errors.New("ID is not set"))
	}
	if !m.To.validSession() {
		errs = append(errs, fmt.Errorf("To %+v must name an Agent ns/name and a session", m.To))
	}
	if m.Hop < 0 {
		errs = append(errs, fmt.Errorf("Hop %d is negative", m.Hop))
	}
	switch m.Kind {
	case KindSend, KindChannel:
		if !m.From.IsExternal() && !m.From.validSession() {
			errs = append(errs, fmt.Errorf("From %+v must be External or name an Agent ns/name and a session", m.From))
		}
		if m.ReplyTo == (Endpoint{}) {
			errs = append(errs, fmt.Errorf("kind=%s needs ReplyTo", m.Kind))
		}
		if m.InReplyTo != uuid.Nil || m.TaskID != "" {
			errs = append(errs, fmt.Errorf("kind=%s has no InReplyTo or TaskID", m.Kind))
		}
		if m.Parts != nil && (m.Kind != KindSend || !m.From.IsExternal() || m.Body != "" || len(m.Parts) == 0) {
			errs = append(errs, fmt.Errorf("kind=%s has Parts only from the external entry, non-empty and without Body", m.Kind))
		}
		if m.Kind == KindSend && m.Channel != nil {
			errs = append(errs, errors.New("kind=send has no Channel"))
		}
		if m.Kind == KindChannel && (m.Channel == nil || m.Channel.Name == "" || m.Channel.InstanceID == "" || m.Channel.PublishID == uuid.Nil) {
			errs = append(errs, errors.New("kind=channel needs Channel with Name, InstanceID and PublishID"))
		}
	case KindReply:
		if !m.From.validSession() {
			errs = append(errs, fmt.Errorf("a reply's From %+v must be the callee's Agent and session", m.From))
		}
		if m.InReplyTo == uuid.Nil || m.TaskID == "" {
			errs = append(errs, errors.New("kind=reply needs InReplyTo and TaskID"))
		}
		if m.Body != "" || m.Channel != nil || m.ReplyTo != (Endpoint{}) {
			errs = append(errs, errors.New("kind=reply has no Body, Channel or ReplyTo"))
		}
	default:
		errs = append(errs, fmt.Errorf("unknown Kind %q", m.Kind))
	}
	if len(errs) > 0 {
		return fmt.Errorf("a2a: invalid message: %w", errors.Join(errs...))
	}
	return nil
}

// ErrNoReply is returned by NewReply for a message that earns no reply.
var ErrNoReply = errors.New("a2a: a reply never earns a reply")

// NewReply builds the automatic reply to m, a send or channel message whose
// task taskID has ended with the result parts (kagent.ResultParts). The parts
// are kept as they are: same slice elements, order and content, so the
// callee's output is never joined, trimmed or filtered. The reply goes from
// the callee (m.To) to m.ReplyTo, which is External for an external-entry
// send: the caller records that reply instead of enqueueing it. It carries
// m's hop and root, and the loop guard never checks it.
func NewReply(m Message, taskID string, parts []*a2a.Part) (Message, error) {
	if !m.EarnsReply() {
		return Message{}, ErrNoReply
	}
	return Message{
		ID:        uuid.New(),
		Kind:      KindReply,
		From:      m.To,
		To:        m.ReplyTo,
		Parts:     parts,
		InReplyTo: m.MessageID(),
		TaskID:    taskID,
		Hop:       m.Hop,
		Root:      m.Root,
	}, nil
}
