//go:build contract

// contract: identity/lookup-* (ai/architecture/identity.md "Integration
// tests"): the owner lookup shim against the fakecontroller.
package identity_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
)

var echoA = identity.AgentRef{Namespace: ns, Name: "echo-a"}

func listCalls(e *env) []fakecontroller.Request {
	return e.fake.RequestsFor(fakecontroller.MethodListSessions)
}

func TestLookupFoundOnPage1(t *testing.T) {
	e := newEnv(t)
	e.fake.AddSession(ns, "echo-b", "b", "")
	target := e.fake.AddSession(ns, "echo-a", "my session", "")
	e.fake.AddSession(ns, "echo-a", "later", "")
	e.fake.OnListSessions(fakecontroller.Step{})

	info, err := e.dir.LookupSession(context.Background(), echoA, target.GetId())
	if err != nil {
		t.Fatalf("LookupSession: %v", err)
	}
	want := identity.SessionInfo{
		ID: target.GetId(), Agent: echoA, AgentUID: e.uidA, Creator: e.fake.OwnerPrincipalID(),
		State: "RUNTIME_STATE_READY", Name: "my session",
	}
	if info != want {
		t.Fatalf("info = %+v, want %+v", info, want)
	}
	// The request: all_creators, the agent filter, limit 100, as the owner.
	reqs := listCalls(e)
	if len(reqs) != 1 {
		t.Fatalf("%d ListSessions calls, want 1", len(reqs))
	}
	wantReq := &apiv1.ListSessionsRequest{
		AllCreators: true,
		Agent:       &apiv1.ResourceReference{Namespace: ns, Name: "echo-a"},
		Page:        &apiv1.PageRequest{Limit: 100},
	}
	if got := reqs[0].Body.(*apiv1.ListSessionsRequest); !proto.Equal(got, wantReq) {
		t.Fatalf("request = %v, want %v", got, wantReq)
	}
	if reqs[0].Principal != e.fake.OwnerPrincipalID() || len(reqs[0].Authorization) != 1 ||
		reqs[0].Authorization[0] != "Bearer "+fakecontroller.DefaultOwnerToken {
		t.Fatalf("ListSessions not sent with exactly the owner bearer")
	}
	if strings.Contains(e.logs.String(), "different principal") {
		t.Fatalf("unexpected creator warning: %s", e.logs.String())
	}
}

func TestLookupFoundOnPage2(t *testing.T) {
	e := newEnv(t)
	var last *apiv1.Session
	for range 101 { // ascending UUIDv7 IDs: the last one is on page 2
		last = e.fake.AddSession(ns, "echo-a", "s", "")
	}
	e.fake.OnListSessions(fakecontroller.Step{}, fakecontroller.Step{})
	info, err := e.dir.LookupSession(context.Background(), echoA, last.GetId())
	if err != nil || info.ID != last.GetId() {
		t.Fatalf("LookupSession = %+v, %v", info, err)
	}
	reqs := listCalls(e)
	if len(reqs) != 2 {
		t.Fatalf("%d ListSessions calls, want 2", len(reqs))
	}
	if tok := reqs[1].Body.(*apiv1.ListSessionsRequest).GetPage().GetPageToken(); tok == "" {
		t.Fatal("page 2 request has no page token")
	}
}

func TestLookupNotFound(t *testing.T) {
	e := newEnv(t)
	for range 101 {
		e.fake.AddSession(ns, "echo-a", "s", "")
	}
	e.fake.OnListSessions(fakecontroller.Step{}, fakecontroller.Step{})
	_, err := e.dir.LookupSession(context.Background(), echoA, uuid.NewString())
	wantIdentityError(t, err, identity.ErrNotFound, identity.CodeNotFound, false)
	if n := len(listCalls(e)); n != 2 {
		t.Fatalf("%d ListSessions calls, want 2 (every page)", n)
	}
}

func TestLookupOtherAgent(t *testing.T) {
	e := newEnv(t)
	other := e.fake.AddSession(ns, "echo-b", "b", "")
	e.fake.OnListSessions(fakecontroller.Step{})
	_, err := e.dir.LookupSession(context.Background(), echoA, other.GetId())
	wantIdentityError(t, err, identity.ErrNotFound, identity.CodeNotFound, false)
}

func TestLookupDeletingOrDeleted(t *testing.T) {
	for _, state := range []apiv1.RuntimeState{apiv1.RuntimeState_RUNTIME_STATE_DELETED, apiv1.RuntimeState_RUNTIME_STATE_DELETING} {
		t.Run(state.String(), func(t *testing.T) {
			e := newEnv(t)
			s := e.fake.AddSession(ns, "echo-a", "s", "")
			e.fake.SetSessionState(s.GetId(), state)
			e.fake.OnListSessions(fakecontroller.Step{})
			_, err := e.dir.LookupSession(context.Background(), echoA, s.GetId())
			wantIdentityError(t, err, identity.ErrNotFound, identity.CodeNotFound, false)
		})
	}
}

func TestLookupOwnerRejected(t *testing.T) {
	e := newEnv(t)
	s := e.fake.AddSession(ns, "echo-a", "s", "")
	e.fake.OnListSessions(fakecontroller.Step{Err: status.Error(codes.Unauthenticated, "invalid credentials")})
	_, err := e.dir.LookupSession(context.Background(), echoA, s.GetId())
	wantIdentityError(t, err, identity.ErrUpstream, identity.CodeUnavailable, false)
	if !strings.Contains(e.logs.String(), "owner token rejected") {
		t.Fatalf("no 'owner token rejected' log; logs:\n%s", e.logs.String())
	}
}

func TestLookupUnavailableIsRetryable(t *testing.T) {
	e := newEnv(t)
	s := e.fake.AddSession(ns, "echo-a", "s", "")
	e.fake.OnListSessions(fakecontroller.Step{Err: status.Error(codes.Unavailable, "down")}, fakecontroller.Step{})
	_, err := e.dir.LookupSession(context.Background(), echoA, s.GetId())
	wantIdentityError(t, err, identity.ErrUpstream, identity.CodeUnavailable, true)
	if _, err := e.dir.LookupSession(context.Background(), echoA, s.GetId()); err != nil {
		t.Fatalf("after recovery (failure not cached): %v", err)
	}
}

// Positive results are cached for 10 s; not-found is not cached.
func TestLookupCache(t *testing.T) {
	e := newEnv(t)
	s := e.fake.AddSession(ns, "echo-a", "s", "")
	missing := uuid.NewString()
	e.fake.OnListSessions(fakecontroller.Step{}, fakecontroller.Step{}, fakecontroller.Step{}, fakecontroller.Step{})

	for range 3 {
		if _, err := e.dir.LookupSession(context.Background(), echoA, s.GetId()); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(listCalls(e)); n != 1 {
		t.Fatalf("%d calls for a burst, want 1", n)
	}
	e.clock.Advance(9 * time.Second)
	_, _ = e.dir.LookupSession(context.Background(), echoA, s.GetId())
	e.clock.Advance(2 * time.Second)
	_, _ = e.dir.LookupSession(context.Background(), echoA, s.GetId())
	if n := len(listCalls(e)); n != 2 {
		t.Fatalf("%d calls after 11 s, want 2", n)
	}
	for range 2 {
		_, err := e.dir.LookupSession(context.Background(), echoA, missing)
		wantIdentityError(t, err, identity.ErrNotFound, identity.CodeNotFound, false)
	}
	if n := len(listCalls(e)); n != 4 {
		t.Fatalf("%d calls, want 4 (not-found never cached)", n)
	}
}

// A session created by another principal is still found, with a warning.
func TestLookupCreatorMismatchWarns(t *testing.T) {
	e := newEnv(t)
	other := fakecontroller.TrustedProxyPrincipalID("someone-else", "bob")
	s := e.fake.AddSession(ns, "echo-a", "s", other)
	e.fake.OnListSessions(fakecontroller.Step{})
	info, err := e.dir.LookupSession(context.Background(), echoA, s.GetId())
	if err != nil || info.Creator != other {
		t.Fatalf("LookupSession = %+v, %v", info, err)
	}
	if !strings.Contains(e.logs.String(), "different principal than the owner") {
		t.Fatalf("no creator warning; logs:\n%s", e.logs.String())
	}
}
