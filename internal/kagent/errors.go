package kagent

import (
	"encoding/json"
	"errors"
	"fmt"
)

// JSON-RPC error codes the proxy cares about (A2A 1.0, as a2a-go v2.7.0 and
// the kagent v1.0.1 controller use them).
const (
	// CodeBusy is the controller's answer to a send while the session runs a
	// task: -32004 "resource conflict", reason UNSUPPORTED_OPERATION, returned
	// at once and before dispatch, so the send can be retried
	// (ai/spikes/README.md, ai/architecture/a2a.md). kagent v1.0.1 also uses
	// -32004 for other refusals; only the code together with BusyMessage or
	// NotAcceptedMessage is the busy signal.
	CodeBusy = -32004
	// CodeVersionNotSupported is the answer to a request without
	// "A2A-Version: 1.0". The client always sets the header, so this means a
	// broken controller or client.
	CodeVersionNotSupported = -32009
)

// BusyMessage is the JSON-RPC error message of a send to a session that is
// running a task.
const BusyMessage = "resource conflict"

// NotAcceptedMessage is the -32004 message kagent v1.0.1 sends (reason
// KAGENT_SEND_NOT_ACCEPTED) when it proves the input was not taken: another
// dispatch held the session for 10 s, or the call into the runtime failed
// and the unused dispatch was revoked (interactions.go reserveDispatch,
// a2agateway finishSend). Both depend on timing, so it is retried like busy
// (owner decision 2026-12-04, kc-dtf.2 question 1a). The other -32004
// messages ("Session cannot accept work during a lifecycle operation",
// "Agent has no successful revision") are not busy.
const NotAcceptedMessage = "input was not accepted; retry after the session becomes available"

// ErrBusy matches (errors.Is) an *RPCError with code CodeBusy and message
// BusyMessage or NotAcceptedMessage. It is the only retry signal of the A2A
// forwarder; every other error, any other -32004 included, is final.
var ErrBusy = errors.New("kagent: session busy (-32004)")

// RPCError is a JSON-RPC error answered by the controller's A2A endpoint. Code,
// Message and Data are as received.
type RPCError struct {
	Method  string // the A2A method called, for example SendMessage
	Code    int
	Message string
	Data    json.RawMessage
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("kagent A2A %s: JSON-RPC error %d: %s", e.Method, e.Code, e.Message)
}

// Is makes errors.Is(err, ErrBusy) true for the busy signal: code CodeBusy
// and message BusyMessage or NotAcceptedMessage.
func (e *RPCError) Is(target error) bool {
	return target == ErrBusy && e.Code == CodeBusy &&
		(e.Message == BusyMessage || e.Message == NotAcceptedMessage)
}

// HTTPError is a non-200 HTTP answer from the controller's A2A endpoint (for
// example 401 when the owner token is refused, or 503). It carries no
// JSON-RPC body.
type HTTPError struct {
	Method     string
	StatusCode int
	Status     string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("kagent A2A %s: unexpected HTTP status %s", e.Method, e.Status)
}
