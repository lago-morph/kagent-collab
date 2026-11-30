package authn

import (
	"context"
	"errors"
	"strings"
)

// MaxTokenBytes caps the bearer token, as kagent's agentidentity.Authenticate
// does (go/core/internal/service/agentidentity/service.go line 51, v1.0.1).
const MaxTokenBytes = 131072

// ErrInvalidCredential is the one error callers see for any actor credential
// failure. Its text is fixed and never contains the token.
var ErrInvalidCredential = errors.New("invalid actor credential")

// CredentialError reports an actor credential failure. Error() is always the
// fixed text "invalid actor credential", and errors.Is(err,
// ErrInvalidCredential) is true. Cause is for fault logs only: header
// failures are fixed text, and verifier errors describe the failed check
// (expired, wrong audience, untrusted key, ...), never the token itself.
type CredentialError struct {
	cause error
}

func (e *CredentialError) Error() string        { return ErrInvalidCredential.Error() }
func (e *CredentialError) Is(target error) bool { return target == ErrInvalidCredential }

// Cause returns why the credential was rejected.
func (e *CredentialError) Cause() error { return e.cause }

func invalid(cause error) error { return &CredentialError{cause: cause} }

// BearerToken applies kagent's agentidentity.Authenticate header rules
// (service.go lines 45-52, v1.0.1) to the raw Authorization values of one
// request: exactly one value, scheme Bearer (case-insensitive), a non-empty
// token of at most MaxTokenBytes. Any failure is a *CredentialError.
func BearerToken(authz []string) (string, error) {
	if len(authz) != 1 {
		return "", invalid(errors.New("exactly one Authorization value is required"))
	}
	scheme, token, ok := strings.Cut(authz[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || len(token) > MaxTokenBytes {
		return "", invalid(errors.New("authorization is not a Bearer token within the size limit"))
	}
	return token, nil
}

// Authenticate is the whole local check for one request: header rules, then
// Verify, then SessionID (ai/architecture/identity.md, state machine START to
// VERIFIED). It returns the verified identity, its session ID and the bearer
// token, which the caller forwards to ResolveAgentIdentity and nowhere else.
// Any failure is a *CredentialError.
func Authenticate(ctx context.Context, v Verifier, authz []string) (ActorIdentity, string, string, error) {
	token, err := BearerToken(authz)
	if err != nil {
		return ActorIdentity{}, "", "", err
	}
	identity, err := v.Verify(ctx, token)
	if err != nil {
		return ActorIdentity{}, "", "", invalid(err)
	}
	sessionID, err := identity.SessionID()
	if err != nil {
		return ActorIdentity{}, "", "", invalid(err)
	}
	return identity, sessionID, token, nil
}
