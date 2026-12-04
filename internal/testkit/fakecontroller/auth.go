package fakecontroller

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// The owner identity of the demo (glossary "owner identity"): the shared
// trusted-proxy JWT that kagent-front injects and the proxy sends.
const (
	OwnerIssuer  = "kagent-collab-demo"
	OwnerSubject = "admin@kagent.dev"
)

// OwnerToken builds an unsigned trusted-proxy JWT like the demo's owner token:
// HS256 header, the given claims, and a junk signature. kagent in trusted-proxy
// mode never checks the signature, only the claims.
func OwnerToken(issuer, subject string) string {
	return TokenWithClaims(map[string]any{"iss": issuer, "sub": subject})
}

// DefaultOwnerToken is OwnerToken(OwnerIssuer, OwnerSubject), the token the fake
// accepts as the owner unless WithOwnerToken says otherwise.
var DefaultOwnerToken = OwnerToken(OwnerIssuer, OwnerSubject)

// TokenWithClaims builds an unsigned JWT with arbitrary claims, for tests of
// rejected owner tokens (expired, no sub, a kubernetes.io claim, ...).
func TokenWithClaims(claims map[string]any) string {
	header, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	enc := base64.RawURLEncoding
	return enc.EncodeToString(header) + "." + enc.EncodeToString(payload) + "." + enc.EncodeToString([]byte("not-a-signature"))
}

// PrincipalID is kagent's auth.PrincipalID (go/core/pkg/auth/credential.go @
// 558e3d7): base64url(authority) + "." + base64url(subject). In trusted-proxy
// mode the authority is "trusted-proxy:" + iss, and this is what kagent stores
// as Session.creator.
func PrincipalID(authority, subject string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(authority)) + "." + base64.RawURLEncoding.EncodeToString([]byte(subject))
}

// TrustedProxyPrincipalID is the creator kagent records for a trusted-proxy
// token with these claims.
func TrustedProxyPrincipalID(issuer, subject string) string {
	return PrincipalID("trusted-proxy:"+issuer, subject)
}

var errUnauthenticated = errors.New("unauthenticated: missing or invalid Authorization header")

// authenticateTrustedProxy mirrors kagent's ProxyAuthenticator
// (go/core/internal/httpserver/auth/proxy_authn.go @ 558e3d7, userIdClaim
// "sub"): exactly one Authorization header, "Bearer " prefix, a JWT whose
// payload parses, a non-empty sub, and exp (if present) in the future. The
// signature is never checked. X-User-Id is ignored, so a bare X-User-Id fails.
func authenticateTrustedProxy(h http.Header, now time.Time) (string, error) {
	values := h.Values("Authorization")
	if len(values) != 1 {
		return "", errUnauthenticated
	}
	token, ok := strings.CutPrefix(values[0], "Bearer ")
	if !ok {
		return "", errUnauthenticated
	}
	claims, err := unverifiedClaims(token)
	if err != nil {
		return "", errUnauthenticated
	}
	sub, _ := claims["sub"].(string)
	if sub == "" {
		return "", errUnauthenticated
	}
	if raw, exists := claims["exp"]; exists {
		seconds, ok := raw.(float64)
		if !ok || seconds <= float64(now.Unix()) {
			return "", errUnauthenticated
		}
	}
	iss, _ := claims["iss"].(string)
	return TrustedProxyPrincipalID(iss, sub), nil
}

func unverifiedClaims(token string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errUnauthenticated
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	claims := map[string]any{}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, err
	}
	return claims, nil
}

// checkActorBearer mirrors kagent's agentidentity.Authenticate header rules
// for ResolveAgentIdentity: exactly one Authorization header, scheme Bearer
// (any case), a non-empty token of at most 131072 bytes.
func checkActorBearer(h http.Header) (string, error) {
	values := h.Values("Authorization")
	if len(values) != 1 {
		return "", errors.New("One Agent identity Bearer credential is required")
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || len(token) > 131072 {
		return "", errors.New("Invalid Agent identity credential")
	}
	return token, nil
}
