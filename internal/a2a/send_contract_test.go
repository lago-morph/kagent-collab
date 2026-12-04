//go:build contract

// contract: a2a/send (ai/architecture/a2a.md "Integration tests"): the
// a2a_send step order through Forwarder.Send, against the fakecontroller
// with the real kagent client, the real owner lookup shim, a static Agent
// cache and the real (open) policy engine. Also the loop-guard refusal in
// the live view and a caller session the proxy has never seen.
package a2a_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	a2ago "github.com/a2aproject/a2a-go/v2/a2a"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/policy"
	"kagent-collab/proxy/internal/reconciler"
	"kagent-collab/proxy/internal/telemetry"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

// orderLog records, in order, the controller calls the forwarder makes and
// the provenance records it reports, and checks at each SendMessage that
// the target session's provenance record already exists.
type orderLog struct {
	mu     sync.Mutex
	events []string
}

func (o *orderLog) add(ev string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, ev)
}

func (o *orderLog) all() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.events...)
}

// orderCtrl wraps the kagent client and logs CreateSession and SendMessage,
// with whether the target's provenance record existed when SendMessage was
// made.
type orderCtrl struct {
	a2a.Controller
	log *orderLog
	fwd func() *a2a.Forwarder
}

func (c *orderCtrl) CreateSession(ctx context.Context, req kagent.CreateSessionRequest) (*apiv1.Session, error) {
	s, err := c.Controller.CreateSession(ctx, req)
	c.log.add("CreateSession")
	return s, err
}

func (c *orderCtrl) SendMessage(ctx context.Context, namespace, agent string, msg *a2ago.Message) (*a2ago.Task, error) {
	if _, ok := c.fwd().Records().Session(msg.ContextID); ok {
		c.log.add("SendMessage(provenance known)")
	} else {
		c.log.add("SendMessage(no provenance)")
	}
	return c.Controller.SendMessage(ctx, namespace, agent, msg)
}

// orderSink is a recordingSink that also logs each new session record.
type orderSink struct {
	recordingSink
	log  *orderLog
	mu   sync.Mutex
	seen map[string]bool
}

func (s *orderSink) Session(v liveview.Session) {
	s.recordingSink.Session(v)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	if v.State == liveview.StateStarting && !s.seen[v.ID] {
		s.seen[v.ID] = true
		s.log.add("provenance(" + v.CreatedBy + ")")
	}
}

// teeSink sends every call to a recording sink and to a real View, so a test
// can read the live view's snapshot too.
type teeSink struct {
	*orderSink
	view *liveview.View
}

func (s teeSink) Session(v liveview.Session) { s.orderSink.Session(v); s.view.Session(v) }
func (s teeSink) Edge(v liveview.Edge)       { s.orderSink.Edge(v); s.view.Edge(v) }
func (s teeSink) Message(v liveview.Message) { s.orderSink.Message(v); s.view.Message(v) }
func (s teeSink) Turn(v liveview.Turn)       { s.orderSink.Turn(v); s.view.Turn(v) }
func (s teeSink) Warning(v liveview.Warning) { s.orderSink.Warning(v); s.view.Warning(v) }

// denyAll is a policy.Decider that denies every request (enforce mode,
// phase 4, stands in for an unlisted caller).
type denyAll struct{ calls int }

func (d *denyAll) Decide(_ context.Context, _ policy.Request) (policy.Decision, error) {
	d.calls++
	return policy.Decision{Allowed: false, Mode: config.ModeEnforce, RuleIndex: -1, Reason: "no rule"}, nil
}

type senv struct {
	t      *testing.T
	fake   *fakecontroller.Controller
	fwd    *a2a.Forwarder
	log    *orderLog
	sink   *orderSink
	view   *liveview.View
	spans  *spanrecorder.Recorder
	cfg    config.Config
	caller identity.Principal
}

type senvOpt struct {
	mod    func(*config.Config)
	policy a2a.Decider
}

func newSendEnv(t *testing.T, o senvOpt) *senv {
	t.Helper()
	cfg, err := config.Parse([]byte("phase: 1\n"))
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	cfg.A2A.Watch.PollInterval = 50 * time.Millisecond
	if o.mod != nil {
		o.mod(&cfg)
	}
	e := &senv{t: t, cfg: cfg, log: &orderLog{}, view: liveview.New(liveview.Options{})}
	e.sink = &orderSink{log: e.log}
	e.spans = spanrecorder.New(t)
	e.spans.Install(t)
	prevLog := slog.Default()
	slog.SetDefault(telemetry.NewLogger(e.spans.LoggerProvider, io.Discard))
	t.Cleanup(func() { slog.SetDefault(prevLog) })

	e.fake = fakecontroller.New(t)
	uidA := e.fake.AddAgent(fakecontroller.Agent{Namespace: ns, Name: "echo-a"})
	e.fake.AddAgent(fakecontroller.Agent{Namespace: ns, Name: "echo-b"})
	path := t.TempDir() + "/token"
	if err := os.WriteFile(path, []byte(fakecontroller.DefaultOwnerToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	owner, err := identity.NewTokenFileOwner(path)
	if err != nil {
		t.Fatalf("NewTokenFileOwner: %v", err)
	}
	client, err := kagent.New(kagent.Config{ControllerAddr: e.fake.Addr(), Owner: owner, IdentityTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("kagent.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	cache := reconciler.NewStaticCache(
		reconciler.Meta{Namespace: ns, Name: "echo-a", UID: uidA},
		reconciler.Meta{Namespace: ns, Name: "echo-b", UID: "uid-b"},
	)
	decider := o.policy
	if decider == nil {
		engine, err := policy.New(cfg.Policy.Mode, cache)
		if err != nil {
			t.Fatalf("policy.New: %v", err)
		}
		decider = engine
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	e.fwd, err = a2a.NewForwarder(ctx, a2a.Deps{
		Config:     cfg.A2A,
		Controller: &orderCtrl{Controller: client, log: e.log, fwd: func() *a2a.Forwarder { return e.fwd }},
		Sessions:   identity.NewDirectory(client, owner, nil),
		Agents:     cache,
		Policy:     decider,
		Sink:       teeSink{orderSink: e.sink, view: e.view},
	})
	if err != nil {
		t.Fatalf("NewForwarder: %v", err)
	}

	// The caller: a session of echo-a the proxy has not seen (as from a
	// kagent UI chat), unless a test records it first.
	s := e.fake.AddSession(ns, "echo-a", "chat", e.fake.OwnerPrincipalID())
	e.caller = identity.Principal{SessionID: s.GetId(), Agent: identity.Agent{AgentRef: identity.AgentRef{Namespace: ns, Name: "echo-a"}, UID: uidA}}
	return e
}

// send calls Forwarder.Send inside a stand-in mcp.tool/a2a_send span.
func (e *senv) send(req a2a.SendRequest) (a2a.SendResult, error) {
	e.t.Helper()
	ctx, span := telemetry.StartSpan(context.Background(), "mcp.tool/a2a_send", nil, trace.WithSpanKind(trace.SpanKindServer))
	defer span.End()
	return e.fwd.Send(ctx, e.caller, req)
}

func (e *senv) mustSend(req a2a.SendRequest) a2a.SendResult {
	e.t.Helper()
	res, err := e.send(req)
	if err != nil {
		e.t.Fatalf("Send(%+v): %v", req, err)
	}
	return res
}

// wantSendErr checks err is a SendError or QuotaError with this code.
func wantSendErr(t *testing.T, err error, code string) {
	t.Helper()
	var ce interface{ Code() string }
	if err == nil || !errors.As(err, &ce) || ce.Code() != code {
		t.Fatalf("err = %v, want code %s", err, code)
	}
}

// waitFor polls cond in real time for up to 10 s.
func (e *senv) waitFor(what string, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatalf("timed out waiting for %s; log %v", what, e.log.all())
}

// waitSends waits until the fake has had n SendMessage calls (deliveries
// run on their own goroutine).
func (e *senv) waitSends(n int) {
	e.t.Helper()
	e.waitFor("SendMessage calls", func() bool { return len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)) >= n })
}

// longTurn is an accepted send whose task keeps working past the test.
func longTurn() fakecontroller.SendStep {
	return fakecontroller.Accept(fakecontroller.Completes(time.Hour, fakecontroller.TextReply("later")))
}

// contract: a2a/send, new session, happy path. CreateSession, then
// provenance, then SendMessage (the record exists when SendMessage
// arrives); created true and a session_id; request_id = message_id; the
// callee name form; returnImmediately; the body exactly as written after the
// envelope line; the span attributes; a2a.enqueue a child of the tool span.
func TestSendNewSession(t *testing.T) {
	e := newSendEnv(t, senvOpt{})
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnSendMessage(longTurn())
	body := "[collab] not an envelope\n  {\"relay\": 3}  \n"
	res := e.mustSend(a2a.SendRequest{Agent: "kagent/echo-b", Message: body})

	if !res.Created || res.SessionID == "" || res.Queued || res.QueuePosition != 0 || res.MessageID == "" {
		t.Fatalf("result %+v, want created, a session_id, not queued", res)
	}
	e.waitFor("SendMessage", func() bool { return len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)) == 1 })
	got := e.log.all()
	want := []string{"CreateSession", "provenance(a2a_send)", "SendMessage(provenance known)"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order %v, want %v", got, want)
	}

	creq := e.fake.RequestsFor(fakecontroller.MethodCreateSession)[0].Body.(*apiv1.CreateSessionRequest)
	wantName := "collab: echo-a → echo-b " + res.MessageID[:8]
	if creq.GetRequestId() != res.MessageID || creq.GetName() != wantName ||
		creq.GetAgent().GetNamespace() != ns || creq.GetAgent().GetName() != "echo-b" {
		t.Fatalf("CreateSession %v, want request_id %s name %q", creq, res.MessageID, wantName)
	}
	msg, conf := sentMessage(t, e.fake.RequestsFor(fakecontroller.MethodSendMessage)[0])
	if conf["returnImmediately"] != true || msg.ID != res.MessageID || msg.ContextID != res.SessionID || len(msg.Parts) != 1 {
		t.Fatalf("sent %+v conf %v", msg, conf)
	}
	text := msg.Parts[0].Text()
	envelope := "[collab] from agent=kagent/echo-a session=" + e.caller.SessionID + " kind=send message=" + res.MessageID
	if text != envelope+"\n\n"+body {
		t.Fatalf("sent text %q, want the envelope line, a blank line and the body unchanged", text)
	}

	callee, ok := e.fwd.Records().Session(res.SessionID)
	if !ok || callee.Role != a2a.RoleCallee || callee.Parent != e.caller.SessionID || callee.Root != e.caller.SessionID ||
		callee.Depth != 1 || !callee.CreatedByProxy || callee.Name != wantName || callee.View.CreatedBy != liveview.CreatedByA2ASend {
		t.Fatalf("callee record %+v", callee)
	}
	if rr, _ := e.fwd.Records().Root(e.caller.SessionID); rr.SessionsCreated != 1 {
		t.Fatalf("root %+v, want 1 session created", rr)
	}

	tool := e.spans.Span(t, "mcp.tool/a2a_send")
	spanrecorder.AssertAttr(t, tool, a2a.AttrMessageID, res.MessageID)
	spanrecorder.AssertAttr(t, tool, a2a.AttrTargetAgent, "kagent/echo-b")
	spanrecorder.AssertAttr(t, tool, a2a.AttrTargetSessionID, res.SessionID)
	spanrecorder.AssertAttr(t, tool, policy.AttrDecision, "allow")
	spanrecorder.AssertAttr(t, tool, policy.AttrMode, "open")
	spanrecorder.AssertParent(t, e.spans.Span(t, a2a.SpanEnqueue), tool)
}

// contract: a2a/send, existing session of that Agent: enqueue, no
// CreateSession; created false; queued behind a running turn.
func TestSendExistingSession(t *testing.T) {
	e := newSendEnv(t, senvOpt{})
	target := e.fake.AddSession(ns, "echo-b", "earlier", e.fake.OwnerPrincipalID()).GetId()
	e.fake.OnListSessions(fakecontroller.Step{})
	e.fake.OnSendMessage(longTurn())
	res := e.mustSend(a2a.SendRequest{Agent: "kagent/echo-b", SessionID: target, Message: "first"})
	if res.Created || res.SessionID != target || res.Queued {
		t.Fatalf("result %+v, want the same session, not created, not queued", res)
	}
	e.waitFor("the first turn", func() bool { _, ok := e.fwd.RunningTurn(target); return ok })

	// The second send waits behind the running turn (the lookup is cached).
	res2 := e.mustSend(a2a.SendRequest{Agent: "echo-b", SessionID: target, Message: "second"})
	if !res2.Queued || res2.QueuePosition != 1 || res2.SessionID != target {
		t.Fatalf("second result %+v, want queued at 1", res2)
	}
	if n := len(e.fake.RequestsFor(fakecontroller.MethodCreateSession)); n != 0 {
		t.Fatalf("%d CreateSession calls, want none", n)
	}
	if _, ok := e.fwd.Records().Session(target); !ok {
		t.Fatal("the target session has no provenance record")
	}
}

// contract: a2a/send, session_id of another Agent, and an unknown
// session_id: both not_found, and nothing sent.
func TestSendSessionNotFound(t *testing.T) {
	e := newSendEnv(t, senvOpt{})
	e.fake.OnListSessions(fakecontroller.Step{}, fakecontroller.Step{})
	for _, sid := range []string{e.caller.SessionID, "00000000-0000-4000-8000-000000000000"} {
		_, err := e.send(a2a.SendRequest{Agent: "kagent/echo-b", SessionID: sid, Message: "hi"})
		wantSendErr(t, err, "not_found")
	}
	if n := len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)); n != 0 {
		t.Fatalf("%d SendMessage calls, want none", n)
	}
}

// contract: a2a/send arguments. A bare name resolves to the caller's
// namespace. Bad names, a bad UUID and an empty message are
// invalid_argument; 64 KiB + 1 is too_large with details.limit message; an
// unknown Agent is not_found. None reaches the controller.
func TestSendArguments(t *testing.T) {
	e := newSendEnv(t, senvOpt{})
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnSendMessage(longTurn())
	res := e.mustSend(a2a.SendRequest{Agent: "echo-b", Message: "bare"})
	e.waitSends(1)
	creq := e.fake.RequestsFor(fakecontroller.MethodCreateSession)[0].Body.(*apiv1.CreateSessionRequest)
	if creq.GetAgent().GetNamespace() != ns || creq.GetAgent().GetName() != "echo-b" || !res.Created {
		t.Fatalf("bare name created %v", creq.GetAgent())
	}

	for _, req := range []a2a.SendRequest{
		{Agent: "", Message: "x"},
		{Agent: "a/b/c", Message: "x"},
		{Agent: "kagent/Echo-B", Message: "x"},
		{Agent: "/echo-b", Message: "x"},
		{Agent: "kagent/echo-b", SessionID: "not-a-uuid", Message: "x"},
		{Agent: "kagent/echo-b", SessionID: "6F1C2A9E-1234-4ABC-8DEF-0123456789AB", Message: "x"},
		{Agent: "kagent/echo-b", Message: ""},
	} {
		_, err := e.send(req)
		wantSendErr(t, err, "invalid_argument")
	}
	_, err := e.send(a2a.SendRequest{Agent: "kagent/echo-b", Message: strings.Repeat("x", a2a.MaxSendMessageBytes+1)})
	wantSendErr(t, err, "too_large")
	var se *a2a.SendError
	if !errors.As(err, &se) || se.Details()["limit"] != "message" || se.Retryable() {
		t.Fatalf("too_large error %+v", err)
	}
	_, err = e.send(a2a.SendRequest{Agent: "kagent/nobody", Message: "x"})
	wantSendErr(t, err, "not_found")
	for m, want := range map[string]int{
		fakecontroller.MethodCreateSession: 1, fakecontroller.MethodSendMessage: 1, fakecontroller.MethodListSessions: 0,
	} {
		if n := len(e.fake.RequestsFor(m)); n != want {
			t.Fatalf("%d %s calls, want only the bare-name send's %d", n, m, want)
		}
	}
}

// contract: a2a/send, CreateSession slower than a2a.createTimeout: the tool
// returns unavailable, nothing is enqueued, and the fan-out count is
// released.
func TestSendCreateTimeout(t *testing.T) {
	e := newSendEnv(t, senvOpt{mod: func(c *config.Config) { c.A2A.CreateTimeout = 200 * time.Millisecond }})
	e.fake.OnCreateSession(fakecontroller.Step{Delay: 5 * time.Second})
	start := time.Now()
	_, err := e.send(a2a.SendRequest{Agent: "kagent/echo-b", Message: "slow"})
	wantSendErr(t, err, "unavailable")
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("Send took %s, want about a2a.createTimeout", took)
	}
	var se *a2a.SendError
	if !errors.As(err, &se) || !se.Retryable() {
		t.Fatalf("unavailable not retryable: %+v", err)
	}
	if n := len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)); n != 0 {
		t.Fatalf("%d SendMessage calls, want none", n)
	}
	if rr, _ := e.fwd.Records().Root(e.caller.SessionID); rr.SessionsCreated != 0 {
		t.Fatalf("root %+v, want the fan-out released", rr)
	}
	for _, ed := range sinkOf[liveview.Edge](&e.sink.recordingSink, "edge") {
		t.Fatalf("an edge was reported: %+v", ed)
	}
}

// contract: a2a/send policy. Open mode (phase 1) allows with and without
// session_id. A denying engine (enforce, phase 4) gives permission_denied
// for both, before any create or send.
func TestSendPolicy(t *testing.T) {
	t.Run("open", func(t *testing.T) {
		e := newSendEnv(t, senvOpt{})
		target := e.fake.AddSession(ns, "echo-b", "earlier", e.fake.OwnerPrincipalID()).GetId()
		e.fake.OnCreateSession(fakecontroller.Step{})
		e.fake.OnListSessions(fakecontroller.Step{})
		e.fake.OnSendMessage(longTurn(), longTurn())
		e.mustSend(a2a.SendRequest{Agent: "kagent/echo-b", Message: "new"})
		e.mustSend(a2a.SendRequest{Agent: "kagent/echo-b", SessionID: target, Message: "existing"})
		e.waitSends(2)
		decisions := e.spans.LogEvents(policy.EventDecision)
		if len(decisions) != 2 {
			t.Fatalf("%d policy decisions, want 2", len(decisions))
		}
		for _, d := range decisions {
			spanrecorder.AssertLogAttr(t, d, "verb", "send")
			spanrecorder.AssertLogAttr(t, d, "allowed", true)
		}
	})
	t.Run("deny", func(t *testing.T) {
		deny := &denyAll{}
		e := newSendEnv(t, senvOpt{policy: deny})
		target := e.fake.AddSession(ns, "echo-b", "earlier", e.fake.OwnerPrincipalID()).GetId()
		e.fake.OnListSessions(fakecontroller.Step{})
		for _, sid := range []string{"", target} {
			_, err := e.send(a2a.SendRequest{Agent: "kagent/echo-b", SessionID: sid, Message: "no"})
			wantSendErr(t, err, "permission_denied")
			var se *a2a.SendError
			if !errors.As(err, &se) || se.Details()["verb"] != "send" || se.Details()["name"] != "echo-b" {
				t.Fatalf("details %+v", err)
			}
		}
		if deny.calls != 2 {
			t.Fatalf("policy asked %d times, want 2", deny.calls)
		}
		for _, m := range []string{fakecontroller.MethodCreateSession, fakecontroller.MethodSendMessage} {
			if n := len(e.fake.RequestsFor(m)); n != 0 {
				t.Fatalf("%d %s calls after a denial", n, m)
			}
		}
	})
}

// contract: a2a/send loop guard, as the live view shows it. A send past
// a2a.loopGuard.maxDepth is quota_exceeded {limit max_depth, value, root_id}
// and one refused edge with the limit reaches the snapshot; nothing is
// created or sent. A create past maxFanoutPerRoot is refused the same way.
func TestSendLoopGuardLiveView(t *testing.T) {
	t.Run("max_depth", func(t *testing.T) {
		e := newSendEnv(t, senvOpt{mod: func(c *config.Config) { c.A2A.LoopGuard.MaxDepth = 4 }})
		root := "11111111-1111-4111-8111-111111111111"
		// The caller's running turn was started by a hop-4 message.
		e.fwd.Records().StartTurn(e.caller.SessionID, a2a.Turn{MessageID: "m4", Root: root, Hop: 4})
		_, err := e.send(a2a.SendRequest{Agent: "kagent/echo-b", Message: `{"relay": 1}`})
		wantSendErr(t, err, "quota_exceeded")
		var qe *a2a.QuotaError
		if !errors.As(err, &qe) {
			t.Fatalf("err %T", err)
		}
		d := qe.Details()
		if d["limit"] != "max_depth" || d["value"] != 5 || d["root_id"] != root {
			t.Fatalf("details %v", d)
		}
		snap := e.view.Snapshot()
		if len(snap.Edges) != 1 {
			t.Fatalf("snapshot edges %+v, want one refused edge", snap.Edges)
		}
		ed := snap.Edges[0]
		want := liveview.LoopGuard{Limit: "max_depth", Value: 5, Max: 4, RootID: root}
		if ed.Status != liveview.StatusRefused || ed.LoopGuard == nil || *ed.LoopGuard != want || ed.Kind != "send" ||
			ed.From.Session != e.caller.SessionID || ed.To.Agent != "kagent/echo-b" || ed.To.Session != "" ||
			ed.Preview != `{"relay": 1}` || ed.TraceID == "" {
			t.Fatalf("refused edge %+v (loopGuard %+v)", ed, ed.LoopGuard)
		}
		if len(e.fake.Requests()) != 0 {
			t.Fatalf("controller calls %d, want none", len(e.fake.Requests()))
		}
		spanrecorder.AssertAttr(t, e.spans.Span(t, "mcp.tool/a2a_send"), a2a.AttrMessageID, ed.ID)
	})
	t.Run("max_fanout_per_root", func(t *testing.T) {
		e := newSendEnv(t, senvOpt{mod: func(c *config.Config) { c.A2A.LoopGuard.MaxFanoutPerRoot = 1 }})
		e.fake.OnCreateSession(fakecontroller.Step{})
		e.fake.OnSendMessage(longTurn())
		e.mustSend(a2a.SendRequest{Agent: "kagent/echo-b", Message: "one"})
		e.waitSends(1)
		_, err := e.send(a2a.SendRequest{Agent: "kagent/echo-b", Message: "two"})
		wantSendErr(t, err, "quota_exceeded")
		var refused []liveview.Edge
		for _, ed := range e.view.Snapshot().Edges {
			if ed.Status == liveview.StatusRefused {
				refused = append(refused, ed)
			}
		}
		want := liveview.LoopGuard{Limit: "max_fanout_per_root", Value: 2, Max: 1, RootID: e.caller.SessionID}
		if len(refused) != 1 || *refused[0].LoopGuard != want || refused[0].Preview != "two" {
			t.Fatalf("refused edges %+v", refused)
		}
		if n := len(e.fake.RequestsFor(fakecontroller.MethodCreateSession)); n != 1 {
			t.Fatalf("%d CreateSession calls, want 1", n)
		}
	})
}

// contract: a2a/send from a caller session the proxy has never seen (a
// kagent UI chat). Its own provenance record, a root at depth 0, is written
// before its message is enqueued, so the callee's automatic reply lands on a
// session the live view knows.
func TestSendUnknownCallerRoot(t *testing.T) {
	e := newSendEnv(t, senvOpt{})
	if _, ok := e.fwd.Records().Session(e.caller.SessionID); ok {
		t.Fatal("the caller is known before its first send")
	}
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnSendMessage(
		fakecontroller.Accept(fakecontroller.Completes(100*time.Millisecond, fakecontroller.TextReply("pong"))),
		longTurn(), // the automatic reply into the caller
	)
	res := e.mustSend(a2a.SendRequest{Agent: "kagent/echo-b", Message: "ping"})

	rec, ok := e.fwd.Records().Session(e.caller.SessionID)
	if !ok || rec.Root != e.caller.SessionID || rec.Depth != 0 || rec.Parent != "" || rec.CreatedByProxy || rec.Agent != "kagent/echo-a" {
		t.Fatalf("caller record %+v", rec)
	}
	callee, _ := e.fwd.Records().Session(res.SessionID)
	if callee.Parent != e.caller.SessionID || callee.Root != e.caller.SessionID || callee.Depth != 1 {
		t.Fatalf("callee record %+v", callee)
	}

	// The reply is delivered into the caller, whose live-view session is
	// known and working.
	e.waitFor("the reply delivered to the caller, which is working", func() bool {
		snap := e.view.Snapshot()
		delivered, working := false, false
		for _, ed := range snap.Edges {
			if ed.Kind == liveview.KindReply && ed.To.Session == e.caller.SessionID && ed.Status == liveview.StatusDelivered {
				delivered = ed.InReplyTo == res.MessageID
			}
		}
		for _, s := range snap.Sessions {
			if s.ID == e.caller.SessionID {
				working = s.State == liveview.StateWorking && s.RootID == e.caller.SessionID && s.Depth == 0
			}
		}
		return delivered && working
	})
}
