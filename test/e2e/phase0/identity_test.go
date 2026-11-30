//go:build e2e

package phase0

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"kagent-collab/proxy/test/e2e/e2ekit"
)

var oneAudienceManifests = []string{
	"test/e2e/manifests/collab-one-audience.yaml",
	"test/e2e/manifests/echo-one-audience.yaml",
}

// testIdentityOneAudience is e2e: P0/identity-one-audience (identity.md
// e2e): echo-one-audience's MCP server collab-one-audience gives it an actor
// JWT for kagent-collab only. The proxy's verifier accepts it, but the
// controller's ResolveAgentIdentity refuses it, so the proxy answers
// unauthenticated: its identity.resolve span has error.code unauthenticated
// and its ResolveAgentIdentity client span the controller's UNAUTHENTICATED.
// No collab tool call of that Agent ever succeeds. The Agent is created once
// per run and deleted at the end (Substrate #2208).
func testIdentityOneAudience(t *testing.T) {
	c := e2ekit.Begin(t)
	ctx := context.Background()
	c.Apply(t, oneAudienceManifests...)
	t.Cleanup(func() {
		// Agent first, then its RemoteMCPServer.
		c.Delete(t, oneAudienceManifests[1], oneAudienceManifests[0])
	})
	c.WaitAgentReady(t, "echo-one-audience", 2*time.Minute)

	from := time.Now()
	turn, err := c.RunTurn("echo-one-audience", whoamiPrompt)
	if err != nil {
		t.Fatalf("echo-one-audience turn: %v", err)
	}
	to := time.Now()

	// The proxy refused every MCP request of that session: identity.resolve
	// failed with unauthenticated because the controller said UNAUTHENTICATED.
	var refused []string
	err = e2ekit.Eventually(ctx, 30*time.Second, time.Second, func() error {
		ids, err := c.Tempo().Search(ctx, `{ resource.service.name = "kagent-collab" && name = "identity.resolve" && span.error.code = "unauthenticated" }`,
			from.Add(-5*time.Second), to.Add(5*time.Second), 50)
		if err != nil {
			return err
		}
		refused = refused[:0]
		for _, id := range ids {
			tr, err := c.Tempo().Get(ctx, id)
			if err != nil {
				return err
			}
			for _, res := range tr.Named("kagent-collab", "identity.resolve") {
				if res.Attrs["error.code"] != "unauthenticated" || res.Start.Before(from) {
					continue
				}
				for _, s := range tr.Spans {
					if s.Parent == res.ID && s.Name == "kagent.api.v1.AgentIdentityService/ResolveAgentIdentity" &&
						s.Kind == "SPAN_KIND_CLIENT" && s.Attrs["rpc.response.status_code"] == "UNAUTHENTICATED" {
						refused = append(refused, id)
					}
				}
			}
		}
		if len(refused) == 0 {
			return fmt.Errorf("no identity.resolve refused by the controller in [%s, %s]", from.Format(time.TimeOnly), to.Format(time.TimeOnly))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	c.Action(refused[0])

	// No mcp.tool span of echo-one-audience succeeded in its turn's trace, and
	// the task holds no collab tool result.
	tr, err := c.Tempo().Get(ctx, turn.TraceID)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range tr.Spans {
		if s.Service == "kagent-collab" && len(s.Name) > 9 && s.Name[:9] == "mcp.tool/" && s.Attrs["error.code"] == "" {
			t.Fatalf("trace %s: %s succeeded for echo-one-audience", tr.ID, s.Name)
		}
	}
	task, err := c.Kagent().GetTask(ctx, "kagent", "echo-one-audience", turn.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := e2ekit.ToolResult(task, "collab_whoami"); ok {
		t.Fatal("echo-one-audience got a collab_whoami result")
	}
	calls := e2ekit.ToolCalls(task)
	e2ekit.Record(t, "one_audience", map[string]any{"refused_traces": refused, "turn_trace": turn.TraceID, "turn_state": turn.State,
		"tool_calls": calls, "model_called_missing_collab_whoami": slices.Contains(calls, "collab_whoami")})
}
