//go:build e2e

package phase1

import (
	"fmt"
	"testing"

	"kagent-collab/proxy/test/e2e/e2ekit"
)

// testSObs2Chain is e2e: P1/s-obs-2-chain, spike S-OBS-2 in its full form
// (observability.md; bead kc-dtf.6, folded into T9). One external-entry
// request -> echo-a -> a2a_send -> echo-b -> automatic reply -> echo-a ->
// automatic reply to the proxy: every span, both sessions and both of
// echo-a's turns are in one trace ID in Tempo, with no orphan root, in 5 of 5
// runs. collab.parent_source on mcp.tool/a2a_send is recorded.
//
// Model variance (echo-a doesn't send exactly once) is retried once for the
// whole series, as in P0/telemetry; every trace check is fatal.
func testSObs2Chain(t *testing.T) {
	c := begin(t)
	retried := false
	var parentSources []string
	for runs, i := 0, 1; runs < 5; i++ {
		ch, err := runChain(t, c)
		if err != nil {
			if retried {
				t.Fatalf("run %d: %v (model variance is retried once only)", i, err)
			}
			retried = true
			t.Logf("flaky-model: run %d: %v; retrying once", i, err)
			e2ekit.Record(t, "flaky-model", err.Error())
			continue
		}
		parentSources = append(parentSources, checkChainTrace(t, c, ch))
		runs++
	}
	e2ekit.Record(t, "parent_sources", parentSources)
}

// checkChainTrace checks one chain's trace and returns the parent_source of
// its mcp.tool/a2a_send.
func checkChainTrace(t *testing.T, c *e2ekit.Case, ch *chain) string {
	t.Helper()
	id := ch.ext.TraceID
	// Every record of the chain in the proxy carries the one trace ID.
	for name, got := range map[string]string{
		"external send": ch.ext.TraceID, "a2a_send": ch.send.TraceID, "reply into echo-a": ch.reply.TraceID,
		"reply to the proxy": ch.back.TraceID, "echo-a turn 1": ch.turnA1.TraceID, "echo-b turn": ch.turnB.TraceID,
		"echo-a turn 2": ch.turnA2.TraceID,
	} {
		if got != id {
			t.Fatalf("%s has trace %s, the external send %s", name, got, id)
		}
	}
	tr := waitTrace(t, c, id, map[[2]string]int{
		{"kagent-collab", "a2a.enqueue"}: 3, {"kagent-collab", "a2a.deliver"}: 3, {"kagent-collab", "a2a.watch"}: 3,
		{"kagent-collab", "mcp.tool/a2a_send"}: 1, {"echo-a", "a2a.request"}: 2, {"echo-a", "invoke_agent echo_a"}: 2,
		{"echo-a", "execute_tool a2a_send"}: 1, {"echo-b", "a2a.request"}: 1, {"echo-b", "invoke_agent echo_b"}: 1,
		{"kagent-controller", "POST /agents/"}: 3,
	})
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("trace %s: %s", tr.ID, fmt.Sprintf(format, args...))
	}
	roots := tr.Roots()
	if len(roots) != 1 || roots[0].Service != "kagent-collab" || roots[0].Name != "POST /agents/kagent/echo-a" {
		fail("roots %v, want only the proxy's POST /agents/kagent/echo-a", spanNames(roots))
	}
	// Both sessions: echo-a's two turns and echo-b's turn.
	perSession := map[string]int{}
	for _, s := range tr.Named("", "a2a.request") {
		perSession[s.Service+" "+s.Attrs["gen_ai.conversation.id"]]++
	}
	if perSession["echo-a "+ch.a] != 2 || perSession["echo-b "+ch.b] != 1 || len(perSession) != 2 {
		fail("runtime turns %v, want two for echo-a %s and one for echo-b %s", perSession, ch.a, ch.b)
	}
	// The send: execute_tool a2a_send in echo-a's first turn, the proxy's
	// mcp.tool/a2a_send inside it, its a2a.enqueue, and echo-b's delivery.
	mcp, _ := tr.One("kagent-collab", "mcp.tool/a2a_send")
	exec, _ := tr.One("echo-a", "execute_tool a2a_send")
	if !e2ekit.Within(exec, mcp) {
		fail("mcp.tool/a2a_send is not inside echo-a's execute_tool a2a_send")
	}
	ps := mcp.Attrs["collab.parent_source"]
	if ps == "" {
		fail("mcp.tool/a2a_send has no collab.parent_source")
	}
	kinds := map[string]int{}
	var replyEnq *e2ekit.Span
	for _, s := range tr.Named("kagent-collab", "a2a.enqueue") {
		kinds[s.Attrs["collab.message_kind"]]++
		if s.Attrs["collab.message_kind"] == "reply" {
			replyEnq = s
		}
	}
	if kinds["send"] != 2 || kinds["reply"] != 1 {
		fail("a2a.enqueue kinds %v, want two sends and one reply", kinds)
	}
	// The reply's a2a.enqueue is a child of echo-b's turn watch.
	if w := tr.ByID(replyEnq.Parent); w == nil || w.Name != "a2a.watch" {
		fail("the reply's a2a.enqueue is not a child of an a2a.watch")
	}
	// Three watches: echo-a's two turns and echo-b's, all ended completed
	// or failed (the reply to the proxy is recorded at echo-a's first
	// watch's end and carries this trace, checked above).
	for _, w := range tr.Named("kagent-collab", "a2a.watch") {
		if w.Attrs["a2a.task.state"] == "" {
			fail("an a2a.watch has no a2a.task.state")
		}
	}
	dangling := map[string]int{}
	for _, s := range tr.Dangling() {
		dangling[s.Service+" "+s.Name]++
	}
	e2ekit.Record(t, "run", map[string]any{"trace": tr.ID, "spans": len(tr.Spans), "services": tr.Services(), "roots": 1,
		"parent_source": ps, "sessions": []string{ch.a, ch.b}, "echo_a_turns": []string{ch.turnA1.State, ch.turnA2.State},
		"unexported_parents": dangling})
	return ps
}
