//go:build contract

// Smoke test of the fake issuer against the proxy's own verifier
// (internal/authn): discovery and JWKS over TLS with the CA file, valid tokens,
// and the minting tricks the identity tests use.
package fakejwks_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"kagent-collab/proxy/internal/authn"
	"kagent-collab/proxy/internal/testkit/fakejwks"
)

func TestIssuerWithVerifier(t *testing.T) {
	iss := fakejwks.New(t)
	rsa := iss.AddKey(t, "rsa-1", "RS256")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	v, err := authn.NewActorJWTVerifier(ctx, iss.URL, iss.CAFile, fakejwks.DefaultAudience, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if iss.Requests("/.well-known/openid-configuration") != 1 || iss.Requests(fakejwks.JWKSPath) != 1 {
		t.Fatal("discovery and JWKS not fetched once each")
	}

	sessionID := uuid.NewString()
	token, actor := iss.MintSession(t, "kagent", sessionID)
	id, err := v.Verify(ctx, token)
	if err != nil {
		t.Fatalf("valid ES256 token: %v", err)
	}
	if got, _ := id.SessionID(); got != sessionID || id.ActorUID != actor.ActorUID || id.Atespace != "kagent" {
		t.Fatalf("identity = %+v", id)
	}
	if _, err := v.Verify(ctx, iss.Mint(t, fakejwks.Claims{Actor: &actor, KID: rsa.KID})); err != nil {
		t.Fatalf("valid RS256 token: %v", err)
	}

	now := time.Now()
	bad := map[string]fakejwks.Claims{
		"HS256":          {Actor: &actor, Alg: "HS256"},
		"none":           {Actor: &actor, Alg: "none"},
		"no kid":         {Actor: &actor, NoKID: true},
		"unknown kid":    {Actor: &actor, KID: "unpublished"},
		"expired":        {Actor: &actor, ExpiresAt: now.Add(-time.Minute)},
		"nbf future":     {Actor: &actor, NotBefore: now.Add(time.Minute)},
		"no exp":         {Actor: &actor, Omit: []string{"exp"}},
		"wrong aud":      {Actor: &actor, Audience: []string{"kagent-agent-info"}},
		"runtime aud":    {Actor: &actor, Audience: []string{"kagent-collab", "kagent-runtime"}},
		"wrong issuer":   {Actor: &actor, Issuer: "https://elsewhere.example"},
		"sub mismatch":   {Actor: &actor, Subject: "actor/kagent/someone-else"},
		"no actor claim": {Subject: "actor/kagent/session-" + sessionID},
	}
	for name, c := range bad {
		if _, err := v.Verify(ctx, iss.Mint(t, c)); err == nil {
			t.Errorf("%s: verified, want rejected", name)
		}
	}
	if big := iss.Mint(t, fakejwks.Claims{Actor: &actor, PadTo: 131073}); len(big) < 131073 {
		t.Errorf("PadTo: token is %d bytes", len(big))
	} else if _, err := authn.BearerToken([]string{"Bearer " + big}); err == nil {
		t.Error("oversized token accepted by the header check")
	}

	// A key published with use=enc is not trusted. The verifier refreshes the
	// JWKS every minute, so this one uses a fresh verifier.
	iss.PublishKey(&fakejwks.Key{KID: "enc-1", Alg: "RS256", Private: rsa.Private, Use: "enc"})
	v2, err := authn.NewActorJWTVerifier(ctx, iss.URL, iss.CAFile, fakejwks.DefaultAudience, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v2.Verify(ctx, iss.Mint(t, fakejwks.Claims{Actor: &actor, KID: "enc-1"})); err == nil {
		t.Error("use=enc key: verified, want rejected")
	}
	iss.RemoveKey("enc-1")
}

func TestDiscoveryOverrides(t *testing.T) {
	iss := fakejwks.New(t)
	ctx := context.Background()
	for name, o := range map[string]fakejwks.DiscoveryOverride{
		"issuer mismatch": {Issuer: "https://other.example"},
		"http jwks_uri":   {JWKSURI: strings.Replace(iss.JWKSURL(), "https://", "http://", 1)},
		"redirect":        {RedirectTo: iss.URL + "/elsewhere"},
		"500":             {Status: http.StatusInternalServerError},
	} {
		iss.SetDiscovery(o)
		if _, err := authn.NewActorJWTVerifier(ctx, iss.URL, iss.CAFile, fakejwks.DefaultAudience, 30*time.Second); err == nil {
			t.Errorf("%s: verifier started, want failure", name)
		}
	}
}
