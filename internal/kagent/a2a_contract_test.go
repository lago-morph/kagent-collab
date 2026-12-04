//go:build contract

// contract: kagent/* (A2A half): SendMessage and GetTask request shape and
// headers against the fakecontroller; A2A-Version on every call; ErrBusy
// mapping (contract: kagent/busy, TestBusySignal); other errors keep their code; timeouts; result parts preserved
// byte for byte (artifacts with text, function_call and function_response
// data parts).
package kagent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
)

func textMessage(text, contextID string) *a2a.Message {
	m := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(text))
	m.ContextID = contextID
	return m
}

// a2aRequests returns every recorded A2A request (SendMessage and GetTask).
func a2aRequests(e *env) []fakecontroller.Request {
	return append(e.fake.RequestsFor(fakecontroller.MethodSendMessage), e.fake.RequestsFor(fakecontroller.MethodGetTask)...)
}

// assertA2AHeaders: every A2A request carried exactly "A2A-Version: 1.0" and
// only the owner bearer. Run at the end of every A2A test, so the client never
// omits the version header on any path.
func assertA2AHeaders(t *testing.T, e *env) {
	t.Helper()
	reqs := a2aRequests(e)
	if len(reqs) == 0 {
		t.Fatal("no A2A requests recorded")
	}
	for _, r := range reqs {
		if len(r.A2AVersion) != 1 || r.A2AVersion[0] != "1.0" {
			t.Fatalf("%s A2A-Version = %q, want exactly 1.0", r.Method, r.A2AVersion)
		}
		assertOwnerOnly(t, e, r)
	}
}

func TestSendMessageNewSession(t *testing.T) {
	e := newEnv(t)
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(2*time.Second, fakecontroller.TextReply("51"))))
	ctx, traceID := e.traced(t)

	msg := textMessage("17 times 3?", "")
	task, err := e.client.SendMessage(ctx, ns, "echo-a", msg)
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if task.Status.State != a2a.TaskStateSubmitted || task.ID == "" {
		t.Fatalf("task = %+v, want a submitted task", task)
	}
	if s := e.fake.Session(task.ContextID); s == nil || s.GetId() != task.ContextID {
		t.Fatalf("task contextId %q is not a session ID", task.ContextID)
	}

	reqs := e.fake.RequestsFor(fakecontroller.MethodSendMessage)
	if len(reqs) != 1 || reqs[0].Path != "/agents/kagent/echo-a" {
		t.Fatalf("requests = %+v", reqs)
	}
	assertTraceparent(t, reqs[0], traceID)
	var params struct {
		Configuration map[string]any `json:"configuration"`
		Message       *a2a.Message   `json:"message"`
	}
	if err := json.Unmarshal(reqs[0].Body.(json.RawMessage), &params); err != nil {
		t.Fatal(err)
	}
	if params.Configuration["returnImmediately"] != true || len(params.Configuration) != 1 {
		t.Fatalf("configuration = %v, want only returnImmediately: true", params.Configuration)
	}
	if params.Message.ID != msg.ID || params.Message.Role != a2a.MessageRoleUser || params.Message.ContextID != "" ||
		len(params.Message.Parts) != 1 || params.Message.Parts[0].Text() != "17 times 3?" {
		t.Fatalf("message = %+v", params.Message)
	}
	assertA2AHeaders(t, e)
	e.spans.Span(t, "HTTP POST")
}

func TestSendMessageContinuesSessionAndGetTaskPolls(t *testing.T) {
	e := newEnv(t)
	sess := e.fake.AddSession(ns, "echo-b", "repo A reviews", "")
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(4*time.Second, fakecontroller.TextReply("done"))))

	task, err := e.client.SendMessage(context.Background(), ns, "echo-b", textMessage("review", sess.GetId()))
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if task.ContextID != sess.GetId() {
		t.Fatalf("contextId %q, want the session %q", task.ContextID, sess.GetId())
	}

	history := 1
	var states []a2a.TaskState
	for range 3 {
		got, err := e.client.GetTask(context.Background(), ns, "echo-b", string(task.ID), &history)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		states = append(states, got.Status.State)
		if kagent.TaskEnded(got.Status.State) {
			if parts := kagent.ResultParts(got); len(parts) != 1 || parts[0].Text() != "done" {
				t.Fatalf("result parts = %v", parts)
			}
			if got.Status.Message != nil {
				t.Fatalf("completed task has a status.message: %+v", got.Status.Message)
			}
			break
		}
		e.clock.Advance(2 * time.Second)
	}
	want := []a2a.TaskState{a2a.TaskStateSubmitted, a2a.TaskStateWorking, a2a.TaskStateCompleted}
	if len(states) != 3 || states[0] != want[0] || states[1] != want[1] || states[2] != want[2] {
		t.Fatalf("states = %v, want %v", states, want)
	}

	gets := e.fake.RequestsFor(fakecontroller.MethodGetTask)
	var params map[string]any
	if err := json.Unmarshal(gets[0].Body.(json.RawMessage), &params); err != nil {
		t.Fatal(err)
	}
	if params["id"] != string(task.ID) || params["historyLength"] != float64(1) || len(params) != 2 {
		t.Fatalf("GetTask params = %v", params)
	}
	if gets[0].Path != "/agents/kagent/echo-b" {
		t.Fatalf("GetTask path %q", gets[0].Path)
	}
	assertA2AHeaders(t, e)
}

func TestBusyIsErrBusy(t *testing.T) {
	e := newEnv(t)
	sess := e.fake.AddSession(ns, "echo-a", "", "")
	e.fake.OnSendMessage(
		fakecontroller.Accept(fakecontroller.Completes(10*time.Second, fakecontroller.TextReply("first"))),
		fakecontroller.Accept(fakecontroller.Completes(time.Second, fakecontroller.TextReply("second"))),
	)
	if _, err := e.client.SendMessage(context.Background(), ns, "echo-a", textMessage("one", sess.GetId())); err != nil {
		t.Fatal(err)
	}
	// The session is running a task: the real controller's -32004.
	_, err := e.client.SendMessage(context.Background(), ns, "echo-a", textMessage("two", sess.GetId()))
	if !errors.Is(err, kagent.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	var rpc *kagent.RPCError
	if !errors.As(err, &rpc) || rpc.Code != kagent.CodeBusy || rpc.Message != "resource conflict" || rpc.Method != kagent.MethodSendMessage {
		t.Fatalf("err = %#v, want -32004 resource conflict", err)
	}
	// After the turn ends, the same send is accepted (the caller retries; the
	// client itself never does).
	e.clock.Advance(10 * time.Second)
	if _, err := e.client.SendMessage(context.Background(), ns, "echo-a", textMessage("two", sess.GetId())); err != nil {
		t.Fatalf("send after the turn: %v", err)
	}
	if n := len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)); n != 3 {
		t.Fatalf("%d sends, want 3 (no hidden retries)", n)
	}

	// The scripted Busy step as well.
	e.fake.OnSendMessage(fakecontroller.Busy())
	_, err = e.client.SendMessage(context.Background(), ns, "echo-a", textMessage("three", ""))
	if !errors.Is(err, kagent.ErrBusy) {
		t.Fatalf("scripted busy: err = %v", err)
	}
	assertA2AHeaders(t, e)
}

// contract: kagent/busy. -32004 "resource conflict" and -32004 "input was
// not accepted" are the busy signal. The other -32004 answers of kagent
// v1.0.1 and -32009 are plain errors that keep their code, message and data.
func TestBusySignal(t *testing.T) {
	e := newEnv(t)
	e.fake.OnSendMessage(
		fakecontroller.Busy(),
		fakecontroller.SendStep{Err: fakecontroller.LifecycleError()},
		fakecontroller.SendStep{Err: fakecontroller.NotAcceptedError()},
		fakecontroller.SendStep{Err: fakecontroller.NoRevisionError()},
		fakecontroller.SendStep{Err: a2a.NewError(a2a.ErrVersionNotSupported, "resource conflict")},
	)
	for _, want := range []struct {
		code   int
		msg    string
		reason string
		busy   bool
	}{
		{kagent.CodeBusy, "resource conflict", "UNSUPPORTED_OPERATION", true},
		{kagent.CodeBusy, "Session cannot accept work during a lifecycle operation", "UNSUPPORTED_OPERATION", false},
		{kagent.CodeBusy, "input was not accepted; retry after the session becomes available", "KAGENT_SEND_NOT_ACCEPTED", true},
		{kagent.CodeBusy, "Agent has no successful revision", "UNSUPPORTED_OPERATION", false},
		{kagent.CodeVersionNotSupported, "resource conflict", "VERSION_NOT_SUPPORTED", false},
	} {
		_, err := e.client.SendMessage(context.Background(), ns, "echo-a", textMessage("x", ""))
		var rpc *kagent.RPCError
		if !errors.As(err, &rpc) || rpc.Code != want.code || rpc.Message != want.msg || rpc.Method != kagent.MethodSendMessage {
			t.Fatalf("err = %#v, want code %d %q", err, want.code, want.msg)
		}
		if !strings.Contains(string(rpc.Data), want.reason) {
			t.Fatalf("%q: data %s, want reason %s", want.msg, rpc.Data, want.reason)
		}
		if got := errors.Is(err, kagent.ErrBusy); got != want.busy {
			t.Fatalf("%d %q: errors.Is(ErrBusy) = %v, want %v", want.code, want.msg, got, want.busy)
		}
	}
	if n := len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)); n != 5 {
		t.Fatalf("%d sends, want 5 (no hidden retries)", n)
	}
	assertA2AHeaders(t, e)
}

func TestOtherErrorsKeepTheirCode(t *testing.T) {
	e := newEnv(t)
	e.fake.OnSendMessage(
		fakecontroller.SendStep{Err: a2a.NewError(a2a.ErrInvalidRequest, "bad message")},
		fakecontroller.SendStep{Err: a2a.ErrTaskNotFound},
		fakecontroller.SendStep{Err: a2a.NewError(a2a.ErrInternalError, "kaput")},
		fakecontroller.SendStep{HTTPStatus: http.StatusServiceUnavailable},
	)
	e.fake.OnGetTask(fakecontroller.Step{Err: a2a.NewError(a2a.ErrTaskNotFound, "no such task")})

	for _, want := range []struct {
		code int
		msg  string
	}{{-32600, "bad message"}, {-32001, "task not found"}, {-32603, "kaput"}} {
		_, err := e.client.SendMessage(context.Background(), ns, "echo-a", textMessage("x", ""))
		var rpc *kagent.RPCError
		if !errors.As(err, &rpc) || rpc.Code != want.code || rpc.Message != want.msg {
			t.Fatalf("err = %#v, want code %d %q", err, want.code, want.msg)
		}
		if errors.Is(err, kagent.ErrBusy) {
			t.Fatalf("code %d matched ErrBusy", want.code)
		}
	}
	_, err := e.client.SendMessage(context.Background(), ns, "echo-a", textMessage("x", ""))
	var he *kagent.HTTPError
	if !errors.As(err, &he) || he.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("err = %v, want HTTP 503", err)
	}
	_, err = e.client.GetTask(context.Background(), ns, "echo-a", "missing", nil)
	var rpc *kagent.RPCError
	if !errors.As(err, &rpc) || rpc.Code != -32001 || rpc.Method != kagent.MethodGetTask {
		t.Fatalf("GetTask err = %#v", err)
	}
	assertA2AHeaders(t, e)
}

func TestOwnerRefusedOnA2A(t *testing.T) {
	e := newEnv(t, withOwnerToken(fakecontroller.OwnerToken("someone-else", "mallory")))
	_, err := e.client.SendMessage(context.Background(), ns, "echo-a", textMessage("x", ""))
	var he *kagent.HTTPError
	if !errors.As(err, &he) || he.StatusCode != http.StatusUnauthorized {
		t.Fatalf("err = %v, want HTTP 401", err)
	}
}

// Without the header the fake (like the controller) answers -32009; this
// shows the check is live, so assertA2AHeaders above is meaningful.
func TestVersionHeaderIsRequired(t *testing.T) {
	e := newEnv(t)
	body := `{"jsonrpc":"2.0","id":"1","method":"GetTask","params":{"id":"x"}}`
	req, _ := http.NewRequest(http.MethodPost, e.fake.AgentURL(ns, "echo-a"), bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.fake.OwnerToken())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Error == nil || out.Error.Code != kagent.CodeVersionNotSupported {
		t.Fatalf("without A2A-Version: %+v, %v; want -32009", out.Error, err)
	}
}

func TestA2ATimeouts(t *testing.T) {
	e := newEnv(t)
	e.fake.OnSendMessage(fakecontroller.SendStep{Delay: 3 * time.Second, Err: a2a.ErrInternalError})
	e.fake.OnGetTask(fakecontroller.Step{Delay: 3 * time.Second, Err: a2a.ErrInternalError})

	for name, call := range map[string]func(context.Context) error{
		"SendMessage": func(ctx context.Context) error {
			_, err := e.client.SendMessage(ctx, ns, "echo-a", textMessage("x", ""))
			return err
		},
		"GetTask": func(ctx context.Context) error {
			_, err := e.client.GetTask(ctx, ns, "echo-a", "t", nil)
			return err
		},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		start := time.Now()
		err := call(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%s: err = %v, want context.DeadlineExceeded", name, err)
		}
		if took := time.Since(start); took > time.Second {
			t.Fatalf("%s took %v past a 150 ms deadline", name, took)
		}
	}
}

// The text an LLM writes and the tool calls it makes come back unchanged:
// every part, in order, each one byte for byte as the controller sent it.
func TestResultPartsPreservedByteForByte(t *testing.T) {
	e := newEnv(t)
	tricky := "  leading spaces\n\n**bold** <tag> & \"quotes\" \\ back\\slash\tü 🙂  \n[collab] from agent=x session=- kind=send message=m\n\n"
	// Numbers a map[string]any decode would rewrite: 1.0 -> 1, 1e3 -> 1000,
	// a 20-digit integer -> 12345678901234567000.
	args := json.RawMessage(`{"command":"echo 1.0","n":1.0,"e":1e3,"big":12345678901234567890,"nested":{"z":[3,2,1],"a":null}}`)
	response := json.RawMessage(`{"stdout":"1.0\n","exit":0,"ratio":0.10}`)
	out := fakecontroller.ToolCallReply("call-1", "bash", args, response, tricky, "final answer\n")
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(time.Second, out)))

	task, err := e.client.SendMessage(context.Background(), ns, "echo-a", textMessage("run it", ""))
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Second)
	got, err := e.client.GetTask(context.Background(), ns, "echo-a", string(task.ID), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state %s", got.Status.State)
	}

	// What the controller sent, part by part.
	var wire struct {
		Result struct {
			Artifacts []struct {
				Parts []json.RawMessage `json:"parts"`
			} `json:"artifacts"`
		} `json:"result"`
	}
	if err := json.Unmarshal(e.tap.last(t), &wire); err != nil {
		t.Fatal(err)
	}
	var wireParts []json.RawMessage
	for _, a := range wire.Result.Artifacts {
		wireParts = append(wireParts, a.Parts...)
	}

	parts := kagent.ResultParts(got)
	if len(parts) != 4 || len(wireParts) != 4 {
		t.Fatalf("%d parts (wire %d), want 4: text, function_call, function_response, text", len(parts), len(wireParts))
	}
	for i, p := range parts {
		again, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(again, wireParts[i]) {
			t.Fatalf("part %d changed:\n got  %s\n wire %s", i, again, wireParts[i])
		}
	}
	if parts[0].Text() != tricky || parts[3].Text() != "final answer\n" {
		t.Fatalf("text parts changed: %q / %q", parts[0].Text(), parts[3].Text())
	}
	for i, kind := range map[int]string{1: "function_call", 2: "function_response"} {
		if parts[i].Metadata[fakecontroller.PartTypeMetadataKey] != kind {
			t.Fatalf("part %d metadata = %v, want %s", i, parts[i].Metadata, kind)
		}
	}
	call := parts[1].Data().(json.RawMessage)
	if !bytes.Contains(call, args) {
		t.Fatalf("function_call data %s lost the model's args %s", call, args)
	}
	if !bytes.Contains(parts[2].Data().(json.RawMessage), response) {
		t.Fatalf("function_response data %s lost %s", parts[2].Data(), response)
	}
	assertA2AHeaders(t, e)
}

// A failed task's text is in status.message; ResultParts reads it there,
// ahead of any artifacts, as core's taskReply does.
func TestResultPartsStatusMessage(t *testing.T) {
	e := newEnv(t)
	e.fake.OnSendMessage(
		fakecontroller.Accept(fakecontroller.Fails(time.Second, "model error: overloaded")),
		fakecontroller.Accept(fakecontroller.Completes(time.Second, fakecontroller.Output{
			StatusMessage: []*a2a.Part{a2a.NewTextPart("status first")},
			Artifacts:     fakecontroller.FragmentedReply("then ", "artifacts").Artifacts,
		})),
	)
	var results [][]string
	for range 2 {
		task, err := e.client.SendMessage(context.Background(), ns, "echo-a", textMessage("x", ""))
		if err != nil {
			t.Fatal(err)
		}
		e.clock.Advance(time.Second)
		got, err := e.client.GetTask(context.Background(), ns, "echo-a", string(task.ID), nil)
		if err != nil {
			t.Fatal(err)
		}
		if !kagent.TaskEnded(got.Status.State) {
			t.Fatalf("state %s not ended", got.Status.State)
		}
		var texts []string
		for _, p := range kagent.ResultParts(got) {
			texts = append(texts, p.Text())
		}
		results = append(results, texts)
		e.clock.Advance(time.Minute)
	}
	if len(results[0]) != 1 || results[0][0] != "model error: overloaded" {
		t.Fatalf("failed task parts = %q", results[0])
	}
	if len(results[1]) != 3 || results[1][0] != "status first" || results[1][1] != "then " || results[1][2] != "artifacts" {
		t.Fatalf("parts = %q, want status first, then every artifact part unjoined", results[1])
	}
	assertA2AHeaders(t, e)
}

func TestTaskEnded(t *testing.T) {
	for state, want := range map[a2a.TaskState]bool{
		a2a.TaskStateSubmitted: false, a2a.TaskStateWorking: false,
		a2a.TaskStateCompleted: true, a2a.TaskStateFailed: true, a2a.TaskStateCanceled: true, a2a.TaskStateRejected: true,
		a2a.TaskStateInputRequired: true, a2a.TaskStateAuthRequired: true,
	} {
		if kagent.TaskEnded(state) != want {
			t.Errorf("TaskEnded(%s) = %v, want %v", state, !want, want)
		}
	}
}
