package a2a

import (
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"

	"kagent-collab/proxy/internal/config"
)

var (
	unitA = Endpoint{Agent: "kagent/echo-a", Session: "11111111-1111-4111-8111-111111111111"}
	unitB = Endpoint{Agent: "kagent/echo-b", Session: "22222222-2222-4222-8222-222222222222"}
)

func validSend() Message {
	return Message{ID: uuid.New(), Kind: KindSend, From: unitA, To: unitB, ReplyTo: unitA, Body: "hi", Hop: 1, Root: unitA.Session}
}

func TestValidate(t *testing.T) {
	reply, err := NewReply(validSend(), "task-1", []*a2a.Part{a2a.NewTextPart("x")})
	if err != nil {
		t.Fatal(err)
	}
	channel := validSend()
	channel.Kind = KindChannel
	channel.Channel = &ChannelRef{Name: "kagent/platform-incidents", InstanceID: "i-1", PublishID: uuid.New()}
	external := validSend()
	external.From, external.ReplyTo = External, External
	externalParts := external
	externalParts.Body, externalParts.Parts = "", []*a2a.Part{a2a.NewTextPart("x"), a2a.NewDataPart(map[string]any{"k": 1})}
	for name, m := range map[string]Message{"send": validSend(), "reply": reply, "channel": channel, "external send": external, "external send with parts": externalParts} {
		if err := m.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	bad := map[string]struct {
		mod  func(*Message)
		want string
	}{
		"no ID":                  {func(m *Message) { m.ID = uuid.Nil }, "ID is not set"},
		"unknown kind":           {func(m *Message) { m.Kind = "notify" }, `unknown Kind "notify"`},
		"target without session": {func(m *Message) { m.To.Session = "" }, "To"},
		"target external":        {func(m *Message) { m.To = External }, "To"},
		"bare agent name":        {func(m *Message) { m.From.Agent = "echo-a" }, "From"},
		"negative hop":           {func(m *Message) { m.Hop = -1 }, "negative"},
		"send without ReplyTo":   {func(m *Message) { m.ReplyTo = Endpoint{} }, "needs ReplyTo"},
		"send with parts":        {func(m *Message) { m.Parts = []*a2a.Part{a2a.NewTextPart("x")} }, "Parts only from the external entry"},
		"external parts and body": {func(m *Message) {
			m.From, m.ReplyTo, m.Parts = External, External, []*a2a.Part{a2a.NewTextPart("x")}
		}, "Parts only from the external entry"},
		"external empty parts": {func(m *Message) {
			m.From, m.ReplyTo, m.Body, m.Parts = External, External, "", []*a2a.Part{}
		}, "Parts only from the external entry"},
		"send with in_reply_to": {func(m *Message) { m.InReplyTo = uuid.New() }, "has no InReplyTo or TaskID"},
		"send with channel":     {func(m *Message) { m.Channel = &ChannelRef{} }, "kind=send has no Channel"},
		"channel without ref":   {func(m *Message) { m.Kind = KindChannel }, "kind=channel needs Channel"},
		"reply without task":    {func(m *Message) { *m = reply; m.TaskID = "" }, "needs InReplyTo and TaskID"},
		"reply with body":       {func(m *Message) { *m = reply; m.Body = "x" }, "has no Body"},
		"reply from external":   {func(m *Message) { *m = reply; m.From = External }, "callee"},
		"reply with reply-to":   {func(m *Message) { *m = reply; m.ReplyTo = unitA }, "has no Body, Channel or ReplyTo"},
	}
	for name, c := range bad {
		m := validSend()
		c.mod(&m)
		err := m.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", name, err, c.want)
		}
	}
}

func TestNewReply(t *testing.T) {
	parts := []*a2a.Part{a2a.NewTextPart("a"), a2a.NewDataPart(map[string]any{"k": 1})}
	send := validSend()
	r, err := NewReply(send, "task-9", parts)
	if err != nil {
		t.Fatal(err)
	}
	if r.Kind != KindReply || r.From != send.To || r.To != send.ReplyTo || r.InReplyTo != send.ID || r.TaskID != "task-9" ||
		r.Hop != send.Hop || r.Root != send.Root || r.ID == send.ID || r.ReplyTo != (Endpoint{}) {
		t.Fatalf("reply %+v", r)
	}
	if len(r.Parts) != 2 || r.Parts[0] != parts[0] || r.Parts[1] != parts[1] {
		t.Fatal("the reply's parts are not the callee's own parts")
	}

	// A channel delivery's reply answers the publish, not the delivery.
	ch := validSend()
	ch.Kind = KindChannel
	ch.Channel = &ChannelRef{Name: "kagent/edge-incidents", InstanceID: "i", PublishID: uuid.New()}
	r, _ = NewReply(ch, "t", nil)
	if r.InReplyTo != ch.Channel.PublishID || ch.MessageID() != ch.Channel.PublishID {
		t.Fatalf("channel reply in_reply_to %s, want the publish %s", r.InReplyTo, ch.Channel.PublishID)
	}

	// An external send's reply goes back to the external caller.
	ext := validSend()
	ext.From, ext.ReplyTo = External, External
	r, _ = NewReply(ext, "t", nil)
	if !r.To.IsExternal() {
		t.Fatalf("external reply to %+v", r.To)
	}

	if _, err := NewReply(r, "t", nil); err != ErrNoReply {
		t.Fatalf("reply to a reply: %v", err)
	}
}

// Loop-guard arithmetic at the edges, with the default limits.
func TestLoopGuardArithmetic(t *testing.T) {
	cfg := config.Defaults().A2A.LoopGuard
	g := NewLoopGuard(cfg, NewRecords())
	m := validSend()
	m.Hop = cfg.MaxDepth
	if err := g.CheckDepth(m); err != nil {
		t.Fatalf("hop = maxDepth refused: %v", err)
	}
	m.Hop = cfg.MaxDepth + 1
	if err := g.CheckDepth(m); err == nil {
		t.Fatal("hop = maxDepth + 1 passed")
	}
	if _, err := g.ReserveFanout("r", cfg.MaxFanoutPerRoot); err != nil {
		t.Fatalf("reserve %d: %v", cfg.MaxFanoutPerRoot, err)
	}
	if _, err := g.ReserveFanout("r", 1); err == nil {
		t.Fatal("reserve past the limit passed")
	}
	if release, err := g.ReserveFanout("r", 0); err != nil || release == nil {
		t.Fatal("a reservation of 0 must pass")
	}
}

func TestEnvelopeLine(t *testing.T) {
	m := validSend()
	want := "[collab] from agent=kagent/echo-a session=" + unitA.Session + " kind=send message=" + m.ID.String()
	if got := Envelope(m); got != want {
		t.Fatalf("Envelope = %q, want %q", got, want)
	}
	m.From = External
	if got := Envelope(m); !strings.HasPrefix(got, "[collab] from agent=external session=- kind=send ") {
		t.Fatalf("external Envelope = %q", got)
	}
}
