package mcp

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/reconciler"
)

func TestToError(t *testing.T) {
	for _, tc := range []struct {
		err       error
		code      string
		retryable bool
	}{
		{&Error{Code: CodeConflict, Message: "x"}, CodeConflict, false},
		{fmt.Errorf("wrapped: %w", &Error{Code: CodeNotFound, Message: "x"}), CodeNotFound, false},
		{&identity.Error{Code: identity.CodeUnauthenticated, Message: "x"}, CodeUnauthenticated, false},
		{&identity.Error{Code: identity.CodeUnavailable, Message: "x", Retryable: true}, CodeUnavailable, true},
		{fmt.Errorf("%w %q", reconciler.ErrUnknownKind, "Foo"), CodeInvalidArgument, false},
		{reconciler.ErrNotFound, CodeNotFound, false},
		{context.DeadlineExceeded, CodeUnavailable, true},
		{fmt.Errorf("anything else"), CodeInternal, true},
	} {
		got := toError(tc.err)
		if got.Code != tc.code || got.Retryable != tc.retryable {
			t.Errorf("toError(%v) = %s/%v, want %s/%v", tc.err, got.Code, got.Retryable, tc.code, tc.retryable)
		}
	}
	if got := toError(fmt.Errorf("token=abc")); got.Message != msgInternal {
		t.Errorf("internal message %q leaks the cause", got.Message)
	}
}

func TestHTTPStatus(t *testing.T) {
	want := map[string]int{
		CodeInvalidArgument: 400, CodeUnauthenticated: 401, CodePermissionDenied: 403, CodeNotFound: 404,
		CodeConflict: 409, CodeFailedPrecondition: 412, CodeTooLarge: 413, CodeQuotaExceeded: 429,
		CodeInternal: 500, CodeUnavailable: 503, "bogus": http.StatusInternalServerError,
	}
	for code, status := range want {
		if got := httpStatus(code); got != status {
			t.Errorf("httpStatus(%s) = %d, want %d", code, got, status)
		}
	}
}

func TestShortIDUnit(t *testing.T) {
	for in, want := range map[string]string{
		"6f1c2a9e-1234-4abc-8def-0123456789ab": "456789ab",
		"abc":                                  "abc",
	} {
		if got := ShortID(in); got != want {
			t.Errorf("ShortID(%q) = %q, want %q", in, got, want)
		}
	}
}
