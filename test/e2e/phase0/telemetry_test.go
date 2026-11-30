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

	"kagent-collab/proxy/test/e2e/e2ekit"
)

// traceRuns are the external-entry runs of P0/telemetry, reused by
// P0/turn-end-lag.
var traceRuns []*whoamiRun

// testTelemetry is e2e: P0/telemetry: S-OBS-1, the phase-0 form of S-OBS-2
// (5 of 5 runs, and the kagent-edge trace) and S-OBS-6.
func testTelemetry(t *testing.T) {
	t.Run("one-trace", testOneTrace)
	t.Run("edge-trace", testEdgeTrace)
	t.Run("central-logs", testCentralLogs)
}

// testOneTrace: one external-entry request (the phase-0 demo action) gives
// one trace: proxy root -> a2a.enqueue -> a2a.deliver -> controller ->
// runtime turn -> execute_tool collab_whoami -> mcp.tool/collab_whoami, with
// no orphan root, in 5 of 5 runs; collab.parent_source recorded. Also S-OBS-1
// for the proxy, controller and runtime (spans in Tempo within 10 s, the
// runtime's with gen_ai.conversation.id = the session).
func testOneTrace(t *testing.T) {
	c := e2ekit.Begin(t)
	traceRuns = nil
	retried := false
	for i := 1; len(traceRuns) < 5; i++ {
		run, err := runWhoami(t, c)
		if err != nil {
			// Model variance (no tool call): one retry for the whole series.
			if retried {
				t.Fatalf("run %d: %v (model variance is retried once only)", i, err)
			}
			retried = true
			t.Logf("flaky-model: run %d: %v; retrying once", i, err)
			e2ekit.Record(t, "flaky-model", err.Error())
			continue
		}
		checkOneTrace(t, run)
		traceRuns = append(traceRuns, run)
	}
}

func checkOneTrace(t *testing.T, run *whoamiRun) {
	t.Helper()
	tr, sid := run.trace, run.turn.SessionID
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("trace %s: %s", tr.ID, fmt.Sprintf(format, args...))
	}
	roots := tr.Roots()
	if len(roots) != 1 || roots[0].Service != "kagent-collab" || roots[0].Name != "POST /agents/kagent/echo-a" {
		names := []string{}
		for _, r := range roots {
			names = append(names, r.Service+":"+r.Name)
		}
		fail("roots %v, want exactly the proxy's POST /agents/kagent/echo-a", names)
	}
	root := roots[0]
	one := func(svc, name string) *e2ekit.Span {
		t.Helper()
		s, err := tr.One(svc, name)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	enqueue, deliver := one("kagent-collab", "a2a.enqueue"), one("kagent-collab", "a2a.deliver")
	if enqueue.Parent != root.ID || deliver.Parent != enqueue.ID {
		fail("a2a.enqueue must be the root's child and a2a.deliver enqueue's child")
	}
	// The controller's A2A server span descends from a2a.deliver (through the
	// kagent client's HTTP span).
	var ctrl *e2ekit.Span
	// The watcher's GetTask calls are later POST /agents/ spans under a2a.watch.
	watch := one("kagent-collab", "a2a.watch")
	for _, s := range tr.Named("kagent-controller", "POST /agents/") {
		if tr.IsAncestor(deliver, s) && !tr.IsAncestor(watch, s) {
			ctrl = s
			break
		}
	}
	if ctrl == nil {
		fail("no controller POST /agents/ for the send under a2a.deliver")
	}
	var ctrlSend *e2ekit.Span
	for _, s := range tr.Named("kagent-controller", "lf.a2a.v1.A2AService/SendMessage") {
		if tr.IsAncestor(ctrl, s) {
			ctrlSend = s
		}
	}
	// The runtime turn: a2a.request -> invoke_agent echo_a -> execute_tool.
	// The runtime's server span's parent is a Substrate hop that is not
	// exported, so the link to the controller is the trace id plus time.
	areq := one("echo-a", "a2a.request")
	if areq.Attrs["gen_ai.conversation.id"] != sid || areq.Attrs["gen_ai.agent.id"] != "kagent/echo-a" {
		fail("a2a.request attrs %v, want conversation %s", areq.Attrs, sid)
	}
	if ctrlSend == nil || areq.Start.Before(ctrlSend.Start) || areq.Start.After(ctrlSend.End) {
		fail("the runtime's a2a.request must start inside the controller's SendMessage")
	}
	invoke := one("echo-a", "invoke_agent echo_a")
	if invoke.Parent != areq.ID || invoke.Attrs["gen_ai.conversation.id"] != sid {
		fail("invoke_agent echo_a must be a2a.request's child, with conversation %s", sid)
	}
	exec := one("echo-a", "execute_tool collab_whoami")
	if !tr.IsAncestor(invoke, exec) {
		fail("execute_tool collab_whoami is not under invoke_agent echo_a")
	}
	mcp := one("kagent-collab", "mcp.tool/collab_whoami")
	if !e2ekit.Within(exec, mcp) {
		fail("mcp.tool/collab_whoami [%s, %s] is not inside execute_tool [%s, %s]", mcp.Start, mcp.End, exec.Start, exec.End)
	}
	if mcp.Attrs["collab.parent_source"] == "" {
		fail("mcp.tool/collab_whoami has no collab.parent_source")
	}
	// Every runtime span carries the session id.
	for _, s := range tr.Spans {
		if s.Service == "echo-a" && s.Scope != "go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc" &&
			!strings.HasPrefix(s.Name, "HTTP ") && !strings.HasPrefix(s.Name, "lf.a2a") && s.Attrs["gen_ai.conversation.id"] != sid {
			fail("runtime span %q lacks gen_ai.conversation.id %s", s.Name, sid)
		}
	}
	// S-OBS-1: the three services within 10 s of the turn's end.
	svcs := tr.Services()
	for _, want := range []string{"kagent-collab", "kagent-controller", "echo-a"} {
		if !slices.Contains(svcs, want) {
			fail("no %s spans", want)
		}
	}
	if run.visible > 10*time.Second {
		fail("the whole trace took %s after the turn ended to reach Tempo, want ≤ 10 s", run.visible)
	}
	dangling := map[string]int{}
	for _, s := range tr.Dangling() {
		dangling[s.Service+" "+s.Name]++
	}
	e2ekit.Record(t, "run", map[string]any{"trace": tr.ID, "spans": len(tr.Spans), "services": svcs, "roots": 1,
		"parent_source": mcp.Attrs["collab.parent_source"], "unexported_parents": dangling,
		"visible_after_turn_end_ms": run.visible.Milliseconds()})
}

// testEdgeTrace: a request through kagent-edge to /agents/kagent/echo-a with
// a traceparent gives one trace in which agentgateway's span parents the
// controller's spans and, through them, the runtime's turn. This is also
// S-OBS-1 for agentgateway (required, owner decision 10).
func testEdgeTrace(t *testing.T) {
	c := e2ekit.Begin(t)
	ctx := context.Background()
	k := c.Kagent()
	traceID, callerSpan, tp := newTraceparent()
	c.Action(traceID)
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "SendMessage", "params": map[string]any{
		"message":       map[string]any{"messageId": uuid.NewString(), "role": "ROLE_USER", "parts": []any{map[string]any{"text": "Answer with one word: edge."}}},
		"configuration": map[string]any{"returnImmediately": true}}})
	var res struct {
		Task *a2a.Task `json:"task"`
	}
	rpcErr, err := e2ekit.RPC(ctx, k.AgentURL("kagent", "echo-a"), k.A2AHeaders("traceparent", tp), body, &res)
	if err != nil || rpcErr != nil || res.Task == nil {
		t.Fatalf("SendMessage through kagent-edge: %v %v", rpcErr, err)
	}
	var ended time.Time
	err = e2ekit.Eventually(ctx, e2ekit.TurnTimeout, time.Second, func() error {
		task, err := k.GetTask(ctx, "kagent", "echo-a", string(res.Task.ID))
		if err != nil {
			return err
		}
		if !task.Status.State.Terminal() {
			return fmt.Errorf("task %s", task.Status.State)
		}
		ended = time.Now()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tr, err := c.Tempo().Wait(ctx, traceID, 30*time.Second, func(tr *e2ekit.Trace) error {
		// Spans arrive per producer batch: wait for every one the checks read.
		if !slices.Contains(tr.Services(), "agentgateway") || len(tr.Named("kagent-controller", "POST /agents/")) == 0 ||
			len(tr.Named("kagent-controller", "lf.a2a.v1.A2AService/SendMessage")) == 0 || len(tr.Named("echo-a", "a2a.request")) == 0 ||
			len(tr.Named("echo-a", "kagent.runtime.v1.TaskStoreService/SettleTask")) == 0 {
			return fmt.Errorf("services %v, not every producer's spans are in yet", tr.Services())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("edge trace %s: %v", traceID, err)
	}
	visible := time.Since(ended)
	var agw []*e2ekit.Span
	for _, s := range tr.Spans {
		if s.Service == "agentgateway" {
			agw = append(agw, s)
		}
	}
	// agentgateway's top span continues the caller's traceparent.
	top := false
	for _, s := range agw {
		if s.Parent == callerSpan {
			top = true
		}
	}
	if !top {
		t.Fatalf("trace %s: no agentgateway span is the child of the caller's span %s", traceID, callerSpan)
	}
	// The controller's A2A span is a child of an agentgateway span.
	var ctrl *e2ekit.Span
	for _, s := range tr.Named("kagent-controller", "POST /agents/") {
		if p := tr.ByID(s.Parent); p != nil && p.Service == "agentgateway" {
			ctrl = s
		}
	}
	if ctrl == nil {
		t.Fatalf("trace %s: no controller POST /agents/ parented by agentgateway (services %v)", traceID, tr.Services())
	}
	// The runtime's turn is in the same trace, under the controller's SendMessage.
	areq, err := tr.One("echo-a", "a2a.request")
	if err != nil {
		t.Fatal(err)
	}
	sends := tr.Named("kagent-controller", "lf.a2a.v1.A2AService/SendMessage")
	if len(sends) == 0 || !tr.IsAncestor(ctrl, sends[0]) || areq.Start.Before(sends[0].Start) {
		t.Fatalf("trace %s: the runtime's a2a.request is not under the controller's SendMessage", traceID)
	}
	if slices.Contains(tr.Services(), "kagent-collab") {
		t.Fatalf("trace %s: the edge request to echo-a passed through the proxy", traceID)
	}
	if visible > 10*time.Second {
		t.Fatalf("trace %s took %s after the task ended to reach Tempo, want ≤ 10 s", traceID, visible)
	}
	names := []string{}
	for _, s := range agw {
		names = append(names, s.Name)
	}
	e2ekit.Record(t, "edge", map[string]any{"trace": traceID, "services": tr.Services(), "agentgateway_spans": names,
		"session": string(res.Task.ContextID), "spans": len(tr.Spans), "visible_after_task_end_ms": visible.Milliseconds()})
}

// testCentralLogs is S-OBS-6: Loki has lines from kagent, ate-system,
// agentgateway-system, the proxy and an actor (the worker pod's lines for the
// session's actor), and a proxy JSON line carries the trace id of its request,
// which is in Tempo.
func testCentralLogs(t *testing.T) {
	c := e2ekit.Begin(t)
	ctx := context.Background()
	if len(traceRuns) == 0 {
		t.Fatal("needs the runs of P0/telemetry/one-trace")
	}
	run := traceRuns[len(traceRuns)-1]
	sid, traceID := run.turn.SessionID, run.turn.TraceID
	loki := c.Loki()
	counts := map[string]int{}
	since := time.Now().Add(-time.Hour)
	for _, ns := range []string{"kagent", "ate-system", "agentgateway-system"} {
		lines, err := loki.Wait(ctx, fmt.Sprintf(`{k8s_namespace_name=%q}`, ns), since, 30*time.Second, nil)
		if err != nil {
			t.Fatalf("namespace %s: %v", ns, err)
		}
		counts[ns] = len(lines)
	}
	// The proxy's own line for this session, with its trace id.
	proxyQ := fmt.Sprintf(`{k8s_namespace_name="kagent", k8s_pod_name=~"kagent-collab-.*"} |= %q`, sid)
	lines, err := loki.Wait(ctx, proxyQ, run.turn.Start.Add(-time.Minute), 30*time.Second, func(l e2ekit.Line) bool {
		return l.Labels["trace_id"] == traceID
	})
	if err != nil {
		t.Fatalf("proxy line for session %s with trace_id %s: %v", sid, traceID, err)
	}
	counts["proxy"] = len(lines)
	var proxyLine struct {
		Msg     string `json:"msg"`
		TraceID string `json:"trace_id"`
	}
	_ = json.Unmarshal([]byte(lines[0].Line), &proxyLine)
	if proxyLine.TraceID != traceID {
		t.Fatalf("proxy line %q: trace_id %q, want %s", lines[0].Line, proxyLine.TraceID, traceID)
	}
	if _, err := c.Tempo().Get(ctx, traceID); err != nil {
		t.Fatalf("the proxy line's trace %s is not in Tempo: %v", traceID, err)
	}
	// The actor: Substrate's worker pod lines labelled with the session's actor.
	actorQ := fmt.Sprintf(`{k8s_namespace_name="kagent"} | ate_actor_name=%q`, "session-"+strings.ToLower(sid))
	actor, err := loki.Wait(ctx, actorQ, run.turn.Start.Add(-time.Minute), 30*time.Second, nil)
	if err != nil {
		t.Fatalf("actor lines: %v", err)
	}
	counts["actor"] = len(actor)
	e2ekit.Record(t, "loki", map[string]any{"counts": counts, "proxy_line": proxyLine.Msg, "trace": traceID,
		"actor_pod": actor[0].Labels["k8s_pod_name"], "actor_query": actorQ})
}

// testTurnEndLag is e2e: P0/turn-end-lag (S-OBS-3): the task watcher's
// collab.turn.ended (the end of a2a.watch) against the end of the runtime's
// turn. The runtime's a2a.request span ends when SendMessage returns
// (returnImmediately), not at the segment's end, so the turn end is the
// runtime's SettleTask (the task store marks the task terminal); the
// a2a.request numbers are recorded too.
func testTurnEndLag(t *testing.T) {
	c := e2ekit.Begin(t)
	runs := traceRuns
	if len(runs) == 0 {
		for range 3 {
			run, err := runWhoami(t, c)
			if err != nil {
				t.Logf("flaky-model: %v", err)
				continue
			}
			runs = append(runs, run)
		}
	}
	var lags []int64
	for _, run := range runs {
		tr := run.trace
		watch, err := tr.One("kagent-collab", "a2a.watch")
		if err != nil {
			t.Fatal(err)
		}
		if watch.Attrs["a2a.task.state"] != string(a2a.TaskStateCompleted) {
			t.Fatalf("a2a.watch state %q", watch.Attrs["a2a.task.state"])
		}
		settles := tr.Named("echo-a", "kagent.runtime.v1.TaskStoreService/SettleTask")
		settle := settles[len(settles)-1]
		areq, _ := tr.One("echo-a", "a2a.request")
		invoke, _ := tr.One("echo-a", "invoke_agent echo_a")
		lag := watch.End.Sub(settle.End)
		lags = append(lags, lag.Milliseconds())
		// One 2 s poll plus slack; never before the runtime settled.
		if lag < 0 || lag > 3500*time.Millisecond {
			t.Fatalf("trace %s: collab.turn.ended came %s after SettleTask, want 0 to 3.5 s (one 2 s poll plus slack)", tr.ID, lag)
		}
		e2ekit.Record(t, "lag", map[string]any{"trace": tr.ID, "after_settle_ms": lag.Milliseconds(),
			"after_invoke_agent_end_ms": watch.End.Sub(invoke.End).Milliseconds(),
			"after_a2a_request_end_ms":  watch.End.Sub(areq.End).Milliseconds(),
			"a2a_request_ms":            areq.End.Sub(areq.Start).Milliseconds()})
	}
	slices.Sort(lags)
	e2ekit.Record(t, "lag_after_settle_ms_sorted", lags)
}
