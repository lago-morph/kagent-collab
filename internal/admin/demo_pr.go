package admin

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"go.opentelemetry.io/otel/attribute"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/liveview"
)

// PRReviewer is scenario A's Agent, in DemoNamespace.
const PRReviewer = "pr-reviewer"

// prRepos are scenario A's fictional repos and their first PR numbers
// (ui-spec §3.1: #101… for A, #201… for B).
var prRepos = []struct {
	name    string
	firstPR int
}{{"A", 101}, {"B", 201}}

// prTitles and prAuthors are the small fixed lists the made-up PRs take
// their title and author from, in turn.
var (
	prTitles = []string{
		"Add retry to payment client",
		"Fix retry jitter",
		"Cache user lookups",
		"Split the config loader",
		"Remove dead feature flags",
		"Log request IDs in the gateway",
	}
	prAuthors = []string{"dana", "lee", "sam", "kim", "alex"}
)

// PRBody is the PR request: the message body, sent as one line of JSON
// (agents-and-harness.md "Request formats from the visualizer").
type PRBody struct {
	Repo   string `json:"repo"`
	PR     int    `json:"pr"`
	Title  string `json:"title"`
	Author string `json:"author"`
}

// DemoPRResponse is the 202 answer to POST /ui/api/demo/pr, sent once the
// message is in the session's queue.
type DemoPRResponse struct {
	ActionID  string `json:"actionId"`
	TraceID   string `json:"traceId"` // the demo.action/pr trace
	MessageID string `json:"messageId"`
	Repo      string `json:"repo"`
	PR        int    `json:"pr"`
	SessionID string `json:"sessionId"`
	Created   bool   `json:"created"`       // the click created the repo's session
	Queued    bool   `json:"queued"`        // QueuePosition > 0
	Position  int    `json:"queuePosition"` // 0 = sent at once; else the 1-based place in the session's queue
}

// handlePR is POST /ui/api/demo/pr {repo: "A"|"B"}: the webhook handler. It
// makes up the repo's next PR and sends it to pr-reviewer through the
// external entry's in-process call. A repo with no cached session gets a new
// one (readable name pr-<repo>-<first 8 of the actionId>), which is cached
// (event caches); a cached session gets the message in its queue. The
// message_id is remembered with the repo and PR, so the automatic reply
// becomes a review.
func (d *demo) handlePR(w http.ResponseWriter, r *http.Request) {
	a := d.startAction(r, ActionPR)
	var req struct {
		Repo string `json:"repo"`
	}
	if err := decodeBody(r, &req); err != nil {
		a.fail(w, CodeInvalidArgument, err.Error())
		return
	}
	if firstPR(req.Repo) == 0 {
		a.fail(w, CodeInvalidArgument, `repo must be "A" or "B"`)
		return
	}
	repo := req.Repo
	a.span.SetAttributes(attribute.String(AttrDemoRepo, repo), attribute.String(a2a.AttrTargetAgent, DemoNamespace+"/"+PRReviewer))

	d.pr.Lock()
	defer d.pr.Unlock()
	pr := d.prNext[repo]
	n := pr - firstPR(repo)
	body, err := json.Marshal(PRBody{Repo: repo, PR: pr, Title: prTitles[n%len(prTitles)], Author: prAuthors[n%len(prAuthors)]})
	if err != nil {
		a.fail(w, CodeInternal, err.Error())
		return
	}
	sub := a2a.SubmitRequest{Namespace: DemoNamespace, Agent: PRReviewer, SessionID: d.prCache[repo], Body: string(body)}
	if sub.SessionID == "" {
		sub.Name = "pr-" + repo + "-" + a.id[:8]
	}
	res, err := d.entry.Submit(a.ctx, sub)
	if err != nil {
		a.failErr(w, err)
		return
	}
	d.prNext[repo] = pr + 1
	d.reqMu.Lock()
	d.prRequests[res.MessageID] = prRequest{repo: repo, pr: pr}
	d.reqMu.Unlock()
	if res.Created {
		d.prCache[repo] = res.SessionID
		d.setCaches(a.ctx, ActionPR, func(c *liveview.DemoCaches) {
			id := res.SessionID
			c.Repos[repo] = &id
		}, slog.String(AttrDemoRepo, repo), slog.String(a2a.AttrTargetSessionID, res.SessionID))
	}
	a.span.End()
	writeJSON(w, http.StatusAccepted, DemoPRResponse{
		ActionID: a.id, TraceID: a.traceID, MessageID: res.MessageID, Repo: repo, PR: pr,
		SessionID: res.SessionID, Created: res.Created, Queued: res.Queued, Position: res.Position,
	})
}

// prRepoNames is snapshot scenarios.pr.repos.
func prRepoNames() []string {
	out := make([]string, 0, len(prRepos))
	for _, r := range prRepos {
		out = append(out, r.name)
	}
	return out
}

func firstPR(repo string) int {
	for _, r := range prRepos {
		if r.name == repo {
			return r.firstPR
		}
	}
	return 0
}

// onExternalReply turns an automatic reply to a remembered PR request into a
// review. It runs on the task watcher's goroutine, so it only takes reqMu.
// The request is always remembered first: Submit returns as soon as the
// message is enqueued, and a reply comes at least one watcher poll after
// kagent accepts the delivery. Text is the reply's text parts joined for
// display only; the stored reply keeps its parts.
func (d *demo) onExternalReply(_ context.Context, r a2a.ExternalReply) {
	d.reqMu.Lock()
	req, ok := d.prRequests[r.Reply.InReplyTo.String()]
	delete(d.prRequests, r.Reply.InReplyTo.String())
	d.reqMu.Unlock()
	if !ok {
		return
	}
	d.sink.Review(liveview.Review{
		ID: r.Reply.ID.String(), Repo: req.repo, PR: req.pr, SessionID: r.Reply.From.Session,
		Text: liveview.DisplayText(r.Reply.Parts), At: liveview.At(r.At), TraceID: r.TraceID,
	})
}
