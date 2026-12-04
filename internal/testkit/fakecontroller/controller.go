// Package fakecontroller is an in-process stand-in for kagent-controller:8083,
// built for contract tests (ai/architecture/test-strategy.md, "Shared fakes and
// containers").
//
// One h2c listener serves, like the real controller:
//   - gRPC kagent.api.v1.SessionService: CreateSession, GetSession, ListSessions;
//   - gRPC kagent.api.v1.AgentIdentityService: ResolveAgentIdentity;
//   - A2A JSON-RPC at POST /agents/{namespace}/{name}: SendMessage, GetTask.
//
// The servers implement the gRPC interfaces of the copied kagent v1.0.1 API
// (internal/kagent/apiv1), and the A2A endpoint runs a2a-go v2.7.0's own
// JSON-RPC handler, as kagent's a2agateway does. Behaviour copied from the real
// controller (ai/spikes/README.md and kagent @ 558e3d7):
//   - owner auth is trusted-proxy only: exactly one Bearer JWT, signature
//     unchecked, sub required, exp checked if present. Anything else, including a
//     bare X-User-Id, is gRPC Unauthenticated or HTTP 401. There is no insecure
//     mode (owner decision 9). Unlike the real controller, the fake also refuses
//     a well-formed token for any principal other than the owner, because the
//     demo has exactly one user;
//   - ResolveAgentIdentity takes the session's own actor token, with kagent's
//     header rules (one Bearer, at most 131072 bytes), never the owner token;
//   - A2A requests without "A2A-Version: 1.0" get -32009 VERSION_NOT_SUPPORTED;
//   - a send to a session whose task is still running gets -32004 "resource
//     conflict" (UNSUPPORTED_OPERATION) at once;
//   - a session's contextId equals its ID;
//   - GetTask returns the task's current state, ending in a terminal state; a
//     completed task carries its answer in artifacts with an empty
//     status.message.
//
// The fake is strict: a call with no script step fails the test, and so does a
// script step that was never used, at cleanup. Every request is recorded with
// its authorization, x-user-id, traceparent and a2a-version headers and time.
package fakecontroller

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"kagent-collab/proxy/internal/kagent/apiv1"
)

// Full gRPC method names served by the fake.
const (
	MethodCreateSession        = apiv1.SessionService_CreateSession_FullMethodName
	MethodGetSession           = apiv1.SessionService_GetSession_FullMethodName
	MethodListSessions         = apiv1.SessionService_ListSessions_FullMethodName
	MethodResolveAgentIdentity = apiv1.AgentIdentityService_ResolveAgentIdentity_FullMethodName
)

// A2A JSON-RPC method names served by the fake (A2A 1.0).
const (
	MethodSendMessage = "SendMessage"
	MethodGetTask     = "GetTask"
)

// Request is one recorded request, gRPC or A2A.
type Request struct {
	Time time.Time
	// Method is a full gRPC method name, or an A2A JSON-RPC method name
	// (MethodSendMessage, MethodGetTask, ...). It is empty for an A2A request
	// whose body was not JSON-RPC.
	Method string
	// Path is the HTTP path: the gRPC method, or /agents/{ns}/{name}.
	Path string
	// Headers (gRPC metadata for gRPC), every value as sent.
	Authorization []string
	XUserID       []string
	Traceparent   []string
	A2AVersion    []string
	// Principal is the trusted-proxy principal ID the request authenticated as,
	// or "" if it did not (or for ResolveAgentIdentity, which uses actor tokens).
	Principal string
	// Body is the decoded request: a *apiv1.XxxRequest for gRPC, the raw
	// JSON-RPC params (json.RawMessage) for A2A.
	Body any
}

// Option configures a Controller.
type Option func(*Controller)

// WithOwnerToken sets the trusted-proxy token whose principal is the owner.
// Default DefaultOwnerToken.
func WithOwnerToken(token string) Option {
	return func(c *Controller) { c.ownerToken = token }
}

// WithClock sets the clock that drives scripted task states and token expiry.
// Default time.Now. Step delays always use real time.
func WithClock(now func() time.Time) Option {
	return func(c *Controller) { c.now = now }
}

// Controller is a running fake. Its methods are safe for concurrent use.
type Controller struct {
	t          testing.TB
	ownerToken string
	owner      string
	now        func() time.Time

	listener   net.Listener
	httpServer *http.Server
	grpcServer *grpc.Server

	mu       sync.Mutex
	requests []Request
	agents   map[string]*agent // "ns/name"
	sessions map[string]*session
	tasks    map[string]*task
	steps    map[string][]Step // method -> queue
	sends    []SendStep
	resolves []ResolveStep
}

// New starts a fake controller on 127.0.0.1 with a random port. It stops, and
// reports unused script steps, when the test ends.
func New(t testing.TB, opts ...Option) *Controller {
	t.Helper()
	c := &Controller{
		t:          t,
		ownerToken: DefaultOwnerToken,
		now:        time.Now,
		agents:     map[string]*agent{},
		sessions:   map[string]*session{},
		tasks:      map[string]*task{},
		steps:      map[string][]Step{},
	}
	for _, opt := range opts {
		opt(c)
	}
	owner, err := authenticateTrustedProxy(http.Header{"Authorization": {"Bearer " + c.ownerToken}}, c.now())
	if err != nil {
		t.Fatalf("fakecontroller: the owner token is not a valid trusted-proxy token: %v", err)
	}
	c.owner = owner

	c.grpcServer = grpc.NewServer(grpc.ChainUnaryInterceptor(c.recordAndGuard))
	apiv1.RegisterSessionServiceServer(c.grpcServer, &sessionServer{c: c})
	apiv1.RegisterAgentIdentityServiceServer(c.grpcServer, &identityServer{c: c})

	mux := http.NewServeMux()
	a2a := c.a2aHandler()
	mux.Handle("POST /agents/{namespace}/{name}", a2a)
	mux.Handle("POST /agents/{namespace}/{name}/{$}", a2a)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		c.record(Request{Path: r.URL.Path, Method: r.Method + " " + r.URL.Path}, r.Header)
		c.t.Errorf("fakecontroller: unscripted HTTP request %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	})

	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	c.httpServer = &http.Server{
		Protocols: protocols,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ProtoMajor == 2 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") {
				c.grpcServer.ServeHTTP(w, r)
				return
			}
			mux.ServeHTTP(w, r)
		}),
	}
	c.listener, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fakecontroller: listen: %v", err)
	}
	go func() { _ = c.httpServer.Serve(c.listener) }()
	t.Cleanup(c.close)
	return c
}

func (c *Controller) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = c.httpServer.Shutdown(ctx)
	c.grpcServer.Stop()
	c.mu.Lock()
	defer c.mu.Unlock()
	for method, queue := range c.steps {
		if len(queue) > 0 {
			c.t.Errorf("fakecontroller: %d scripted %s step(s) never used", len(queue), method)
		}
	}
	if len(c.sends) > 0 {
		c.t.Errorf("fakecontroller: %d scripted SendMessage step(s) never used", len(c.sends))
	}
	if len(c.resolves) > 0 {
		c.t.Errorf("fakecontroller: %d scripted ResolveAgentIdentity step(s) never used", len(c.resolves))
	}
}

// Addr is host:port of the listener, the value for kagent.controllerAddr.
func (c *Controller) Addr() string { return c.listener.Addr().String() }

// URL is the base URL for A2A JSON-RPC, http://host:port (no trailing slash).
func (c *Controller) URL() string { return "http://" + c.Addr() }

// AgentURL is the A2A endpoint of one Agent, URL()/agents/{ns}/{name}.
func (c *Controller) AgentURL(namespace, name string) string {
	return c.URL() + "/agents/" + namespace + "/" + name
}

// OwnerToken is the bearer the fake accepts as the owner.
func (c *Controller) OwnerToken() string { return c.ownerToken }

// OwnerPrincipalID is the creator kagent records for the owner token.
func (c *Controller) OwnerPrincipalID() string { return c.owner }

// Dial opens a plaintext (h2c) gRPC client connection to the fake, closed when
// the test ends.
func (c *Controller) Dial(t testing.TB, opts ...grpc.DialOption) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient(c.Addr(), append([]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}, opts...)...)
	if err != nil {
		t.Fatalf("fakecontroller: dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// Requests returns every request so far, in arrival order.
func (c *Controller) Requests() []Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Request(nil), c.requests...)
}

// RequestsFor returns the recorded requests for one method (a full gRPC method
// name or an A2A method name).
func (c *Controller) RequestsFor(method string) []Request {
	var out []Request
	for _, r := range c.Requests() {
		if r.Method == method {
			out = append(out, r)
		}
	}
	return out
}

// record appends a request built from HTTP-style headers and returns its index.
func (c *Controller) record(r Request, h http.Header) int {
	r.Time = time.Now()
	r.Authorization = h.Values("Authorization")
	r.XUserID = h.Values("X-User-Id")
	r.Traceparent = h.Values("Traceparent")
	r.A2AVersion = h.Values("A2A-Version")
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, r)
	return len(c.requests) - 1
}

func (c *Controller) setPrincipal(index int, principal string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests[index].Principal = principal
}

// Step scripts one gRPC call (CreateSession, GetSession or ListSessions) or a
// fault on one GetTask call. The zero Step answers normally.
type Step struct {
	// Delay is waited (in real time) before answering; a cancelled request
	// context ends the wait.
	Delay time.Duration
	// Err, if set, is returned instead of the normal answer: a gRPC status
	// error (status.Error(codes.Unavailable, ...)) for gRPC, an a2a-go error
	// for GetTask.
	Err error
	// HTTPStatus, for GetTask only, answers with this plain HTTP status
	// instead of JSON-RPC (for example 503 for an unavailable controller).
	HTTPStatus int
}

// OnCreateSession scripts the next CreateSession calls, one step each. A
// normal answer creates a session (state READY, contextId = ID, creator = the
// caller's principal) for an Agent added with AddAgent.
func (c *Controller) OnCreateSession(steps ...Step) { c.addSteps(MethodCreateSession, steps) }

// OnGetSession scripts the next GetSession calls. A normal answer reads the
// session store; an unknown ID is NotFound.
func (c *Controller) OnGetSession(steps ...Step) { c.addSteps(MethodGetSession, steps) }

// OnListSessions scripts the next ListSessions calls. A normal answer reads
// the session store: the caller's sessions (all of them with all_creators),
// filtered by agent, ordered by ID, paged (default 50, at most 100).
func (c *Controller) OnListSessions(steps ...Step) { c.addSteps(MethodListSessions, steps) }

// OnGetTask scripts faults on the next GetTask calls. GetTask on a task
// created by an accepted send needs no step; a queued step is used first.
func (c *Controller) OnGetTask(steps ...Step) { c.addSteps(MethodGetTask, steps) }

func (c *Controller) addSteps(method string, steps []Step) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.steps[method] = append(c.steps[method], steps...)
}

// nextStep pops the next step for method. ok is false if none is scripted.
func (c *Controller) nextStep(method string) (Step, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	queue := c.steps[method]
	if len(queue) == 0 {
		return Step{}, false
	}
	c.steps[method] = queue[1:]
	return queue[0], true
}

func wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

var errUnscripted = errors.New("fakecontroller: unscripted call")

func (c *Controller) unscripted(method string, detail string) error {
	c.t.Errorf("fakecontroller: unscripted %s call%s", method, detail)
	return fmt.Errorf("%w: %s", errUnscripted, method)
}
