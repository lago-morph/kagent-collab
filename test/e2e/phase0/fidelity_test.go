//go:build e2e

package phase0

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/test/e2e/e2ekit"
)

func wantCode(t *testing.T, what string, err error, want codes.Code) {
	t.Helper()
	if got := status.Code(err); got != want {
		t.Fatalf("%s: code %v (%v), want %v (the fakecontroller's answer)", what, got, err, want)
	}
}

// testFakeFidelity is e2e: P0/fake-fidelity: the calls the fakecontroller
// scripts in contract: testkit/fakecontroller-fidelity (owner auth, create,
// get, list, resolve, send, get task, busy) answered by the real controller
// with the same shapes and codes. Proxy-free and model-free except one short
// turn, whose wording is never read.
func testFakeFidelity(t *testing.T) {
	c := e2ekit.Begin(t)
	ctx := context.Background()
	k := c.Kagent()
	echoB := c.Agent(t, "echo-b")
	owner := k.OwnerPrincipalID(t)
	checked := []string{}

	// Owner auth: trusted-proxy only. A bare X-User-Id, Basic and a non-JWT
	// bearer are Unauthenticated; the owner token passes.
	list := func(ctx context.Context) error {
		_, err := k.Sessions.ListSessions(ctx, &apiv1.ListSessionsRequest{Page: &apiv1.PageRequest{Limit: 1}})
		return err
	}
	wantCode(t, "ListSessions with only X-User-Id", list(metadata.AppendToOutgoingContext(ctx, "x-user-id", "admin@kagent.dev")), codes.Unauthenticated)
	wantCode(t, "ListSessions with Basic", list(metadata.AppendToOutgoingContext(ctx, "authorization", "Basic abc")), codes.Unauthenticated)
	wantCode(t, "ListSessions with a non-JWT bearer", list(metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer not-a-jwt")), codes.Unauthenticated)
	if err := list(k.OwnerCtx(ctx)); err != nil {
		t.Fatalf("ListSessions as the owner: %v", err)
	}
	checked = append(checked, "owner-auth")

	// CreateSession: contextId = id, creator = the owner's principal, the
	// Agent's uid, the readable name.
	name := "collab fidelity " + uuid.NewString()[:8]
	cr, err := k.Sessions.CreateSession(k.OwnerCtx(ctx), &apiv1.CreateSessionRequest{
		Agent: &apiv1.ResourceReference{Namespace: "kagent", Name: "echo-b"}, RequestId: uuid.NewString(), Name: name,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	s := cr.GetSession()
	if s.GetContextId() != s.GetId() || s.GetCreator() != owner || s.GetAgent().GetUid() != string(echoB.GetUID()) || s.GetName() != name {
		t.Fatalf("created session = %v; want contextId = id, creator %s, agent uid %s, name %q", s, owner, echoB.GetUID(), name)
	}
	e2ekit.Record(t, "create_session", map[string]any{"id": s.GetId(), "state": s.GetState().String(), "agent_ref": s.GetAgent().GetRef().GetName()})
	checked = append(checked, "create")

	// GetSession: found; an unknown id is NotFound.
	got, err := k.Sessions.GetSession(k.OwnerCtx(ctx), &apiv1.GetSessionRequest{SessionId: s.GetId()})
	if err != nil || got.GetSession().GetId() != s.GetId() {
		t.Fatalf("GetSession = %v, %v", got, err)
	}
	_, err = k.Sessions.GetSession(k.OwnerCtx(ctx), &apiv1.GetSessionRequest{SessionId: uuid.NewString()})
	wantCode(t, "GetSession of an unknown id", err, codes.NotFound)
	checked = append(checked, "get")

	// ListSessions{all_creators, agent} in pages of 2 finds it; a page over 100 is InvalidArgument.
	found, pages := false, 0
	for token := ""; ; {
		resp, err := k.Sessions.ListSessions(k.OwnerCtx(ctx), &apiv1.ListSessionsRequest{AllCreators: true,
			Agent: &apiv1.ResourceReference{Namespace: "kagent", Name: "echo-b"}, Page: &apiv1.PageRequest{Limit: 2, PageToken: token}})
		if err != nil {
			t.Fatalf("ListSessions page %d: %v", pages, err)
		}
		pages++
		for _, x := range resp.GetSessions() {
			if x.GetId() == s.GetId() {
				found = true
			}
			if x.GetAgent().GetRef().GetName() != "" && x.GetAgent().GetRef().GetName() != "echo-b" {
				t.Fatalf("agent filter echo-b returned a session of %s", x.GetAgent().GetRef().GetName())
			}
		}
		token = resp.GetPage().GetNextPageToken()
		if token == "" || found {
			break
		}
	}
	if !found {
		t.Fatalf("ListSessions{all_creators, agent echo-b} did not list session %s (%d pages)", s.GetId(), pages)
	}
	_, err = k.Sessions.ListSessions(k.OwnerCtx(ctx), &apiv1.ListSessionsRequest{Page: &apiv1.PageRequest{Limit: 101}})
	wantCode(t, "ListSessions limit 101", err, codes.InvalidArgument)
	_, err = k.Sessions.CreateSession(k.OwnerCtx(ctx), &apiv1.CreateSessionRequest{
		Agent: &apiv1.ResourceReference{Namespace: "kagent", Name: "no-such-agent"}, RequestId: uuid.NewString()})
	wantCode(t, "CreateSession for an unknown Agent", err, codes.FailedPrecondition)
	e2ekit.Record(t, "list_pages_to_find", pages)
	checked = append(checked, "list")

	// ResolveAgentIdentity header rules (the fake checks them before any
	// script): none, Basic and an oversized bearer are Unauthenticated. The
	// success shape with a real actor token is P0/whoami, through the proxy.
	resolve := func(md ...string) error {
		_, err := k.Identity.ResolveAgentIdentity(metadata.AppendToOutgoingContext(ctx, md...), &apiv1.ResolveAgentIdentityRequest{})
		return err
	}
	wantCode(t, "ResolveAgentIdentity without a bearer", resolve(), codes.Unauthenticated)
	wantCode(t, "ResolveAgentIdentity with Basic", resolve("authorization", "Basic x"), codes.Unauthenticated)
	wantCode(t, "ResolveAgentIdentity with an oversized bearer", resolve("authorization", "Bearer "+strings.Repeat("a", 131073)), codes.Unauthenticated)
	ownerAsActor := resolve("authorization", "Bearer "+c.OwnerToken(t))
	e2ekit.Record(t, "resolve_with_owner_token", status.Code(ownerAsActor).String())
	if code := status.Code(ownerAsActor); code != codes.Unauthenticated && code != codes.PermissionDenied {
		t.Fatalf("ResolveAgentIdentity with the owner (non-actor) token = %v, want Unauthenticated or PermissionDenied", ownerAsActor)
	}
	checked = append(checked, "resolve")

	// A2A through kagent-edge. No A2A-Version: -32009 naming 0.3.
	url := k.AgentURL("kagent", "echo-b")
	noVersion := k.A2AHeaders()
	delete(noVersion, "A2A-Version")
	rpcErr, err := e2ekit.RPC(ctx, url, noVersion, []byte(`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"x"}}`), nil)
	if err != nil || rpcErr == nil || rpcErr.Code != -32009 || !strings.Contains(rpcErr.Message, `"0.3"`) {
		t.Fatalf("A2A without A2A-Version = %v %v, want -32009 naming \"0.3\"", rpcErr, err)
	}
	// A bare X-User-Id is a plain 401 before JSON-RPC.
	_, err = e2ekit.RPC(ctx, url, map[string]string{"X-User-Id": "admin@kagent.dev", "A2A-Version": "1.0"},
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"x"}}`), nil)
	if he, ok := err.(*e2ekit.HTTPError); !ok || he.Status != 401 {
		t.Fatalf("A2A with a bare X-User-Id = %v, want HTTP 401", err)
	}

	// SendMessage with returnImmediately to the created session: the task is
	// submitted in that context. A second send at once is busy: -32004
	// "resource conflict", UNSUPPORTED_OPERATION.
	send := func(text string) (*a2a.Task, *e2ekit.RPCError, error) {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "SendMessage", "params": map[string]any{
			"message":       map[string]any{"messageId": uuid.NewString(), "role": "ROLE_USER", "contextId": s.GetId(), "parts": []any{map[string]any{"text": text}}},
			"configuration": map[string]any{"returnImmediately": true}}})
		var res struct {
			Task *a2a.Task `json:"task"`
		}
		rpcErr, err := e2ekit.RPC(ctx, url, k.A2AHeaders(), body, &res)
		return res.Task, rpcErr, err
	}
	task, rpcErr, err := send("Answer with one word: ready.")
	if err != nil || rpcErr != nil || task == nil {
		t.Fatalf("SendMessage = %v %v %v", task, rpcErr, err)
	}
	if task.Status.State != a2a.TaskStateSubmitted || string(task.ContextID) != s.GetId() {
		t.Fatalf("accepted task: state %s context %s, want submitted in %s", task.Status.State, task.ContextID, s.GetId())
	}
	start := time.Now()
	_, busy, err := send("again")
	if err != nil || busy == nil || busy.Code != -32004 || busy.Message != "resource conflict" || !strings.Contains(string(busy.Data), "UNSUPPORTED_OPERATION") {
		t.Fatalf("send to a running session = %v %v, want -32004 resource conflict UNSUPPORTED_OPERATION", busy, err)
	}
	e2ekit.Record(t, "busy_ms", time.Since(start).Milliseconds())
	checked = append(checked, "send", "busy")

	// GetTask until terminal: completed, an empty status.message, the answer
	// in artifacts (the kagent-harness shape the fake returns).
	var done *a2a.Task
	err = e2ekit.Eventually(ctx, e2ekit.TurnTimeout, e2ekit.Poll, func() error {
		got, err := k.GetTask(ctx, "kagent", "echo-b", string(task.ID))
		if err != nil {
			return err
		}
		if !got.Status.State.Terminal() {
			return fmt.Errorf("task %s %s", task.ID, got.Status.State)
		}
		done = got
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if done.Status.State != a2a.TaskStateCompleted || done.Status.Message != nil || len(done.Artifacts) == 0 || string(done.ContextID) != s.GetId() {
		t.Fatalf("completed task: state %s, status.message %v, %d artifacts, context %s", done.Status.State, done.Status.Message, len(done.Artifacts), done.ContextID)
	}
	last := done.Artifacts[len(done.Artifacts)-1]
	if len(last.Parts) == 0 || last.Parts[len(last.Parts)-1].Text() == "" {
		t.Fatalf("the last artifact has no text part: %+v", last)
	}
	shape := []int{}
	for _, a := range done.Artifacts {
		shape = append(shape, len(a.Parts))
	}
	e2ekit.Record(t, "completed_artifact_parts", shape)
	// GetTask of an unknown task: -32001.
	_, err = k.GetTask(ctx, "kagent", "echo-b", uuid.NewString())
	if re, ok := err.(*e2ekit.RPCError); !ok || re.Code != -32001 {
		t.Fatalf("GetTask of an unknown task = %v, want -32001", err)
	}
	checked = append(checked, "get-task")
	slices.Sort(checked)
	e2ekit.Record(t, "checked", checked)
}
