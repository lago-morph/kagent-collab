//go:build contract

package kagent_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/metadata"

	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

const ns = "kagent"

// staticOwner is a test OwnerAuth: a fixed trusted-proxy bearer.
type staticOwner struct{ token string }

func (o staticOwner) HTTP(req *http.Request) error {
	req.Header.Set("Authorization", "Bearer "+o.token)
	return nil
}

func (o staticOwner) GRPC(ctx context.Context) (context.Context, error) {
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+o.token), nil
}

// fakeClock drives the fake's task states.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// bodyTap keeps the raw body of every A2A response, for byte-level checks.
type bodyTap struct {
	mu     sync.Mutex
	bodies [][]byte
}

func (b *bodyTap) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	b.mu.Lock()
	b.bodies = append(b.bodies, raw)
	b.mu.Unlock()
	return resp, nil
}

func (b *bodyTap) last(t *testing.T) []byte {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.bodies) == 0 {
		t.Fatal("no A2A response captured")
	}
	return b.bodies[len(b.bodies)-1]
}

type env struct {
	fake   *fakecontroller.Controller
	client *kagent.Client
	clock  *fakeClock
	spans  *spanrecorder.Recorder
	tap    *bodyTap
}

type envOpt func(*kagent.Config)

func withOwnerToken(tok string) envOpt {
	return func(c *kagent.Config) { c.Owner = staticOwner{token: tok} }
}

func withIdentityTimeout(d time.Duration) envOpt {
	return func(c *kagent.Config) { c.IdentityTimeout = d }
}

// newEnv starts a fake controller with Agents echo-a and echo-b and a client
// for it, recording spans and A2A response bodies.
func newEnv(t *testing.T, opts ...envOpt) *env {
	t.Helper()
	clock := &fakeClock{now: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	fake := fakecontroller.New(t, fakecontroller.WithClock(clock.Now))
	fake.AddAgent(fakecontroller.Agent{Namespace: ns, Name: "echo-a", UID: "uid-echo-a", Labels: map[string]string{"team": "a"}})
	fake.AddAgent(fakecontroller.Agent{Namespace: ns, Name: "echo-b", UID: "uid-echo-b"})
	spans := spanrecorder.New(t)
	tap := &bodyTap{}
	cfg := kagent.Config{
		ControllerAddr:  fake.Addr(),
		Owner:           staticOwner{token: fake.OwnerToken()},
		IdentityTimeout: 5 * time.Second,
		TracerProvider:  spans.TracerProvider,
		HTTPTransport:   tap,
	}
	for _, o := range opts {
		o(&cfg)
	}
	client, err := kagent.New(cfg)
	if err != nil {
		t.Fatalf("kagent.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return &env{fake: fake, client: client, clock: clock, spans: spans, tap: tap}
}

// traced returns a context inside a fresh test span and that span's trace ID.
func (e *env) traced(t *testing.T) (context.Context, string) {
	t.Helper()
	ctx, span := e.spans.TracerProvider.Tracer("test").Start(context.Background(), "test.parent")
	t.Cleanup(func() { span.End() })
	return ctx, span.SpanContext().TraceID().String()
}

// assertTraceparent checks one recorded traceparent header in the trace.
func assertTraceparent(t *testing.T, r fakecontroller.Request, traceID string) {
	t.Helper()
	if len(r.Traceparent) != 1 || len(r.Traceparent[0]) != 55 || r.Traceparent[0][3:35] != traceID {
		t.Fatalf("%s traceparent = %q, want one header in trace %s", r.Method, r.Traceparent, traceID)
	}
}

func assertOwnerOnly(t *testing.T, e *env, r fakecontroller.Request) {
	t.Helper()
	if len(r.Authorization) != 1 || r.Authorization[0] != "Bearer "+e.fake.OwnerToken() {
		t.Fatalf("%s authorization = %q, want exactly the owner bearer", r.Method, r.Authorization)
	}
	if r.Principal != e.fake.OwnerPrincipalID() {
		t.Fatalf("%s principal = %q, want the owner %q", r.Method, r.Principal, e.fake.OwnerPrincipalID())
	}
	if len(r.XUserID) != 0 {
		t.Fatalf("%s sent x-user-id %q", r.Method, r.XUserID)
	}
}
