package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/reconciler"
)

// The proxy error codes (glossary "Error codes", mcp-layer.md "Error object").
const (
	CodeInvalidArgument    = "invalid_argument"
	CodeUnauthenticated    = "unauthenticated"
	CodePermissionDenied   = "permission_denied"
	CodeNotFound           = "not_found"
	CodeConflict           = "conflict"
	CodeFailedPrecondition = "failed_precondition"
	CodeTooLarge           = "too_large"
	CodeQuotaExceeded      = "quota_exceeded"
	CodeInternal           = "internal"
	CodeUnavailable        = "unavailable"
)

// Fixed messages.
const (
	msgCallTimedOut = "call timed out"
	msgInternal     = "internal error in the collab proxy"
	msgTooLarge     = "request body is larger than mcp.maxRequestBytes"
)

// Error is the error object (mcp-layer.md "Error object"). It is the body of
// an HTTP auth failure and the text content of an isError tool result.
// Message is plain English for the model; it never holds a token or another
// session's data.
type Error struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Retryable bool           `json:"retryable"`
	Details   map[string]any `json:"details,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// NewError builds an error object with the usual retryable value for its
// code (internal and unavailable retry; nothing else does).
func NewError(code, message string) *Error {
	return &Error{Code: code, Message: message, Retryable: code == CodeInternal || code == CodeUnavailable}
}

func invalidArgument(message string) *Error { return NewError(CodeInvalidArgument, message) }

// codedError is an error that carries its proxy error code. Components that
// can't import this package (internal/a2a) return one.
type codedError interface {
	error
	Code() string
}

// toError maps any error a component (or identity) returns to an error
// object. Typed errors keep their code, retryable flag and details; an
// unknown error is internal and its text is not shown (it may hold anything).
func toError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	var ie *identity.Error
	if errors.As(err, &ie) {
		return &Error{Code: ie.Code, Message: ie.Message, Retryable: ie.Retryable}
	}
	// A component's own typed error (a2a.SendError, a2a.QuotaError): its
	// code and message, with retryable and details when it has them.
	var ce codedError
	if errors.As(err, &ce) {
		e := NewError(ce.Code(), ce.Error())
		if r, ok := ce.(interface{ Retryable() bool }); ok {
			e.Retryable = r.Retryable()
		}
		if d, ok := ce.(interface{ Details() map[string]any }); ok {
			e.Details = d.Details()
		}
		return e
	}
	switch {
	case errors.Is(err, reconciler.ErrUnknownKind):
		return invalidArgument(err.Error())
	case errors.Is(err, reconciler.ErrNotFound):
		return NewError(CodeNotFound, "not found")
	case errors.Is(err, context.DeadlineExceeded):
		return NewError(CodeUnavailable, msgCallTimedOut)
	}
	return NewError(CodeInternal, msgInternal)
}

// httpStatus is the HTTP status of a code on a non-MCP response
// (mcp-layer.md, the error table). The MCP endpoint uses it only for
// failures before JSON-RPC processing: 401, 413, 503 (and 500).
func httpStatus(code string) int {
	switch code {
	case CodeInvalidArgument:
		return http.StatusBadRequest
	case CodeUnauthenticated:
		return http.StatusUnauthorized
	case CodePermissionDenied:
		return http.StatusForbidden
	case CodeNotFound:
		return http.StatusNotFound
	case CodeConflict:
		return http.StatusConflict
	case CodeFailedPrecondition:
		return http.StatusPreconditionFailed
	case CodeTooLarge:
		return http.StatusRequestEntityTooLarge
	case CodeQuotaExceeded:
		return http.StatusTooManyRequests
	case CodeUnavailable:
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// writeHTTPError writes the error object as the whole HTTP response.
func writeHTTPError(w http.ResponseWriter, e *Error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(httpStatus(e.Code))
	_ = json.NewEncoder(w).Encode(e)
}
