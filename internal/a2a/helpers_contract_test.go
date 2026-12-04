//go:build contract

package a2a_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	a2ago "github.com/a2aproject/a2a-go/v2/a2a"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/reconciler"
	"kagent-collab/proxy/internal/telemetry"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

const ns = "kagent"

// call is one recorded Sink call.
type call struct {
	Kind string // "session", "edge", "message", "turn", "trace", other
	V    any
}

// recordingSink is a liveview.Sink that records every call in order.
type recordingSink struct {
	mu    sync.Mutex
	calls []call
}

func (s *recordingSink) add(kind string, v any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call{kind, v})
}

func (s *recordingSink) Session(v liveview.Session)       { s.add("session", v) }
func (s *recordingSink) Edge(v liveview.Edge)             { s.add("edge", v) }
func (s *recordingSink) Message(v liveview.Message)       { s.add("message", v) }
func (s *recordingSink) Turn(v liveview.Turn)             { s.add("turn", v) }
func (s *recordingSink) KV(v liveview.KvStoreView)        { s.add("kv", v) }
func (s *recordingSink) Objects(v []liveview.ObjectEntry) { s.add("objects", v) }
func (s *recordingSink) Review(v liveview.Review)         { s.add("review", v) }
func (s *recordingSink) Denial(v liveview.Denial)         { s.add("denial", v) }
func (s *recordingSink) Caches(v liveview.DemoCaches)     { s.add("caches", v) }
func (s *recordingSink) Policy(v liveview.Policy)         { s.add("policy", v) }
func (s *recordingSink) Warning(v liveview.Warning)       { s.add("warning", v) }
func (s *recordingSink) Trace(v liveview.RecentTrace)     { s.add("trace", v) }
func (s *recordingSink) all() []call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]call(nil), s.calls...)
}
func (s *recordingSink) kinds() (out []string) {
	for _, c := range s.all() {
		out = append(out, c.Kind)
	}
	return out
}

func sinkOf[T any](s *recordingSink, kind string) []T {
	var out []T
	for _, c := range s.all() {
		if c.Kind == kind {
			out = append(out, c.V.(T))
		}
	}
	return out
}

// env is the entry wired to the fakecontroller through the real kagent
// client (owner credential) and the real owner lookup shim, with a static
// Agent cache, a recording Sink, and spans and log events recorded through
// the OTel globals (tests using it don't run in parallel).
type env struct {
	t      *testing.T
	fake   *fakecontroller.Controller
	entry  *a2a.Entry
	sink   *recordingSink
	spans  *spanrecorder.Recorder
	url    string
	cfg    config.Config
	client *kagent.Client
}

func newEnv(t *testing.T, mod func(*config.Config)) *env {
	t.Helper()
	cfg, err := config.Parse([]byte("phase: 0\n"))
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	cfg.A2A.Watch.PollInterval = 50 * time.Millisecond
	if mod != nil {
		mod(&cfg)
	}
	e := &env{t: t, cfg: cfg, sink: &recordingSink{}}
	e.spans = spanrecorder.New(t)
	e.spans.Install(t)
	prevLog := slog.Default()
	slog.SetDefault(telemetry.NewLogger(e.spans.LoggerProvider, io.Discard))
	t.Cleanup(func() { slog.SetDefault(prevLog) })

	e.fake = fakecontroller.New(t)
	e.fake.AddAgent(fakecontroller.Agent{Namespace: ns, Name: "echo-a"})
	e.fake.AddAgent(fakecontroller.Agent{Namespace: ns, Name: "echo-b"})

	path := t.TempDir() + "/token"
	if err := os.WriteFile(path, []byte(fakecontroller.DefaultOwnerToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	owner, err := identity.NewTokenFileOwner(path)
	if err != nil {
		t.Fatalf("NewTokenFileOwner: %v", err)
	}
	e.client, err = kagent.New(kagent.Config{ControllerAddr: e.fake.Addr(), Owner: owner, IdentityTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("kagent.New: %v", err)
	}
	t.Cleanup(func() { _ = e.client.Close() })

	cache := reconciler.NewStaticCache(
		reconciler.Meta{Namespace: ns, Name: "echo-a", UID: "uid-a"},
		reconciler.Meta{Namespace: ns, Name: "echo-b", UID: "uid-b"},
	)
	// The watches end with the test (the proxy's lifetime in production).
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	e.entry, err = a2a.New(ctx, a2a.Deps{
		Config: cfg.A2A, Controller: e.client, Sessions: identity.NewDirectory(e.client, owner, nil),
		Agents: cache, Sink: e.sink,
	})
	if err != nil {
		t.Fatalf("a2a.New: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle(a2a.Route, e.entry)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	e.url = srv.URL
	return e
}

// rpcResponse is the entry's JSON-RPC response.
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	} `json:"error"`
}

// post sends one raw body to /agents/{ns}/{agent}; it checks HTTP 200.
func (e *env) post(agent, body string, headers http.Header) rpcResponse {
	e.t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.url+"/agents/"+ns+"/"+agent, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("HTTP status %d, want 200", resp.StatusCode)
	}
	var out rpcResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		e.t.Fatalf("decode response: %v", err)
	}
	if out.JSONRPC != "2.0" {
		e.t.Fatalf("jsonrpc = %q", out.JSONRPC)
	}
	return out
}

// sendBody is a SendMessage request with one text part and an optional
// contextId.
func sendBody(t *testing.T, text, contextID string) string {
	t.Helper()
	msg := a2ago.NewMessage(a2ago.MessageRoleUser, a2ago.NewTextPart(text))
	msg.ContextID = contextID
	b, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": "req-1", "method": "SendMessage",
		"params": &a2ago.SendMessageRequest{Message: msg},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// send posts a text message and returns the accepted response Message.
func (e *env) send(agent, text, contextID string) *a2ago.Message {
	e.t.Helper()
	return e.sendRaw(agent, sendBody(e.t, text, contextID))
}

// rpcErr posts a body and returns its JSON-RPC error, failing on success.
func (e *env) rpcErr(agent, body string) (code int, message string, data json.RawMessage) {
	e.t.Helper()
	resp := e.post(agent, body, nil)
	if resp.Error == nil {
		e.t.Fatalf("want a JSON-RPC error, got result %s", resp.Result)
	}
	return resp.Error.Code, resp.Error.Message, resp.Error.Data
}

func collabCode(t *testing.T, data json.RawMessage) string {
	t.Helper()
	var d struct {
		Code string `json:"collab_code"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatalf("error data %s: %v", data, err)
	}
	return d.Code
}

// waitTurnEnd waits for the Sink's turn event with End set for the message
// the entry's response names (collab.message_id); the response has no task.
func (e *env) waitTurnEnd(resp *a2ago.Message) liveview.Turn {
	e.t.Helper()
	messageID := messageIDOf(e.t, resp)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, tr := range sinkOf[liveview.Turn](e.sink, "turn") {
			if tr.MessageID == messageID && tr.End != nil {
				return tr
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("the watcher never ended the turn of message %s; sink: %v", messageID, e.sink.kinds())
	return liveview.Turn{}
}

// messageIDOf is the entry response's collab.message_id.
func messageIDOf(t *testing.T, resp *a2ago.Message) string {
	t.Helper()
	id, _ := resp.Metadata[a2a.MetaMessageID].(string)
	if len(id) != 36 {
		t.Fatalf("response metadata %v has no collab.message_id", resp.Metadata)
	}
	return id
}

// sendParts is a SendMessage request with the given parts and an optional
// contextId.
func sendParts(t *testing.T, contextID string, parts ...*a2ago.Part) string {
	t.Helper()
	msg := a2ago.NewMessage(a2ago.MessageRoleUser, parts...)
	msg.ContextID = contextID
	b, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": "req-1", "method": "SendMessage",
		"params": &a2ago.SendMessageRequest{Message: msg},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// sendRaw posts a body and returns the accepted response Message.
func (e *env) sendRaw(agent, body string) *a2ago.Message {
	e.t.Helper()
	return resultMessage(e.t, e.post(agent, body, nil))
}

// resultMessage is the accepted response Message of an entry response.
func resultMessage(t *testing.T, resp rpcResponse) *a2ago.Message {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("JSON-RPC error %d %s %s", resp.Error.Code, resp.Error.Message, resp.Error.Data)
	}
	var wrapper struct {
		Message *a2ago.Message `json:"message"`
	}
	if err := json.Unmarshal(resp.Result, &wrapper); err != nil || wrapper.Message == nil {
		t.Fatalf("result %s is not {message}: %v", resp.Result, err)
	}
	if string(wrapper.Message.TaskID) != "" {
		t.Fatalf("response has taskId %s; the entry's response names no task", wrapper.Message.TaskID)
	}
	return wrapper.Message
}

// sentMessage decodes the message of a recorded SendMessage request.
func sentMessage(t *testing.T, r fakecontroller.Request) (*a2ago.Message, map[string]any) {
	t.Helper()
	var params struct {
		Configuration map[string]any `json:"configuration"`
		Message       *a2ago.Message `json:"message"`
	}
	if err := json.Unmarshal(r.Body.(json.RawMessage), &params); err != nil {
		t.Fatal(err)
	}
	return params.Message, params.Configuration
}

// assertOwnerA2A checks an A2A request carries exactly the owner bearer and
// A2A-Version: 1.0.
func (e *env) assertOwnerA2A(r fakecontroller.Request) {
	e.t.Helper()
	if len(r.Authorization) != 1 || r.Authorization[0] != "Bearer "+e.fake.OwnerToken() || r.Principal != e.fake.OwnerPrincipalID() {
		e.t.Fatalf("%s authorization = %q principal %q, want exactly the owner bearer", r.Method, r.Authorization, r.Principal)
	}
	if len(r.A2AVersion) != 1 || r.A2AVersion[0] != kagent.A2AVersion {
		e.t.Fatalf("%s A2A-Version = %q, want exactly 1.0", r.Method, r.A2AVersion)
	}
}

// rawTaskParts reads a task from the fake with a plain JSON-RPC GetTask and
// returns its result parts as the controller sent them, in core's taskReply
// order: status.message parts, then every artifact's parts.
func (e *env) rawTaskParts(agent, taskID string) []json.RawMessage {
	e.t.Helper()
	return rawTaskParts(e.t, e.fake, agent, taskID)
}

// rawTaskParts is env.rawTaskParts for any fake controller.
func rawTaskParts(t *testing.T, fake *fakecontroller.Controller, agent, taskID string) []json.RawMessage {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": "x", "method": "GetTask", "params": map[string]any{"id": taskID}})
	req, _ := http.NewRequest(http.MethodPost, fake.AgentURL(ns, agent), bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("A2A-Version", kagent.A2AVersion)
	req.Header.Set("Authorization", "Bearer "+fake.OwnerToken())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Result struct {
			Status struct {
				Message *struct {
					Parts []json.RawMessage `json:"parts"`
				} `json:"message"`
			} `json:"status"`
			Artifacts []struct {
				Parts []json.RawMessage `json:"parts"`
			} `json:"artifacts"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	var parts []json.RawMessage
	if m := out.Result.Status.Message; m != nil {
		parts = append(parts, m.Parts...)
	}
	for _, a := range out.Result.Artifacts {
		parts = append(parts, a.Parts...)
	}
	return parts
}
