package identity

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.opentelemetry.io/otel/attribute"

	"kagent-collab/proxy/internal/authn"
	"kagent-collab/proxy/internal/telemetry"
)

// Span and attribute names (glossary "Telemetry names").
const (
	SpanResolve       = "identity.resolve"
	AttrIdentityCache = "collab.identity.cache" // "hit" or "miss"
	AttrErrorCode     = "error.code"
)

// AgentRef names a kagent Agent.
type AgentRef struct{ Namespace, Name string }

// Agent is the caller's Agent as the controller reports it, with live labels.
type Agent struct {
	AgentRef
	UID    string
	Labels map[string]string
}

// Principal is who is calling: one session of one Agent.
type Principal struct {
	SessionID       string
	ActorUID        string
	Atespace        string
	Agent           Agent
	RuntimeRevision string
}

// Resolver turns one request's Authorization header into a Principal.
type Resolver interface {
	// Resolve takes the raw Authorization header values of one request.
	Resolve(ctx context.Context, authz []string) (Principal, error)
}

// ResolveRequest resolves an HTTP request's caller from its Authorization
// header alone. Nothing else in the request (X-User-Id, Mcp-Session-Id,
// X-Agent-Name, the body) contributes to identity.
func ResolveRequest(ctx context.Context, res Resolver, r *http.Request) (Principal, error) {
	return res.Resolve(ctx, r.Header.Values("Authorization"))
}

// ResolverConfig configures NewResolver.
type ResolverConfig struct {
	// Verifier checks the actor JWT locally (audience kagent-collab).
	Verifier authn.Verifier
	// Directory forwards the same token to ResolveAgentIdentity.
	Directory Directory
	// CacheTTL is identity.cacheTTL; entries also end at the token's exp.
	CacheTTL time.Duration
	// Now is the cache clock; default time.Now. The verifier keeps its own.
	Now func() time.Time
}

// CachingResolver is the Resolver of identity.md: verify locally, then
// ResolveAgentIdentity with the same token, check the answer against the
// token, and cache the Principal by (session_id, actorUID) for min(cacheTTL,
// token exp), single-flight, failures never cached. Every call is verified
// locally first, so a cache hit never skips signature and expiry checks.
type CachingResolver struct {
	verifier  authn.Verifier
	directory Directory
	ttl       time.Duration
	cache     *ttlCache[Principal]
}

var _ Resolver = (*CachingResolver)(nil)

// NewResolver builds a CachingResolver.
func NewResolver(cfg ResolverConfig) (*CachingResolver, error) {
	switch {
	case cfg.Verifier == nil:
		return nil, errors.New("identity: Verifier is required")
	case cfg.Directory == nil:
		return nil, errors.New("identity: Directory is required")
	case cfg.CacheTTL <= 0:
		return nil, errors.New("identity: CacheTTL must be positive")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &CachingResolver{verifier: cfg.Verifier, directory: cfg.Directory, ttl: cfg.CacheTTL, cache: newTTLCache[Principal](now)}, nil
}

// Resolve implements Resolver. Every error is an *Error: ErrUnauthenticated
// (not retryable) or ErrUpstream (retryable).
func (r *CachingResolver) Resolve(ctx context.Context, authz []string) (p Principal, err error) {
	ctx, span := telemetry.StartSpan(ctx, SpanResolve, nil)
	defer func() {
		var ie *Error
		if errors.As(err, &ie) {
			span.SetAttributes(attribute.String(AttrErrorCode, ie.Code))
		}
		telemetry.EndSpan(span, err)
	}()

	actor, sessionID, token, aerr := authn.Authenticate(ctx, r.verifier, authz)
	if aerr != nil {
		return Principal{}, unauthenticated(msgInvalidCredential, aerr)
	}
	key := sessionID + "/" + actor.ActorUID
	if cached, ok := r.cache.get(key); ok {
		span.SetAttributes(attribute.String(AttrIdentityCache, "hit"))
		return cached, nil
	}
	span.SetAttributes(attribute.String(AttrIdentityCache, "miss"))

	expires := r.cache.now().Add(r.ttl)
	if exp := tokenExpiry(token); !exp.IsZero() && exp.Before(expires) {
		expires = exp
	}
	p, err = r.cache.fill(ctx, key, func(ctx context.Context) (Principal, time.Time, error) {
		resolved, err := r.directory.ResolveAgentIdentity(ctx, token)
		if err != nil {
			return Principal{}, time.Time{}, err
		}
		if err := checkConsistent(ctx, resolved, actor, sessionID); err != nil {
			return Principal{}, time.Time{}, err
		}
		resolved.ActorUID, resolved.Atespace = actor.ActorUID, actor.Atespace
		return resolved, expires, nil
	})
	if err != nil {
		var ie *Error
		if !errors.As(err, &ie) {
			err = unavailable("identity lookup unavailable", true, err) // the caller's ctx ended
		}
		return Principal{}, err
	}
	return p, nil
}

// tokenExpiry reads exp from a token Authenticate has already verified (so
// exp is present and trusted). Zero if it can't be read.
func tokenExpiry(token string) time.Time {
	claims := &jwt.RegisteredClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(token, claims); err != nil || claims.ExpiresAt == nil {
		return time.Time{}
	}
	return claims.ExpiresAt.Time
}

// checkConsistent is the defence-in-depth check of the controller's answer
// against the token (identity.md "ResolveAgentIdentity"). A mismatch is
// unauthenticated and logged as a fault.
func checkConsistent(ctx context.Context, p Principal, actor authn.ActorIdentity, sessionID string) error {
	var reason string
	switch {
	case p.SessionID != sessionID:
		reason = "session_id differs from the token's session"
	case p.Agent.Namespace != actor.Atespace:
		reason = "agent namespace differs from the token's atespace"
	case p.Agent.UID == "" || p.Agent.Name == "" || p.Agent.Namespace == "":
		reason = "agent uid, name or namespace is empty"
	default:
		return nil
	}
	slog.ErrorContext(ctx, "identity: ResolveAgentIdentity answer inconsistent with the actor token",
		"reason", reason, "token_session_id", sessionID, "token_atespace", actor.Atespace,
		"response_session_id", p.SessionID, "response_agent_namespace", p.Agent.Namespace,
		"response_agent_name", p.Agent.Name)
	return unauthenticated(msgInvalidCredential, errors.New(reason))
}
