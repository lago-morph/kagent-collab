//go:build contract

// contract: identity/owner-* (ai/architecture/identity.md "Integration
// tests"): the trusted-proxy owner credential from owner.tokenFile, against
// the fakecontroller.
package identity_test

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/metadata"

	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/internal/readiness"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
)

// The fake sees exactly the bearer from owner.tokenFile, on gRPC and on A2A
// HTTP.
func TestOwnerExactBearerFromTokenFile(t *testing.T) {
	e := newEnv(t)
	e.fake.OnListSessions(fakecontroller.Step{})
	if _, _, err := e.client.ListSessions(context.Background(), kagent.ListSessionsRequest{Limit: 1}); err != nil {
		t.Fatalf("ListSessions as the owner: %v", err)
	}
	r := listCalls(e)[0]
	if len(r.Authorization) != 1 || r.Authorization[0] != "Bearer "+fakecontroller.DefaultOwnerToken || len(r.XUserID) != 0 {
		t.Fatal("ListSessions did not carry exactly the owner bearer from the file")
	}
	if r.Principal != e.fake.OwnerPrincipalID() {
		t.Fatalf("principal %q, want %q", r.Principal, e.fake.OwnerPrincipalID())
	}

	req, _ := http.NewRequest(http.MethodPost, e.fake.AgentURL(ns, "echo-a"), nil)
	req.Header.Set("Authorization", "Bearer something-else")
	if err := e.owner.HTTP(req); err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Values("Authorization"); len(got) != 1 || got[0] != "Bearer "+fakecontroller.DefaultOwnerToken {
		t.Fatal("HTTP did not set exactly the owner bearer")
	}

	// GRPC replaces an authorization already in the outgoing metadata.
	ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer actor", "x-other", "kept")
	ctx, err := e.owner.GRPC(ctx)
	if err != nil {
		t.Fatal(err)
	}
	md, _ := metadata.FromOutgoingContext(ctx)
	if got := md.Get("authorization"); len(got) != 1 || got[0] != "Bearer "+fakecontroller.DefaultOwnerToken || md.Get("x-other")[0] != "kept" {
		t.Fatal("GRPC metadata does not hold exactly the owner bearer")
	}
}

// Rewriting the file switches the token without a restart.
func TestOwnerTokenFileRewrite(t *testing.T) {
	first := fakecontroller.TokenWithClaims(map[string]any{"iss": fakecontroller.OwnerIssuer, "sub": fakecontroller.OwnerSubject, "jti": "1"})
	second := fakecontroller.TokenWithClaims(map[string]any{"iss": fakecontroller.OwnerIssuer, "sub": fakecontroller.OwnerSubject, "jti": "2"})
	fake := fakecontroller.New(t, fakecontroller.WithOwnerToken(first))
	path := writeTokenFile(t, t.TempDir(), first)
	owner, err := identity.NewTokenFileOwner(path)
	if err != nil {
		t.Fatal(err)
	}
	client, err := kagent.New(kagent.Config{ControllerAddr: fake.Addr(), Owner: owner, IdentityTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	fake.OnListSessions(fakecontroller.Step{}, fakecontroller.Step{})

	if _, _, err := client.ListSessions(context.Background(), kagent.ListSessionsRequest{Limit: 1}); err != nil {
		t.Fatal(err)
	}
	// Rewrite the file the way a Secret update lands: a new file renamed over
	// the old path.
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(second), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	if _, _, err := client.ListSessions(context.Background(), kagent.ListSessionsRequest{Limit: 1}); err != nil {
		t.Fatal(err)
	}
	reqs := fake.RequestsFor(fakecontroller.MethodListSessions)
	if reqs[0].Authorization[0] != "Bearer "+first || reqs[1].Authorization[0] != "Bearer "+second {
		t.Fatal("the rewritten token file was not picked up")
	}
}

// A token kagent would route to TokenReview, or can't read as a user, is
// refused at startup, and the error doesn't contain the token.
func TestOwnerForbiddenClaimsRefusedAtStartup(t *testing.T) {
	for name, token := range map[string]string{
		"kubernetes.io claim": fakecontroller.TokenWithClaims(map[string]any{
			"iss": fakecontroller.OwnerIssuer, "sub": fakecontroller.OwnerSubject, "kubernetes.io": map[string]any{"namespace": "kagent"}}),
		"service account sub": fakecontroller.TokenWithClaims(map[string]any{
			"iss": "https://kubernetes.default.svc", "sub": "system:serviceaccount:kagent:collab-proxy"}),
		"no sub":  fakecontroller.TokenWithClaims(map[string]any{"iss": fakecontroller.OwnerIssuer}),
		"expired": fakecontroller.TokenWithClaims(map[string]any{"iss": fakecontroller.OwnerIssuer, "sub": "a", "exp": time.Now().Add(-time.Minute).Unix()}),
		"not jwt": "not-a-jwt",
		"empty":   "",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := identity.NewTokenFileOwner(writeTokenFile(t, t.TempDir(), token))
			if err == nil {
				t.Fatal("NewTokenFileOwner accepted the token")
			}
			if token != "" && strings.Contains(err.Error(), token) {
				t.Fatal("error contains the token")
			}
		})
	}
	if _, err := identity.NewTokenFileOwner("/nonexistent/token"); err == nil {
		t.Fatal("missing token file accepted")
	}
	// A token without exp is fine: kagent checks exp only if present.
	if _, err := identity.NewTokenFileOwner(writeTokenFile(t, t.TempDir(), fakecontroller.DefaultOwnerToken)); err != nil {
		t.Fatalf("the demo owner token was refused: %v", err)
	}
}

// PrincipalID() equals kagent's auth.PrincipalID("trusted-proxy:"+iss, sub)
// for the token's claims (golden value).
func TestOwnerPrincipalIDGolden(t *testing.T) {
	const golden = "dHJ1c3RlZC1wcm94eTprYWdlbnQtY29sbGFiLWRlbW8.YWRtaW5Aa2FnZW50LmRldg" // trusted-proxy:kagent-collab-demo . admin@kagent.dev
	owner, err := identity.NewTokenFileOwner(writeTokenFile(t, t.TempDir(), fakecontroller.DefaultOwnerToken))
	if err != nil {
		t.Fatal(err)
	}
	if got := owner.PrincipalID(); got != golden {
		t.Fatalf("PrincipalID = %q, want %q", got, golden)
	}
	if got := identity.PrincipalID("trusted-proxy:kagent-collab-demo", "admin@kagent.dev"); got != golden {
		t.Fatalf("identity.PrincipalID = %q", got)
	}
	// And it is the creator the controller records for sessions it creates.
	e := newEnv(t)
	e.fake.OnCreateSession(fakecontroller.Step{})
	s, err := e.client.CreateSession(context.Background(), kagent.CreateSessionRequest{Namespace: ns, Agent: "echo-a", RequestID: "r-1", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	if s.GetCreator() != golden {
		t.Fatalf("controller recorded creator %q, want %q", s.GetCreator(), golden)
	}
}

// The controller rejects the owner token at startup: the proxy stays not
// ready and logs the line.
func TestOwnerRejectedAtStartupNotReady(t *testing.T) {
	// The fake's owner is a different principal, so it refuses ours.
	e := newEnv(t, withFake(fakecontroller.WithOwnerToken(fakecontroller.OwnerToken("other-issuer", "someone"))))
	gate := readiness.New()
	input := gate.Register(readiness.InputOwnerProbe)
	gate.Seal()

	done := make(chan struct{})
	go func() {
		identity.RunOwnerProbe(context.Background(), e.dir, 10*time.Millisecond, input.Done)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the probe kept going after the owner token was refused")
	}
	if gate.Ready() {
		t.Fatal("ready although the controller refused the owner token")
	}
	if !strings.Contains(e.logs.String(), "owner token rejected by the controller; it must run in trusted-proxy mode") {
		t.Fatalf("missing log line; logs:\n%s", e.logs.String())
	}
	if n := len(listCalls(e)); n != 1 {
		t.Fatalf("%d probe calls, want 1", n)
	}
}

// The probe succeeds: readiness input done after one ListSessions{limit: 1}.
func TestOwnerProbeReady(t *testing.T) {
	e := newEnv(t)
	e.fake.OnListSessions(fakecontroller.Step{})
	gate := readiness.New()
	input := gate.Register(readiness.InputOwnerProbe)
	gate.Seal()
	identity.RunOwnerProbe(context.Background(), e.dir, 10*time.Millisecond, input.Done)
	if !gate.Ready() {
		t.Fatal("not ready after a successful owner probe")
	}
	reqs := listCalls(e)
	if len(reqs) != 1 {
		t.Fatalf("%d probe calls, want 1", len(reqs))
	}
	if got := reqs[0].Body.(*apiv1.ListSessionsRequest); got.GetPage().GetLimit() != 1 || got.GetAgent() != nil {
		t.Fatalf("probe request = %v, want ListSessions{limit: 1}", got)
	}
}
