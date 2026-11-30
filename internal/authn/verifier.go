// Copyright the kagent authors.
// Modifications copyright (c) 2026 Lagomorph Labs (listed below).
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// Ported from kagent v1.0.1 (https://github.com/kagent-dev/kagent, commit
// 558e3d7), file go/core/internal/substrate/actor_jwt.go, with
// clientTLSConfig from go/core/internal/substrate/client.go. The upstream
// package is internal/, so it can't be imported (ai/architecture/identity.md,
// "Verifier").
//
// Changes from upstream, and only these:
//   - The leeway is a constructor argument (config identity.clockLeeway)
//     instead of the constant runtimeJWTClockSkew (30 s).
//   - The audience comes from config identity.audience (kagent-collab); the
//     constructor already took it as an argument upstream.
//   - ForAudience is not copied (one audience here).
//   - The JWKS refresh error is logged with log/slog instead of kagent's
//     logging package.
//   - clientTLSConfig keeps only the CA part (no client certificate).
//   - The fixed 1-minute refresh interval is the package variable
//     jwksRefreshInterval, so the rotation test can shorten it; nothing else
//     changes it.

// Package authn verifies the Substrate actor JWT that the egress gateway
// injects on every /mcp request.
package authn

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/lestrrat-go/jwx/jwk"
)

// RuntimeJWTAudience is kagent's runtime audience. A token for any other
// audience that also carries it is rejected (actor_jwt.go lines 22, 170-172).
const RuntimeJWTAudience = "kagent-runtime"

// jwksRefreshInterval is upstream's fixed time.Minute (actor_jwt.go line 95).
var jwksRefreshInterval = time.Minute

// Verifier is the port the identity resolver depends on, so tests can fake it.
type Verifier interface {
	// Verify checks signature, issuer, audience, time claims and actor claims.
	Verify(ctx context.Context, raw string) (ActorIdentity, error)
}

// ActorIdentity is the identity asserted by Substrate's actor.ate.dev claim.
// Worker-for-actor tokens deliberately use a different claim and subject.
// (actor_jwt.go lines 26-32)
type ActorIdentity struct {
	Atespace  string `json:"atespace"`
	ActorName string `json:"actorName"`
	ActorUID  string `json:"actorUID"`
}

// actor_jwt.go lines 34-37.
type actorClaims struct {
	jwt.RegisteredClaims
	Actor ActorIdentity `json:"actor.ate.dev"`
}

// ActorJWTVerifier trusts one configured issuer and refreshes its signing keys.
// (actor_jwt.go lines 39-45, plus leeway)
type ActorJWTVerifier struct {
	issuer   string
	jwksURL  string
	keys     *jwk.AutoRefresh
	audience string
	leeway   time.Duration
}

var _ Verifier = (*ActorJWTVerifier)(nil)

// NewActorJWTVerifier loads discovery over verified TLS. The context owns key
// refreshes; callers must cancel it when the verifier is no longer used.
// (actor_jwt.go lines 47-113; the leeway argument is new)
func NewActorJWTVerifier(ctx context.Context, issuer, caFile, audience string, leeway time.Duration) (*ActorJWTVerifier, error) {
	if audience == "" || strings.TrimSpace(audience) != audience {
		return nil, fmt.Errorf("actor JWT audience must not be empty or have surrounding whitespace")
	}
	if leeway < 0 {
		return nil, fmt.Errorf("actor JWT clock leeway must not be negative")
	}
	if err := validateIssuerURL(issuer); err != nil {
		return nil, err
	}
	tlsConfig, err := clientTLSConfig(caFile)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	client := &http.Client{
		Transport: transport, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer transport.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(issuer, "/")+"/.well-known/openid-configuration", nil)
	if err != nil {
		return nil, fmt.Errorf("create Actor JWT discovery request: %w", err)
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch Actor JWT discovery: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("actor JWT discovery returned HTTP %d", response.StatusCode)
	}
	var discovery struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&discovery); err != nil {
		return nil, fmt.Errorf("decode Actor JWT discovery: %w", err)
	}
	if discovery.Issuer != issuer {
		return nil, fmt.Errorf("actor JWT discovery issuer does not match configured issuer")
	}
	if err := validateIssuerURL(discovery.JWKSURI); err != nil {
		return nil, fmt.Errorf("invalid Actor JWT signing key URL: %w", err)
	}
	keys := jwk.NewAutoRefresh(ctx)
	// Refresh on a fixed interval instead of allowing untrusted token kids to
	// trigger network requests. Publish new keys at least a minute before use.
	keys.Configure(discovery.JWKSURI, jwk.WithHTTPClient(client), jwk.WithRefreshInterval(jwksRefreshInterval))
	if _, err := keys.Refresh(ctx, discovery.JWKSURI); err != nil {
		return nil, fmt.Errorf("load Actor JWT signing keys: %w", err)
	}
	errors := make(chan jwk.AutoRefreshError, 1)
	keys.ErrorSink(errors)
	go func() {
		defer transport.CloseIdleConnections()
		for {
			select {
			case <-ctx.Done():
				return
			case err := <-errors:
				slog.ErrorContext(ctx, "failed to refresh Actor JWT signing keys", "error", err.Error)
			}
		}
	}()
	return &ActorJWTVerifier{issuer: issuer, jwksURL: discovery.JWKSURI, keys: keys, audience: audience, leeway: leeway}, nil
}

// SessionID identifies a kagent Session actor. Other Substrate actors do not gain
// Session authority merely by having a valid issuer signature.
// (actor_jwt.go lines 123-135, unchanged)
func (a ActorIdentity) SessionID() (string, error) {
	id, ok := strings.CutPrefix(a.ActorName, "session-")
	if !ok || a.Atespace == "" || a.ActorUID == "" {
		return "", fmt.Errorf("actor does not identify a kagent Session")
	}
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.String() != id {
		return "", fmt.Errorf("actor has an invalid Session identifier")
	}
	return id, nil
}

// actor_jwt.go lines 137-143, unchanged.
func validateIssuerURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return fmt.Errorf("expected an HTTPS issuer URL without credentials, query, or fragment")
	}
	return nil
}

// Verify authenticates an Actor token for this verifier's audience. Authorization remains with the
// control-plane service and checks this identity against the recorded Actor UID.
// (actor_jwt.go lines 145-185; only the leeway changed)
func (v *ActorJWTVerifier) Verify(ctx context.Context, raw string) (ActorIdentity, error) {
	if v.audience == "" || strings.TrimSpace(v.audience) != v.audience {
		return ActorIdentity{}, fmt.Errorf("actor JWT verifier has no valid audience")
	}
	claims := &actorClaims{}
	_, err := jwt.ParseWithClaims(raw, claims, func(token *jwt.Token) (any, error) {
		kid, ok := token.Header["kid"].(string)
		if !ok || kid == "" {
			return nil, fmt.Errorf("actor JWT requires a signing key ID")
		}
		keys, err := v.keys.Fetch(ctx, v.jwksURL)
		if err != nil {
			return nil, fmt.Errorf("get Actor JWT signing keys: %w", err)
		}
		key, ok := keys.LookupKeyID(kid)
		if !ok || key.Algorithm() != token.Method.Alg() || key.KeyUsage() != "sig" {
			return nil, fmt.Errorf("actor JWT signing key is not trusted")
		}
		var publicKey any
		if err := key.Raw(&publicKey); err != nil {
			return nil, fmt.Errorf("decode Actor JWT signing key: %w", err)
		}
		return publicKey, nil
	}, jwt.WithValidMethods([]string{"ES256", "RS256", "RS384", "RS512"}),
		jwt.WithIssuer(v.issuer), jwt.WithAudience(v.audience), jwt.WithExpirationRequired(), jwt.WithIssuedAt(),
		jwt.WithLeeway(v.leeway))
	if err != nil {
		return ActorIdentity{}, fmt.Errorf("verify Actor JWT: %w", err)
	}
	if v.audience != RuntimeJWTAudience && slices.Contains(claims.Audience, RuntimeJWTAudience) {
		return ActorIdentity{}, fmt.Errorf("outbound Actor token also grants runtime authority")
	}
	a := claims.Actor
	if a.Atespace == "" || a.ActorName == "" || a.ActorUID == "" || strings.ContainsAny(a.Atespace+a.ActorName, "/") ||
		claims.Subject != "actor/"+a.Atespace+"/"+a.ActorName || claims.NotBefore == nil || claims.IssuedAt == nil {
		return ActorIdentity{}, fmt.Errorf("actor JWT has incomplete or inconsistent identity claims")
	}
	return a, nil
}

// clientTLSConfig is the CA part of client.go lines 71-93 (no client certificate).
func clientTLSConfig(caFile string) (*tls.Config, error) {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("authn: read CA file: %w", err)
		}
		tlsCfg.RootCAs = x509.NewCertPool()
		if !tlsCfg.RootCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("authn: CA file %q contains no certificates", caFile)
		}
	}
	return tlsCfg, nil
}
