//go:build e2e

package phase1

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"

	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/test/e2e/e2ekit"
)

const (
	agentA = "kagent/echo-a"
	agentB = "kagent/echo-b"
	// stepTimeout is one scenario step (test-strategy.md: ≤ 3 min).
	stepTimeout = 3 * time.Minute
	// quiet is how long a test waits for something that must not happen
	// (a reply to a reply): two watcher polls, a queue retry and slack.
	quiet = 10 * time.Second
)

// chain is one external-entry request to echo-a that asks it to send a text
// to echo-b: the S-OBS-2 chain. Every field comes from the proxy's records,
// except result, which is a2a_send's own result as kagent stored it in
// echo-a's task (the proxy's output, verbatim).
type chain struct {
	text   string         // the external request's body
	sent   *e2ekit.Sent   // the external entry's answer
	a, b   string         // echo-a's and echo-b's sessions
	ext    liveview.Edge  // external -> echo-a, kind send
	send   liveview.Edge  // echo-a -> echo-b, kind send (a2a_send)
	reply  liveview.Edge  // echo-b -> echo-a, kind reply
	back   liveview.Edge  // echo-a -> the visualizer, kind reply (to the external send)
	turnA1 liveview.Turn  // echo-a's first turn (the external send)
	turnB  liveview.Turn  // echo-b's turn
	turnA2 liveview.Turn  // echo-a's reply-handling turn
	task1  *a2a.Task      // echo-a's first task, as the owner reads it
	result map[string]any // the a2a_send result in task1
	snap   *liveview.Snapshot
}

func shortID() string { return strings.Split(uuid.NewString(), "-")[0] }

// sendsFrom are the kind=send edges whose sender is the session.
func sendsFrom(s *liveview.Snapshot, session string) []liveview.Edge {
	return e2ekit.SnapEdges(s, func(e liveview.Edge) bool { return e.Kind == liveview.KindSend && e.From.Session == session })
}

// runChain sends the request and waits until the whole chain has run:
// echo-a's turn and its a2a_send, echo-b's turn, the automatic reply into
// echo-a and echo-a's reply-handling turn, and the automatic reply to the
// external caller. If echo-a did not make exactly one a2a_send to echo-b
// (model variance), it returns an error; anything the proxy records wrongly
// is fatal.
func runChain(t *testing.T, c *e2ekit.Case) (*chain, error) {
	t.Helper()
	ctx := context.Background()
	p := c.Proxy()
	ch := &chain{text: fmt.Sprintf(`Send the text "ping-%s" to echo-b.`, shortID())}
	sent, rpcErr, err := p.Send(ctx, e2ekit.NSKagent, "echo-a", ch.text, "")
	if err != nil || rpcErr != nil {
		t.Fatalf("external entry: %v %v", rpcErr, err)
	}
	ch.sent, ch.a = sent, sent.SessionID

	// echo-a's first turn ends.
	snap, err := p.WaitSnapshot(ctx, e2ekit.TurnTimeout, func(s *liveview.Snapshot) error {
		tr, ok := e2ekit.SnapTurn(s, sent.MessageID)
		if !ok || tr.End == nil {
			return fmt.Errorf("echo-a's turn for %s has not ended", sent.MessageID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ch.turnA1, _ = e2ekit.SnapTurn(snap, sent.MessageID)
	c.Action(ch.turnA1.TraceID)
	ch.ext, _ = e2ekit.SnapEdge(snap, sent.MessageID)

	// What the model did: exactly one a2a_send to echo-b.
	sends := sendsFrom(snap, ch.a)
	if len(sends) != 1 || sends[0].To.Agent != agentB {
		return nil, fmt.Errorf("echo-a (session %s, turn %s) made %d sends %v, want one to %s", ch.a, ch.turnA1.State, len(sends), endpoints(sends), agentB)
	}
	ch.send, ch.b = sends[0], sends[0].To.Session

	// The rest is the proxy's: delivery, echo-b's turn, the automatic reply,
	// echo-a's second turn, and the reply to the external caller.
	snap, err = p.WaitSnapshot(ctx, stepTimeout, func(s *liveview.Snapshot) error {
		if tb, ok := e2ekit.SnapTurn(s, ch.send.ID); !ok || tb.End == nil {
			return fmt.Errorf("echo-b's turn for %s has not ended", ch.send.ID)
		}
		r, ok := e2ekit.SnapReplyTo(s, ch.send.ID)
		if !ok || r.Status != liveview.StatusDelivered {
			return fmt.Errorf("no delivered reply to %s yet", ch.send.ID)
		}
		if ta, ok := e2ekit.SnapTurn(s, r.ID); !ok || ta.End == nil {
			return fmt.Errorf("echo-a's reply turn for %s has not ended", r.ID)
		}
		if _, ok := e2ekit.SnapReplyTo(s, sent.MessageID); !ok {
			return fmt.Errorf("no reply to the external send %s yet", sent.MessageID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("chain from session %s: %v", ch.a, err)
	}
	ch.snap = snap
	ch.send, _ = e2ekit.SnapEdge(snap, ch.send.ID)
	ch.ext, _ = e2ekit.SnapEdge(snap, sent.MessageID)
	ch.turnB, _ = e2ekit.SnapTurn(snap, ch.send.ID)
	ch.reply, _ = e2ekit.SnapReplyTo(snap, ch.send.ID)
	ch.turnA2, _ = e2ekit.SnapTurn(snap, ch.reply.ID)
	ch.back, _ = e2ekit.SnapReplyTo(snap, sent.MessageID)

	k := c.Kagent()
	if ch.task1, err = k.GetTask(ctx, e2ekit.NSKagent, "echo-a", ch.turnA1.TaskID); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if ch.result, ok = e2ekit.ToolResult(ch.task1, "a2a_send"); !ok {
		t.Fatalf("echo-a's task %s has a send edge %s but no a2a_send result (calls %v)", ch.turnA1.TaskID, ch.send.ID, e2ekit.ToolCalls(ch.task1))
	}
	return ch, nil
}

// chainOnce runs one chain with the one model retry.
func chainOnce(t *testing.T, c *e2ekit.Case) *chain {
	t.Helper()
	var ch *chain
	e2ekit.ModelRetry(t, "echo-a sends once to echo-b", func(int) error {
		var err error
		ch, err = runChain(t, c)
		return err
	})
	return ch
}

func endpoints(es []liveview.Edge) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.To.Agent+"/"+e.To.Session)
	}
	return out
}

// waitTrace waits until Tempo has at least the given number of spans of each
// (service, name) and returns the trace.
func waitTrace(t *testing.T, c *e2ekit.Case, id string, want map[[2]string]int) *e2ekit.Trace {
	t.Helper()
	tr, err := c.Tempo().Wait(context.Background(), id, 60*time.Second, func(tr *e2ekit.Trace) error {
		for k, n := range want {
			if got := len(tr.Named(k[0], k[1])); got < n {
				return fmt.Errorf("trace %s has %d %s span(s) %q, want %d (services %v)", tr.ID, got, k[0], k[1], n, tr.Services())
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// testAsyncSend is e2e: P1/async-send. echo-a's a2a_send returns before
// echo-b's turn starts: the mcp.tool/a2a_send span ends before echo-b's
// invoke_agent echo_b starts (and before the proxy's delivery to echo-b was
// accepted).
func testAsyncSend(t *testing.T) {
	c := begin(t)
	ch := chainOnce(t, c)
	tr := waitTrace(t, c, ch.send.TraceID, map[[2]string]int{
		{"kagent-collab", "mcp.tool/a2a_send"}: 1, {"echo-b", "invoke_agent echo_b"}: 1,
	})
	mcp, err := tr.One("kagent-collab", "mcp.tool/a2a_send")
	if err != nil {
		t.Fatal(err)
	}
	invoke, err := tr.One("echo-b", "invoke_agent echo_b")
	if err != nil {
		t.Fatal(err)
	}
	if !mcp.End.Before(invoke.Start) {
		t.Fatalf("trace %s: mcp.tool/a2a_send ended %s, after echo-b's invoke_agent started %s", tr.ID, mcp.End, invoke.Start)
	}
	if !mcp.End.Before(time.Time(ch.turnB.Start)) {
		t.Fatalf("mcp.tool/a2a_send ended %s, after the delivery to echo-b was accepted %s", mcp.End, time.Time(ch.turnB.Start))
	}
	e2ekit.Record(t, "async", map[string]any{"trace": tr.ID, "a2a_send_ms": mcp.End.Sub(mcp.Start).Milliseconds(),
		"send_end_to_callee_invoke_ms": invoke.Start.Sub(mcp.End).Milliseconds()})
}

// testAutomaticReply is e2e: P1/automatic-reply. When echo-b's task ends, the
// task watcher delivers echo-b's output into echo-a's session as kind=reply
// with in_reply_to = the message_id a2a_send returned, and echo-a gets a
// second turn.
func testAutomaticReply(t *testing.T) {
	c := begin(t)
	ch := chainOnce(t, c)
	mid, _ := ch.result["message_id"].(string)
	if mid == "" || mid != ch.send.ID {
		t.Fatalf("a2a_send returned message_id %q, the proxy's send edge is %s", mid, ch.send.ID)
	}
	r := ch.reply
	if r.Kind != liveview.KindReply || r.InReplyTo != mid || r.From.Session != ch.b || r.From.Agent != agentB ||
		r.To.Session != ch.a || r.To.Agent != agentA || r.TaskID != ch.turnB.TaskID || r.Status != liveview.StatusDelivered {
		t.Fatalf("reply edge %+v, want kind reply from echo-b %s to echo-a %s, in_reply_to %s, task %s, delivered", r, ch.b, ch.a, mid, ch.turnB.TaskID)
	}
	// The reply is sent only after echo-b's turn ended.
	if time.Time(r.At).Before(time.Time(*ch.turnB.End)) {
		t.Fatalf("reply enqueued at %s, before echo-b's turn ended at %s", time.Time(r.At), time.Time(*ch.turnB.End))
	}
	// echo-a's second turn is the reply's.
	if ch.turnA2.Session != ch.a || ch.turnA2.TaskID == ch.turnA1.TaskID || ch.turnA2.End == nil {
		t.Fatalf("echo-a's reply turn %+v, want a second, ended turn in session %s", ch.turnA2, ch.a)
	}
	e2ekit.Record(t, "reply", map[string]any{"send": mid, "reply": r.ID, "callee_end_to_reply_delivered_ms": time.Time(*r.DeliveredAt).Sub(time.Time(*ch.turnB.End)).Milliseconds(),
		"reply_turn_state": ch.turnA2.State, "first_turn_state": ch.turnA1.State, "attempts": r.Attempts})
}

// testNoReplyToReply is e2e: P1/no-reply-to-reply. echo-a's reply-handling
// turn earns nothing: no message answers the reply, and echo-b's session
// receives exactly one message.
func testNoReplyToReply(t *testing.T) {
	c := begin(t)
	ch := chainOnce(t, c)
	time.Sleep(quiet)
	snap, err := c.Proxy().Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := e2ekit.SnapReplyTo(snap, ch.reply.ID); ok {
		t.Fatalf("the reply %s earned a reply %+v", ch.reply.ID, r)
	}
	if r, ok := e2ekit.SnapReplyTo(snap, ch.back.ID); ok {
		t.Fatalf("the reply to the external caller %s earned a reply %+v", ch.back.ID, r)
	}
	intoB := e2ekit.SnapEdges(snap, func(e liveview.Edge) bool { return e.To.Session == ch.b })
	if len(intoB) != 1 || intoB[0].ID != ch.send.ID {
		t.Fatalf("echo-b's session %s received %d messages, want exactly the one send %s", ch.b, len(intoB), ch.send.ID)
	}
	var turnsB int
	for _, tr := range snap.Turns {
		if tr.Session == ch.b {
			turnsB++
		}
	}
	if turnsB != 1 {
		t.Fatalf("echo-b's session %s had %d turns, want 1", ch.b, turnsB)
	}
	e2ekit.Record(t, "messages_into_echo_b", len(intoB))
}

// testFanOutReplies is e2e: P1/fan-out-replies. echo-a, told to send to
// echo-b twice in two new sessions, gets exactly two replies, each with the
// in_reply_to of its own send.
func testFanOutReplies(t *testing.T) {
	c := begin(t)
	ctx := context.Background()
	p := c.Proxy()
	e2ekit.ModelRetry(t, "echo-a sends twice to echo-b", func(int) error {
		id := shortID()
		text := fmt.Sprintf(`Send to echo-b twice, each in a new session: first the text "fan-1-%s", then the text "fan-2-%s".`, id, id)
		sent, rpcErr, err := p.Send(ctx, e2ekit.NSKagent, "echo-a", text, "")
		if err != nil || rpcErr != nil {
			t.Fatalf("external entry: %v %v", rpcErr, err)
		}
		a := sent.SessionID
		snap, err := p.WaitSnapshot(ctx, e2ekit.TurnTimeout, func(s *liveview.Snapshot) error {
			if tr, ok := e2ekit.SnapTurn(s, sent.MessageID); !ok || tr.End == nil {
				return fmt.Errorf("echo-a's turn for %s has not ended", sent.MessageID)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		turn1, _ := e2ekit.SnapTurn(snap, sent.MessageID)
		c.Action(turn1.TraceID)
		sends := sendsFrom(snap, a)
		if len(sends) != 2 || sends[0].To.Agent != agentB || sends[1].To.Agent != agentB || sends[0].To.Session == sends[1].To.Session {
			return fmt.Errorf("echo-a (session %s) made sends %v, want two to echo-b in two new sessions", a, endpoints(sends))
		}
		// Proxy-side from here: both delivered, both answered, replies into
		// echo-a matched by in_reply_to.
		snap, err = p.WaitSnapshot(ctx, stepTimeout, func(s *liveview.Snapshot) error {
			for _, sd := range sends {
				r, ok := e2ekit.SnapReplyTo(s, sd.ID)
				if !ok || r.Status != liveview.StatusDelivered {
					return fmt.Errorf("no delivered reply to %s yet", sd.ID)
				}
				if tr, ok := e2ekit.SnapTurn(s, r.ID); !ok || tr.End == nil {
					return fmt.Errorf("echo-a's turn for reply %s has not ended", r.ID)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(quiet)
		if snap, err = p.Snapshot(ctx); err != nil {
			t.Fatal(err)
		}
		replies := e2ekit.SnapEdges(snap, func(e liveview.Edge) bool { return e.Kind == liveview.KindReply && e.To.Session == a })
		if len(replies) != 2 {
			t.Fatalf("echo-a's session %s got %d replies, want exactly 2", a, len(replies))
		}
		var states []string
		for _, sd := range sends {
			r, _ := e2ekit.SnapReplyTo(snap, sd.ID)
			if r.From.Session != sd.To.Session || r.From.Agent != agentB || r.To.Session != a {
				t.Fatalf("reply %+v to send %s does not come from its callee session %s", r, sd.ID, sd.To.Session)
			}
			tr, _ := e2ekit.SnapTurn(snap, r.ID)
			states = append(states, tr.State)
		}
		// a2a_send's own results name the same two message IDs.
		task, err := c.Kagent().GetTask(ctx, e2ekit.NSKagent, "echo-a", turn1.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, r := range e2ekit.ToolResults(task, "a2a_send") {
			if s, _ := r["message_id"].(string); s != "" {
				ids = append(ids, s)
			}
		}
		slices.Sort(ids)
		want := []string{sends[0].ID, sends[1].ID}
		slices.Sort(want)
		if !slices.Equal(ids, want) {
			t.Fatalf("a2a_send results name message IDs %v, the proxy's send edges are %v", ids, want)
		}
		e2ekit.Record(t, "fan_out", map[string]any{"session": a, "sends": want, "reply_turn_states": states, "trace": turn1.TraceID})
		return nil
	})
}

// envelopeLine is the caller envelope grammar (glossary "caller envelope")
// for kinds send and reply.
var envelopeLine = regexp.MustCompile(`^\[collab\] from agent=(\S+) session=(\S+) kind=(send|reply|channel) message=(\S+)(?: channel=(\S+))?(?: in_reply_to=(\S+) task=(\S+))?$`)

// testEnvelope is e2e: P1/envelope. Every message of a chain, read from the
// forwarder's record (GET /ui/api/messages/{id}), starts with the caller
// envelope: sender Agent and session (agent=external session=- for the
// external entry), kind, message ID, and in_reply_to and task on replies.
func testEnvelope(t *testing.T) {
	c := begin(t)
	ctx := context.Background()
	ch := chainOnce(t, c)
	type want struct {
		edge            liveview.Edge
		agent, session  string
		inReplyTo, task string
		body            string // the exact body after the blank line, "" = not checked
	}
	wants := []want{
		{edge: ch.ext, agent: "external", session: "-", body: ch.text},
		{edge: ch.send, agent: agentA, session: ch.a},
		{edge: ch.reply, agent: agentB, session: ch.b, inReplyTo: ch.send.ID, task: ch.turnB.TaskID},
		{edge: ch.back, agent: agentA, session: ch.a, inReplyTo: ch.ext.ID, task: ch.turnA1.TaskID},
	}
	var lines []string
	for _, w := range wants {
		m, err := c.Proxy().Message(ctx, w.edge.ID)
		if err != nil {
			t.Fatal(err)
		}
		line, rest, found := strings.Cut(m.Text, "\n")
		g := envelopeLine.FindStringSubmatch(line)
		if g == nil {
			t.Fatalf("message %s (%s) does not start with a caller envelope: %q", w.edge.ID, w.edge.Kind, line)
		}
		if g[1] != w.agent || g[2] != w.session || g[3] != w.edge.Kind || g[4] != w.edge.ID || g[5] != "" || g[6] != w.inReplyTo || g[7] != w.task {
			t.Fatalf("message %s envelope %q, want agent=%s session=%s kind=%s message=%s in_reply_to=%q task=%q",
				w.edge.ID, line, w.agent, w.session, w.edge.Kind, w.edge.ID, w.inReplyTo, w.task)
		}
		if !found || !strings.HasPrefix(rest, "\n") {
			t.Fatalf("message %s: no blank line after the envelope: %q", w.edge.ID, m.Text)
		}
		if w.body != "" && rest[1:] != w.body {
			t.Fatalf("message %s body %q, want the request's text %q verbatim", w.edge.ID, rest[1:], w.body)
		}
		if m.TraceID != w.edge.TraceID {
			t.Fatalf("message %s trace %s, its edge's %s", w.edge.ID, m.TraceID, w.edge.TraceID)
		}
		lines = append(lines, line)
	}
	e2ekit.Record(t, "envelopes", lines)
}

// testCreateWaits is e2e: P1/create-waits. a2a_send without session_id
// returns only after CreateSession, always with a session_id: the result
// names the new session (created: true), the proxy's CreateSession call ends
// inside mcp.tool/a2a_send before its a2a.enqueue, and the session is in
// kagent (owner ListSessions) and in the snapshot with its provenance.
func testCreateWaits(t *testing.T) {
	c := begin(t)
	ctx := context.Background()
	ch := chainOnce(t, c)
	sid, _ := ch.result["session_id"].(string)
	created, _ := ch.result["created"].(bool)
	if sid == "" || sid != ch.b || !created {
		t.Fatalf("a2a_send result %v, want session_id %s and created true", ch.result, ch.b)
	}
	tr := waitTrace(t, c, ch.send.TraceID, map[[2]string]int{
		{"kagent-collab", "mcp.tool/a2a_send"}: 1, {"kagent-collab", "kagent.api.v1.SessionService/CreateSession"}: 2,
		{"kagent-collab", "a2a.enqueue"}: 3,
	})
	mcp, _ := tr.One("kagent-collab", "mcp.tool/a2a_send")
	var create, enqueue *e2ekit.Span
	for _, s := range tr.Named("kagent-collab", "kagent.api.v1.SessionService/CreateSession") {
		if tr.IsAncestor(mcp, s) {
			create = s
		}
	}
	for _, s := range tr.Named("kagent-collab", "a2a.enqueue") {
		if s.Parent == mcp.ID {
			enqueue = s
		}
	}
	if create == nil || enqueue == nil {
		t.Fatalf("trace %s: mcp.tool/a2a_send has no CreateSession descendant (%v) or a2a.enqueue child (%v)", tr.ID, create != nil, enqueue != nil)
	}
	if create.End.After(enqueue.Start) || create.End.After(mcp.End) {
		t.Fatalf("trace %s: CreateSession ended %s, after a2a.enqueue started %s or a2a_send ended %s", tr.ID, create.End, enqueue.Start, mcp.End)
	}
	s, ok := e2ekit.SnapSession(ch.snap, sid)
	if !ok || s.Agent != agentB || s.CreatedBy != liveview.CreatedByA2ASend || s.ParentSessionID != ch.a || s.Depth != 1 || s.RootID != ch.a {
		t.Fatalf("snapshot session %+v, want echo-b created by a2a_send, parent %s, depth 1, root %s", s, ch.a, ch.a)
	}
	wantName := "collab: echo-a → echo-b " + ch.send.ID[:8]
	k := c.Kagent()
	var listed *apiv1.Session
	for token, pages := "", 0; pages < 50 && listed == nil; pages++ {
		resp, err := k.Sessions.ListSessions(k.OwnerCtx(ctx), &apiv1.ListSessionsRequest{AllCreators: true,
			Agent: &apiv1.ResourceReference{Namespace: "kagent", Name: "echo-b"}, Page: &apiv1.PageRequest{Limit: 100, PageToken: token}})
		if err != nil {
			t.Fatal(err)
		}
		for _, ls := range resp.GetSessions() {
			if ls.GetId() == sid {
				listed = ls
			}
		}
		if token = resp.GetPage().GetNextPageToken(); token == "" {
			break
		}
	}
	if listed == nil || listed.GetName() != wantName || s.Name != wantName {
		t.Fatalf("session %s: kagent lists %v, snapshot name %q, want %q", sid, listed, s.Name, wantName)
	}
	e2ekit.Record(t, "create", map[string]any{"session": sid, "create_session_ms": create.End.Sub(create.Start).Milliseconds(),
		"a2a_send_ms": mcp.End.Sub(mcp.Start).Milliseconds(), "trace": tr.ID})
}
