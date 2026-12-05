//go:build e2e

package phase1

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/test/e2e/e2ekit"
)

const agentPR = "kagent/pr-reviewer"

// The PR tests read only the proxy's records: the demo controls' answers,
// the repo cache, sessions, edges, turns and reviews. pr-reviewer makes no
// tool calls and every review is its automatic reply, which the proxy builds
// whatever the model wrote, so nothing here is model-driven and nothing
// retries. The review text is never asserted.

// click presses "New PR in repo <repo>" and fails the test on an error.
func click(t *testing.T, c *e2ekit.Case, repo string) *e2ekit.Click {
	t.Helper()
	cl, err := c.Proxy().DemoPR(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if cl.Repo != repo {
		t.Fatalf("demo/pr %s answered repo %q", repo, cl.Repo)
	}
	c.Action(cl.TraceID)
	return cl
}

// waitReviews waits until every click has its review and returns the
// snapshot.
func waitReviews(t *testing.T, c *e2ekit.Case, clicks ...*e2ekit.Click) *liveview.Snapshot {
	t.Helper()
	snap, err := c.Proxy().WaitSnapshot(context.Background(), stepTimeout, func(s *liveview.Snapshot) error {
		for _, cl := range clicks {
			if _, ok := e2ekit.SnapReview(s, cl); !ok {
				return fmt.Errorf("no review yet for PR #%d in repo %s (message %s)", cl.PR, cl.Repo, cl.MessageID)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// checkReview checks a click's review against the proxy's records: the
// automatic reply from the click's session, to the visualizer, answering the
// click's message, in the click's trace.
func checkReview(t *testing.T, snap *liveview.Snapshot, cl *e2ekit.Click) liveview.Review {
	t.Helper()
	r, _ := e2ekit.SnapReview(snap, cl)
	reply, _ := e2ekit.SnapEdge(snap, r.ID)
	if r.Repo != cl.Repo || r.PR != cl.PR || r.SessionID != cl.SessionID || r.TraceID != cl.TraceID {
		t.Fatalf("review %+v for click %+v: want repo, PR, session and trace of the click", r, cl.DemoPRResponse)
	}
	if reply.Kind != liveview.KindReply || reply.InReplyTo != cl.MessageID || reply.From.Session != cl.SessionID ||
		reply.From.Agent != agentPR || reply.To.Actor != liveview.ActorVisualizer {
		t.Fatalf("review %s: reply edge %+v, want pr-reviewer's reply from %s to the visualizer, in_reply_to %s", r.ID, reply, cl.SessionID, cl.MessageID)
	}
	return r
}

// prSessions are the pr-reviewer sessions for a repo created at or after
// since (the readable name pr-<repo>-<id>).
func prSessions(snap *liveview.Snapshot, repo string, since time.Time) []liveview.Session {
	var out []liveview.Session
	for _, s := range snap.Sessions {
		if s.Agent == agentPR && strings.HasPrefix(s.Name, "pr-"+repo+"-") && !time.Time(s.CreatedAt).Before(since.Add(-time.Second)) {
			out = append(out, s)
		}
	}
	return out
}

func cached(snap *liveview.Snapshot, repo string) string {
	if sid := snap.Caches.Repos[repo]; sid != nil {
		return *sid
	}
	return ""
}

// testPRFirstAndCached is e2e: P1/pr-first-and-cached. demo/pr A twice gives
// one session for A, cached; two reviews, the automatic replies to the two PR
// requests, each with the in_reply_to of its request.
func testPRFirstAndCached(t *testing.T) {
	c := begin(t)
	first := click(t, c, "A")
	if !first.Created {
		t.Fatalf("the first click after forget-sessions did not create a session: %+v", first.DemoPRResponse)
	}
	snap := waitReviews(t, c, first)
	if got := cached(snap, "A"); got != first.SessionID {
		t.Fatalf("repo A cached to %q, want %s", got, first.SessionID)
	}
	second := click(t, c, "A")
	if second.Created || second.SessionID != first.SessionID || second.PR <= first.PR {
		t.Fatalf("second click %+v, want the cached session %s, not created, a later PR than #%d", second.DemoPRResponse, first.SessionID, first.PR)
	}
	snap = waitReviews(t, c, first, second)
	r1, r2 := checkReview(t, snap, first), checkReview(t, snap, second)
	if n := len(prSessions(snap, "A", c.Start)); n != 1 {
		t.Fatalf("%d pr-reviewer sessions for repo A since the test started, want 1", n)
	}
	s, _ := e2ekit.SnapSession(snap, first.SessionID)
	if s.CreatedBy != liveview.CreatedByVisualizer || s.Depth != 0 {
		t.Fatalf("PR session %+v, want created by the visualizer at depth 0", s)
	}
	e2ekit.Record(t, "pr", map[string]any{"session": first.SessionID, "prs": []int{first.PR, second.PR}, "reviews": []string{r1.ID, r2.ID},
		"click_to_review_ms": []int64{time.Time(r1.At).Sub(first.At).Milliseconds(), time.Time(r2.At).Sub(second.At).Milliseconds()}})
}

// testPRRapidClicks is e2e: P1/pr-rapid-clicks. Three fast clicks on A: one
// session, its queue count reaches at least 1 (the click answers and the
// session's SSE events), and three reviews in PR order.
func testPRRapidClicks(t *testing.T) {
	c := begin(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, err := c.Proxy().Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	depths := map[string]int{} // session -> highest queueDepth seen on SSE
	go func() {
		for ev := range events {
			var s liveview.Session
			if ev.Event != liveview.EventSession || json.Unmarshal(ev.Data, &s) != nil {
				continue
			}
			mu.Lock()
			if s.QueueDepth > depths[s.ID] {
				depths[s.ID] = s.QueueDepth
			}
			mu.Unlock()
		}
	}()
	clicks := []*e2ekit.Click{click(t, c, "A"), click(t, c, "A"), click(t, c, "A")}
	sid := clicks[0].SessionID
	maxPos := 0
	for i, cl := range clicks {
		if cl.SessionID != sid || cl.Created != (i == 0) {
			t.Fatalf("click %d %+v, want session %s, created only on the first", i+1, cl.DemoPRResponse, sid)
		}
		if i > 0 && cl.PR <= clicks[i-1].PR {
			t.Fatalf("click %d got PR #%d after #%d", i+1, cl.PR, clicks[i-1].PR)
		}
		maxPos = max(maxPos, cl.Position)
	}
	if maxPos < 1 {
		t.Fatalf("none of three fast clicks was queued: positions %d %d %d", clicks[0].Position, clicks[1].Position, clicks[2].Position)
	}
	snap := waitReviews(t, c, clicks...)
	var starts []time.Time
	var reviewAt []time.Time
	for _, cl := range clicks {
		r := checkReview(t, snap, cl)
		tr, _ := e2ekit.SnapTurn(snap, cl.MessageID)
		starts, reviewAt = append(starts, time.Time(tr.Start)), append(reviewAt, time.Time(r.At))
	}
	for i := 1; i < 3; i++ {
		if !starts[i].After(starts[i-1]) || !reviewAt[i].After(reviewAt[i-1]) {
			t.Fatalf("PR #%d was handled or reviewed before PR #%d: turn starts %v, reviews %v", clicks[i].PR, clicks[i-1].PR, starts, reviewAt)
		}
	}
	if n := len(prSessions(snap, "A", c.Start)); n != 1 {
		t.Fatalf("%d pr-reviewer sessions for repo A since the test started, want 1", n)
	}
	cancel()
	mu.Lock()
	sseDepth := depths[sid]
	mu.Unlock()
	if sseDepth < 1 {
		t.Fatalf("the session's SSE events never showed a queue count ≥ 1 (positions %d %d %d)", clicks[0].Position, clicks[1].Position, clicks[2].Position)
	}
	e2ekit.Record(t, "rapid", map[string]any{"session": sid, "prs": []int{clicks[0].PR, clicks[1].PR, clicks[2].PR},
		"queue_positions": []int{clicks[0].Position, clicks[1].Position, clicks[2].Position}, "sse_max_queue_depth": sseDepth})
}

// testPRTwoRepos is e2e: P1/pr-two-repos. A and B get separate sessions, each
// cached for its repo.
func testPRTwoRepos(t *testing.T) {
	c := begin(t)
	a, b := click(t, c, "A"), click(t, c, "B")
	if !a.Created || !b.Created || a.SessionID == b.SessionID {
		t.Fatalf("clicks A %+v and B %+v, want two new sessions", a.DemoPRResponse, b.DemoPRResponse)
	}
	snap := waitReviews(t, c, a, b)
	checkReview(t, snap, a)
	checkReview(t, snap, b)
	if cached(snap, "A") != a.SessionID || cached(snap, "B") != b.SessionID {
		t.Fatalf("caches %v, want A=%s B=%s", snap.Caches.Repos, a.SessionID, b.SessionID)
	}
	if len(prSessions(snap, "A", c.Start)) != 1 || len(prSessions(snap, "B", c.Start)) != 1 {
		t.Fatalf("want one pr-reviewer session per repo since the test started")
	}
	e2ekit.Record(t, "two_repos", map[string]any{"A": a.SessionID, "B": b.SessionID, "prs": []int{a.PR, b.PR}})
}

// testOneTracePerClick is e2e: P1/one-trace-per-click. Each click's trace
// (from its traceId) holds its delivery, the callee's turn and the automatic
// reply, under one root, demo.action/pr. Two fast clicks, so the second is
// delivered from the queue after the first turn.
func testOneTracePerClick(t *testing.T) {
	c := begin(t)
	clicks := []*e2ekit.Click{click(t, c, "B"), click(t, c, "B")}
	snap := waitReviews(t, c, clicks...)
	var runs []map[string]any
	for _, cl := range clicks {
		checkReview(t, snap, cl)
		turn, _ := e2ekit.SnapTurn(snap, cl.MessageID)
		send, _ := e2ekit.SnapEdge(snap, cl.MessageID)
		if turn.TraceID != cl.TraceID || send.TraceID != cl.TraceID {
			t.Fatalf("PR #%d: turn trace %s, send edge trace %s, want the click's %s", cl.PR, turn.TraceID, send.TraceID, cl.TraceID)
		}
		tr := waitTrace(t, c, cl.TraceID, map[[2]string]int{
			{"kagent-collab", "demo.action/pr"}: 1, {"kagent-collab", "a2a.enqueue"}: 1, {"kagent-collab", "a2a.deliver"}: 1,
			{"kagent-collab", "a2a.watch"}: 1, {"pr-reviewer", "invoke_agent pr_reviewer"}: 1,
			{"pr-reviewer", "kagent.runtime.v1.TaskStoreService/SettleTask"}: 1,
		})
		roots := tr.Roots()
		if len(roots) != 1 || roots[0].Name != "demo.action/pr" || roots[0].Service != "kagent-collab" {
			t.Fatalf("trace %s: roots %v, want only demo.action/pr", tr.ID, spanNames(roots))
		}
		one := func(svc, name string) *e2ekit.Span {
			t.Helper()
			s, err := tr.One(svc, name)
			if err != nil {
				t.Fatal(err)
			}
			return s
		}
		enq, del, watch := one("kagent-collab", "a2a.enqueue"), one("kagent-collab", "a2a.deliver"), one("kagent-collab", "a2a.watch")
		invoke := one("pr-reviewer", "invoke_agent pr_reviewer")
		if enq.Parent != roots[0].ID || del.Parent != enq.ID || watch.Parent != del.ID {
			t.Fatalf("trace %s: want demo.action/pr -> a2a.enqueue -> a2a.deliver -> a2a.watch", tr.ID)
		}
		if invoke.Attrs["gen_ai.conversation.id"] != cl.SessionID || invoke.Start.Before(del.Start) || watch.End.Before(invoke.End) {
			t.Fatalf("trace %s: pr-reviewer's turn (conversation %s) is not between the delivery and the watch end", tr.ID, invoke.Attrs["gen_ai.conversation.id"])
		}
		// The automatic reply is recorded at the watch's end, in the same
		// trace: the review and its reply edge carry it.
		if st := watch.Attrs["a2a.task.state"]; st != turn.State {
			t.Fatalf("trace %s: a2a.watch state %q, the turn's %q", tr.ID, st, turn.State)
		}
		runs = append(runs, map[string]any{"pr": cl.PR, "trace": tr.ID, "spans": len(tr.Spans), "services": tr.Services(),
			"queued": cl.Queued, "deliver_attempt_events": countEvents(del, "a2a.attempt")})
	}
	e2ekit.Record(t, "clicks", runs)
}

func spanNames(ss []*e2ekit.Span) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Service+":"+s.Name)
	}
	return out
}

func countEvents(s *e2ekit.Span, name string) int {
	n := 0
	for _, e := range s.Events {
		if e == name {
			n++
		}
	}
	return n
}
