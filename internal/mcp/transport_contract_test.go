//go:build contract

// contract: mcp/* transport and tool-list cases (ai/architecture/mcp-layer.md
// "Integration tests"): the real internal/mcp handler, a go-sdk MCP client
// over HTTP, the real identity resolver against fakejwks and the
// fakecontroller.
package mcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/mcp"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

const (
	rpcInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"raw","version":"v0"}}}`
	rpcToolsList  = `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
	rpcWhoami     = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"collab_whoami","arguments":{}}}`
	rpcList       = `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"collab_list","arguments":{}}}`
)

// contract: mcp/no-auth. initialize, tools/list and tools/call without
// Authorization (or with a bad token) are 401 with code unauthenticated, and
// no component is called.
func TestTransportNoAuth(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct{ name, body, authz string }{
		{"initialize", rpcInitialize, ""},
		{"tools/list", rpcToolsList, ""},
		{"tools/call collab_list", rpcList, ""},
		{"tools/call bad token", rpcList, "Bearer not-a-jwt"},
		{"tools/call basic auth", rpcList, "Basic dXNlcjpwYXNz"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			if tc.authz != "" {
				h.Set("Authorization", tc.authz)
			}
			resp := e.rawPost(tc.body, h)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401", resp.StatusCode)
			}
			if got := httpError(t, resp); got.Code != mcp.CodeUnauthenticated || got.Retryable {
				t.Fatalf("error %+v, want unauthenticated, not retryable", got)
			}
		})
	}
	if n := e.cache.calls.Load(); n != 0 {
		t.Fatalf("component called %d times without auth", n)
	}
	// The go-sdk client fails to initialize.
	if _, err := e.connect(nil); err == nil {
		t.Fatal("connect without Authorization succeeded")
	}
	// The tools/call spans record the failure. The HTTP layer ends them after
	// the response is written, so wait for all three.
	for _, span := range e.spans.WaitNamed(t, "mcp.tool/collab_list", 3) {
		spanrecorder.AssertAttr(t, span, mcp.AttrErrorCode, mcp.CodeUnauthenticated)
	}
}

// contract: mcp/identity-unavailable. Identity unreachable is 503,
// unavailable, retryable.
func TestTransportIdentityUnavailable(t *testing.T) {
	e := newEnv(t)
	e.resolver = e.deadResolver()
	e.swap.set(e.newServer())
	_, token := e.unscriptedSession("echo-a")
	for _, body := range []string{rpcInitialize, rpcWhoami} {
		resp := e.rawPost(body, bearer(token))
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("status %d, want 503", resp.StatusCode)
		}
		if got := httpError(t, resp); got.Code != mcp.CodeUnavailable || !got.Retryable {
			t.Fatalf("error %+v, want unavailable, retryable", got)
		}
	}
	if n := e.cache.calls.Load(); n != 0 {
		t.Fatalf("component called %d times", n)
	}
}

// contract: mcp/methods. GET and DELETE /mcp are 405, before any auth.
func TestTransportMethods(t *testing.T) {
	e := newEnv(t)
	_, token := e.unscriptedSession("echo-a")
	for _, m := range []string{http.MethodGet, http.MethodDelete, http.MethodPut} {
		for _, authz := range []string{"", "Bearer " + token} {
			req, _ := http.NewRequest(m, e.url, nil)
			req.Header.Set("Accept", "text/event-stream")
			if authz != "" {
				req.Header.Set("Authorization", authz)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusMethodNotAllowed {
				t.Fatalf("%s (auth %v): status %d, want 405", m, authz != "", resp.StatusCode)
			}
			if got := resp.Header.Get("Allow"); got != http.MethodPost {
				t.Fatalf("%s: Allow %q, want POST", m, got)
			}
		}
	}
}

// contract: mcp/stateless. No Mcp-Session-Id is issued; a made-up one is
// ignored, and two sessions sending the same one resolve to their own
// principals.
func TestTransportStateless(t *testing.T) {
	e := newEnv(t)
	idA, tokenA := e.session("echo-a")
	idB, tokenB := e.session("echo-b")

	resp := e.rawPost(rpcInitialize, bearer(tokenA))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize: status %d", resp.StatusCode)
	}
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		t.Fatalf("initialize issued Mcp-Session-Id %q", sid)
	}
	rpcResult(t, resp)

	for _, tc := range []struct{ token, wantID, wantAgent string }{
		{tokenA, idA, "echo-a"}, {tokenB, idB, "echo-b"}, {tokenA, idA, "echo-a"},
	} {
		h := bearer(tc.token)
		h.Set("Mcp-Session-Id", "made-up-session-id")
		resp := e.rawPost(rpcWhoami, h)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("whoami: status %d", resp.StatusCode)
		}
		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			t.Fatalf("tools/call issued Mcp-Session-Id %q", sid)
		}
		var res mcpsdk.CallToolResult
		if err := json.Unmarshal(rpcResult(t, resp), &res); err != nil {
			t.Fatal(err)
		}
		var who mcp.WhoamiResult
		if err := json.Unmarshal([]byte(textOf(t, &res)), &who); err != nil {
			t.Fatal(err)
		}
		if who.SessionID != tc.wantID || who.Agent.Name != tc.wantAgent {
			t.Fatalf("whoami = %s %s, want %s %s", who.SessionID, who.Agent.Name, tc.wantID, tc.wantAgent)
		}
	}
}

// contract: mcp/body-limit. A body of mcp.maxRequestBytes + 1 is 413
// too_large, before auth; one of exactly the limit is processed.
func TestTransportBodyLimit(t *testing.T) {
	e := newEnv(t)
	_, token := e.session("echo-a")
	limit := int(e.cfg.MCP.MaxRequestBytes)
	if limit != 1<<20 {
		t.Fatalf("mcp.maxRequestBytes default %d, want 1 MiB", limit)
	}
	pad := func(n int) string { // a valid tools/call body of exactly n bytes
		head := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"collab_whoami","arguments":{}},"pad":"`
		return head + strings.Repeat("x", n-len(head)-2) + `"}`
	}
	for _, authz := range []http.Header{nil, bearer(token)} {
		resp := e.rawPost(pad(limit+1), authz)
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("status %d, want 413", resp.StatusCode)
		}
		if got := httpError(t, resp); got.Code != mcp.CodeTooLarge {
			t.Fatalf("error %+v, want too_large", got)
		}
	}
	resp := e.rawPost(pad(limit), bearer(token))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("body at the limit: status %d, want 200", resp.StatusCode)
	}
}

// contract: mcp/reinitialize. A client that re-initializes on every call
// (the harness cold-boot pattern) works.
func TestTransportReinitializeEveryCall(t *testing.T) {
	e := newEnv(t)
	id, token := e.session("echo-a")
	for i := range 3 {
		cs := e.mustConnect(token)
		var who mcp.WhoamiResult
		mustUnmarshal(t, resultJSON(t, call(t, cs, mcp.ToolWhoami, nil)), &who)
		if who.SessionID != id {
			t.Fatalf("call %d: session %s, want %s", i, who.SessionID, id)
		}
		_ = cs.Close()
	}
}

// contract: mcp/restart. The proxy restarts between two calls: the second
// call on the same client session succeeds without re-initializing.
func TestTransportProxyRestart(t *testing.T) {
	e := newEnv(t)
	id, token := e.session("echo-a")
	cs := e.mustConnect(token)
	resultJSON(t, call(t, cs, mcp.ToolWhoami, nil))

	e.resolver = e.liveResolver() // a restart rebuilds everything, caches included
	e.scriptResolve(id, token)
	e.swap.set(e.newServer())

	var who mcp.WhoamiResult
	mustUnmarshal(t, resultJSON(t, call(t, cs, mcp.ToolWhoami, nil)), &who)
	if who.SessionID != id {
		t.Fatalf("after restart: session %s, want %s", who.SessionID, id)
	}
}

// contract: mcp/tool-list. mcp.tools [core] lists exactly collab_whoami and
// collab_list; a call to a tool that is not enabled is a JSON-RPC error.
func TestToolListCore(t *testing.T) {
	e := newEnv(t)
	if !slices.Equal(e.cfg.MCP.Tools, []string{config.GroupCore}) {
		t.Fatalf("phase 0 mcp.tools = %v, want [core]", e.cfg.MCP.Tools)
	}
	_, token := e.session("echo-a")
	cs := e.mustConnect(token)
	tools := listTools(t, cs)
	var names []string
	for _, tl := range tools {
		names = append(names, tl.Name)
	}
	slices.Sort(names) // go-sdk lists tools by name
	if !slices.Equal(names, []string{mcp.ToolList, mcp.ToolWhoami}) {
		t.Fatalf("tools/list = %v, want [collab_list collab_whoami]", names)
	}
	for _, name := range []string{"a2a_send", "kv_get", "no_such_tool"} {
		_, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err == nil || !strings.Contains(err.Error(), "unknown tool") {
			t.Fatalf("call %s: err %v, want a JSON-RPC unknown tool error", name, err)
		}
	}
	if n := e.cache.calls.Load(); n != 0 {
		t.Fatalf("component called %d times", n)
	}
}

// contract: mcp/tool-list (disabled group). Without core in mcp.tools the
// core tools are neither listed nor callable; only a2a_send is.
func TestToolListCoreDisabled(t *testing.T) {
	e := newEnv(t, withConfig(func(c *config.Config) { c.MCP.Tools = []string{config.GroupA2A} }), withA2A(&fakeSender{}))
	_, token := e.session("echo-a")
	cs := e.mustConnect(token)
	if tools := listTools(t, cs); len(tools) != 1 || tools[0].Name != mcp.ToolA2ASend {
		t.Fatalf("tools/list has %d tools, want only a2a_send", len(tools))
	}
	_, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: mcp.ToolWhoami})
	if err == nil {
		t.Fatal("disabled collab_whoami: no JSON-RPC error")
	}
}

// contract: mcp/input-schema-golden. Every tool's inputSchema matches
// testdata/<tool>.input_schema.json (the wire contract in mcp-layer.md), and
// every tool has a description. Phase 1 (A2A) tools: core and a2a.
func TestInputSchemaGolden(t *testing.T) {
	e := newEnv(t, withConfig(phase1), withA2A(&fakeSender{}))
	_, token := e.session("echo-a")
	cs := e.mustConnect(token)
	tools := listTools(t, cs)
	if len(tools) != 3 {
		t.Fatalf("tools/list has %d tools, want 3", len(tools))
	}
	for _, tl := range tools {
		got, err := json.Marshal(tl.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(filepath.Join("testdata", tl.Name+".input_schema.json"))
		if err != nil {
			t.Fatalf("golden for %s: %v", tl.Name, err)
		}
		if !jsonEqual(t, got, want) {
			t.Errorf("%s inputSchema\n got %s\nwant %s", tl.Name, got, want)
		}
		if tl.Description == "" {
			t.Errorf("%s has no description", tl.Name)
		}
	}
}

func listTools(t *testing.T, cs *mcpsdk.ClientSession) []*mcpsdk.Tool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	return res.Tools
}

func mustUnmarshal(t *testing.T, data []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("unmarshal %s: %v", data, err)
	}
}
