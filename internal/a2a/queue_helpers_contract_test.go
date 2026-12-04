//go:build contract

package a2a_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	a2ago "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/telemetry"
	"kagent-collab/proxy/internal/testkit/fakeclock"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

// t0 is where every queue test's fake clock starts.
var t0 = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// sendCall is one SendMessage the forwarder made: the fake clock's time and
// the A2A message ID.
type sendCall struct {
	At time.Time
	ID string
}

// timedCtrl wraps the real kagent client and records, per SendMessage, the
// fake clock's time and, per target session, how many sends were in flight at
// once (maxInflight is the most for any one session).
type timedCtrl struct {
	a2a.Controller
	clk *fakeclock.Clock

	mu          sync.Mutex
	inflight    map[string]int
	maxInflight int
	sends       []sendCall
}

func (c *timedCtrl) SendMessage(ctx context.Context, namespace, agent string, msg *a2ago.Message) (*a2ago.Task, error) {
	c.mu.Lock()
	if c.inflight == nil {
		c.inflight = map[string]int{}
	}
	c.inflight[msg.ContextID]++
	c.maxInflight = max(c.maxInflight, c.inflight[msg.ContextID])
	c.sends = append(c.sends, sendCall{At: c.clk.Now(), ID: msg.ID})
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.inflight[msg.ContextID]--
		c.mu.Unlock()
	}()
	return c.Controller.SendMessage(ctx, namespace, agent, msg)
}

func (c *timedCtrl) calls() []sendCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]sendCall(nil), c.sends...)
}

// qenv is the forwarder on its own, wired to the fakecontroller through the
// real kagent client (owner credential), with one fake clock driving the
// queue's retry timer, the watcher's poll and the fake's scripted tasks, a
// recording Sink, and spans and log events recorded through the OTel
// globals (tests using it don't run in parallel).
type qenv struct {
	t      *testing.T
	clk    *fakeclock.Clock
	fake   *fakecontroller.Controller
	client *kagent.Client
	ctrl   *timedCtrl
	fwd    *a2a.Forwarder
	sink   *recordingSink
	spans  *spanrecorder.Recorder
	cfg    config.Config
}

func newQueueEnv(t *testing.T, mod func(*config.Config)) *qenv {
	t.Helper()
	cfg, err := config.Parse([]byte("phase: 1\n"))
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	if mod != nil {
		mod(&cfg)
	}
	e := &qenv{t: t, cfg: cfg, sink: &recordingSink{}, clk: fakeclock.New(t0)}
	e.spans = spanrecorder.New(t)
	e.spans.Install(t)
	prevLog := slog.Default()
	slog.SetDefault(telemetry.NewLogger(e.spans.LoggerProvider, io.Discard))
	t.Cleanup(func() { slog.SetDefault(prevLog) })

	e.fake = fakecontroller.New(t, fakecontroller.WithClock(e.clk.Now))
	e.fake.AddAgent(fakecontroller.Agent{Namespace: ns, Name: "echo-a"})
	e.fake.AddAgent(fakecontroller.Agent{Namespace: ns, Name: "echo-b"})
	path := t.TempDir() + "/token"
	if err := os.WriteFile(path, []byte(fakecontroller.DefaultOwnerToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	owner, err := identity.NewTokenFileOwner(path)
	if err != nil {
		t.Fatalf("NewTokenFileOwner: %v", err)
	}
	e.client, err = kagent.New(kagent.Config{ControllerAddr: e.fake.Addr(), Owner: owner, IdentityTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("kagent.New: %v", err)
	}
	t.Cleanup(func() { _ = e.client.Close() })
	e.ctrl = &timedCtrl{Controller: e.client, clk: e.clk}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	e.fwd, err = a2a.NewForwarder(ctx, a2a.Deps{Config: cfg.A2A, Controller: e.ctrl, Sink: e.sink, Clock: e.clk})
	if err != nil {
		t.Fatalf("NewForwarder: %v", err)
	}
	return e
}

// session adds a session of agent to the fake and records it as a root the
// external entry created, as the entry does before its first enqueue.
func (e *qenv) session(agent string) string {
	e.t.Helper()
	s := e.fake.AddSession(ns, agent, agent+"-test", e.fake.OwnerPrincipalID())
	if _, _, err := e.fwd.Provenance().Record(context.Background(), a2a.SessionRecord{
		SessionID: s.GetId(), Agent: ns + "/" + agent, Name: agent + "-test", CreatedByProxy: true,
		Root: s.GetId(), Role: a2a.RoleExternal,
	}, ""); err != nil {
		e.t.Fatal(err)
	}
	return s.GetId()
}

// send builds a kind=send message from `from` to session `to` of echo-b.
func sendMsg(from a2a.Endpoint, to, body string) a2a.Message {
	hop := 0
	if !from.IsExternal() {
		hop = 1
	}
	return a2a.Message{
		ID: uuid.New(), Kind: a2a.KindSend, From: from, To: a2a.Endpoint{Agent: ns + "/echo-b", Session: to},
		Body: body, ReplyTo: from, Hop: hop, Root: to,
	}
}

func (e *qenv) enqueue(ctx context.Context, m a2a.Message) int {
	e.t.Helper()
	pos, err := e.fwd.Enqueue(ctx, m)
	if err != nil {
		e.t.Fatalf("Enqueue: %v", err)
	}
	return pos
}

// waitFor polls cond in real time for up to 10 s.
func (e *qenv) waitFor(what string, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	e.t.Fatalf("timed out waiting for %s; sink: %v", what, e.sink.kinds())
}

// waitSends waits until the forwarder has made n SendMessage calls.
func (e *qenv) waitSends(n int) {
	e.t.Helper()
	e.waitFor(fmt.Sprintf("%d sends", n), func() bool { return len(e.ctrl.calls()) >= n })
}

// lastEdge is the newest upsert of one edge, and whether there is one.
func (e *qenv) lastEdge(id string) (liveview.Edge, bool) {
	var out liveview.Edge
	found := false
	for _, ed := range sinkOf[liveview.Edge](e.sink, "edge") {
		if ed.ID == id {
			out, found = ed, true
		}
	}
	return out, found
}

// waitEdge waits until the edge reaches status.
func (e *qenv) waitEdge(id, status string) liveview.Edge {
	e.t.Helper()
	var ed liveview.Edge
	e.waitFor("edge "+id+" "+status, func() bool {
		var ok bool
		ed, ok = e.lastEdge(id)
		return ok && ed.Status == status
	})
	return ed
}

// waitTurnStart waits for the turn event that starts a turn for message id.
func (e *qenv) waitTurnStart(id string) liveview.Turn {
	e.t.Helper()
	var tr liveview.Turn
	e.waitFor("turn start of "+id, func() bool {
		for _, x := range sinkOf[liveview.Turn](e.sink, "turn") {
			if x.MessageID == id && x.End == nil {
				tr = x
				return true
			}
		}
		return false
	})
	return tr
}

// waitReplyDelivered waits until an automatic reply has been delivered into
// session to.
func (e *qenv) waitReplyDelivered(to string) {
	e.t.Helper()
	e.waitFor("a reply delivered to "+to, func() bool {
		for _, ed := range sinkOf[liveview.Edge](e.sink, "edge") {
			if ed.Kind == liveview.KindReply && ed.To.Session == to && ed.Status == liveview.StatusDelivered {
				return true
			}
		}
		return false
	})
}

// lastSession is the newest upsert of one session.
func (e *qenv) lastSession(id string) liveview.Session {
	var out liveview.Session
	for _, s := range sinkOf[liveview.Session](e.sink, "session") {
		if s.ID == id {
			out = s
		}
	}
	return out
}

// sentIDs are the A2A message IDs of the SendMessage requests the fake got
// for echo-b (the target of every queue test), in order. Automatic replies
// to a calling echo-a session are left out.
func (e *qenv) sentIDs() []string {
	var out []string
	for _, r := range e.fake.RequestsFor(fakecontroller.MethodSendMessage) {
		if r.Path != "/agents/"+ns+"/echo-b" {
			continue
		}
		var p struct {
			Message struct {
				ID string `json:"messageId"`
			} `json:"message"`
		}
		_ = json.Unmarshal(r.Body.(json.RawMessage), &p)
		out = append(out, p.Message.ID)
	}
	return out
}
