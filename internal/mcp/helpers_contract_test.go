//go:build contract

package mcp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/authn"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/mcp"
	"kagent-collab/proxy/internal/policy"
	"kagent-collab/proxy/internal/reconciler"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/fakejwks"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

const ns = "kagent"

// recordingCache wraps a reconciler.Cache: it counts calls, and can block
// until its ctx ends, panic, or fail, to stand in for a misbehaving
// component.
type recordingCache struct {
	next  reconciler.Cache
	calls atomic.Int32

	mu       sync.Mutex
	block    bool
	panicMsg string
	err      error
	ctxDone  chan error         // receives ctx.Err() when a blocked call ends
	deadline chan time.Duration // receives the time left on ctx at call time
}

func (c *recordingCache) GetAgentMeta(ctx context.Context, namespace, name string) (reconciler.Meta, error) {
	c.calls.Add(1)
	return c.next.GetAgentMeta(ctx, namespace, name)
}

func (c *recordingCache) ListAll(ctx context.Context, kind string) ([]reconciler.Meta, error) {
	c.calls.Add(1)
	c.mu.Lock()
	block, panicMsg, err, ctxDone, deadline := c.block, c.panicMsg, c.err, c.ctxDone, c.deadline
	c.mu.Unlock()
	if deadline != nil {
		d, ok := ctx.Deadline()
		if !ok {
			d = time.Time{}
		}
		deadline <- time.Until(d)
	}
	if panicMsg != "" {
		panic(panicMsg)
	}
	if block {
		<-ctx.Done()
		ctxDone <- ctx.Err()
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return c.next.ListAll(ctx, kind)
}

func (c *recordingCache) set(f func(c *recordingCache)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f(c)
}

// fakeTurns is a TurnContexts with fixed running turns.
type fakeTurns map[string]trace.SpanContext

func (f fakeTurns) RunningTurn(sessionID string) (trace.SpanContext, bool) {
	sc, ok := f[sessionID]
	return sc, ok
}

// swapHandler lets a test replace the whole MCP server behind one URL (a
// proxy restart).
type swapHandler struct{ h atomic.Pointer[http.Handler] }

func (s *swapHandler) set(h http.Handler) { s.h.Store(&h) }
func (s *swapHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	(*s.h.Load()).ServeHTTP(w, r)
}

type env struct {
	t        *testing.T
	fake     *fakecontroller.Controller
	issuer   *fakejwks.Issuer
	owner    *identity.TokenFileOwner
	resolver identity.Resolver
	cache    *recordingCache
	cfg      config.Config
	turns    mcp.TurnContexts
	a2a      mcp.A2ASender
	// fwd, with withForwarder, is a real A2A forwarder on the env's
	// fakecontroller: the MCP layer's A2ASender and TurnContexts.
	fwd     *a2a.Forwarder
	wantFwd bool
	view    *liveview.View
	spans   *spanrecorder.Recorder
	swap    *swapHandler
	server  *mcp.Server
	url     string
	uidA    string
	uidB    string
}

type envOpt func(*env)

func withConfig(f func(*config.Config)) envOpt { return func(e *env) { f(&e.cfg) } }
func withTurns(t mcp.TurnContexts) envOpt      { return func(e *env) { e.turns = t } }
func withA2A(s mcp.A2ASender) envOpt           { return func(e *env) { e.a2a = s } }

// withForwarder wires a real A2A forwarder as a2a_send and the running-turn
// source, with mcp.tools [core, a2a] (phase 1).
func withForwarder() envOpt { return func(e *env) { e.wantFwd = true } }

// buildForwarder makes the real forwarder on the env's fakecontroller, the
// real owner lookup shim, the recording Agent cache and the open policy
// engine, reporting to a real live view.
func (e *env) buildForwarder() {
	e.t.Helper()
	client, err := kagent.New(kagent.Config{ControllerAddr: e.fake.Addr(), Owner: e.owner, IdentityTimeout: 5 * time.Second})
	if err != nil {
		e.t.Fatalf("kagent.New: %v", err)
	}
	e.t.Cleanup(func() { _ = client.Close() })
	engine, err := policy.New(e.cfg.Policy.Mode, e.cache)
	if err != nil {
		e.t.Fatalf("policy.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	cfg := e.cfg.A2A
	cfg.Watch.PollInterval = 50 * time.Millisecond
	e.view = liveview.New(liveview.Options{})
	e.fwd, err = a2a.NewForwarder(ctx, a2a.Deps{
		Config: cfg, Controller: client, Sessions: identity.NewDirectory(client, e.owner, nil),
		Agents: e.cache, Policy: engine, Sink: e.view,
	})
	if err != nil {
		e.t.Fatalf("NewForwarder: %v", err)
	}
	e.a2a, e.turns = e.fwd, e.fwd
	e.cfg.MCP.Tools = config.ToolsForPhase(1)
}

// The Agents in the cache: echo-a (the usual caller), echo-b and one in
// another namespace.
var cachedAgents = []reconciler.Meta{
	{Namespace: ns, Name: "echo-a", UID: "uid-a", Description: "Echo A"},
	{Namespace: ns, Name: "echo-b", UID: "uid-b", Description: "Echo B"},
	{Namespace: "team-x", Name: "helper", UID: "uid-x", Description: ""},
}

// newEnv wires the real MCP layer, the real identity resolver (fakejwks and
// the fakecontroller, with Agents echo-a (labelled) and echo-b), the static
// Agent cache behind a recordingCache and the open policy engine, served by
// an httptest server. Spans are recorded through the OTel globals, so tests
// using it don't run in parallel.
func newEnv(t *testing.T, opts ...envOpt) *env {
	t.Helper()
	cfg, err := config.Parse([]byte("phase: 0\n"))
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	e := &env{t: t, cfg: cfg}
	for _, o := range opts {
		o(e)
	}
	e.spans = spanrecorder.New(t)
	e.spans.Install(t)

	e.fake = fakecontroller.New(t)
	e.uidA = e.fake.AddAgent(fakecontroller.Agent{Namespace: ns, Name: "echo-a", Labels: map[string]string{"team": "a"}})
	e.uidB = e.fake.AddAgent(fakecontroller.Agent{Namespace: ns, Name: "echo-b"})
	e.owner = ownerFor(t)
	e.issuer = fakejwks.New(t)
	e.resolver = e.liveResolver()
	e.cache = &recordingCache{next: reconciler.NewStaticCache(cachedAgents...)}
	if e.wantFwd {
		e.buildForwarder()
	}

	e.swap = &swapHandler{}
	e.server = e.newServer()
	e.swap.set(e.server)
	srv := httptest.NewServer(e.swap)
	t.Cleanup(srv.Close)
	e.url = srv.URL + mcp.Path
	return e
}

func ownerFor(t *testing.T) *identity.TokenFileOwner {
	t.Helper()
	path := t.TempDir() + "/token"
	if err := os.WriteFile(path, []byte(fakecontroller.DefaultOwnerToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	owner, err := identity.NewTokenFileOwner(path)
	if err != nil {
		t.Fatalf("NewTokenFileOwner: %v", err)
	}
	return owner
}

func (e *env) newResolver(dir identity.Directory) identity.Resolver {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	v, err := authn.NewActorJWTVerifier(ctx, e.issuer.URL, e.issuer.CAFile, fakejwks.DefaultAudience, 30*time.Second)
	if err != nil {
		e.t.Fatalf("NewActorJWTVerifier: %v", err)
	}
	res, err := identity.NewResolver(identity.ResolverConfig{Verifier: v, Directory: dir, CacheTTL: 60 * time.Second})
	if err != nil {
		e.t.Fatalf("NewResolver: %v", err)
	}
	return res
}

// newServer builds a fresh MCP server on the env's dependencies.
func (e *env) newServer() *mcp.Server {
	e.t.Helper()
	engine, err := policy.New(e.cfg.Policy.Mode, e.cache)
	if err != nil {
		e.t.Fatalf("policy.New: %v", err)
	}
	s, err := mcp.New(mcp.Deps{Config: e.cfg, Resolver: e.resolver, Cache: e.cache, Policy: engine, Turns: e.turns, A2A: e.a2a})
	if err != nil {
		e.t.Fatalf("mcp.New: %v", err)
	}
	return s
}

// liveResolver is a new real resolver (verifier, controller client,
// directory) against the env's fakejwks and fakecontroller.
func (e *env) liveResolver() identity.Resolver {
	e.t.Helper()
	client, err := kagent.New(kagent.Config{ControllerAddr: e.fake.Addr(), Owner: e.owner, IdentityTimeout: 5 * time.Second})
	if err != nil {
		e.t.Fatalf("kagent.New: %v", err)
	}
	e.t.Cleanup(func() { _ = client.Close() })
	return e.newResolver(identity.NewDirectory(client, e.owner, nil))
}

// deadResolver is a real resolver whose controller address refuses
// connections, so Resolve fails with unavailable.
func (e *env) deadResolver() identity.Resolver {
	e.t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		e.t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	client, err := kagent.New(kagent.Config{ControllerAddr: addr, Owner: e.owner, IdentityTimeout: time.Second})
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = client.Close() })
	return e.newResolver(identity.NewDirectory(client, e.owner, nil))
}

// session adds a session of an Agent, mints its actor token and scripts the
// one ResolveAgentIdentity call its first request makes (the resolver caches
// the answer). Steps are a queue: a test's first calls must come in session
// order.
func (e *env) session(agent string) (id, token string) {
	e.t.Helper()
	id, token = e.unscriptedSession(agent)
	e.scriptResolve(id, token)
	return id, token
}

// unscriptedSession adds a session and mints its token, scripting nothing.
func (e *env) unscriptedSession(agent string) (id, token string) {
	e.t.Helper()
	s := e.fake.AddSession(ns, agent, "test", "")
	token, _ = e.issuer.MintSession(e.t, ns, s.GetId())
	return s.GetId(), token
}

// scriptResolve scripts one ResolveAgentIdentity answer for a session.
func (e *env) scriptResolve(id, token string) {
	e.fake.OnResolveAgentIdentity(fakecontroller.ResolveStep{Token: token, Response: e.fake.IdentityResponse(id)})
}

// headerTransport adds fixed headers to every request.
type headerTransport struct {
	headers http.Header
	next    http.RoundTripper
}

func (h *headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, vs := range h.headers {
		r.Header[k] = vs
	}
	return h.next.RoundTrip(r)
}

// connect opens a go-sdk MCP client session with these extra headers (for
// example Authorization).
func (e *env) connect(headers http.Header) (*mcpsdk.ClientSession, error) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "contract-test", Version: "v0"}, nil)
	transport := &mcpsdk.StreamableClientTransport{
		Endpoint:             e.url,
		HTTPClient:           &http.Client{Transport: &headerTransport{headers: headers, next: http.DefaultTransport}},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}
	cs, err := client.Connect(ctx, transport, nil)
	if err == nil {
		e.t.Cleanup(func() { _ = cs.Close() })
	}
	return cs, err
}

func (e *env) mustConnect(token string) *mcpsdk.ClientSession {
	e.t.Helper()
	cs, err := e.connect(bearer(token))
	if err != nil {
		e.t.Fatalf("connect: %v", err)
	}
	return cs
}

func bearer(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

// call runs one tools/call and fails the test on a protocol error.
func call(t *testing.T, cs *mcpsdk.ClientSession, name string, args map[string]any) *mcpsdk.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool %s: %v", name, err)
	}
	return res
}

// resultJSON returns a successful result's text content, after checking it
// equals structuredContent.
func resultJSON(t *testing.T, res *mcpsdk.CallToolResult) []byte {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected isError result: %s", textOf(t, res))
	}
	text := textOf(t, res)
	sc, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structuredContent: %v", err)
	}
	if !jsonEqual(t, []byte(text), sc) {
		t.Fatalf("text content %s != structuredContent %s", text, sc)
	}
	return []byte(text)
}

// toolError returns an isError result's error object.
func toolError(t *testing.T, res *mcpsdk.CallToolResult) mcp.Error {
	t.Helper()
	if !res.IsError {
		t.Fatalf("want isError, got %s", textOf(t, res))
	}
	var e mcp.Error
	if err := json.Unmarshal([]byte(textOf(t, res)), &e); err != nil {
		t.Fatalf("error object: %v (%s)", err, textOf(t, res))
	}
	return e
}

func textOf(t *testing.T, res *mcpsdk.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("want one content block, got %d", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcpsdk.TextContent)
	if !ok {
		t.Fatalf("content is %T, want text", res.Content[0])
	}
	return tc.Text
}

func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("json %s: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("json %s: %v", b, err)
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return bytes.Equal(xa, ya)
}

// rawPost sends one JSON-RPC body to /mcp the way a streamable HTTP client
// does.
func (e *env) rawPost(body string, headers http.Header) *http.Response {
	e.t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.url, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, vs := range headers {
		req.Header[k] = vs
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("POST: %v", err)
	}
	e.t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// rpcResult reads a JSON-RPC response from a JSON or SSE body.
func rpcResult(t *testing.T, resp *http.Response) json.RawMessage {
	t.Helper()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		sc := bufio.NewScanner(bytes.NewReader(data))
		for sc.Scan() {
			if line, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				data = []byte(line)
				break
			}
		}
	}
	var msg struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatalf("JSON-RPC response %q: %v", data, err)
	}
	if msg.Error != nil {
		t.Fatalf("JSON-RPC error: %s", msg.Error)
	}
	return msg.Result
}

// httpError reads an error object from a non-200 response.
func httpError(t *testing.T, resp *http.Response) mcp.Error {
	t.Helper()
	var e mcp.Error
	if err := json.NewDecoder(resp.Body).Decode(&e); err != nil {
		t.Fatalf("error body: %v", err)
	}
	return e
}
