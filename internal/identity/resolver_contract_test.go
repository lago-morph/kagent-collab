//go:build contract

// contract: identity/resolve-* (ai/architecture/identity.md "Integration
// tests"), plus the forged-header cases: the real verifier against fakejwks,
// the real kagent client against the fakecontroller.
package identity_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/fakejwks"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

func wantIdentityError(t *testing.T, err error, kind error, code string, retryable bool) *identity.Error {
	t.Helper()
	var ie *identity.Error
	if !errors.As(err, &ie) {
		t.Fatalf("err = %v (%T), want *identity.Error", err, err)
	}
	if !errors.Is(err, kind) || ie.Code != code || ie.Retryable != retryable {
		t.Fatalf("err = %q code %q retryable %v, want %v code %q retryable %v", ie.Message, ie.Code, ie.Retryable, kind, code, retryable)
	}
	return ie
}

func resolveCalls(e *env) int {
	return len(e.fake.RequestsFor(fakecontroller.MethodResolveAgentIdentity))
}

func TestResolveHappyPath(t *testing.T) {
	e := newEnv(t)
	id, token, actor := e.session(t)
	e.fake.OnResolveAgentIdentity(fakecontroller.ResolveStep{Token: token, Response: e.fake.IdentityResponse(id)})

	p, err := e.resolver.Resolve(context.Background(), bearer(token))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	want := identity.Principal{
		SessionID: id, ActorUID: actor.ActorUID, Atespace: ns,
		Agent:           identity.Agent{AgentRef: identity.AgentRef{Namespace: ns, Name: "echo-a"}, UID: e.uidA, Labels: map[string]string{"team": "a"}},
		RuntimeRevision: "echo-a-rev-1",
	}
	if p.SessionID != want.SessionID || p.ActorUID != want.ActorUID || p.Atespace != want.Atespace ||
		p.Agent.AgentRef != want.Agent.AgentRef || p.Agent.UID != want.Agent.UID || !maps.Equal(p.Agent.Labels, want.Agent.Labels) ||
		p.RuntimeRevision != want.RuntimeRevision {
		t.Fatalf("principal = %+v, want %+v", p, want)
	}
	reqs := e.fake.RequestsFor(fakecontroller.MethodResolveAgentIdentity)
	if len(reqs) != 1 || len(reqs[0].Authorization) != 1 || reqs[0].Authorization[0] != "Bearer "+token {
		t.Fatalf("ResolveAgentIdentity got authorization %d request(s), want exactly the request's token once", len(reqs))
	}
	span := e.spans.Span(t, identity.SpanResolve)
	spanrecorder.AssertAttr(t, span, identity.AttrIdentityCache, "miss")

	// Second call: verified locally again, served from the cache.
	e.spans.Reset()
	if _, err := e.resolver.Resolve(context.Background(), bearer(token)); err != nil {
		t.Fatalf("second Resolve: %v", err)
	}
	if n := resolveCalls(e); n != 1 {
		t.Fatalf("%d RPCs after a cached call, want 1", n)
	}
	spanrecorder.AssertAttr(t, e.spans.Span(t, identity.SpanResolve), identity.AttrIdentityCache, "hit")
}

// A forged X-User-Id, Mcp-Session-Id or X-Agent-Name next to a valid token
// doesn't change the principal, and is never sent to the controller.
func TestResolveForgedHeadersIgnored(t *testing.T) {
	e := newEnv(t)
	id, token, _ := e.session(t)
	other := e.fake.AddSession(ns, "echo-b", "other", "")
	e.fake.OnResolveAgentIdentity(fakecontroller.ResolveStep{Token: token, Response: e.fake.IdentityResponse(id)})

	plain := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	plain.Header.Set("Authorization", "Bearer "+token)
	forged := plain.Clone(context.Background())
	forged.Header.Set("X-User-Id", "system:serviceaccount:kagent:someone-else")
	forged.Header.Set("Mcp-Session-Id", other.GetId())
	forged.Header.Set("X-Agent-Name", ns+"/echo-b")

	p1, err := identity.ResolveRequest(context.Background(), e.resolver, plain)
	if err != nil {
		t.Fatalf("plain: %v", err)
	}
	e.resolver = mustFreshResolver(t, e) // no cache: the forged request goes to the controller too
	e.fake.OnResolveAgentIdentity(fakecontroller.ResolveStep{Token: token, Response: e.fake.IdentityResponse(id)})
	p2, err := identity.ResolveRequest(context.Background(), e.resolver, forged)
	if err != nil {
		t.Fatalf("forged: %v", err)
	}
	if p1.SessionID != id || p2.SessionID != id || p2.Agent.Name != "echo-a" || p2.Agent.UID != p1.Agent.UID {
		t.Fatalf("forged headers changed the principal: %+v vs %+v", p2, p1)
	}
	for _, r := range e.fake.RequestsFor(fakecontroller.MethodResolveAgentIdentity) {
		if len(r.XUserID) != 0 || len(r.Authorization) != 1 || r.Authorization[0] != "Bearer "+token {
			t.Fatalf("controller saw x-user-id %q / %d authorization values", r.XUserID, len(r.Authorization))
		}
	}
}

func mustFreshResolver(t *testing.T, e *env) *identity.CachingResolver {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	v := mustVerifier(t, ctx, e.issuer)
	r, err := identity.NewResolver(identity.ResolverConfig{Verifier: v, Directory: e.dir, CacheTTL: time.Minute, Now: e.clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestResolveLocalFailuresNeverReachController(t *testing.T) {
	e := newEnv(t)
	_, token, _ := e.session(t)
	a := fakejwks.SessionActor(ns, uuid.NewString())
	for name, authz := range map[string][]string{
		"no header":      nil,
		"two headers":    {"Bearer " + token, "Bearer " + token},
		"basic":          {"Basic " + token},
		"wrong audience": bearer(e.issuer.Mint(t, fakejwks.Claims{Actor: &a, Audience: []string{"kagent-agent-info"}})),
		"worker actor":   bearer(e.issuer.Mint(t, fakejwks.Claims{Actor: &fakejwks.Actor{Atespace: ns, ActorName: "worker-for-actor", ActorUID: "u"}})),
	} {
		_, err := e.resolver.Resolve(context.Background(), authz)
		ie := wantIdentityError(t, err, identity.ErrUnauthenticated, identity.CodeUnauthenticated, false)
		if ie.Message != "invalid actor credential" {
			t.Errorf("%s: message %q", name, ie.Message)
		}
	}
	if n := resolveCalls(e); n != 0 {
		t.Fatalf("%d RPCs for locally invalid credentials, want 0", n)
	}
}

// PermissionDenied, NotFound, Unauthenticated (and InvalidArgument) are
// unauthenticated, and nothing is cached: the next call asks again.
func TestResolveCredentialErrorsNotCached(t *testing.T) {
	for _, tc := range []struct {
		code    codes.Code
		message string
	}{
		{codes.PermissionDenied, "session not active (PermissionDenied)"},
		{codes.NotFound, "agent deleted or recreated (NotFound)"},
		{codes.Unauthenticated, "actor credential rejected by the controller (Unauthenticated)"},
		{codes.InvalidArgument, "invalid actor credential (InvalidArgument)"},
	} {
		t.Run(tc.code.String(), func(t *testing.T) {
			e := newEnv(t)
			id, token, _ := e.session(t)
			e.fake.OnResolveAgentIdentity(
				fakecontroller.ResolveStep{Token: token, Err: status.Error(tc.code, "controller says no")},
				fakecontroller.ResolveStep{Token: token, Response: e.fake.IdentityResponse(id)},
			)
			_, err := e.resolver.Resolve(context.Background(), bearer(token))
			ie := wantIdentityError(t, err, identity.ErrUnauthenticated, identity.CodeUnauthenticated, false)
			if ie.Message != tc.message {
				t.Fatalf("message %q, want %q", ie.Message, tc.message)
			}
			spanrecorder.AssertAttr(t, e.spans.Span(t, identity.SpanResolve), identity.AttrErrorCode, "unauthenticated")
			if _, err := e.resolver.Resolve(context.Background(), bearer(token)); err != nil {
				t.Fatalf("second call (session now active): %v", err)
			}
			if n := resolveCalls(e); n != 2 {
				t.Fatalf("%d RPCs, want 2 (no negative caching)", n)
			}
		})
	}
}

func TestResolveUnavailable(t *testing.T) {
	e := newEnv(t)
	id, token, _ := e.session(t)
	e.fake.OnResolveAgentIdentity(
		fakecontroller.ResolveStep{Err: status.Error(codes.Unavailable, "down")},
		fakecontroller.ResolveStep{Err: status.Error(codes.Internal, "boom")},
		fakecontroller.ResolveStep{Response: e.fake.IdentityResponse(id)},
	)
	for range 2 {
		_, err := e.resolver.Resolve(context.Background(), bearer(token))
		wantIdentityError(t, err, identity.ErrUpstream, identity.CodeUnavailable, true)
	}
	if _, err := e.resolver.Resolve(context.Background(), bearer(token)); err != nil {
		t.Fatalf("after recovery: %v", err)
	}
	if n := resolveCalls(e); n != 3 {
		t.Fatalf("%d RPCs, want 3", n)
	}
}

func TestResolveTimeout(t *testing.T) {
	e := newEnv(t, withIdentityTimeout(200*time.Millisecond))
	id, token, _ := e.session(t)
	e.fake.OnResolveAgentIdentity(fakecontroller.ResolveStep{Delay: 2 * time.Second, Response: e.fake.IdentityResponse(id)})
	start := time.Now()
	_, err := e.resolver.Resolve(context.Background(), bearer(token))
	ie := wantIdentityError(t, err, identity.ErrUpstream, identity.CodeUnavailable, true)
	if el := time.Since(start); el > time.Second {
		t.Fatalf("timed out after %v, want about identity.controllerTimeout (200ms)", el)
	}
	if !strings.Contains(ie.Message, "DeadlineExceeded") {
		t.Fatalf("message %q, want it to name DeadlineExceeded", ie.Message)
	}
}

func TestResolveUnreachableController(t *testing.T) {
	e := newEnv(t)
	_, token, _ := e.session(t)
	dead := deadDirectory(t, e)
	r, err := identity.NewResolver(identity.ResolverConfig{Verifier: mustVerifier(t, context.Background(), e.issuer), Directory: dead, CacheTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Resolve(context.Background(), bearer(token))
	wantIdentityError(t, err, identity.ErrUpstream, identity.CodeUnavailable, true)
}

func TestResolveInconsistentAnswer(t *testing.T) {
	for name, mutate := range map[string]func(*apiv1.ResolveAgentIdentityResponse){
		"session_id":    func(r *apiv1.ResolveAgentIdentityResponse) { r.SessionId = uuid.NewString() },
		"namespace":     func(r *apiv1.ResolveAgentIdentityResponse) { r.Agent.Namespace = "other-ns" },
		"empty uid":     func(r *apiv1.ResolveAgentIdentityResponse) { r.Agent.Uid = "" },
		"empty name":    func(r *apiv1.ResolveAgentIdentityResponse) { r.Agent.Name = "" },
		"missing agent": func(r *apiv1.ResolveAgentIdentityResponse) { r.Agent = nil },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			id, token, _ := e.session(t)
			resp := e.fake.IdentityResponse(id)
			mutate(resp)
			e.fake.OnResolveAgentIdentity(fakecontroller.ResolveStep{Response: resp})
			_, err := e.resolver.Resolve(context.Background(), bearer(token))
			wantIdentityError(t, err, identity.ErrUnauthenticated, identity.CodeUnauthenticated, false)
			if !strings.Contains(e.logs.String(), "inconsistent with the actor token") {
				t.Fatalf("no fault log; logs:\n%s", e.logs.String())
			}
		})
	}
}

// 50 parallel first calls for one session: exactly one RPC.
func TestResolveSingleFlight(t *testing.T) {
	e := newEnv(t)
	id, token, _ := e.session(t)
	e.fake.OnResolveAgentIdentity(fakecontroller.ResolveStep{Token: token, Delay: 300 * time.Millisecond, Response: e.fake.IdentityResponse(id)})

	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for range 50 {
		wg.Go(func() {
			p, err := e.resolver.Resolve(context.Background(), bearer(token))
			if err == nil && p.SessionID != id {
				err = fmt.Errorf("session %q", p.SessionID)
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("parallel Resolve: %v", err)
		}
	}
	if n := resolveCalls(e); n != 1 {
		t.Fatalf("%d RPCs for 50 parallel first calls, want 1", n)
	}
}

// A cached entry ends at the token's exp when that comes before the TTL.
func TestResolveCacheExpiresAtTokenExp(t *testing.T) {
	e := newEnv(t, withTTL(60*time.Second))
	s := e.fake.AddSession(ns, "echo-a", "test", "")
	a := fakejwks.SessionActor(ns, s.GetId())
	token := e.issuer.Mint(t, fakejwks.Claims{Actor: &a, ExpiresAt: e.clock.Now().Add(30 * time.Second)})
	e.fake.OnResolveAgentIdentity(
		fakecontroller.ResolveStep{Response: e.fake.IdentityResponse(s.GetId())},
		fakecontroller.ResolveStep{Response: e.fake.IdentityResponse(s.GetId())},
	)
	mustResolve(t, e, token)
	e.clock.Advance(29 * time.Second)
	mustResolve(t, e, token)
	if n := resolveCalls(e); n != 1 {
		t.Fatalf("before exp: %d RPCs, want 1", n)
	}
	e.clock.Advance(2 * time.Second) // past exp (31 s), well before the TTL
	mustResolve(t, e, token)
	if n := resolveCalls(e); n != 2 {
		t.Fatalf("after exp: %d RPCs, want 2", n)
	}
}

// A cached entry ends at the TTL when the token lives longer, and a label
// change on the Agent is seen after it.
func TestResolveLabelChangeSeenAfterTTL(t *testing.T) {
	e := newEnv(t, withTTL(60*time.Second))
	id, token, _ := e.session(t) // exp now + 10 min
	before := e.fake.IdentityResponse(id)
	after := e.fake.IdentityResponse(id)
	after.Agent.Labels = map[string]string{"team": "b", "tier": "gold"}
	e.fake.OnResolveAgentIdentity(fakecontroller.ResolveStep{Response: before}, fakecontroller.ResolveStep{Response: after})

	if p := mustResolve(t, e, token); p.Agent.Labels["team"] != "a" {
		t.Fatalf("labels %v", p.Agent.Labels)
	}
	e.clock.Advance(59 * time.Second)
	if p := mustResolve(t, e, token); p.Agent.Labels["team"] != "a" {
		t.Fatalf("within TTL: labels %v, want the cached ones", p.Agent.Labels)
	}
	e.clock.Advance(2 * time.Second)
	if p := mustResolve(t, e, token); !maps.Equal(p.Agent.Labels, after.Agent.Labels) {
		t.Fatalf("after TTL: labels %v, want %v", p.Agent.Labels, after.Agent.Labels)
	}
	if n := resolveCalls(e); n != 2 {
		t.Fatalf("%d RPCs, want 2", n)
	}
}

// The token never appears in logs, spans or error bodies, on success and on
// every failure path.
func TestResolveTokenNeverLeaks(t *testing.T) {
	e := newEnv(t, withIdentityTimeout(200*time.Millisecond))
	id, token, _ := e.session(t)
	good := e.fake.IdentityResponse(id)
	bad := e.fake.IdentityResponse(id)
	bad.SessionId = uuid.NewString()
	e.fake.OnResolveAgentIdentity(
		fakecontroller.ResolveStep{Err: status.Error(codes.PermissionDenied, "no")},
		fakecontroller.ResolveStep{Err: status.Error(codes.Unavailable, "down")},
		fakecontroller.ResolveStep{Delay: time.Second, Response: good},
		fakecontroller.ResolveStep{Response: bad},
		fakecontroller.ResolveStep{Response: good},
	)
	var bodies []string
	for range 5 {
		_, err := e.resolver.Resolve(context.Background(), bearer(token))
		if err != nil {
			var ie *identity.Error
			errors.As(err, &ie)
			bodies = append(bodies, err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", ie), ie.Cause().Error())
		}
	}
	mustResolve(t, e, token) // cache hit
	// Local failures carry the token too.
	for _, authz := range [][]string{{"Basic " + token}, {"Bearer " + token + "x"}, {"Bearer " + token, "Bearer " + token}} {
		_, err := e.resolver.Resolve(context.Background(), authz)
		var ie *identity.Error
		errors.As(err, &ie)
		bodies = append(bodies, err.Error(), fmt.Sprintf("%#v", ie), ie.Cause().Error())
	}

	secrets := []string{token, strings.Split(token, ".")[2]} // the whole token and its signature
	for _, s := range secrets {
		for _, b := range bodies {
			if strings.Contains(b, s) {
				t.Fatalf("token in an error body: %q", b)
			}
		}
		if strings.Contains(e.logs.String(), s) {
			t.Fatalf("token in logs:\n%s", e.logs.String())
		}
		for _, span := range e.spans.Ended() {
			check := func(where, v string) {
				if strings.Contains(v, s) {
					t.Fatalf("token in span %s %s", span.Name(), where)
				}
			}
			check("name", span.Name())
			check("status", span.Status().Description)
			for _, kv := range span.Attributes() {
				check(string(kv.Key), kv.Value.Emit())
			}
			for _, ev := range span.Events() {
				check(ev.Name, ev.Name)
				for _, kv := range ev.Attributes {
					check(ev.Name+"."+string(kv.Key), kv.Value.Emit())
				}
			}
		}
	}
	if len(e.spans.Named(identity.SpanResolve)) != 9 {
		t.Fatalf("%d identity.resolve spans, want 9", len(e.spans.Named(identity.SpanResolve)))
	}
}

func mustResolve(t *testing.T, e *env, token string) identity.Principal {
	t.Helper()
	p, err := e.resolver.Resolve(context.Background(), bearer(token))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return p
}
