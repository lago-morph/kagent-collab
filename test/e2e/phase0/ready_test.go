//go:build e2e

package phase0

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"kagent-collab/proxy/test/e2e/e2ekit"
)

// testProxyReady is e2e: P0/proxy-ready: /readyz 200, and the trusted-proxy
// owner probe passed (the proxy's own "proxy ready" log line lists the input
// owner-probe; there is no insecure fallback).
func testProxyReady(t *testing.T) {
	c := e2ekit.Begin(t)
	ctx := context.Background()
	code, body, err := c.Proxy().Readyz(ctx)
	if err != nil || code != 200 || body != "ready" {
		t.Fatalf("/readyz = %d %q %v, want 200 ready", code, body, err)
	}
	var inputs []string
	sc := bufio.NewScanner(strings.NewReader(c.ProxyLogs(t, time.Time{})))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var line struct {
			Msg    string   `json:"msg"`
			Inputs []string `json:"inputs"`
		}
		if json.Unmarshal(sc.Bytes(), &line) == nil && line.Msg == "proxy ready" {
			inputs = line.Inputs
		}
	}
	if !slices.Contains(inputs, "owner-probe") || !slices.Contains(inputs, "jwks-loaded") {
		t.Fatalf("the proxy's \"proxy ready\" line has inputs %v, want owner-probe and jwks-loaded", inputs)
	}
	h, err := c.Proxy().Health(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !h.OK || !h.Checks["controller"].OK {
		t.Fatalf("/ui/api/health = %+v, want all ok (controller: the owner's ListSessions)", h)
	}
	e2ekit.Record(t, "readyz", body)
	e2ekit.Record(t, "ready_inputs", inputs)
}

func newTraceparent() (traceID, spanID, header string) {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	traceID, spanID = hex.EncodeToString(b[:16]), hex.EncodeToString(b[16:])
	return traceID, spanID, fmt.Sprintf("00-%s-%s-01", traceID, spanID)
}

// testEdgeRouting is e2e: P0/edge-routing (deployment-spec §4): through
// kagent-edge, /agents/kagent/pr-reviewer reaches the proxy, and
// /agents/kagent/echo-a reaches the controller (kagent's own error shape,
// and a trace with agentgateway and kagent-controller spans and no proxy span).
//
// The pr-reviewer probe is a GetTask, which only the proxy's external entry
// answers with its own shape (-32004, data.collab_code invalid_argument, "only
// SendMessage is served here"), whether the Agent exists or not: it exists
// from phase 1 (A2A), and this test also runs on later phases' clusters. A
// GetTask creates no session and starts no turn.
func testEdgeRouting(t *testing.T) {
	c := e2ekit.Begin(t)
	ctx := context.Background()

	// pr-reviewer -> HTTPRoute collab-writers -> the proxy's external entry.
	rpcErr, err := e2ekit.RPC(ctx, c.EdgeURL+"/agents/kagent/pr-reviewer", map[string]string{"A2A-Version": "1.0"},
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"edge-routing-no-such-task"}}`), nil)
	if err != nil {
		t.Fatalf("pr-reviewer through kagent-edge: %v", err)
	}
	if rpcErr == nil || rpcErr.Code != -32004 || rpcErr.CollabCode() != "invalid_argument" ||
		!strings.Contains(rpcErr.Message, "only SendMessage is served here") {
		t.Fatalf("pr-reviewer through kagent-edge = %v, want the proxy's -32004 with data.collab_code invalid_argument (only SendMessage is served here)", rpcErr)
	}
	e2ekit.Record(t, "pr_reviewer", rpcErr.Error())

	// echo-a -> HTTPRoute kagent-a2a -> the controller. Without the owner token
	// the controller refuses before JSON-RPC (plain 401); with it, GetTask of
	// an unknown task is kagent's -32001 without a collab_code.
	_, err = e2ekit.RPC(ctx, c.EdgeURL+"/agents/kagent/echo-a", map[string]string{"A2A-Version": "1.0"},
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"edge-routing-no-such-task"}}`), nil)
	if he, ok := err.(*e2ekit.HTTPError); !ok || he.Status != 401 {
		t.Fatalf("echo-a through kagent-edge without the owner token = %v, want the controller's HTTP 401", err)
	}
	k := c.Kagent()
	traceID, _, tp := newTraceparent()
	c.Action(traceID)
	rpcErr, err = e2ekit.RPC(ctx, k.AgentURL("kagent", "echo-a"), k.A2AHeaders("traceparent", tp),
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"edge-routing-no-such-task"}}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if rpcErr == nil || rpcErr.Code != -32001 || rpcErr.CollabCode() != "" {
		t.Fatalf("echo-a GetTask through kagent-edge = %v, want kagent's -32001 task not found", rpcErr)
	}
	tr, err := c.Tempo().Wait(ctx, traceID, 30*time.Second, func(tr *e2ekit.Trace) error {
		svcs := tr.Services()
		if !slices.Contains(svcs, "agentgateway") || !slices.Contains(svcs, "kagent-controller") {
			return fmt.Errorf("services %v", svcs)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("edge trace %s: %v", traceID, err)
	}
	if slices.Contains(tr.Services(), "kagent-collab") {
		t.Fatalf("edge trace %s for echo-a has proxy spans: %v", traceID, tr.Services())
	}
	e2ekit.Record(t, "echo_a", map[string]any{"error": rpcErr.Error(), "trace": traceID, "services": tr.Services()})
}
