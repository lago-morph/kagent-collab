//go:build contract

// contract: kagent/* (gRPC half): request shape and headers of CreateSession,
// ListSessions and ResolveAgentIdentity against the fakecontroller; the owner
// bearer on every owner call and never the actor token; timeouts.
package kagent_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
)

func wantCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if got := status.Code(err); got != want {
		t.Fatalf("code = %v (%v), want %v", got, err, want)
	}
}

func TestNewValidates(t *testing.T) {
	owner := staticOwner{token: "x"}
	for name, cfg := range map[string]kagent.Config{
		"no addr":    {Owner: owner, IdentityTimeout: time.Second},
		"no owner":   {ControllerAddr: "127.0.0.1:1", IdentityTimeout: time.Second},
		"no timeout": {ControllerAddr: "127.0.0.1:1", Owner: owner},
	} {
		if _, err := kagent.New(cfg); err == nil {
			t.Errorf("%s: New succeeded, want an error", name)
		}
	}
}

func TestCreateSession(t *testing.T) {
	e := newEnv(t)
	e.fake.OnCreateSession(fakecontroller.Step{})
	ctx, traceID := e.traced(t)

	s, err := e.client.CreateSession(ctx, kagent.CreateSessionRequest{
		Namespace: ns, Agent: "echo-a", RequestID: "6f1c2a8e-0000-4000-8000-000000000001", Name: "collab: echo-a 6f1c2a8e",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if s.GetId() == "" || s.GetContextId() != s.GetId() {
		t.Fatalf("session id %q, contextId %q: want contextId = id", s.GetId(), s.GetContextId())
	}
	if s.GetCreator() != e.fake.OwnerPrincipalID() || s.GetName() != "collab: echo-a 6f1c2a8e" {
		t.Fatalf("session creator %q name %q", s.GetCreator(), s.GetName())
	}

	reqs := e.fake.RequestsFor(fakecontroller.MethodCreateSession)
	if len(reqs) != 1 {
		t.Fatalf("%d CreateSession requests, want 1", len(reqs))
	}
	assertOwnerOnly(t, e, reqs[0])
	assertTraceparent(t, reqs[0], traceID)
	want := &apiv1.CreateSessionRequest{
		Agent:     &apiv1.ResourceReference{Namespace: ns, Name: "echo-a"},
		RequestId: "6f1c2a8e-0000-4000-8000-000000000001",
		Name:      "collab: echo-a 6f1c2a8e",
	}
	if got := reqs[0].Body.(*apiv1.CreateSessionRequest); !proto.Equal(got, want) {
		t.Fatalf("request = %v, want %v", got, want)
	}
	e.spans.Span(t, "kagent.api.v1.SessionService/CreateSession")
}

func TestCreateSessionErrorsAndTimeout(t *testing.T) {
	e := newEnv(t)
	e.fake.OnCreateSession(
		fakecontroller.Step{Err: status.Error(codes.Unavailable, "controller down")},
		fakecontroller.Step{Delay: 2 * time.Second},
	)
	_, err := e.client.CreateSession(context.Background(), kagent.CreateSessionRequest{Namespace: ns, Agent: "echo-a", RequestID: "r1"})
	wantCode(t, err, codes.Unavailable)

	// The caller's deadline (a2a.createTimeout) bounds the wait.
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = e.client.CreateSession(ctx, kagent.CreateSessionRequest{Namespace: ns, Agent: "echo-a", RequestID: "r2"})
	wantCode(t, err, codes.DeadlineExceeded)
	if took := time.Since(start); took > time.Second {
		t.Fatalf("CreateSession took %v past a 150 ms deadline", took)
	}
}

func TestListSessions(t *testing.T) {
	e := newEnv(t)
	var ids []string
	for range 3 {
		ids = append(ids, e.fake.AddSession(ns, "echo-a", "", "").GetId())
	}
	other := e.fake.AddSession(ns, "echo-a", "", fakecontroller.TrustedProxyPrincipalID("someone", "else")).GetId()
	e.fake.AddSession(ns, "echo-b", "", "")
	e.fake.OnListSessions(fakecontroller.Step{}, fakecontroller.Step{}, fakecontroller.Step{})

	ctx, traceID := e.traced(t)
	var got []string
	token := ""
	for page := 0; ; page++ {
		sessions, next, err := e.client.ListSessions(ctx, kagent.ListSessionsRequest{
			AllCreators: true, Namespace: ns, Agent: "echo-a", Limit: 2, PageToken: token,
		})
		if err != nil {
			t.Fatalf("ListSessions page %d: %v", page, err)
		}
		for _, s := range sessions {
			got = append(got, s.GetId())
		}
		if next == "" {
			break
		}
		token = next
	}
	want := append(append([]string(nil), ids...), other)
	if strings.Join(got, ",") != strings.Join(sortedCopy(want), ",") {
		t.Fatalf("listed %v, want %v (all creators, echo-a only, ID order)", got, sortedCopy(want))
	}

	reqs := e.fake.RequestsFor(fakecontroller.MethodListSessions)
	if len(reqs) != 2 {
		t.Fatalf("%d ListSessions requests, want 2 pages", len(reqs))
	}
	for i, r := range reqs {
		assertOwnerOnly(t, e, r)
		assertTraceparent(t, r, traceID)
		body := r.Body.(*apiv1.ListSessionsRequest)
		if !body.GetAllCreators() || body.GetAgent().GetNamespace() != ns || body.GetAgent().GetName() != "echo-a" || body.GetPage().GetLimit() != 2 {
			t.Fatalf("page %d request = %v", i, body)
		}
		if (i == 0) != (body.GetPage().GetPageToken() == "") {
			t.Fatalf("page %d token = %q", i, body.GetPage().GetPageToken())
		}
	}

	// No agent filter and own sessions only: the request carries no agent.
	if _, _, err := e.client.ListSessions(context.Background(), kagent.ListSessionsRequest{Limit: 1}); err != nil {
		t.Fatalf("ListSessions{limit 1}: %v", err)
	}
	last := e.fake.RequestsFor(fakecontroller.MethodListSessions)[2].Body.(*apiv1.ListSessionsRequest)
	if last.GetAgent() != nil || last.GetAllCreators() || last.GetPage().GetLimit() != 1 {
		t.Fatalf("readiness-style request = %v", last)
	}
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	slices.Sort(out)
	return out
}

func TestOwnerTokenRejected(t *testing.T) {
	// The fake refuses a token for another principal before any script step,
	// as the real controller refuses a token it can't authenticate.
	e := newEnv(t, withOwnerToken(fakecontroller.OwnerToken("someone-else", "mallory")))
	_, _, err := e.client.ListSessions(context.Background(), kagent.ListSessionsRequest{Limit: 1})
	wantCode(t, err, codes.Unauthenticated)
}

func TestResolveAgentIdentity(t *testing.T) {
	e := newEnv(t)
	sess := e.fake.AddSession(ns, "echo-a", "", "")
	const actor = "actor.jwt.token"
	e.fake.OnResolveAgentIdentity(fakecontroller.ResolveStep{Token: actor, Response: e.fake.IdentityResponse(sess.GetId())})
	ctx, traceID := e.traced(t)

	resp, err := e.client.ResolveAgentIdentity(ctx, actor)
	if err != nil {
		t.Fatalf("ResolveAgentIdentity: %v", err)
	}
	if resp.GetSessionId() != sess.GetId() || resp.GetAgent().GetName() != "echo-a" || resp.GetAgent().GetUid() != "uid-echo-a" || resp.GetAgent().GetLabels()["team"] != "a" {
		t.Fatalf("response = %v", resp)
	}
	reqs := e.fake.RequestsFor(fakecontroller.MethodResolveAgentIdentity)
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	r := reqs[0]
	if len(r.Authorization) != 1 || r.Authorization[0] != "Bearer "+actor {
		t.Fatalf("authorization = %q, want exactly the actor bearer", r.Authorization)
	}
	if r.Principal != "" || len(r.XUserID) != 0 {
		t.Fatalf("principal %q x-user-id %q: the owner must not be on this call", r.Principal, r.XUserID)
	}
	if !proto.Equal(r.Body.(*apiv1.ResolveAgentIdentityRequest), &apiv1.ResolveAgentIdentityRequest{}) {
		t.Fatalf("request not empty: %v", r.Body)
	}
	assertTraceparent(t, r, traceID)
}

func TestResolveAgentIdentityErrorsPassThrough(t *testing.T) {
	e := newEnv(t)
	for _, c := range []codes.Code{codes.PermissionDenied, codes.NotFound, codes.Unauthenticated, codes.Unavailable} {
		e.fake.OnResolveAgentIdentity(fakecontroller.ResolveStep{Err: status.Error(c, "scripted")})
		_, err := e.client.ResolveAgentIdentity(context.Background(), "actor-token-value")
		wantCode(t, err, c)
		if strings.Contains(err.Error(), "actor-token-value") {
			t.Fatalf("error %q contains the token", err)
		}
	}
	if _, err := e.client.ResolveAgentIdentity(context.Background(), ""); err == nil {
		t.Fatal("empty token accepted")
	}
}

func TestResolveAgentIdentityTimeout(t *testing.T) {
	e := newEnv(t, withIdentityTimeout(150*time.Millisecond))
	e.fake.OnResolveAgentIdentity(fakecontroller.ResolveStep{Delay: 3 * time.Second})
	start := time.Now()
	// No deadline from the caller: identity.controllerTimeout applies.
	_, err := e.client.ResolveAgentIdentity(context.Background(), "tok")
	wantCode(t, err, codes.DeadlineExceeded)
	if took := time.Since(start); took < 100*time.Millisecond || took > time.Second {
		t.Fatalf("took %v, want about the 150 ms identity timeout", took)
	}
}

// The owner bearer goes on every owner call and the actor token only on
// ResolveAgentIdentity, even when the caller's context already carries an
// actor authorization in its outgoing metadata.
func TestOwnerAndActorCredentialsNeverMix(t *testing.T) {
	e := newEnv(t)
	const actor = "actor.jwt.secret"
	sess := e.fake.AddSession(ns, "echo-a", "", "")
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnListSessions(fakecontroller.Step{})
	e.fake.OnResolveAgentIdentity(fakecontroller.ResolveStep{Token: actor, Response: e.fake.IdentityResponse(sess.GetId())})
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(time.Second, fakecontroller.TextReply("ok"))))

	dirty := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer "+actor, "x-user-id", "admin@kagent.dev")
	if _, err := e.client.ResolveAgentIdentity(dirty, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.client.CreateSession(dirty, kagent.CreateSessionRequest{Namespace: ns, Agent: "echo-a", RequestID: "r"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.client.ListSessions(dirty, kagent.ListSessionsRequest{Limit: 1}); err != nil {
		t.Fatal(err)
	}
	task, err := e.client.SendMessage(dirty, ns, "echo-a", textMessage("hi", sess.GetId()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.client.GetTask(dirty, ns, "echo-a", string(task.ID), nil); err != nil {
		t.Fatal(err)
	}

	for _, r := range e.fake.Requests() {
		if r.Method == fakecontroller.MethodResolveAgentIdentity {
			if len(r.Authorization) != 1 || r.Authorization[0] != "Bearer "+actor {
				t.Fatalf("ResolveAgentIdentity authorization = %q", r.Authorization)
			}
			continue
		}
		assertOwnerOnly(t, e, r)
		for _, v := range r.Authorization {
			if strings.Contains(v, actor) {
				t.Fatalf("%s carried the actor token", r.Method)
			}
		}
	}
	if n := len(e.fake.Requests()); n != 5 {
		t.Fatalf("%d requests, want 5", n)
	}
}

func TestGRPCStatusIsUnwrapped(t *testing.T) {
	e := newEnv(t)
	e.fake.OnListSessions(fakecontroller.Step{Err: status.Error(codes.Internal, "boom")})
	_, _, err := e.client.ListSessions(context.Background(), kagent.ListSessionsRequest{Limit: 1})
	var se interface{ GRPCStatus() *status.Status }
	if !errors.As(err, &se) || se.GRPCStatus().Message() != "boom" {
		t.Fatalf("err = %v, want the controller's status as is", err)
	}
}
