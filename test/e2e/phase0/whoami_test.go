//go:build e2e

package phase0

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"kagent-collab/proxy/test/e2e/e2ekit"
)

const whoamiPrompt = "Call the collab_whoami tool."

// whoamiRun is one external-entry request to echo-a asking for collab_whoami.
type whoamiRun struct {
	turn    *e2ekit.Turn
	task    *a2a.Task
	trace   *e2ekit.Trace
	visible time.Duration // from the watcher's turn end until Tempo had the whole trace
}

// runWhoami sends the request and waits for the turn and its trace. A turn in
// which the model did not call collab_whoami is a model failure (returned, so
// the caller retries once); anything the proxy or kagent records wrongly is
// fatal.
func runWhoami(t *testing.T, c *e2ekit.Case) (*whoamiRun, error) {
	t.Helper()
	ctx := context.Background()
	turn, err := c.RunTurn("echo-a", whoamiPrompt)
	if err != nil {
		t.Fatalf("whoami turn: %v", err)
	}
	k := c.Kagent()
	task, err := k.GetTask(ctx, "kagent", "echo-a", turn.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if calls := e2ekit.ToolCalls(task); !slices.Contains(calls, "collab_whoami") {
		return nil, fmt.Errorf("echo-a (session %s, task %s, %s) called %v, not collab_whoami", turn.SessionID, turn.TaskID, turn.State, calls)
	}
	tr, err := c.Tempo().Wait(ctx, turn.TraceID, 30*time.Second, func(tr *e2ekit.Trace) error {
		for _, want := range [][2]string{
			{"kagent-collab", "mcp.tool/collab_whoami"}, {"kagent-collab", "a2a.watch"},
			{"echo-a", "invoke_agent echo_a"}, {"echo-a", "execute_tool collab_whoami"},
			{"echo-a", "kagent.runtime.v1.TaskStoreService/SettleTask"}, {"kagent-controller", "POST /agents/"},
		} {
			if len(tr.Named(want[0], want[1])) == 0 {
				return fmt.Errorf("trace %s has no %s span %q yet (services %v)", tr.ID, want[0], want[1], tr.Services())
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return &whoamiRun{turn: turn, task: task, trace: tr, visible: time.Since(turn.End)}, nil
}

// testWhoami is e2e: P0/whoami. echo-a, asked through the external entry to
// call collab_whoami, gets its own namespace, name, UID and session ID: read
// from the mcp.tool/collab_whoami span and the tool's result part (the proxy's
// output, verbatim in the task), checked against the proxy's snapshot and the
// Agent object. The call succeeds only if the proxy forwarded the session's
// actor token to ResolveAgentIdentity. Also: harness built-ins and reasoning
// (deployment-spec §4): 0 reasoning tokens, and no ask_user.
func testWhoami(t *testing.T) {
	c := e2ekit.Begin(t)
	var run *whoamiRun
	e2ekit.ModelRetry(t, "echo-a calls collab_whoami", func(int) error {
		var err error
		run, err = runWhoami(t, c)
		return err
	})
	checkWhoami(t, c, run)
}

func checkWhoami(t *testing.T, c *e2ekit.Case, run *whoamiRun) {
	t.Helper()
	sid := run.turn.SessionID
	uid := string(c.Agent(t, "echo-a").GetUID())

	// The proxy's span.
	mcp, err := run.trace.One("kagent-collab", "mcp.tool/collab_whoami")
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"collab.session_id": sid, "gen_ai.conversation.id": sid, "collab.agent": "kagent/echo-a",
		"gen_ai.agent.id": "kagent/echo-a", "collab.tool": "collab_whoami",
	} {
		if mcp.Attrs[k] != want {
			t.Fatalf("mcp.tool/collab_whoami %s = %q, want %q (attrs %v)", k, mcp.Attrs[k], want, mcp.Attrs)
		}
	}
	if mcp.Attrs["error.code"] != "" || mcp.Status == "STATUS_CODE_ERROR" {
		t.Fatalf("mcp.tool/collab_whoami failed: %v %s", mcp.Attrs, mcp.Status)
	}

	// The proxy's records: the session in the snapshot.
	if run.turn.Session.ID != sid || run.turn.Session.Agent != "kagent/echo-a" {
		t.Fatalf("snapshot session = %+v", run.turn.Session)
	}

	// The tool's result, as the proxy returned it (function_response part).
	res, ok := e2ekit.ToolResult(run.task, "collab_whoami")
	if !ok {
		t.Fatalf("task %s has no collab_whoami function_response part", run.turn.TaskID)
	}
	agent, _ := res["agent"].(map[string]any)
	if res["session_id"] != sid || agent["namespace"] != "kagent" || agent["name"] != "echo-a" || agent["uid"] != uid {
		t.Fatalf("collab_whoami result = %v, want session %s, kagent/echo-a, uid %s", res, sid, uid)
	}
	// short_id is the last 8 hex characters of the session UUID (kc-dtf.21).
	if res["short_id"] != sid[len(sid)-8:] {
		t.Fatalf("collab_whoami short_id = %v for session %s", res["short_id"], sid)
	}

	// Reasoning off: every generate_content reports 0 reasoning tokens.
	gens := run.trace.Named("echo-a", "generate_content claude-haiku-4-5")
	if len(gens) == 0 {
		t.Fatal("no generate_content spans")
	}
	for _, g := range gens {
		if g.Attrs["gen_ai.usage.reasoning.output_tokens"] != "0" {
			t.Fatalf("generate_content reasoning tokens = %q, want 0", g.Attrs["gen_ai.usage.reasoning.output_tokens"])
		}
	}
	// No ask_user: the controller compiles every runtime with
	// disableAskUser, no ask_user call or span appears, and the turn ends
	// completed, not input-required. (Tool lists are not on spans: content
	// capture is off and the collector drops llm_request.)
	if cfg := c.ConfigMapData(t, "kagent", "kagent-controller", "controller.yaml"); !strings.Contains(cfg, "disableAskUser: true") {
		t.Fatal("kagent-controller config lacks runtimeDefaults.builtinTools.disableAskUser: true")
	}
	if len(run.trace.Named("echo-a", "execute_tool ask_user")) > 0 || slices.Contains(e2ekit.ToolCalls(run.task), "ask_user") {
		t.Fatal("the turn called ask_user")
	}
	if run.turn.State != string(a2a.TaskStateCompleted) {
		t.Fatalf("turn state %s, want %s", run.turn.State, a2a.TaskStateCompleted)
	}
	in := []string{}
	for _, g := range gens {
		in = append(in, g.Attrs["gen_ai.usage.input_tokens"])
	}
	e2ekit.Record(t, "whoami", map[string]any{"trace": run.trace.ID, "session": sid, "uid": uid, "parent_source": mcp.Attrs["collab.parent_source"],
		"input_tokens": in, "reasoning_tokens": 0, "turn_ms": run.turn.End.Sub(run.turn.Start).Milliseconds()})
}
