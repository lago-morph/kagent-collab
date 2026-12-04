package kagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
)

// A2AVersion is sent as the A2A-Version header on every A2A call. Without it
// the controller answers -32009 VERSION_NOT_SUPPORTED ("requested 0.3").
const A2AVersion = "1.0"

// A2A JSON-RPC methods the proxy calls.
const (
	MethodSendMessage = "SendMessage"
	MethodGetTask     = "GetTask"
)

// maxResponseBytes caps an A2A response body. Replies are small in the demo;
// a bigger body is an error, not a truncation.
const maxResponseBytes = 32 << 20

// The JSON-RPC envelope is built here rather than with a2aclient, for two
// reasons the contract needs: a2aclient turns every error code it doesn't
// know into -32603, and it decodes data parts into map[string]any, which
// rewrites numbers (1.0 becomes 1, big integers lose digits). The payloads
// are a2a-go v2.7.0 types, as on the controller.

// SendMessage sends msg to the Agent namespace/name as the owner, with
// configuration.returnImmediately, and returns the task the controller
// created (normally in TASK_STATE_SUBMITTED). msg.ContextID set continues that
// session (the session ID is the contextId); empty starts a new one. A busy
// session (-32004 "resource conflict") is an *RPCError that matches ErrBusy;
// other JSON-RPC errors, other -32004 messages included, keep their code and
// do not match it. The caller bounds the call with ctx (a2a.sendTimeout).
func (c *Client) SendMessage(ctx context.Context, namespace, agent string, msg *a2a.Message) (*a2a.Task, error) {
	if msg == nil {
		return nil, errors.New("kagent: SendMessage needs a message")
	}
	params := &a2a.SendMessageRequest{
		Config:  &a2a.SendMessageConfig{ReturnImmediately: true},
		Message: msg,
	}
	result, err := c.call(ctx, namespace, agent, MethodSendMessage, params)
	if err != nil {
		return nil, err
	}
	var wrapper struct {
		Task    json.RawMessage `json:"task"`
		Message json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(result, &wrapper); err != nil {
		return nil, fmt.Errorf("kagent A2A %s: decode result: %w", MethodSendMessage, err)
	}
	if len(wrapper.Task) == 0 || string(wrapper.Task) == "null" {
		return nil, fmt.Errorf("kagent A2A %s: expected a task in the result, got %s", MethodSendMessage, abbreviate(result))
	}
	return decodeTask(MethodSendMessage, wrapper.Task)
}

// GetTask reads a task from the controller's store as the owner. It never
// wakes the Agent. historyLength nil leaves the controller's default.
func (c *Client) GetTask(ctx context.Context, namespace, agent, taskID string, historyLength *int) (*a2a.Task, error) {
	params := &a2a.GetTaskRequest{ID: a2a.TaskID(taskID), HistoryLength: historyLength}
	result, err := c.call(ctx, namespace, agent, MethodGetTask, params)
	if err != nil {
		return nil, err
	}
	return decodeTask(MethodGetTask, result)
}

// TaskEnded reports whether a task's turn is over: a terminal state
// (completed, failed, canceled, rejected) or input-required / auth-required,
// where kagent quiesces the session (ai/architecture/a2a.md).
func TaskEnded(state a2a.TaskState) bool {
	return state.Terminal() || state == a2a.TaskStateInputRequired || state == a2a.TaskStateAuthRequired
}

// ResultParts is a task's output, read as kagent core's taskReply does:
// the status.message parts, then every part of every artifact, in order.
// Nothing is joined, trimmed, dropped or copied: the parts are the task's
// own. On the kagent harness a completed text turn is one artifact of one
// text part with an empty status.message; a tool call adds artifacts with
// function_call and function_response data parts; a failed task usually has
// only a status.message.
func ResultParts(task *a2a.Task) []*a2a.Part {
	if task == nil {
		return nil
	}
	var parts []*a2a.Part
	if task.Status.Message != nil {
		parts = append(parts, task.Status.Message.Parts...)
	}
	for _, art := range task.Artifacts {
		if art != nil {
			parts = append(parts, art.Parts...)
		}
	}
	return parts
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
	ID      string `json:"id"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	} `json:"error"`
}

// call makes one JSON-RPC call to /agents/{namespace}/{agent} as the owner,
// with A2A-Version: 1.0 and the traceparent injected by otelhttp.
func (c *Client) call(ctx context.Context, namespace, agent, method string, params any) (json.RawMessage, error) {
	body, err := json.Marshal(rpcRequest{JSONRPC: "2.0", Method: method, Params: params, ID: uuid.NewString()})
	if err != nil {
		return nil, fmt.Errorf("kagent A2A %s: encode request: %w", method, err)
	}
	endpoint := c.baseURL + "/agents/" + url.PathEscape(namespace) + "/" + url.PathEscape(agent)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("kagent A2A %s: %w", method, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("A2A-Version", A2AVersion)
	if err := c.owner.HTTP(req); err != nil {
		return nil, fmt.Errorf("kagent A2A %s: owner credential: %w", method, err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("kagent A2A %s: %w", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, &HTTPError{Method: method, StatusCode: resp.StatusCode, Status: resp.Status}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("kagent A2A %s: read response: %w", method, err)
	}
	if len(raw) > maxResponseBytes {
		return nil, fmt.Errorf("kagent A2A %s: response larger than %d bytes", method, maxResponseBytes)
	}
	var out rpcResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("kagent A2A %s: decode response: %w", method, err)
	}
	if out.Error != nil {
		return nil, &RPCError{Method: method, Code: out.Error.Code, Message: out.Error.Message, Data: out.Error.Data}
	}
	if len(out.Result) == 0 {
		return nil, fmt.Errorf("kagent A2A %s: response has neither result nor error", method)
	}
	return out.Result, nil
}

// decodeTask decodes a task with a2a-go's types, then puts back each data
// part's content exactly as received (json.RawMessage), so numbers and the
// rest of model-written tool calls and results stay unchanged when the part
// is read or marshalled again.
func decodeTask(method string, raw json.RawMessage) (*a2a.Task, error) {
	var task a2a.Task
	if err := json.Unmarshal(raw, &task); err != nil {
		return nil, fmt.Errorf("kagent A2A %s: decode task: %w", method, err)
	}
	var shadow struct {
		Status struct {
			Message *rawParts `json:"message"`
		} `json:"status"`
		Artifacts []*rawParts `json:"artifacts"`
		History   []*rawParts `json:"history"`
	}
	if err := json.Unmarshal(raw, &shadow); err != nil {
		return nil, fmt.Errorf("kagent A2A %s: decode task parts: %w", method, err)
	}
	if task.Status.Message != nil {
		if err := keepRawData(task.Status.Message.Parts, shadow.Status.Message); err != nil {
			return nil, fmt.Errorf("kagent A2A %s: status.message: %w", method, err)
		}
	}
	if len(shadow.Artifacts) != len(task.Artifacts) || len(shadow.History) != len(task.History) {
		return nil, fmt.Errorf("kagent A2A %s: task part lists don't line up", method)
	}
	for i, art := range task.Artifacts {
		if art != nil {
			if err := keepRawData(art.Parts, shadow.Artifacts[i]); err != nil {
				return nil, fmt.Errorf("kagent A2A %s: artifact %d: %w", method, i, err)
			}
		}
	}
	for i, msg := range task.History {
		if msg != nil {
			if err := keepRawData(msg.Parts, shadow.History[i]); err != nil {
				return nil, fmt.Errorf("kagent A2A %s: history %d: %w", method, i, err)
			}
		}
	}
	return &task, nil
}

type rawParts struct {
	Parts []struct {
		Data json.RawMessage `json:"data"`
	} `json:"parts"`
}

func keepRawData(parts []*a2a.Part, raw *rawParts) error {
	if raw == nil || len(raw.Parts) != len(parts) {
		return errors.New("part lists don't line up")
	}
	for i, p := range parts {
		if p == nil {
			continue
		}
		if _, ok := p.Content.(a2a.Data); ok {
			p.Content = a2a.Data{Value: raw.Parts[i].Data}
		}
	}
	return nil
}

func abbreviate(b []byte) string {
	if len(b) > 200 {
		return string(b[:200]) + "..."
	}
	return string(b)
}
