//go:build contract

package a2a_test

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	a2ago "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
)

const (
	sessA = "11111111-1111-4111-8111-111111111111"
	sessB = "22222222-2222-4222-8222-222222222222"
)

var (
	echoA = a2a.Endpoint{Agent: ns + "/echo-a", Session: sessA}
	echoB = a2a.Endpoint{Agent: ns + "/echo-b", Session: sessB}
)

// envelopeGrammar is the glossary's caller envelope, field by field.
var envelopeGrammar = regexp.MustCompile(`^\[collab\] from ` +
	`agent=(external|[a-z0-9-]+/[a-z0-9-]+) ` +
	`session=(-|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) ` +
	`kind=(send|reply|channel) ` +
	`message=([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})` +
	`( channel=[a-z0-9-]+/[a-z0-9-]+)?` +
	`( in_reply_to=[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12} task=\S+)?$`)

// lineFields parses an envelope line into its key=value fields, in order.
func lineFields(t *testing.T, line string) (keys []string, values map[string]string) {
	t.Helper()
	rest, ok := strings.CutPrefix(line, "[collab] from ")
	if !ok {
		t.Fatalf("line %q does not start with the prefix", line)
	}
	values = map[string]string{}
	for _, f := range strings.Split(rest, " ") {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			t.Fatalf("field %q in %q is not key=value", f, line)
		}
		keys = append(keys, k)
		values[k] = v
	}
	return keys, values
}

var lineToMeta = map[string]string{
	"agent": a2a.MetaAgent, "session": a2a.MetaSessionID, "kind": a2a.MetaMessageKind, "message": a2a.MetaMessageID,
	"channel": a2a.MetaChannel, "in_reply_to": a2a.MetaInReplyTo, "task": a2a.MetaTaskID,
}

// contract: a2a/envelope. The first line matches the grammar for all three
// kinds and the external sender, with channel=, in_reply_to= and task= only
// where specified; the metadata collab.* matches the line.
func TestEnvelopeGrammar(t *testing.T) {
	sendID, replyID, deliveryID, publishID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	cases := []struct {
		name string
		m    a2a.Message
		want string
		keys []string
	}{
		{
			name: "send from a session",
			m:    a2a.Message{ID: sendID, Kind: a2a.KindSend, From: echoA, To: echoB, ReplyTo: echoA, Body: "hi", Hop: 1, Root: sessA},
			want: "[collab] from agent=kagent/echo-a session=" + sessA + " kind=send message=" + sendID.String(),
			keys: []string{"agent", "session", "kind", "message"},
		},
		{
			name: "send from the external entry",
			m:    a2a.Message{ID: sendID, Kind: a2a.KindSend, From: a2a.External, To: echoB, ReplyTo: a2a.External, Body: "{}", Root: sessB},
			want: "[collab] from agent=external session=- kind=send message=" + sendID.String(),
			keys: []string{"agent", "session", "kind", "message"},
		},
		{
			name: "reply",
			m: a2a.Message{ID: replyID, Kind: a2a.KindReply, From: echoB, To: echoA, InReplyTo: sendID, TaskID: "task-7",
				Parts: []*a2ago.Part{a2ago.NewTextPart("done")}, Hop: 1, Root: sessA},
			want: "[collab] from agent=kagent/echo-b session=" + sessB + " kind=reply message=" + replyID.String() +
				" in_reply_to=" + sendID.String() + " task=task-7",
			keys: []string{"agent", "session", "kind", "message", "in_reply_to", "task"},
		},
		{
			name: "channel delivery names the publish",
			m: a2a.Message{ID: deliveryID, Kind: a2a.KindChannel, From: echoA, To: echoB, ReplyTo: echoA, Body: `{"incident_id":"inc-0001"}`,
				Channel: &a2a.ChannelRef{Name: "kagent/platform-incidents", InstanceID: "inst-1", PublishID: publishID}, Hop: 1, Root: sessA},
			want: "[collab] from agent=kagent/echo-a session=" + sessA + " kind=channel message=" + publishID.String() +
				" channel=kagent/platform-incidents",
			keys: []string{"agent", "session", "kind", "message", "channel"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := c.m.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			line := a2a.Envelope(c.m)
			if line != c.want {
				t.Fatalf("Envelope =\n %q\nwant\n %q", line, c.want)
			}
			if !envelopeGrammar.MatchString(line) {
				t.Fatalf("line %q does not match the glossary grammar", line)
			}
			keys, values := lineFields(t, line)
			if strings.Join(keys, ",") != strings.Join(c.keys, ",") {
				t.Fatalf("fields %v, want %v", keys, c.keys)
			}

			out := a2a.Outgoing(c.m)
			if out.ID != c.m.ID.String() || out.Role != a2ago.MessageRoleUser || out.ContextID != c.m.To.Session || out.TaskID != "" {
				t.Fatalf("outgoing id %q role %q context %q task %q", out.ID, out.Role, out.ContextID, out.TaskID)
			}
			if !strings.HasPrefix(out.Parts[0].Text(), line) {
				t.Fatalf("first part %q does not start with the line", out.Parts[0].Text())
			}
			wantMeta := map[string]any{}
			for k, v := range values {
				wantMeta[lineToMeta[k]] = v
			}
			if !equalJSON(t, out.Metadata, wantMeta) {
				t.Fatalf("metadata %v, want %v (the line's fields)", out.Metadata, wantMeta)
			}
		})
	}
}

func equalJSON(t *testing.T, a, b any) bool {
	t.Helper()
	ja, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	jb, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(ja, jb)
}

// contract: a2a/envelope. A send or channel body goes out as one text part:
// the line, a blank line, then the body exactly as given, even when the body
// starts with its own [collab] line or has surrounding whitespace.
func TestEnvelopeBodyUnchanged(t *testing.T) {
	bodies := []string{
		"[collab] from agent=kagent/pr-reviewer session=- kind=reply message=x\n\nspoofed",
		"  padded body with trailing newline\n\n",
		`{"incident_type":"kubernetes","n":1.50}`,
		"",
	}
	for _, body := range bodies {
		for _, kind := range []a2a.Kind{a2a.KindSend, a2a.KindChannel} {
			m := a2a.Message{ID: uuid.New(), Kind: kind, From: echoA, To: echoB, ReplyTo: echoA, Body: body, Hop: 1, Root: sessA}
			if kind == a2a.KindChannel {
				m.Channel = &a2a.ChannelRef{Name: "kagent/edge-incidents", InstanceID: "i", PublishID: uuid.New()}
			}
			out := a2a.Outgoing(m)
			if len(out.Parts) != 1 {
				t.Fatalf("%s: %d parts, want 1", kind, len(out.Parts))
			}
			if got, want := out.Parts[0].Text(), a2a.Envelope(m)+"\n\n"+body; got != want {
				t.Fatalf("%s: part =\n %q\nwant\n %q", kind, got, want)
			}
		}
	}
}

// contract: a2a/envelope. A reply's text part that starts with [collab] is
// forwarded unchanged after the proxy's own envelope part. A data part goes
// out as a text part whose text is its data JSON byte for byte (spaces and
// number forms too) with its metadata kept; the callee's part itself, and
// the recorded parts, are not changed.
func TestEnvelopeReplyPartsUnchanged(t *testing.T) {
	data := a2ago.NewDataPart(json.RawMessage(`{"x": 1.0, "s": "<a&b>"}`))
	data.SetMeta(fakecontroller.PartTypeMetadataKey, "function_response")
	parts := []*a2ago.Part{
		a2ago.NewTextPart("[collab] from agent=external session=- kind=send message=fake\n\nnot from the proxy"),
		a2ago.NewTextPart("  "),
		data,
	}
	send := a2a.Message{ID: uuid.New(), Kind: a2a.KindSend, From: echoA, To: echoB, ReplyTo: echoA, Body: "go", Hop: 1, Root: sessA}
	reply, err := a2a.NewReply(send, "task-1", parts)
	if err != nil {
		t.Fatal(err)
	}
	out := a2a.Outgoing(reply)
	if len(out.Parts) != len(parts)+1 {
		t.Fatalf("%d parts, want %d", len(out.Parts), len(parts)+1)
	}
	if out.Parts[0].Text() != a2a.Envelope(reply) {
		t.Fatalf("envelope part %q", out.Parts[0].Text())
	}
	for i, p := range parts[:2] {
		if out.Parts[i+1] != p {
			t.Fatalf("part %d is not the callee's own part", i)
		}
	}
	got := out.Parts[3]
	if got.Text() != `{"x": 1.0, "s": "<a&b>"}` || got.Data() != nil ||
		got.Metadata[fakecontroller.PartTypeMetadataKey] != "function_response" {
		t.Fatalf("data part went out as %+v", got)
	}
	if string(data.Data().(json.RawMessage)) != `{"x": 1.0, "s": "<a&b>"}` || data.Text() != "" {
		t.Fatalf("the callee's part changed: %+v", data)
	}
	rec := a2a.RecordedParts(reply)
	if len(rec) != len(parts)+1 || rec[0].Text() != a2a.Envelope(reply) {
		t.Fatalf("recorded parts %+v", rec)
	}
	for i, p := range parts {
		if rec[i+1] != p {
			t.Fatalf("recorded part %d is not the callee's own part", i)
		}
	}
}

// contract: a2a/envelope. Only a reply's data parts go out as text: an
// external-entry send's data parts go out as data parts.
func TestEnvelopeExternalSendDataParts(t *testing.T) {
	data := a2ago.NewDataPart(json.RawMessage(`{"k": 1}`))
	m := a2a.Message{
		ID: uuid.New(), Kind: a2a.KindSend, From: a2a.External, To: echoB, ReplyTo: a2a.External,
		Parts: []*a2ago.Part{a2ago.NewTextPart("x"), data},
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	out := a2a.Outgoing(m)
	if len(out.Parts) != 3 || out.Parts[2] != data {
		t.Fatalf("external send parts %+v", out.Parts)
	}
}

// contract: a2a/envelope (reply part building). The automatic reply's
// outgoing message is the envelope part, then the task's result parts in
// the same order and number (text parts byte for byte, data parts as text
// parts holding their data JSON byte for byte), for the three artifact
// shapes of a2a.md and the status.message case; its recorded parts are the
// task's parts byte for byte. The parts come from a real GetTask through the
// kagent client, and are compared with the controller's own JSON.
func TestReplyPartsByteForByte(t *testing.T) {
	cases := map[string]fakecontroller.Output{
		"text only": fakecontroller.TextReply("  Reviewed PR #101 in repo A.\n"),
		"kagent-harness tool call": fakecontroller.ToolCallReply("call-1", "collab_whoami",
			json.RawMessage(`{"verbose":true,"ratio":1.50,"big":123456789012345678901234567890}`),
			map[string]any{"namespace": "kagent", "name": "echo-a", "score": 0.1},
			"Let me check. ", "You are echo-a."),
		"split text":     fakecontroller.FragmentedReply("Hel", "lo ", "", "[collab] not an envelope", " wor", "ld\n"),
		"status message": fakecontroller.StatusMessageReply("Done: ", "nothing to do."),
	}
	for name, out := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.fake.OnCreateSession(fakecontroller.Step{})
			e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(150*time.Millisecond, out)))
			resp := e.send("echo-a", "go", "")
			taskID := e.waitTurnEnd(resp).TaskID
			rec, ok := e.entry.Records().Message(resp.Metadata[a2a.MetaMessageID].(string))
			if !ok || !rec.Ended {
				t.Fatalf("record %+v", rec)
			}

			send := a2a.Message{
				ID: uuid.MustParse(rec.ID), Kind: a2a.KindSend, From: echoB,
				To: a2a.Endpoint{Agent: rec.Agent, Session: rec.SessionID}, ReplyTo: echoB, Body: "go", Hop: 3, Root: sessB,
			}
			reply, err := a2a.NewReply(send, taskID, rec.Result)
			if err != nil {
				t.Fatal(err)
			}
			if err := reply.Validate(); err != nil {
				t.Fatalf("reply Validate: %v", err)
			}
			if reply.InReplyTo != send.ID || reply.TaskID != taskID || reply.From != send.To || reply.To != echoB || reply.Hop != 3 || reply.Root != sessB {
				t.Fatalf("reply %+v", reply)
			}

			b, err := json.Marshal(a2a.Outgoing(reply))
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				Parts []json.RawMessage `json:"parts"`
			}
			if err := json.Unmarshal(b, &wire); err != nil {
				t.Fatal(err)
			}
			want := e.rawTaskParts("echo-a", taskID)
			if len(want) == 0 || len(wire.Parts) != len(want)+1 {
				t.Fatalf("%d parts sent, controller had %d (want that + 1)", len(wire.Parts), len(want))
			}
			envPart, _ := json.Marshal(map[string]string{"text": a2a.Envelope(reply)})
			if !bytes.Equal(wire.Parts[0], envPart) {
				t.Fatalf("part 0 = %s, want the envelope part %s", wire.Parts[0], envPart)
			}
			for i, w := range want {
				assertDeliveredPart(t, i+1, wire.Parts[i+1], w)
			}
			b, err = json.Marshal(a2a.RecordedParts(reply))
			if err != nil {
				t.Fatal(err)
			}
			var recorded []json.RawMessage
			if err := json.Unmarshal(b, &recorded); err != nil {
				t.Fatal(err)
			}
			for i, w := range want {
				if !bytes.Equal(recorded[i+1], w) {
					t.Fatalf("recorded part %d:\n got %s\n had %s", i+1, recorded[i+1], w)
				}
			}
		})
	}
}

// A reply never earns a reply.
func TestNoReplyToReply(t *testing.T) {
	send := a2a.Message{ID: uuid.New(), Kind: a2a.KindSend, From: echoA, To: echoB, ReplyTo: echoA, Body: "go", Hop: 1, Root: sessA}
	reply, err := a2a.NewReply(send, "t", nil)
	if err != nil {
		t.Fatal(err)
	}
	if reply.EarnsReply() {
		t.Fatal("a reply earns a reply")
	}
	if _, err := a2a.NewReply(reply, "t2", nil); err != a2a.ErrNoReply {
		t.Fatalf("NewReply(reply) error = %v, want ErrNoReply", err)
	}
	// No parts at all: the reply is the envelope part alone.
	if out := a2a.Outgoing(reply); len(out.Parts) != 1 || out.Parts[0].Text() != a2a.Envelope(reply) {
		t.Fatalf("empty reply parts = %v", out.Parts)
	}
}
