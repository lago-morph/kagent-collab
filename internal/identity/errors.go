package identity

import (
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The typed identity errors (identity.md "Interfaces"). Every error this
// package returns is an *Error, and errors.Is matches exactly one of these.
var (
	// ErrUnauthenticated: the caller's actor credential is missing, invalid,
	// or refused by the controller. Proxy code unauthenticated.
	ErrUnauthenticated = errors.New("identity: unauthenticated")
	// ErrNotFound: the session doesn't exist, belongs to another Agent, or is
	// being deleted. Proxy code not_found.
	ErrNotFound = errors.New("identity: not found")
	// ErrUpstream: the controller is unreachable, timed out, failed, or
	// refused the owner credential. Proxy code unavailable.
	ErrUpstream = errors.New("identity: upstream unavailable")
)

// The proxy error codes identity failures map to (glossary "Error codes",
// mcp-layer.md "Error object").
const (
	CodeUnauthenticated = "unauthenticated"
	CodeNotFound        = "not_found"
	CodeUnavailable     = "unavailable"
)

// Error is an identity failure, already mapped to a proxy error code
// (identity.md "Error mapping"). Error() is Message, plain English that never
// contains a token or controller text; Cause() keeps the underlying error for
// fault logs and also never contains a token.
type Error struct {
	Code      string
	Message   string
	Retryable bool
	kind      error
	cause     error
}

func (e *Error) Error() string        { return e.Message }
func (e *Error) Is(target error) bool { return target == e.kind }

// Cause is the underlying error, for fault logs only.
func (e *Error) Cause() error { return e.cause }

func unauthenticated(message string, cause error) *Error {
	return &Error{Code: CodeUnauthenticated, Message: message, kind: ErrUnauthenticated, cause: cause}
}

func notFound(message string) *Error {
	return &Error{Code: CodeNotFound, Message: message, kind: ErrNotFound}
}

func unavailable(message string, retryable bool, cause error) *Error {
	return &Error{Code: CodeUnavailable, Message: message, Retryable: retryable, kind: ErrUpstream, cause: cause}
}

// Fixed messages. The resolve messages name the gRPC code's meaning, as
// identity.md asks ("session not active").
const (
	msgInvalidCredential = "invalid actor credential"
	msgOwnerRejected     = "owner token rejected by the controller; it must run in trusted-proxy mode"
)

// mapResolveError maps a ResolveAgentIdentity failure (identity.md state
// machine): the credential-class codes are unauthenticated, everything else
// (Unavailable, DeadlineExceeded, Internal, transport errors) is unavailable
// and retryable. Nothing is cached either way.
func mapResolveError(err error) *Error {
	switch status.Code(err) {
	case codes.Unauthenticated:
		return unauthenticated("actor credential rejected by the controller (Unauthenticated)", err)
	case codes.PermissionDenied:
		return unauthenticated("session not active (PermissionDenied)", err)
	case codes.NotFound:
		return unauthenticated("agent deleted or recreated (NotFound)", err)
	case codes.InvalidArgument:
		return unauthenticated("invalid actor credential (InvalidArgument)", err)
	default:
		return unavailable("identity lookup unavailable ("+status.Code(err).String()+")", true, err)
	}
}

// mapOwnerError maps a failed owner call (ListSessions). Unauthenticated means
// the controller refused the owner token: unavailable, not retryable, and the
// caller logs msgOwnerRejected. Anything else is unavailable and retryable.
func mapOwnerError(err error) *Error {
	if status.Code(err) == codes.Unauthenticated {
		return unavailable(msgOwnerRejected, false, err)
	}
	var credErr *ownerCredentialError
	if errors.As(err, &credErr) {
		return unavailable("owner credential unavailable", false, err)
	}
	return unavailable("session lookup unavailable ("+status.Code(err).String()+")", true, err)
}
