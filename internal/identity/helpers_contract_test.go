//go:build contract

package identity_test

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"kagent-collab/proxy/internal/authn"
	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/fakejwks"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

const ns = "kagent"

// clock is a settable clock for the identity caches.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Now()} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// logBuffer captures every slog record as JSON, unredacted, so scans prove
// the code never logs a token in the first place.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureLogs(t *testing.T) *logBuffer {
	t.Helper()
	b := &logBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(b, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return b
}

// writeTokenFile writes an owner token file (with a trailing newline, as a
// Secret mount may have) and returns its path.
func writeTokenFile(t *testing.T, dir, token string) string {
	t.Helper()
	path := filepath.Join(dir, "token")
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	return path
}

type env struct {
	fake     *fakecontroller.Controller
	issuer   *fakejwks.Issuer
	owner    *identity.TokenFileOwner
	client   *kagent.Client
	dir      *identity.ControllerDirectory
	resolver *identity.CachingResolver
	clock    *clock
	spans    *spanrecorder.Recorder
	logs     *logBuffer
	uidA     string
}

type envConfig struct {
	ttl             time.Duration
	identityTimeout time.Duration
	fakeOpts        []fakecontroller.Option
}

type envOpt func(*envConfig)

func withTTL(d time.Duration) envOpt { return func(c *envConfig) { c.ttl = d } }
func withIdentityTimeout(d time.Duration) envOpt {
	return func(c *envConfig) { c.identityTimeout = d }
}
func withFake(o ...fakecontroller.Option) envOpt {
	return func(c *envConfig) { c.fakeOpts = append(c.fakeOpts, o...) }
}

// newEnv wires the real identity component (verifier, kagent client,
// directory, resolver, token-file owner) against fakejwks and the
// fakecontroller, with Agents echo-a (labelled) and echo-b. Spans are recorded
// through the OTel globals and logs captured, so tests using it don't run in
// parallel.
func newEnv(t *testing.T, opts ...envOpt) *env {
	t.Helper()
	cfg := envConfig{ttl: 60 * time.Second, identityTimeout: 5 * time.Second}
	for _, o := range opts {
		o(&cfg)
	}
	spans := spanrecorder.New(t)
	spans.Install(t)
	logs := captureLogs(t)

	fake := fakecontroller.New(t, cfg.fakeOpts...)
	uidA := fake.AddAgent(fakecontroller.Agent{Namespace: ns, Name: "echo-a", Labels: map[string]string{"team": "a"}})
	fake.AddAgent(fakecontroller.Agent{Namespace: ns, Name: "echo-b"})

	owner, err := identity.NewTokenFileOwner(writeTokenFile(t, t.TempDir(), fakecontroller.DefaultOwnerToken))
	if err != nil {
		t.Fatalf("NewTokenFileOwner: %v", err)
	}
	client, err := kagent.New(kagent.Config{ControllerAddr: fake.Addr(), Owner: owner, IdentityTimeout: cfg.identityTimeout})
	if err != nil {
		t.Fatalf("kagent.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	issuer := fakejwks.New(t)
	verifier := mustVerifier(t, context.Background(), issuer)
	clk := newClock()
	dir := identity.NewDirectory(client, owner, clk.Now)
	resolver, err := identity.NewResolver(identity.ResolverConfig{Verifier: verifier, Directory: dir, CacheTTL: cfg.ttl, Now: clk.Now})
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	return &env{fake: fake, issuer: issuer, owner: owner, client: client, dir: dir, resolver: resolver,
		clock: clk, spans: spans, logs: logs, uidA: uidA}
}

// session adds an owner session of echo-a and mints its actor token.
func (e *env) session(t *testing.T) (id, token string, actor fakejwks.Actor) {
	t.Helper()
	s := e.fake.AddSession(ns, "echo-a", "test", "")
	token, actor = e.issuer.MintSession(t, ns, s.GetId())
	return s.GetId(), token, actor
}

// mustVerifier builds a verifier for the fake issuer.
func mustVerifier(t *testing.T, ctx context.Context, issuer *fakejwks.Issuer) *authn.ActorJWTVerifier {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	v, err := authn.NewActorJWTVerifier(ctx, issuer.URL, issuer.CAFile, fakejwks.DefaultAudience, 30*time.Second)
	if err != nil {
		t.Fatalf("NewActorJWTVerifier: %v", err)
	}
	return v
}

// deadDirectory is a directory whose controller address refuses connections.
func deadDirectory(t *testing.T, e *env) *identity.ControllerDirectory {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	client, err := kagent.New(kagent.Config{ControllerAddr: addr, Owner: e.owner, IdentityTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return identity.NewDirectory(client, e.owner, nil)
}

func bearer(token string) []string { return []string{"Bearer " + token} }
