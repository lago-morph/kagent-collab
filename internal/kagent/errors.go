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
	// -32004 for other refusals that do not clear by themselves; only the code
	// together with BusyMessage is the busy signal.
	CodeBusy = -32004
	// CodeVersionNotSupported is the answer to a request without
	// "A2A-Version: 1.0". The client always sets the header, so this means a
	// broken controller or client.
	CodeVersionNotSupported = -32009
)

// BusyMessage is the JSON-RPC error message of the busy signal. The other
// -32004 messages of kagent v1.0.1 ("Session cannot accept work during a
// lifecycle operation", "input was not accepted; retry after the session
// becomes available", "Agent has no successful revision") are not busy.
const BusyMessage = "resource conflict"

// ErrBusy matches (errors.Is) an *RPCError with code CodeBusy and message
// BusyMessage. It is the only retry signal of the A2A forwarder; every other
// error, any other -32004 included, is final.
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
// and message BusyMessage.
func (e *RPCError) Is(target error) bool {
	return target == ErrBusy && e.Code == CodeBusy && e.Message == BusyMessage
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
