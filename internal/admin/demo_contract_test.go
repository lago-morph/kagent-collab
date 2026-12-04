//go:build contract

package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	a2ago "github.com/a2aproject/a2a-go/v2/a2a"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/admin"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/reconciler"
	"kagent-collab/proxy/internal/telemetry"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

// contract: admin/demo-actions, PR part. The real external entry and
// forwarder run against the fake controller; the demo controls call the
// entry in-process exactly as the proxy wires them (cmd/collab-proxy).

const prReviewer = "kagent/pr-reviewer"

type demoEnv struct {
	t     *testing.T
	cfg   config.Config
	view  *liveview.View
	fake  *fakecontroller.Controller
	spans *spanrecorder.Recorder
	url   string
}

// newDemoEnv starts the proxy's /ui with demo controls. withAgent false
// leaves pr-reviewer out of the Agent cache (the Agent is missing).
func newDemoEnv(t *testing.T, withAgent bool, mod func(*config.Config)) *demoEnv {
	t.Helper()
	cfg := config.Defaults()
	cfg.Phase = 1
	cfg.A2A.Watch.PollInterval = 50 * time.Millisecond
	if mod != nil {
		mod(&cfg)
	}
	e := &demoEnv{t: t, cfg: cfg, view: liveview.New(liveview.Options{})}
	e.spans = spanrecorder.New(t)
	e.spans.Install(t)
	prevLog := slog.Default()
	slog.SetDefault(telemetry.NewLogger(e.spans.LoggerProvider, io.Discard))
	t.Cleanup(func() { slog.SetDefault(prevLog) })

	e.fake = fakecontroller.New(t)
	e.fake.AddAgent(fakecontroller.Agent{Namespace: "kagent", Name: "pr-reviewer"})
	path := t.TempDir() + "/token"
	if err := os.WriteFile(path, []byte(e.fake.OwnerToken()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	owner, err := identity.NewTokenFileOwner(path)
	if err != nil {
		t.Fatal(err)
	}
	client, err := kagent.New(kagent.Config{ControllerAddr: e.fake.Addr(), Owner: owner, IdentityTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	var metas []reconciler.Meta
	if withAgent {
		metas = append(metas, reconciler.Meta{Namespace: "kagent", Name: "pr-reviewer", UID: "uid-pr"})
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	entry, err := a2a.New(ctx, a2a.Deps{
		Config: cfg.A2A, Controller: client, Sessions: identity.NewDirectory(client, owner, nil),
		Agents: reconciler.NewStaticCache(metas...), Sink: e.view,
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	admin.Register(mux, admin.Options{
		View: e.view, Cache: reconciler.NewStaticCache(metas...), Config: cfg, UI: testUI,
		Health:  admin.NewHealth(admin.HealthOptions{Epoch: e.view.Epoch(), GrafanaBaseURL: "http://localhost:3000/grafana"}),
		Queues:  entry.Forwarder(),
		Entry:   entry,
		Replies: entry.Forwarder(),
	})
	srv := httptest.NewServer(admin.Guard(actorIssuer, mux))
	t.Cleanup(srv.Close)
	e.url = srv.URL
	return e
}

// post sends a JSON body to a /ui/api path.
func (e *demoEnv) post(path, body string) (int, []byte) {
	e.t.Helper()
	resp, err := http.Post(e.url+path, "application/json", strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if ct := resp.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		e.t.Fatalf("POST %s: Content-Type %q", path, ct)
	}
	return resp.StatusCode, b
}

// click presses "New PR on repo <repo>" and wants 202.
func (e *demoEnv) click(repo string) admin.DemoPRResponse {
	e.t.Helper()
	code, body := e.post("/ui/api/demo/pr", `{"repo":"`+repo+`"}`)
	if code != http.StatusAccepted {
		e.t.Fatalf("demo/pr %s: %d %s", repo, code, body)
	}
	var r admin.DemoPRResponse
	if err := json.Unmarshal(body, &r); err != nil {
		e.t.Fatal(err)
	}
	if r.ActionID == "" || len(r.TraceID) != 32 || r.MessageID == "" || r.SessionID == "" || r.Repo != repo {
		e.t.Fatalf("demo/pr response = %+v", r)
	}
	return r
}

// clickErr presses a PR button and wants an error body with code and status.
func (e *demoEnv) clickErr(body, code string, status int) {
	e.t.Helper()
	got, b := e.post("/ui/api/demo/pr", body)
	if got != status || decodeError(e.t, b).Code != code {
		e.t.Fatalf("demo/pr %s: %d %s, want %d %s", body, got, b, status, code)
	}
}

func (e *demoEnv) snapshot() liveview.Snapshot {
	e.t.Helper()
	_, body := do(e.t, http.MethodGet, e.url+"/ui/api/snapshot", nil)
	var s liveview.Snapshot
	if err := json.Unmarshal(body, &s); err != nil {
		e.t.Fatalf("snapshot: %v", err)
	}
	return s
}

// waitReviews waits until the view holds n reviews.
func (e *demoEnv) waitReviews(n int) []liveview.Review {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if rv := e.view.Snapshot().Reviews; len(rv) >= n {
			return rv
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("want %d reviews, have %+v", n, e.view.Snapshot().Reviews)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// sentText is the one text part of a recorded SendMessage.
func sentText(t *testing.T, r fakecontroller.Request) (string, string) {
	t.Helper()
	var params struct {
		Message *a2ago.Message `json:"message"`
	}
	if err := json.Unmarshal(r.Body.(json.RawMessage), &params); err != nil {
		t.Fatal(err)
	}
	if len(params.Message.Parts) != 1 {
		t.Fatalf("sent %d parts", len(params.Message.Parts))
	}
	return params.Message.ContextID, params.Message.Parts[0].Text()
}

func cachedRepo(c liveview.DemoCaches, repo string) string {
	if p := c.Repos[repo]; p != nil {
		return *p
	}
	return ""
}

// First and second click on repo A: CreateSession once (named
// pr-A-<first 8 of the actionId>, request_id = the message_id), the session
// cached (event caches), then a send to the cached session; both messages
// go through the external entry (envelope agent=external) with the PR as one
// line of JSON. Each fake task completes, and its reply becomes a review with
// the right repo, PR, session, text and trace. Each click is a
// demo.action/pr root span, the parent of its a2a.enqueue, in recentTraces.
func TestDemoPRFirstAndCachedClick(t *testing.T) {
	e := newDemoEnv(t, true, nil)
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnListSessions(fakecontroller.Step{}) // the second click's session lookup
	e.fake.OnSendMessage(
		fakecontroller.Accept(fakecontroller.Completes(200*time.Millisecond, fakecontroller.TextReply("Reviewed PR #101 in repo A."))),
		fakecontroller.Accept(fakecontroller.Completes(200*time.Millisecond, fakecontroller.FragmentedReply("Reviewed PR ", "#102 in repo A."))),
	)

	first := e.click("A")
	if !first.Created || first.PR != 101 || first.Queued || first.Position != 0 {
		t.Fatalf("first click = %+v", first)
	}
	creates := e.fake.RequestsFor(fakecontroller.MethodCreateSession)
	creq := creates[0].Body.(*apiv1.CreateSessionRequest)
	if creq.GetName() != "pr-A-"+first.ActionID[:8] || creq.GetRequestId() != first.MessageID ||
		creq.GetAgent().GetNamespace() != "kagent" || creq.GetAgent().GetName() != "pr-reviewer" {
		t.Fatalf("CreateSession = %v", creq)
	}
	if got := cachedRepo(e.view.Snapshot().Caches, "A"); got != first.SessionID {
		t.Fatalf("cache A = %q, want %s", got, first.SessionID)
	}
	if got := cachedRepo(e.view.Snapshot().Caches, "B"); got != "" {
		t.Fatalf("cache B = %q, want none", got)
	}
	r1 := e.waitReviews(1)[0]

	second := e.click("A")
	if second.Created || second.PR != 102 || second.SessionID != first.SessionID || second.TraceID == first.TraceID {
		t.Fatalf("second click = %+v (first %+v)", second, first)
	}
	r2 := e.waitReviews(2)[1]

	if n := len(e.fake.RequestsFor(fakecontroller.MethodCreateSession)); n != 1 {
		t.Fatalf("%d CreateSession calls, want 1", n)
	}
	sends := e.fake.RequestsFor(fakecontroller.MethodSendMessage)
	if len(sends) != 2 {
		t.Fatalf("%d sends, want 2", len(sends))
	}
	for i, want := range []struct {
		click admin.DemoPRResponse
		body  string
	}{
		{first, `{"repo":"A","pr":101,"title":"Add retry to payment client","author":"dana"}`},
		{second, `{"repo":"A","pr":102,"title":"Fix retry jitter","author":"lee"}`},
	} {
		ctxID, text := sentText(t, sends[i])
		envelope := "[collab] from agent=external session=- kind=send message=" + want.click.MessageID
		if ctxID != first.SessionID || text != envelope+"\n\n"+want.body {
			t.Fatalf("send %d to %s = %q", i, ctxID, text)
		}
	}

	for i, c := range []struct {
		rv    liveview.Review
		click admin.DemoPRResponse
		text  string
	}{{r1, first, "Reviewed PR #101 in repo A."}, {r2, second, "Reviewed PR #102 in repo A."}} {
		rv := c.rv
		if rv.Repo != "A" || rv.PR != c.click.PR || rv.SessionID != first.SessionID || rv.Text != c.text ||
			rv.TraceID != c.click.TraceID || rv.ID == c.click.MessageID {
			t.Fatalf("review %d = %+v for click %+v", i, rv, c.click)
		}
		// The review's ID is the reply's message_id: its message answers the click.
		if m, ok := e.view.GetMessage(rv.ID); !ok || !strings.HasSuffix(m.Text, c.text) ||
			!strings.Contains(m.Text, "in_reply_to="+c.click.MessageID) {
			t.Fatalf("reply message %s = %+v", rv.ID, m)
		}
	}

	// Spans: two demo.action/pr roots (SERVER), each the parent of its enqueue.
	actions := e.spans.WaitNamed(t, admin.SpanDemoActionPrefix+admin.ActionPR, 2)
	enqueues := e.spans.WaitNamed(t, a2a.SpanEnqueue, 2) // the two sends; replies to the proxy are recorded, not enqueued
	for i, click := range []admin.DemoPRResponse{first, second} {
		s := actions[i]
		spanrecorder.AssertRoot(t, s)
		if s.SpanKind() != trace.SpanKindServer || s.SpanContext().TraceID().String() != click.TraceID {
			t.Fatalf("action span %d: kind %v trace %s", i, s.SpanKind(), s.SpanContext().TraceID())
		}
		spanrecorder.AssertAttr(t, s, admin.AttrDemoAction, "pr")
		spanrecorder.AssertAttr(t, s, admin.AttrDemoRepo, "A")
		spanrecorder.AssertAttr(t, s, a2a.AttrMessageID, click.MessageID)
		spanrecorder.AssertAttr(t, s, a2a.AttrTargetAgent, prReviewer)
		spanrecorder.AssertAttr(t, s, a2a.AttrTargetSessionID, first.SessionID)
		found := false
		for _, enq := range enqueues {
			if v, _ := spanrecorder.Attr(enq, a2a.AttrMessageID); v.AsString() == click.MessageID {
				spanrecorder.AssertParent(t, enq, s)
				found = true
			}
		}
		if !found {
			t.Fatalf("no a2a.enqueue for click %d", i)
		}
	}
	traces := map[string]liveview.RecentTrace{}
	for _, tr := range e.snapshot().RecentTraces {
		traces[tr.TraceID] = tr
	}
	for _, click := range []admin.DemoPRResponse{first, second} {
		if tr, ok := traces[click.TraceID]; !ok || tr.Root != "demo.action/pr" || tr.Error {
			t.Fatalf("recent trace of %s = %+v (%v)", click.TraceID, tr, ok)
		}
	}
	if len(e.spans.LogEvents(admin.EventDemoCacheChanged)) != 1 {
		t.Fatal("want one collab.demo.cache.changed (the first click)")
	}
}

// A click on a busy cached session is queued: the response says so, and the
// message goes out after the running turn ends (rapid clicks queue).
func TestDemoPRQueuesBehindBusySession(t *testing.T) {
	e := newDemoEnv(t, true, nil)
	e.fake.OnCreateSession(fakecontroller.Step{})
	e.fake.OnListSessions(fakecontroller.Step{})
	e.fake.OnSendMessage(
		fakecontroller.Accept(fakecontroller.Completes(500*time.Millisecond, fakecontroller.TextReply("one"))),
		fakecontroller.Accept(fakecontroller.Completes(200*time.Millisecond, fakecontroller.TextReply("two"))),
	)
	first := e.click("A")
	waitFor(t, func() bool { return len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)) == 1 })
	second := e.click("A")
	if !second.Queued || second.Position != 1 || second.SessionID != first.SessionID || second.PR != 102 {
		t.Fatalf("second click = %+v, want queued at 1", second)
	}
	rv := e.waitReviews(2)
	if rv[0].PR != 101 || rv[0].Text != "one" || rv[1].PR != 102 || rv[1].Text != "two" {
		t.Fatalf("reviews = %+v", rv)
	}
}

// Two first clicks on repo A at the same moment create one session: the
// second waits for the first's CreateSession, then sends to the cached
// session. The PRs are 101 and 102, one click each.
func TestDemoPRConcurrentFirstClicks(t *testing.T) {
	e := newDemoEnv(t, true, nil)
	e.fake.OnCreateSession(fakecontroller.Step{Delay: 300 * time.Millisecond}) // one step: a second CreateSession fails the test
	e.fake.OnListSessions(fakecontroller.Step{})
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(time.Hour, fakecontroller.TextReply("x"))))

	var wg sync.WaitGroup
	got := make([]admin.DemoPRResponse, 2)
	codes := make([]int, 2)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Post(e.url+"/ui/api/demo/pr", "application/json", strings.NewReader(`{"repo":"A"}`))
			if err != nil {
				return
			}
			defer resp.Body.Close()
			codes[i] = resp.StatusCode
			_ = json.NewDecoder(resp.Body).Decode(&got[i])
		}()
	}
	wg.Wait()
	if codes[0] != http.StatusAccepted || codes[1] != http.StatusAccepted {
		t.Fatalf("statuses = %v", codes)
	}
	sort.Slice(got, func(i, j int) bool { return got[i].PR < got[j].PR })
	if got[0].SessionID != got[1].SessionID || !got[0].Created || got[1].Created || got[0].PR != 101 || got[1].PR != 102 || !got[1].Queued {
		t.Fatalf("clicks = %+v", got)
	}
	if n := len(e.fake.RequestsFor(fakecontroller.MethodCreateSession)); n != 1 {
		t.Fatalf("%d CreateSession calls, want 1", n)
	}
	sessions := 0
	for _, s := range e.view.Snapshot().Sessions {
		if s.Agent == prReviewer {
			sessions++
		}
	}
	if sessions != 1 {
		t.Fatalf("%d pr-reviewer sessions in the view, want 1", sessions)
	}
	// The first message goes out; the second waits behind its turn.
	waitFor(t, func() bool { return len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)) == 1 })
}

// CreateSession slower than a2a.createTimeout (20 s): unavailable after about
// 20 s, nothing sent, nothing cached, the action's trace marked failed. The
// PR number is not used up.
func TestDemoPRCreateTimeout(t *testing.T) {
	e := newDemoEnv(t, true, nil)
	if e.cfg.A2A.CreateTimeout != 20*time.Second {
		t.Fatalf("a2a.createTimeout = %v, want 20s", e.cfg.A2A.CreateTimeout)
	}
	e.fake.OnCreateSession(fakecontroller.Step{Delay: 25 * time.Second}, fakecontroller.Step{})
	e.fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(time.Hour, fakecontroller.TextReply("x"))))

	start := time.Now()
	e.clickErr(`{"repo":"A"}`, admin.CodeUnavailable, http.StatusServiceUnavailable)
	if took := time.Since(start); took < 20*time.Second || took > 23*time.Second {
		t.Fatalf("answered after %v, want about 20s", took)
	}
	if n := len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)); n != 0 {
		t.Fatalf("%d sends, want 0", n)
	}
	snap := e.snapshot()
	if cachedRepo(snap.Caches, "A") != "" || len(snap.RecentTraces) != 1 || !snap.RecentTraces[0].Error {
		t.Fatalf("caches %+v, traces %+v", snap.Caches, snap.RecentTraces)
	}
	s := e.spans.WaitSpan(t, "demo.action/pr")
	spanrecorder.AssertAttr(t, s, admin.AttrErrorCode, "unavailable")

	// The next click creates the session and gets PR #101.
	if c := e.click("A"); !c.Created || c.PR != 101 {
		t.Fatalf("next click = %+v", c)
	}
	waitFor(t, func() bool { return len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)) == 1 })
}

// Forget sessions (pr): the repo cache is cleared and caches emitted;
// sessions stay in the view model; the next click creates a new session. A
// and B have separate sessions. "incident" is accepted and changes nothing
// until phase 3 (channels).
func TestDemoForgetSessions(t *testing.T) {
	e := newDemoEnv(t, true, nil)
	e.fake.OnCreateSession(fakecontroller.Step{}, fakecontroller.Step{}, fakecontroller.Step{})
	long := fakecontroller.Accept(fakecontroller.Completes(time.Hour, fakecontroller.TextReply("x")))
	e.fake.OnSendMessage(long, long, long)

	a, b := e.click("A"), e.click("B")
	if !a.Created || !b.Created || a.SessionID == b.SessionID || b.PR != 201 {
		t.Fatalf("A %+v, B %+v", a, b)
	}
	caches := e.snapshot().Caches
	if cachedRepo(caches, "A") != a.SessionID || cachedRepo(caches, "B") != b.SessionID {
		t.Fatalf("caches = %+v", caches)
	}
	code, body := e.post("/ui/api/demo/forget-sessions", `{"scenario":"pr"}`)
	var resp admin.ForgetSessionsResponse
	if code != http.StatusOK || json.Unmarshal(body, &resp) != nil {
		t.Fatalf("forget-sessions: %d %s", code, body)
	}
	if !bytes.Equal(mustJSON(t, resp.Caches.Repos), []byte(`{"A":null,"B":null}`)) {
		t.Fatalf("forget response caches = %s", body)
	}
	snap := e.snapshot()
	if cachedRepo(snap.Caches, "A") != "" || cachedRepo(snap.Caches, "B") != "" {
		t.Fatalf("after forget: caches %+v", snap.Caches)
	}
	if n := len(e.spans.LogEvents(admin.EventDemoCacheChanged)); n != 3 { // A, B, forget
		t.Fatalf("%d collab.demo.cache.changed, want 3", n)
	}
	if len(snap.Sessions) != 2 {
		t.Fatalf("sessions after forget = %d, want both kept", len(snap.Sessions))
	}
	s := e.spans.WaitSpan(t, "demo.action/forget-sessions")
	spanrecorder.AssertRoot(t, s)

	again := e.click("A")
	if !again.Created || again.SessionID == a.SessionID || again.PR != 102 {
		t.Fatalf("click after forget = %+v", again)
	}
	waitFor(t, func() bool { return len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)) == 3 })

	code, body = e.post("/ui/api/demo/forget-sessions", `{"scenario":"incident"}`)
	if code != http.StatusOK || cachedRepo(e.snapshot().Caches, "A") != again.SessionID ||
		len(e.spans.LogEvents(admin.EventDemoCacheChanged)) != 4 { // A, B, forget, A again; incident changes nothing
		t.Fatalf("forget incident: %d %s", code, body)
	}
}

// Every error code, in the one /ui/api error body: unknown repo or bad body
// invalid_argument; pr-reviewer missing not_found; the controller
// unavailable or refusing as not ready. Nothing is cached, and invalid
// requests never reach the controller.
func TestDemoPRErrors(t *testing.T) {
	e := newDemoEnv(t, true, nil)
	for _, body := range []string{`{"repo":"C"}`, `{"repo":"a"}`, `{}`, `not json`, `{"repo":1}`} {
		e.clickErr(body, admin.CodeInvalidArgument, http.StatusBadRequest)
	}
	for _, body := range []string{`{"scenario":"kv"}`, `{}`, `[`} {
		if code, b := e.post("/ui/api/demo/forget-sessions", body); code != http.StatusBadRequest || decodeError(t, b).Code != admin.CodeInvalidArgument {
			t.Fatalf("forget-sessions %s: %d %s", body, code, b)
		}
	}
	if n := len(e.fake.Requests()); n != 0 {
		t.Fatalf("%d controller calls, want 0", n)
	}

	e.fake.OnCreateSession(
		fakecontroller.Step{Err: status.Error(codes.Unavailable, "controller down")},
		fakecontroller.Step{Err: status.Error(codes.FailedPrecondition, "Agent does not have a ready prepared revision")},
	)
	e.clickErr(`{"repo":"A"}`, admin.CodeUnavailable, http.StatusServiceUnavailable)
	e.clickErr(`{"repo":"A"}`, admin.CodeFailedPrecondition, http.StatusPreconditionFailed)
	if cachedRepo(e.snapshot().Caches, "A") != "" || len(e.fake.RequestsFor(fakecontroller.MethodSendMessage)) != 0 {
		t.Fatal("a failed click cached a session or sent something")
	}
	// The GET of a POST-only demo route is not_found JSON, never HTML.
	if resp, b := do(t, http.MethodGet, e.url+"/ui/api/demo/pr", nil); resp.StatusCode != http.StatusNotFound || decodeError(t, b).Code != admin.CodeNotFound {
		t.Fatalf("GET demo/pr: %d %s", resp.StatusCode, b)
	}

	missing := newDemoEnv(t, false, nil)
	missing.clickErr(`{"repo":"B"}`, admin.CodeNotFound, http.StatusNotFound)
	if n := len(missing.fake.Requests()); n != 0 {
		t.Fatalf("%d controller calls for a missing Agent, want 0", n)
	}
}

// The snapshot's scenarios.pr shows from phase 1 (A2A), with the repos; the
// empty caches have both repos as null.
func TestDemoSnapshotScenarios(t *testing.T) {
	snap := newDemoEnv(t, true, nil).snapshot()
	if snap.Scenarios.PR.Agent != prReviewer || strings.Join(snap.Scenarios.PR.Repos, ",") != "A,B" || snap.Policy.A2A != "open" {
		t.Fatalf("phase 1 scenarios %+v, policy %+v", snap.Scenarios, snap.Policy)
	}
	if !bytes.Equal(mustJSON(t, snap.Caches), []byte(`{"repos":{"A":null,"B":null},"responders":{}}`)) {
		t.Fatalf("caches = %s", mustJSON(t, snap.Caches))
	}
	p0 := newDemoEnv(t, true, func(c *config.Config) { c.Phase = 0 }).snapshot()
	if p0.Scenarios.PR.Agent != "" || len(p0.Scenarios.PR.Repos) != 0 {
		t.Fatalf("phase 0 scenarios = %+v", p0.Scenarios)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in 10s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
