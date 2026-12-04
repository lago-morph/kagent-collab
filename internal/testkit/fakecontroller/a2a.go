package fakecontroller

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"iter"
	"net/http"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/google/uuid"
)

// SendStep scripts one A2A SendMessage call.
type SendStep struct {
	// Delay is waited (in real time) before answering.
	Delay time.Duration
	// Err, if set, is the JSON-RPC error answered (an a2a-go error such as
	// a2a.NewError(a2a.ErrInvalidRequest, "...")). See Busy.
	Err error
	// HTTPStatus, if set, answers with this plain HTTP status instead of
	// JSON-RPC (for example 503 for an unavailable controller).
	HTTPStatus int
	// Task, for an accepted send, scripts the task the send creates.
	Task *TaskScript
}

// Busy is the real controller's answer to a send while the session's task is
// still running: JSON-RPC -32004 "resource conflict", reason
// UNSUPPORTED_OPERATION, returned at once.
func Busy() SendStep { return SendStep{Err: BusyError()} }

// BusyError is the error value of Busy, fresh on each call.
func BusyError() error { return a2a.NewError(a2a.ErrUnsupportedOperation, "resource conflict") }

// The other -32004 answers of the kagent v1.0.1 controller to a send
// (go/core/internal/service/session/interactions.go). They share the busy
// code but are not the busy signal: none clears by itself. Each is fresh on
// each call; use them as SendStep{Err: ...}.

// LifecycleError is the answer for a session that is not ready or is in a
// lifecycle operation (pause, suspend, resume).
func LifecycleError() error {
	return a2a.NewError(a2a.ErrUnsupportedOperation, "Session cannot accept work during a lifecycle operation")
}

// NotAcceptedError is the answer when no dispatch happened or an unused one
// was revoked, reason KAGENT_SEND_NOT_ACCEPTED.
func NotAcceptedError() error {
	return a2a.NewError(a2a.ErrUnsupportedOperation, "input was not accepted; retry after the session becomes available").
		WithErrorInfoMeta(map[string]string{"reason": "KAGENT_SEND_NOT_ACCEPTED", "retryAfterMs": "100"})
}

// NoRevisionError is the answer for an Agent with no successful revision.
func NoRevisionError() error {
	return a2a.NewError(a2a.ErrUnsupportedOperation, "Agent has no successful revision")
}

// Accept accepts the send and runs script for the task it creates.
func Accept(script TaskScript) SendStep { return SendStep{Task: &script} }

// TaskScript is the life of one accepted task, read by GetTask.
type TaskScript struct {
	// States is the progression, each entered After this long since the send
	// was accepted (by the fake's clock). The first state should be at 0. The
	// last state should be terminal (completed, failed, canceled, rejected) or
	// input-required.
	States []TaskStateAt
	// Final is attached when the last state is reached.
	Final Output
}

// TaskStateAt is one scripted state.
type TaskStateAt struct {
	State a2a.TaskState
	After time.Duration
}

// Completes is submitted at once, working right after, and completed after
// the given time, with out as the final output.
func Completes(after time.Duration, out Output) TaskScript {
	return TaskScript{States: []TaskStateAt{
		{State: a2a.TaskStateSubmitted},
		{State: a2a.TaskStateWorking, After: after / 2},
		{State: a2a.TaskStateCompleted, After: after},
	}, Final: out}
}

// Fails is submitted at once and failed after the given time, with message as
// the agent's status message.
func Fails(after time.Duration, message string) TaskScript {
	return TaskScript{States: []TaskStateAt{
		{State: a2a.TaskStateSubmitted},
		{State: a2a.TaskStateFailed, After: after},
	}, Final: StatusMessageReply(message)}
}

// InputRequired is submitted at once and input-required after the given time.
func InputRequired(after time.Duration, out Output) TaskScript {
	return TaskScript{States: []TaskStateAt{
		{State: a2a.TaskStateSubmitted},
		{State: a2a.TaskStateInputRequired, After: after},
	}, Final: out}
}

// Output is a task's final output.
type Output struct {
	// Artifacts are returned as the task's artifacts.
	Artifacts []*a2a.Artifact
	// StatusMessage, if non-empty, becomes status.message (role agent). A
	// completed task on kagent v1.0.1 has an empty status.message.
	StatusMessage []*a2a.Part
}

// PartTypeMetadataKey is kagent's data-part metadata key for tool activity
// (go/api/a2a/metadata.go @ 558e3d7).
const PartTypeMetadataKey = "kagent.dev/a2a/part-type"

// TextReply is the kagent harness's answer shape: one artifact with one text
// part, empty status.message (ai/spikes/README.md).
func TextReply(text string) Output {
	return Output{Artifacts: []*a2a.Artifact{{ID: a2a.NewArtifactID(), Parts: a2a.ContentParts{a2a.NewTextPart(text)}}}}
}

// FragmentedReply is the Claude harness's answer shape: one artifact with one
// text part per streamed fragment, empty status.message.
func FragmentedReply(fragments ...string) Output {
	parts := make(a2a.ContentParts, 0, len(fragments))
	for _, f := range fragments {
		parts = append(parts, a2a.NewTextPart(f))
	}
	return Output{Artifacts: []*a2a.Artifact{{ID: a2a.NewArtifactID(), Parts: parts}}}
}

// ToolCallReply is the kagent harness's shape for a turn with one tool call:
// three artifacts, [text + data(function_call)], [data(function_response)],
// [text]. preamble "" leaves the first text part out, as when the model writes
// nothing before the call.
func ToolCallReply(callID, tool string, args, response any, preamble, answer string) Output {
	first := a2a.ContentParts{}
	if preamble != "" {
		first = append(first, a2a.NewTextPart(preamble))
	}
	first = append(first, ToolCallPart(callID, tool, args))
	return Output{Artifacts: []*a2a.Artifact{
		{ID: a2a.NewArtifactID(), Parts: first},
		{ID: a2a.NewArtifactID(), Parts: a2a.ContentParts{ToolResultPart(callID, tool, response)}},
		{ID: a2a.NewArtifactID(), Parts: a2a.ContentParts{a2a.NewTextPart(answer)}},
	}}
}

// ToolCallPart is a kagent function_call data part: {id, name, args}.
func ToolCallPart(id, name string, args any) *a2a.Part {
	p := a2a.NewDataPart(map[string]any{"id": id, "name": name, "args": args})
	p.SetMeta(PartTypeMetadataKey, "function_call")
	return p
}

// ToolResultPart is a kagent function_response data part: {id, name, response}.
func ToolResultPart(id, name string, response any) *a2a.Part {
	p := a2a.NewDataPart(map[string]any{"id": id, "name": name, "response": response})
	p.SetMeta(PartTypeMetadataKey, "function_response")
	return p
}

// StatusMessageReply puts text parts in status.message only, with no
// artifacts (the reply-extraction fallback, and failure messages).
func StatusMessageReply(texts ...string) Output {
	parts := make([]*a2a.Part, 0, len(texts))
	for _, t := range texts {
		parts = append(parts, a2a.NewTextPart(t))
	}
	return Output{StatusMessage: parts}
}

type task struct {
	id, contextID, agent, creator string
	accepted                      time.Time
	script                        TaskScript
}

func (t *task) stateAt(now time.Time) (a2a.TaskState, bool) {
	elapsed := now.Sub(t.accepted)
	state := a2a.TaskStateSubmitted
	last := false
	for i, s := range t.script.States {
		if s.After <= elapsed {
			state = s.State
			last = i == len(t.script.States)-1
		}
	}
	return state, last
}

func (t *task) snapshot(now time.Time) *a2a.Task {
	state, last := t.stateAt(now)
	out := &a2a.Task{
		ID:        a2a.TaskID(t.id),
		ContextID: t.contextID,
		Status:    a2a.TaskStatus{State: state},
	}
	ts := now.UTC()
	out.Status.Timestamp = &ts
	if last {
		out.Artifacts = cloneArtifacts(t.script.Final.Artifacts)
		if len(t.script.Final.StatusMessage) > 0 {
			msg := a2a.NewMessage(a2a.MessageRoleAgent, cloneParts(t.script.Final.StatusMessage)...)
			msg.TaskID = out.ID
			msg.ContextID = t.contextID
			out.Status.Message = msg
		}
	}
	return out
}

func (t *task) running(now time.Time) bool {
	state, _ := t.stateAt(now)
	return !state.Terminal() && state != a2a.TaskStateInputRequired
}

func cloneParts(in []*a2a.Part) []*a2a.Part {
	out := make([]*a2a.Part, 0, len(in))
	for _, p := range in {
		cp := *p
		out = append(out, &cp)
	}
	return out
}

func cloneArtifacts(in []*a2a.Artifact) []*a2a.Artifact {
	if in == nil {
		return nil
	}
	out := make([]*a2a.Artifact, 0, len(in))
	for _, a := range in {
		cp := *a
		cp.Parts = cloneParts(a.Parts)
		out = append(out, &cp)
	}
	return out
}

// OnSendMessage scripts the next SendMessage calls, one step each. A request
// without "A2A-Version: 1.0" gets -32009 without using a step. An Accept step
// for a session whose task is still running answers Busy and stays queued.
func (c *Controller) OnSendMessage(steps ...SendStep) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sends = append(c.sends, steps...)
}

type a2aCtxKey struct{}

type a2aCall struct {
	agent     string // "ns/name" from the URL
	principal string
}

// a2aHandler is the HTTP side: record, trusted-proxy auth (plain 401 like
// kagent's a2agateway), plain-HTTP faults, then a2a-go's JSON-RPC handler,
// which does the A2A-Version check.
func (c *Controller) a2aHandler() http.Handler {
	h := &a2aServer{c: c}
	rpc := a2asrv.NewJSONRPCHandler(&a2asrv.InterceptedHandler{Handler: h})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		r.Body = io.NopCloser(bytes.NewReader(body))
		var peek struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(body, &peek)
		index := c.record(Request{Method: peek.Method, Path: r.URL.Path, Body: peek.Params}, r.Header)
		w.Header().Set("Cache-Control", "private, no-store")
		principal, err := authenticateTrustedProxy(r.Header, c.now())
		if err != nil || principal != c.owner {
			http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
			return
		}
		c.setPrincipal(index, principal)
		if status, delay, ok := c.popHTTPFault(peek.Method); ok {
			if wait(r.Context(), delay) == nil {
				http.Error(w, http.StatusText(status), status)
			}
			return
		}
		ctx := context.WithValue(r.Context(), a2aCtxKey{}, a2aCall{
			agent: r.PathValue("namespace") + "/" + r.PathValue("name"), principal: principal,
		})
		rpc.ServeHTTP(w, r.WithContext(ctx))
	})
}

// popHTTPFault pops the head step of a method if it is a plain-HTTP fault.
func (c *Controller) popHTTPFault(method string) (int, time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch method {
	case MethodSendMessage:
		if len(c.sends) > 0 && c.sends[0].HTTPStatus != 0 {
			s := c.sends[0]
			c.sends = c.sends[1:]
			return s.HTTPStatus, s.Delay, true
		}
	case MethodGetTask:
		if q := c.steps[MethodGetTask]; len(q) > 0 && q[0].HTTPStatus != 0 {
			c.steps[MethodGetTask] = q[1:]
			return q[0].HTTPStatus, q[0].Delay, true
		}
	}
	return 0, 0, false
}

// a2aServer implements a2asrv.RequestHandler, serving SendMessage and GetTask;
// every other method fails the test.
type a2aServer struct{ c *Controller }

var _ a2asrv.RequestHandler = (*a2aServer)(nil)

func callOf(ctx context.Context) a2aCall {
	call, _ := ctx.Value(a2aCtxKey{}).(a2aCall)
	return call
}

func (s *a2aServer) SendMessage(ctx context.Context, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	c := s.c
	call := callOf(ctx)
	c.mu.Lock()
	if len(c.sends) == 0 {
		c.mu.Unlock()
		return nil, a2a.NewError(a2a.ErrInternalError, c.unscripted(MethodSendMessage, " to "+call.agent).Error())
	}
	step := c.sends[0]
	c.sends = c.sends[1:]
	c.mu.Unlock()

	if err := wait(ctx, step.Delay); err != nil {
		return nil, err
	}
	if step.Err != nil {
		return nil, step.Err
	}
	if step.Task == nil {
		return nil, a2a.NewError(a2a.ErrInternalError, "fakecontroller: SendStep has neither Err nor Task")
	}
	if req.Tenant != "" && req.Tenant != call.agent {
		return nil, a2a.NewError(a2a.ErrInvalidRequest, "tenant does not match the Agent URL")
	}
	if req.Message == nil {
		return nil, a2a.ErrInvalidParams
	}

	c.mu.Lock()
	a := c.agents[call.agent]
	if a == nil {
		c.mu.Unlock()
		return nil, a2a.ErrTaskNotFound
	}
	var sess *session
	if id := req.Message.ContextID; id != "" {
		sess = c.sessions[id]
		ref := sess.agentKey()
		if sess == nil || ref != call.agent || sess.pb.GetCreator() != call.principal {
			c.mu.Unlock()
			return nil, a2a.ErrTaskNotFound
		}
	} else {
		// A send without contextId creates a session, as on the real controller.
		sess = c.newSessionLocked(a, "", call.principal)
	}
	now := c.now()
	for _, t := range c.tasks {
		if t.contextID == sess.pb.GetId() && t.running(now) {
			// Busy: the step stays queued for the client's retry.
			c.sends = append([]SendStep{step}, c.sends...)
			c.mu.Unlock()
			return nil, BusyError()
		}
	}
	t := &task{
		id: uuid.NewString(), contextID: sess.pb.GetId(), agent: call.agent, creator: call.principal,
		accepted: now, script: *step.Task,
	}
	c.tasks[t.id] = t
	c.mu.Unlock()

	if req.Config != nil && req.Config.ReturnImmediately {
		return t.snapshot(now), nil
	}
	// A blocking send returns when the task reaches its last state.
	if n := len(t.script.States); n > 0 {
		if err := wait(ctx, t.script.States[n-1].After); err != nil {
			return nil, err
		}
		return t.snapshot(t.accepted.Add(t.script.States[n-1].After)), nil
	}
	return t.snapshot(now), nil
}

func (s *session) agentKey() string {
	if s == nil {
		return ""
	}
	return s.pb.GetAgent().GetRef().GetNamespace() + "/" + s.pb.GetAgent().GetRef().GetName()
}

func (s *a2aServer) GetTask(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error) {
	c := s.c
	call := callOf(ctx)
	if step, ok := c.nextStep(MethodGetTask); ok {
		if err := wait(ctx, step.Delay); err != nil {
			return nil, err
		}
		if step.Err != nil {
			return nil, step.Err
		}
	}
	if req.Tenant != "" && req.Tenant != call.agent {
		return nil, a2a.NewError(a2a.ErrInvalidRequest, "tenant does not match the Agent URL")
	}
	c.mu.Lock()
	t := c.tasks[string(req.ID)]
	c.mu.Unlock()
	if t == nil || t.agent != call.agent || t.creator != call.principal {
		c.unscripted(MethodGetTask, " for unknown task "+string(req.ID)+" on "+call.agent)
		return nil, a2a.ErrTaskNotFound
	}
	return t.snapshot(c.now()), nil
}

func (s *a2aServer) unscripted(method string) error {
	return a2a.NewError(a2a.ErrUnsupportedOperation, s.c.unscripted(method, " (A2A method not served by the fake)").Error())
}

func (s *a2aServer) ListTasks(context.Context, *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	return nil, s.unscripted("ListTasks")
}

func (s *a2aServer) CancelTask(context.Context, *a2a.CancelTaskRequest) (*a2a.Task, error) {
	return nil, s.unscripted("CancelTask")
}

func (s *a2aServer) SubscribeToTask(context.Context, *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
	err := s.unscripted("SubscribeToTask")
	return func(yield func(a2a.Event, error) bool) { yield(nil, err) }
}

func (s *a2aServer) SendStreamingMessage(context.Context, *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
	err := s.unscripted("SendStreamingMessage")
	return func(yield func(a2a.Event, error) bool) { yield(nil, err) }
}

func (s *a2aServer) GetTaskPushConfig(context.Context, *a2a.GetTaskPushConfigRequest) (*a2a.PushConfig, error) {
	return nil, s.unscripted("GetTaskPushNotificationConfig")
}

func (s *a2aServer) ListTaskPushConfigs(context.Context, *a2a.ListTaskPushConfigRequest) (*a2a.ListTaskPushConfigResponse, error) {
	return nil, s.unscripted("ListTaskPushNotificationConfigs")
}

func (s *a2aServer) CreateTaskPushConfig(context.Context, *a2a.PushConfig) (*a2a.PushConfig, error) {
	return nil, s.unscripted("CreateTaskPushNotificationConfig")
}

func (s *a2aServer) DeleteTaskPushConfig(context.Context, *a2a.DeleteTaskPushConfigRequest) error {
	return s.unscripted("DeleteTaskPushNotificationConfig")
}

func (s *a2aServer) GetExtendedAgentCard(context.Context, *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
	return nil, s.unscripted("GetExtendedAgentCard")
}
