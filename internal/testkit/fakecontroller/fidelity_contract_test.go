//go:build contract

// contract: testkit/fakecontroller-fidelity. The compile-time half is in
// sessions.go (the fake implements the copied kagent server interfaces); this
// smoke test drives each scripted behaviour once.
package fakecontroller_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
)

const traceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

// fakeClock is a settable clock for task states.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func ownerCtx(c *fakecontroller.Controller) context.Context {
	return metadata.AppendToOutgoingContext(context.Background(),
		"authorization", "Bearer "+c.OwnerToken(), "traceparent", traceparent)
}

func setup(t *testing.T, opts ...fakecontroller.Option) (*fakecontroller.Controller, apiv1.SessionServiceClient, apiv1.AgentIdentityServiceClient) {
	c := fakecontroller.New(t, opts...)
	c.AddAgent(fakecontroller.Agent{Namespace: "kagent", Name: "echo-a", UID: "uid-echo-a",
		Labels: map[string]string{"team": "a"}, Annotations: map[string]string{"collab.kagent.dev/access": "open"}})
	c.AddAgent(fakecontroller.Agent{Namespace: "kagent", Name: "echo-b"})
	conn := c.Dial(t)
	return c, apiv1.NewSessionServiceClient(conn), apiv1.NewAgentIdentityServiceClient(conn)
}

func wantCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if got := status.Code(err); got != want {
		t.Fatalf("code = %v (%v), want %v", got, err, want)
	}
}

func TestOwnerAuthTrustedProxyOnly(t *testing.T) {
	c, sessions, _ := setup(t)
	call := func(md ...string) error {
		ctx := metadata.AppendToOutgoingContext(context.Background(), md...)
		_, err := sessions.ListSessions(ctx, &apiv1.ListSessionsRequest{Page: &apiv1.PageRequest{Limit: 1}})
		return err
	}
	wantCode(t, call("x-user-id", "admin@kagent.dev"), codes.Unauthenticated)
	wantCode(t, call("authorization", "Bearer "+c.OwnerToken(), "authorization", "Bearer "+c.OwnerToken()), codes.Unauthenticated)
	wantCode(t, call("authorization", "Basic abc"), codes.Unauthenticated)
	wantCode(t, call("authorization", "Bearer not-a-jwt"), codes.Unauthenticated)
	wantCode(t, call("authorization", "Bearer "+fakecontroller.TokenWithClaims(map[string]any{"iss": fakecontroller.OwnerIssuer})), codes.Unauthenticated)
	expired := fakecontroller.TokenWithClaims(map[string]any{"iss": fakecontroller.OwnerIssuer, "sub": fakecontroller.OwnerSubject, "exp": time.Now().Add(-time.Minute).Unix()})
	wantCode(t, call("authorization", "Bearer "+expired), codes.Unauthenticated)
	wantCode(t, call("authorization", "Bearer "+fakecontroller.OwnerToken("other", "someone")), codes.Unauthenticated)
	if n := len(c.RequestsFor(fakecontroller.MethodListSessions)); n != 7 {
		t.Fatalf("recorded %d ListSessions requests, want 7", n)
	}

	// The owner token passes; an exp in the future is fine too.
	c.OnListSessions(fakecontroller.Step{}, fakecontroller.Step{})
	if err := call("authorization", "Bearer "+c.OwnerToken()); err != nil {
		t.Fatal(err)
	}
	if fakecontroller.TrustedProxyPrincipalID(fakecontroller.OwnerIssuer, fakecontroller.OwnerSubject) != c.OwnerPrincipalID() {
		t.Fatal("owner principal mismatch")
	}
	// Golden value of kagent's auth.PrincipalID("trusted-proxy:kagent-collab-demo", "admin@kagent.dev").
	if got, want := c.OwnerPrincipalID(), "dHJ1c3RlZC1wcm94eTprYWdlbnQtY29sbGFiLWRlbW8.YWRtaW5Aa2FnZW50LmRldg"; got != want {
		t.Fatalf("PrincipalID = %q, want %q", got, want)
	}
	withExp := fakecontroller.TokenWithClaims(map[string]any{"iss": fakecontroller.OwnerIssuer, "sub": fakecontroller.OwnerSubject, "exp": time.Now().Add(time.Hour).Unix()})
	if err := call("authorization", "Bearer "+withExp); err != nil {
		t.Fatal(err)
	}

	// A2A: a bare X-User-Id is a plain 401 before JSON-RPC.
	resp := postRaw(t, c.AgentURL("kagent", "echo-a"), map[string]string{"X-User-Id": "admin@kagent.dev", "A2A-Version": "1.0"}, rpcBody(fakecontroller.MethodGetTask, map[string]any{"id": "x"}))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("A2A with bare X-User-Id: HTTP %d, want 401", resp.StatusCode)
	}
}

func TestSessions(t *testing.T) {
	c, sessions, _ := setup(t)
	ctx := ownerCtx(c)

	c.OnCreateSession(fakecontroller.Step{}, fakecontroller.Step{}, fakecontroller.Step{})
	var created []*apiv1.Session
	for i := range 3 {
		resp, err := sessions.CreateSession(ctx, &apiv1.CreateSessionRequest{
			Agent: &apiv1.ResourceReference{Namespace: "kagent", Name: "echo-a"}, RequestId: fmt.Sprint("req-", i), Name: fmt.Sprint("collab ", i),
		})
		if err != nil {
			t.Fatal(err)
		}
		s := resp.GetSession()
		if s.GetContextId() != s.GetId() || s.GetCreator() != c.OwnerPrincipalID() || s.GetAgent().GetUid() != "uid-echo-a" ||
			s.GetName() != fmt.Sprint("collab ", i) || s.GetState() != apiv1.RuntimeState_RUNTIME_STATE_READY {
			t.Fatalf("created session = %v", s)
		}
		created = append(created, s)
	}
	other := c.AddSession("kagent", "echo-a", "someone else's", fakecontroller.TrustedProxyPrincipalID("x", "y"))
	c.AddSession("kagent", "echo-b", "", "")

	c.OnGetSession(fakecontroller.Step{}, fakecontroller.Step{})
	got, err := sessions.GetSession(ctx, &apiv1.GetSessionRequest{SessionId: created[1].GetId()})
	if err != nil || got.GetSession().GetId() != created[1].GetId() {
		t.Fatalf("GetSession = %v, %v", got, err)
	}
	_, err = sessions.GetSession(ctx, &apiv1.GetSessionRequest{SessionId: other.GetId()})
	wantCode(t, err, codes.NotFound)

	// all_creators + agent filter, two per page: 4 sessions of echo-a, 2 pages,
	// then the owner's own sessions and a too-large page.
	c.OnListSessions(fakecontroller.Step{}, fakecontroller.Step{}, fakecontroller.Step{}, fakecontroller.Step{})
	var ids []string
	token := ""
	for page := 0; ; page++ {
		resp, err := sessions.ListSessions(ctx, &apiv1.ListSessionsRequest{
			AllCreators: true, Agent: &apiv1.ResourceReference{Namespace: "kagent", Name: "echo-a"},
			Page: &apiv1.PageRequest{Limit: 2, PageToken: token},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range resp.GetSessions() {
			ids = append(ids, s.GetId())
		}
		token = resp.GetPage().GetNextPageToken()
		if token == "" {
			break
		}
	}
	if len(ids) != 4 || !strings.Contains(strings.Join(ids, ","), other.GetId()) {
		t.Fatalf("all_creators pages = %v", ids)
	}
	// Without all_creators only the owner's own sessions come back.
	resp, err := sessions.ListSessions(ctx, &apiv1.ListSessionsRequest{Agent: &apiv1.ResourceReference{Namespace: "kagent", Name: "echo-a"}})
	if err != nil || len(resp.GetSessions()) != 3 {
		t.Fatalf("own sessions = %d, %v", len(resp.GetSessions()), err)
	}
	_, err = sessions.ListSessions(ctx, &apiv1.ListSessionsRequest{Page: &apiv1.PageRequest{Limit: 101}})
	wantCode(t, err, codes.InvalidArgument)

	// CreateSession for an unknown Agent: FailedPrecondition, as the real
	// controller answers (e2e: P0/fake-fidelity).
	c.OnCreateSession(fakecontroller.Step{})
	_, err = sessions.CreateSession(ctx, &apiv1.CreateSessionRequest{Agent: &apiv1.ResourceReference{Namespace: "kagent", Name: "nope"}, RequestId: "r"})
	wantCode(t, err, codes.FailedPrecondition)

	// Recorded headers.
	r := c.RequestsFor(fakecontroller.MethodCreateSession)[0]
	if len(r.Authorization) != 1 || r.Authorization[0] != "Bearer "+c.OwnerToken() || len(r.Traceparent) != 1 || r.Traceparent[0] != traceparent ||
		r.Principal != c.OwnerPrincipalID() || r.Time.IsZero() {
		t.Fatalf("recorded request = %+v", r)
	}
	if _, ok := r.Body.(*apiv1.CreateSessionRequest); !ok {
		t.Fatalf("recorded body is %T", r.Body)
	}
}

func TestFaults(t *testing.T) {
	c, sessions, _ := setup(t)
	ctx := ownerCtx(c)
	c.OnListSessions(fakecontroller.Step{Err: status.Error(codes.Unavailable, "controller down")})
	_, err := sessions.ListSessions(ctx, &apiv1.ListSessionsRequest{})
	wantCode(t, err, codes.Unavailable)

	// A CreateSession slower than the caller's timeout.
	c.OnCreateSession(fakecontroller.Step{Delay: 300 * time.Millisecond})
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = sessions.CreateSession(short, &apiv1.CreateSessionRequest{Agent: &apiv1.ResourceReference{Namespace: "kagent", Name: "echo-a"}, RequestId: "r"})
	wantCode(t, err, codes.DeadlineExceeded)
	if time.Since(start) > 250*time.Millisecond {
		t.Fatal("deadline not honoured")
	}
}

func TestResolveAgentIdentity(t *testing.T) {
	c, _, identity := setup(t)
	s := c.AddSession("kagent", "echo-a", "", "")
	actorToken := "actor.jwt.token"
	call := func(md ...string) (*apiv1.ResolveAgentIdentityResponse, error) {
		return identity.ResolveAgentIdentity(metadata.AppendToOutgoingContext(context.Background(), md...), &apiv1.ResolveAgentIdentityRequest{})
	}
	// Header rules, no step used.
	_, err := call()
	wantCode(t, err, codes.Unauthenticated)
	_, err = call("authorization", "Basic x")
	wantCode(t, err, codes.Unauthenticated)
	_, err = call("authorization", "Bearer "+strings.Repeat("a", 131073))
	wantCode(t, err, codes.Unauthenticated)

	c.OnResolveAgentIdentity(
		fakecontroller.ResolveStep{Token: actorToken, Response: c.IdentityResponse(s.GetId())},
		fakecontroller.ResolveStep{Err: status.Error(codes.PermissionDenied, "Actor does not belong to an active Agent Session")},
	)
	resp, err := call("authorization", "bearer "+actorToken)
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetSessionId() != s.GetId() || resp.GetAgent().GetUid() != "uid-echo-a" || resp.GetAgent().GetNamespace() != "kagent" ||
		resp.GetAgent().GetAnnotations()["collab.kagent.dev/access"] != "open" || resp.GetAgent().GetLabels()["team"] != "a" {
		t.Fatalf("identity = %v", resp)
	}
	_, err = call("authorization", "Bearer "+actorToken)
	wantCode(t, err, codes.PermissionDenied)
	if got := c.RequestsFor(fakecontroller.MethodResolveAgentIdentity); len(got) != 5 || got[3].Authorization[0] != "bearer "+actorToken || got[3].Principal != "" {
		t.Fatalf("recorded = %+v", got)
	}
}

// --- A2A JSON-RPC ---

func rpcBody(method string, params any) []byte {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	return b
}

func postRaw(t *testing.T, url string, headers map[string]string, body []byte) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
	HTTP   int
}

func a2aCall(t *testing.T, c *fakecontroller.Controller, agent, method string, params any, version bool) rpcResponse {
	t.Helper()
	h := map[string]string{"Authorization": "Bearer " + c.OwnerToken(), "Traceparent": traceparent}
	if version {
		h["A2A-Version"] = "1.0"
	}
	resp := postRaw(t, c.AgentURL("kagent", agent), h, rpcBody(method, params))
	out := rpcResponse{HTTP: resp.StatusCode}
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func sendParams(contextID, text string, immediate bool) map[string]any {
	msg := map[string]any{"messageId": a2a.NewMessageID(), "role": "ROLE_USER", "parts": []any{map[string]any{"text": text}}}
	if contextID != "" {
		msg["contextId"] = contextID
	}
	return map[string]any{"message": msg, "configuration": map[string]any{"returnImmediately": immediate}}
}

func sentTask(t *testing.T, r rpcResponse) *a2a.Task {
	t.Helper()
	if r.Error != nil {
		t.Fatalf("SendMessage error %d %s", r.Error.Code, r.Error.Message)
	}
	var res struct {
		Task *a2a.Task `json:"task"`
	}
	if err := json.Unmarshal(r.Result, &res); err != nil || res.Task == nil {
		t.Fatalf("SendMessage result %s: %v", r.Result, err)
	}
	return res.Task
}

func gotTask(t *testing.T, r rpcResponse) *a2a.Task {
	t.Helper()
	if r.Error != nil {
		t.Fatalf("GetTask error %d %s", r.Error.Code, r.Error.Message)
	}
	var task a2a.Task
	if err := json.Unmarshal(r.Result, &task); err != nil {
		t.Fatalf("GetTask result %s: %v", r.Result, err)
	}
	return &task
}

func TestA2A(t *testing.T) {
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	c, _, _ := setup(t, fakecontroller.WithClock(clock.Now))
	s := c.AddSession("kagent", "echo-a", "", "")

	// No A2A-Version: -32009, and no step is used.
	r := a2aCall(t, c, "echo-a", fakecontroller.MethodSendMessage, sendParams(s.GetId(), "hi", true), false)
	if r.Error == nil || r.Error.Code != -32009 || !strings.Contains(r.Error.Message, `requested "0.3"`) {
		t.Fatalf("without A2A-Version: %+v", r.Error)
	}

	// Busy (scripted) then accepted.
	c.OnSendMessage(fakecontroller.Busy(),
		fakecontroller.Accept(fakecontroller.Completes(2*time.Second, fakecontroller.TextReply("51"))))
	r = a2aCall(t, c, "echo-a", fakecontroller.MethodSendMessage, sendParams(s.GetId(), "17 times 3?", true), true)
	if r.Error == nil || r.Error.Code != -32004 || r.Error.Message != "resource conflict" || !strings.Contains(string(r.Error.Data), "UNSUPPORTED_OPERATION") {
		t.Fatalf("busy: %+v", r.Error)
	}
	task := sentTask(t, a2aCall(t, c, "echo-a", fakecontroller.MethodSendMessage, sendParams(s.GetId(), "17 times 3?", true), true))
	if task.Status.State != a2a.TaskStateSubmitted || task.ContextID != s.GetId() {
		t.Fatalf("accepted task = %+v", task)
	}

	// A second send while the task runs is busy at once; its Accept stays queued.
	c.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(0, fakecontroller.FragmentedReply("Fif", "ty-", "one."))))
	start := time.Now()
	r = a2aCall(t, c, "echo-a", fakecontroller.MethodSendMessage, sendParams(s.GetId(), "again", true), true)
	if r.Error == nil || r.Error.Code != -32004 || time.Since(start) > time.Second {
		t.Fatalf("send to a running session: %+v", r.Error)
	}

	// GetTask follows the clock to a terminal state.
	get := func(id a2a.TaskID) *a2a.Task {
		return gotTask(t, a2aCall(t, c, "echo-a", fakecontroller.MethodGetTask, map[string]any{"id": id}, true))
	}
	clock.Advance(time.Second)
	if got := get(task.ID); got.Status.State != a2a.TaskStateWorking || len(got.Artifacts) != 0 {
		t.Fatalf("at 1s: %+v", got)
	}
	clock.Advance(time.Second)
	done := get(task.ID)
	if done.Status.State != a2a.TaskStateCompleted || done.Status.Message != nil || done.ContextID != s.GetId() ||
		len(done.Artifacts) != 1 || len(done.Artifacts[0].Parts) != 1 || done.Artifacts[0].Parts[0].Text() != "51" {
		t.Fatalf("completed task = %+v", done)
	}

	// Now the queued Accept goes through: the Claude-harness fragmented shape.
	frag := sentTask(t, a2aCall(t, c, "echo-a", fakecontroller.MethodSendMessage, sendParams(s.GetId(), "again", false), true))
	if frag.Status.State != a2a.TaskStateCompleted || len(frag.Artifacts) != 1 || len(frag.Artifacts[0].Parts) != 3 || frag.Artifacts[0].Parts[1].Text() != "ty-" {
		t.Fatalf("fragmented = %+v", frag)
	}

	// A send without contextId creates a session; tool-call shape; failure; input-required; fallback shape.
	c.OnSendMessage(
		fakecontroller.Accept(fakecontroller.Completes(0, fakecontroller.ToolCallReply("call-1", "collab_whoami", map[string]any{}, map[string]any{"name": "echo-b"}, "Let me check.", "You are echo-b."))),
		fakecontroller.Accept(fakecontroller.Fails(0, "model error")),
		fakecontroller.Accept(fakecontroller.InputRequired(0, fakecontroller.StatusMessageReply("Which one?"))),
	)
	tool := sentTask(t, a2aCall(t, c, "echo-b", fakecontroller.MethodSendMessage, sendParams("", "who am I?", true), true))
	if c.Session(tool.ContextID) == nil || c.Session(tool.ContextID).GetAgent().GetRef().GetName() != "echo-b" {
		t.Fatalf("no session created for contextId %q", tool.ContextID)
	}
	if len(tool.Artifacts) != 3 || len(tool.Artifacts[0].Parts) != 2 || tool.Artifacts[0].Parts[1].Metadata[fakecontroller.PartTypeMetadataKey] != "function_call" ||
		tool.Artifacts[1].Parts[0].Metadata[fakecontroller.PartTypeMetadataKey] != "function_response" || tool.Artifacts[2].Parts[0].Text() != "You are echo-b." {
		t.Fatalf("tool-call shape = %+v", tool.Artifacts)
	}
	if data, _ := tool.Artifacts[0].Parts[1].Data().(map[string]any); data["name"] != "collab_whoami" || data["id"] != "call-1" {
		t.Fatalf("function_call data = %v", tool.Artifacts[0].Parts[1].Data())
	}
	failed := sentTask(t, a2aCall(t, c, "echo-b", fakecontroller.MethodSendMessage, sendParams(tool.ContextID, "x", true), true))
	if failed.Status.State != a2a.TaskStateFailed || failed.Status.Message == nil || failed.Status.Message.Role != a2a.MessageRoleAgent ||
		failed.Status.Message.TaskID != failed.ID || failed.Status.Message.Parts[0].Text() != "model error" {
		t.Fatalf("failed = %+v", failed.Status)
	}
	input := sentTask(t, a2aCall(t, c, "echo-b", fakecontroller.MethodSendMessage, sendParams(tool.ContextID, "y", true), true))
	if input.Status.State != a2a.TaskStateInputRequired || len(input.Artifacts) != 0 || input.Status.Message.Parts[0].Text() != "Which one?" {
		t.Fatalf("input-required = %+v", input)
	}

	// Non-busy refusal, plain-HTTP unavailable, slow answer, GetTask faults.
	c.OnSendMessage(
		fakecontroller.SendStep{Err: a2a.NewError(a2a.ErrInvalidRequest, "message ID was already used with a different request")},
		fakecontroller.SendStep{HTTPStatus: http.StatusServiceUnavailable},
		fakecontroller.SendStep{Delay: 200 * time.Millisecond, Err: fakecontroller.BusyError()},
	)
	if r := a2aCall(t, c, "echo-a", fakecontroller.MethodSendMessage, sendParams(s.GetId(), "z", true), true); r.Error == nil || r.Error.Code != -32600 {
		t.Fatalf("invalid request: %+v", r)
	}
	if r := a2aCall(t, c, "echo-a", fakecontroller.MethodSendMessage, sendParams(s.GetId(), "z", true), true); r.HTTP != http.StatusServiceUnavailable {
		t.Fatalf("unavailable: HTTP %d", r.HTTP)
	}
	start = time.Now()
	if r := a2aCall(t, c, "echo-a", fakecontroller.MethodSendMessage, sendParams(s.GetId(), "z", true), true); r.Error == nil || time.Since(start) < 200*time.Millisecond {
		t.Fatalf("slow: %+v after %v", r.Error, time.Since(start))
	}
	c.OnGetTask(fakecontroller.Step{HTTPStatus: http.StatusServiceUnavailable}, fakecontroller.Step{Err: a2a.ErrTaskNotFound})
	if r := a2aCall(t, c, "echo-a", fakecontroller.MethodGetTask, map[string]any{"id": task.ID}, true); r.HTTP != http.StatusServiceUnavailable {
		t.Fatalf("GetTask unavailable: HTTP %d", r.HTTP)
	}
	if r := a2aCall(t, c, "echo-a", fakecontroller.MethodGetTask, map[string]any{"id": task.ID}, true); r.Error == nil || r.Error.Code != -32001 {
		t.Fatalf("GetTask not found: %+v", r.Error)
	}

	// Every A2A request is recorded with its headers.
	sends := c.RequestsFor(fakecontroller.MethodSendMessage)
	if len(sends[0].A2AVersion) != 0 || sends[1].A2AVersion[0] != "1.0" || sends[1].Traceparent[0] != traceparent ||
		sends[1].Authorization[0] != "Bearer "+c.OwnerToken() || sends[1].Path != "/agents/kagent/echo-a" || len(sends[1].Body.(json.RawMessage)) == 0 {
		t.Fatalf("recorded sends = %+v", sends[:2])
	}
}

// spyTB catches the fake's test failures.
type spyTB struct {
	testing.TB
	mu   sync.Mutex
	errs []string
}

func (s *spyTB) Errorf(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errs = append(s.errs, fmt.Sprintf(format, args...))
}

func (s *spyTB) failures() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.errs...)
}

func TestStrict(t *testing.T) {
	spy := &spyTB{}
	t.Run("calls", func(t *testing.T) {
		spy.TB = t
		c := fakecontroller.New(spy)
		c.AddAgent(fakecontroller.Agent{Namespace: "kagent", Name: "echo-a"})
		sessions := apiv1.NewSessionServiceClient(c.Dial(t))
		ctx := ownerCtx(c)
		// Unscripted gRPC call, a method the fake does not serve, an unscripted send.
		_, err := sessions.ListSessions(ctx, &apiv1.ListSessionsRequest{})
		wantCode(t, err, codes.Internal)
		_, err = sessions.DeleteSession(ctx, &apiv1.DeleteSessionRequest{SessionId: "x"})
		wantCode(t, err, codes.Unimplemented)
		if r := a2aCall(t, c, "echo-a", fakecontroller.MethodSendMessage, sendParams("", "x", true), true); r.Error == nil {
			t.Fatal("unscripted send answered")
		}
		// GetTask for a task the fake never created.
		a2aCall(t, c, "echo-a", fakecontroller.MethodGetTask, map[string]any{"id": "nope"}, true)
		// A step never used.
		c.OnCreateSession(fakecontroller.Step{})
	})
	got := spy.failures()
	want := []string{"unscripted /kagent.api.v1.SessionService/ListSessions", "DeleteSession call (method not served", "unscripted SendMessage", "unknown task nope", "CreateSession step(s) never used"}
	if len(got) != len(want) {
		t.Fatalf("fake reported %q", got)
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Errorf("failure %d = %q, want it to contain %q", i, got[i], want[i])
		}
	}
}
