//go:build e2e

package e2ekit

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/golang-jwt/jwt/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
)

// Kagent is a kagent client acting as the owner: A2A JSON-RPC through
// kagent-edge (which routes non-writer Agents to the controller) and gRPC to
// the controller through an in-process port-forward.
type Kagent struct {
	EdgeURL  string
	token    string
	conn     *grpc.ClientConn
	Sessions apiv1.SessionServiceClient
	Identity apiv1.AgentIdentityServiceClient
}

// Kagent connects as the owner. The gRPC connection and its port-forward
// close when the test ends.
func (c *Case) Kagent() *Kagent {
	t := c.T
	t.Helper()
	addr := c.PortForward(t, NSKagent, ServiceCtrl, ControllerPort)
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &Kagent{EdgeURL: c.EdgeURL, token: c.OwnerToken(t), conn: conn,
		Sessions: apiv1.NewSessionServiceClient(conn), Identity: apiv1.NewAgentIdentityServiceClient(conn)}
}

// OwnerCtx adds the owner bearer (trusted-proxy) to an outgoing gRPC context.
func (k *Kagent) OwnerCtx(ctx context.Context, md ...string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, append([]string{"authorization", "Bearer " + k.token}, md...)...)
}

// OwnerPrincipalID is kagent's principal id for the owner token's claims:
// auth.PrincipalID("trusted-proxy:"+iss, sub). The token is parsed, not
// verified (the controller verifies it).
func (k *Kagent) OwnerPrincipalID(t testing.TB) string {
	t.Helper()
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(k.token, claims); err != nil {
		t.Fatalf("owner token is not a JWT: %v", err)
	}
	iss, _ := claims["iss"].(string)
	sub, _ := claims["sub"].(string)
	return fakecontroller.TrustedProxyPrincipalID(iss, sub)
}

// A2AHeaders are the owner's A2A headers; extra pairs are added.
func (k *Kagent) A2AHeaders(extra ...string) map[string]string {
	h := map[string]string{"Authorization": "Bearer " + k.token, "A2A-Version": "1.0"}
	for i := 0; i+1 < len(extra); i += 2 {
		h[extra[i]] = extra[i+1]
	}
	return h
}

// AgentURL is the A2A URL of an Agent through kagent-edge.
func (k *Kagent) AgentURL(ns, name string) string {
	return fmt.Sprintf("%s/agents/%s/%s", k.EdgeURL, ns, name)
}

// GetTask reads a task as the owner.
func (k *Kagent) GetTask(ctx context.Context, ns, agent, taskID string) (*a2a.Task, error) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "GetTask", "params": map[string]any{"id": taskID}})
	var task a2a.Task
	rpcErr, err := RPC(ctx, k.AgentURL(ns, agent), k.A2AHeaders(), body, &task)
	if err != nil {
		return nil, err
	}
	if rpcErr != nil {
		return nil, rpcErr
	}
	return &task, nil
}

// PartType is kagent's part-type metadata key on data parts.
const PartTypeKey = "kagent.dev/a2a/part-type"

// ToolResult finds the successful function_response data part of a tool in the task's
// artifacts and status message and decodes the tool's JSON result. The proxy
// tool's result reaches the task verbatim; this never reads model text.
func ToolResult(task *a2a.Task, tool string) (map[string]any, bool) {
	all := ToolResults(task, tool)
	if len(all) == 0 {
		return nil, false
	}
	return all[0], true
}

// ToolResults is every successful result of a tool in the task, in order
// (a turn that called the tool several times has several).
func ToolResults(task *a2a.Task, tool string) []map[string]any {
	var results []map[string]any
	var parts []*a2a.Part
	if task.Status.Message != nil {
		parts = append(parts, task.Status.Message.Parts...)
	}
	for _, art := range task.Artifacts {
		parts = append(parts, art.Parts...)
	}
parts:
	for _, p := range parts {
		if p == nil || p.Metadata[PartTypeKey] != "function_response" {
			continue
		}
		data, ok := asMap(p.Data())
		if !ok || data["name"] != tool {
			continue
		}
		resp, _ := asMap(data["response"])
		// A failed call (for example the ADK's "tool 'x' not found" when the
		// model calls a tool the session does not have) is not a result.
		if _, failed := resp["error"]; failed || resp["isError"] == true {
			continue
		}
		// The Go ADK wraps an MCP tool's structured result as {output: {...}}
		// (seen on kagent v1.0.1); plain MCP shapes are accepted too.
		if out, ok := asMap(resp["output"]); ok {
			results = append(results, out)
			continue
		}
		if sc, ok := asMap(resp["structuredContent"]); ok {
			results = append(results, sc)
			continue
		}
		if content, ok := resp["content"].([]any); ok {
			for _, c := range content {
				cm, _ := asMap(c)
				if s, ok := cm["text"].(string); ok {
					var out map[string]any
					if json.Unmarshal([]byte(s), &out) == nil {
						results = append(results, out)
						continue parts
					}
				}
			}
		}
		if s, ok := resp["result"].(string); ok {
			var out map[string]any
			if json.Unmarshal([]byte(s), &out) == nil {
				results = append(results, out)
				continue
			}
		}
		results = append(results, resp)
	}
	return results
}

// ToolCalls lists the names of the function_call parts of a task.
func ToolCalls(task *a2a.Task) []string {
	var names []string
	var parts []*a2a.Part
	if task.Status.Message != nil {
		parts = append(parts, task.Status.Message.Parts...)
	}
	for _, art := range task.Artifacts {
		parts = append(parts, art.Parts...)
	}
	for _, p := range parts {
		if p == nil || p.Metadata[PartTypeKey] != "function_call" {
			continue
		}
		if data, ok := asMap(p.Data()); ok {
			if n, ok := data["name"].(string); ok {
				names = append(names, n)
			}
		}
	}
	return names
}

func asMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case json.RawMessage:
		var out map[string]any
		return out, json.Unmarshal(m, &out) == nil
	case []byte:
		var out map[string]any
		return out, json.Unmarshal(m, &out) == nil
	}
	// a2a.Data and other wrappers: round-trip through JSON.
	if v == nil {
		return nil, false
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	var out map[string]any
	if json.Unmarshal(b, &out) != nil {
		return nil, false
	}
	if inner, ok := out["Value"]; ok && len(out) == 1 {
		return asMap(inner)
	}
	return out, true
}
