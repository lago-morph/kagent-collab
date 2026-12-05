//go:build e2e

package e2ekit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"kagent-collab/proxy/internal/admin"
	"kagent-collab/proxy/internal/liveview"
)

// post sends a JSON body to the proxy and decodes a 2xx answer into out. Any
// other status is an *HTTPError with the body (the proxy's {error:{code,
// message}}).
func (p *Proxy) post(ctx context.Context, path string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.URL+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rb, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return &HTTPError{Status: resp.StatusCode, Body: strings.TrimSpace(string(rb))}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(rb, out); err != nil {
		return fmt.Errorf("POST %s: decode %s: %w", path, rb, err)
	}
	return nil
}

// Click is one press of a PR button: the request time and the proxy's answer.
type Click struct {
	admin.DemoPRResponse
	At time.Time
}

// DemoPR is POST /ui/api/demo/pr {repo}: one press of "New PR in repo
// <repo>" (ui.md "Demo-control endpoints"). It returns once the request is
// enqueued, with the PR number the proxy picked, the session and the click's
// trace.
func (p *Proxy) DemoPR(ctx context.Context, repo string) (*Click, error) {
	c := &Click{At: time.Now()}
	if err := p.post(ctx, "/ui/api/demo/pr", map[string]string{"repo": repo}, &c.DemoPRResponse); err != nil {
		return nil, fmt.Errorf("demo/pr %s: %w", repo, err)
	}
	if c.MessageID == "" || c.SessionID == "" || c.TraceID == "" || c.PR == 0 {
		return nil, fmt.Errorf("demo/pr %s: answer lacks messageId, sessionId, traceId or pr: %+v", repo, c.DemoPRResponse)
	}
	return c, nil
}

// ForgetSessions is POST /ui/api/demo/forget-sessions {scenario}: the
// scenario's cache is cleared; sessions stay in the view model.
func (p *Proxy) ForgetSessions(ctx context.Context, scenario string) (*admin.ForgetSessionsResponse, error) {
	var r admin.ForgetSessionsResponse
	if err := p.post(ctx, "/ui/api/demo/forget-sessions", map[string]string{"scenario": scenario}, &r); err != nil {
		return nil, fmt.Errorf("demo/forget-sessions %s: %w", scenario, err)
	}
	return &r, nil
}

// Queue is GET /ui/api/sessions/{id}/queue: the messages the forwarder holds
// for one session, in delivery order.
func (p *Proxy) Queue(ctx context.Context, sessionID string) (*liveview.Queue, error) {
	var q liveview.Queue
	return &q, p.getJSON(ctx, "/ui/api/sessions/"+sessionID+"/queue", &q)
}

// WaitSnapshot polls /ui/api/snapshot every Poll until cond accepts it, within
// timeout, and returns the accepted snapshot.
func (p *Proxy) WaitSnapshot(ctx context.Context, timeout time.Duration, cond func(*liveview.Snapshot) error) (*liveview.Snapshot, error) {
	var snap *liveview.Snapshot
	err := Eventually(ctx, timeout, Poll, func() error {
		s, err := p.Snapshot(ctx)
		if err != nil {
			return err
		}
		if err := cond(s); err != nil {
			return err
		}
		snap = s
		return nil
	})
	return snap, err
}

// ForgetPR starts a test the way test-strategy.md "Isolation" asks: the PR
// repo cache is cleared, so the test's first click on a repo creates a new
// session. PR numbers are fresh on every click (the proxy's per-repo
// counter only grows).
func (c *Case) ForgetPR() {
	c.T.Helper()
	r, err := c.Proxy().ForgetSessions(context.Background(), "pr")
	if err != nil {
		c.T.Fatal(err)
	}
	for repo, sid := range r.Caches.Repos {
		if sid != nil {
			c.T.Fatalf("forget-sessions pr left repo %s cached to %s", repo, *sid)
		}
	}
}

// --- snapshot lookups ---

// SnapEdge returns the edge with this message ID.
func SnapEdge(s *liveview.Snapshot, id string) (liveview.Edge, bool) {
	for _, e := range s.Edges {
		if e.ID == id {
			return e, true
		}
	}
	return liveview.Edge{}, false
}

// SnapSession returns the session with this ID.
func SnapSession(s *liveview.Snapshot, id string) (liveview.Session, bool) {
	for _, ss := range s.Sessions {
		if ss.ID == id {
			return ss, true
		}
	}
	return liveview.Session{}, false
}

// SnapTurn returns the turn started by this message.
func SnapTurn(s *liveview.Snapshot, messageID string) (liveview.Turn, bool) {
	for _, t := range s.Turns {
		if t.MessageID == messageID {
			return t, true
		}
	}
	return liveview.Turn{}, false
}

// SnapReplyTo returns the reply edge whose in_reply_to is this message.
func SnapReplyTo(s *liveview.Snapshot, messageID string) (liveview.Edge, bool) {
	for _, e := range s.Edges {
		if e.Kind == liveview.KindReply && e.InReplyTo == messageID {
			return e, true
		}
	}
	return liveview.Edge{}, false
}

// SnapEdges returns the edges keep accepts, oldest first.
func SnapEdges(s *liveview.Snapshot, keep func(liveview.Edge) bool) []liveview.Edge {
	var out []liveview.Edge
	for _, e := range s.Edges {
		if keep(e) {
			out = append(out, e)
		}
	}
	return out
}

// SnapReview returns the review that is the automatic reply to a PR click:
// the review whose reply edge answers the click's message.
func SnapReview(s *liveview.Snapshot, click *Click) (liveview.Review, bool) {
	reply, ok := SnapReplyTo(s, click.MessageID)
	if !ok {
		return liveview.Review{}, false
	}
	for _, r := range s.Reviews {
		if r.ID == reply.ID {
			return r, true
		}
	}
	return liveview.Review{}, false
}
