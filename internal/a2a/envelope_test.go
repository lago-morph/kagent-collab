package a2a

import (
	"encoding/json"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// partType is kagent's part-type metadata key (kagent v1.0.1
// go/api/a2a/metadata.go PartTypeMetadataKey).
const partType = "kagent.dev/a2a/part-type"

// A reply's function_call and function_response data parts go out as text
// parts holding their data JSON byte for byte, with their metadata; text
// parts go out as the same parts; the record keeps the parts as they are.
func TestOutgoingReplyToolPartsAsText(t *testing.T) {
	callJSON := `{"args":{"big":123456789012345678901234567890, "ratio":1.50},"id":"call-1","name":"collab_whoami"}`
	respJSON := `{"id":"call-1","name":"collab_whoami","response":{"s":"<a&b>\n"}}`
	call := a2a.NewDataPart(json.RawMessage(callJSON))
	call.SetMeta(partType, "function_call")
	resp := a2a.NewDataPart(json.RawMessage(respJSON))
	resp.SetMeta(partType, "function_response")
	resp.MediaType = "application/json"
	pre, answer := a2a.NewTextPart("Let me check. "), a2a.NewTextPart("You are echo-b.")
	parts := []*a2a.Part{pre, call, resp, answer}

	reply, err := NewReply(validSend(), "task-1", parts)
	if err != nil {
		t.Fatal(err)
	}
	out := Outgoing(reply)
	if len(out.Parts) != 5 || out.Parts[0].Text() != Envelope(reply) {
		t.Fatalf("outgoing parts %+v", out.Parts)
	}
	if out.Parts[1] != pre || out.Parts[4] != answer {
		t.Fatal("text parts are not the callee's own parts")
	}
	for i, c := range []struct {
		json, kind, mediaType string
	}{{callJSON, "function_call", ""}, {respJSON, "function_response", "application/json"}} {
		got := out.Parts[i+2]
		if got.Text() != c.json || got.Data() != nil {
			t.Fatalf("part %d went out as %+v, want text %s", i+2, got, c.json)
		}
		if got.Metadata[partType] != c.kind || got.MediaType != c.mediaType || len(got.Metadata) != 1 {
			t.Fatalf("part %d metadata %v media type %q", i+2, got.Metadata, got.MediaType)
		}
	}
	// On the wire: {"text": <the JSON as a string>, ...}.
	b, err := json.Marshal(out.Parts[2])
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(b, &wire); err != nil || wire.Text != callJSON {
		t.Fatalf("wire part %s (%v)", b, err)
	}

	// The callee's parts and the record are unchanged.
	if string(call.Data().(json.RawMessage)) != callJSON || string(resp.Data().(json.RawMessage)) != respJSON {
		t.Fatal("the callee's data parts changed")
	}
	rec := RecordedParts(reply)
	if len(rec) != 5 || rec[0].Text() != Envelope(reply) {
		t.Fatalf("recorded parts %+v", rec)
	}
	for i, p := range parts {
		if rec[i+1] != p {
			t.Fatalf("recorded part %d is not the callee's own part", i)
		}
	}
	// The display text is the text parts only, as before.
	if got := displayText(reply, out); got != Envelope(reply)+"\n\nLet me check. You are echo-b." {
		t.Fatalf("display text %q", got)
	}
}

// A data part built in Go (not read from kagent) is marshalled.
func TestDeliveredPartGoValue(t *testing.T) {
	p := DeliveredPart(a2a.NewDataPart(map[string]any{"k": 1}))
	if p.Text() != `{"k":1}` {
		t.Fatalf("text %q", p.Text())
	}
	if DeliveredPart(nil) != nil {
		t.Fatal("nil part")
	}
}
