//go:build contract

package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/admin"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/reconciler"
	"kagent-collab/proxy/internal/testkit/fakeclock"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
)

// contract: liveview/queue. GET /ui/api/sessions/{id}/queue reads the
// forwarder's queue: the head being retried (attempts > 0) and the messages
// behind it, in order, with sender, preview, enqueue time and trace ID; the
// snapshot's session has the same queueDepth and the retrying flag. Once the
// queue drains the list is empty, and an unknown session is not_found.
func TestLiveviewQueue(t *testing.T) {
	clk := fakeclock.New(time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC))
	fake := fakecontroller.New(t, fakecontroller.WithClock(clk.Now))
	fake.AddAgent(fakecontroller.Agent{Namespace: "kagent", Name: "echo-b", UID: "uid-echo-b"})
	sess := fake.AddSession("kagent", "echo-b", "echo-b-test", fake.OwnerPrincipalID())
	sid := sess.GetId()
	client := newClient(t, fake)

	view := liveview.New(liveview.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	fwd, err := a2a.NewForwarder(ctx, a2a.Deps{Config: config.Defaults().A2A, Controller: client, Sink: view, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	health := admin.NewHealth(admin.HealthOptions{Epoch: view.Epoch(), GrafanaBaseURL: "http://localhost:3000/grafana"})
	admin.Register(mux, admin.Options{View: view, Cache: reconciler.NewStaticCache(), Config: config.Defaults(), Health: health, UI: testUI, Queues: fwd})
	srv := httptest.NewServer(admin.Guard(actorIssuer, mux))
	t.Cleanup(srv.Close)

	if _, _, err := fwd.Provenance().Record(ctx, a2a.SessionRecord{
		SessionID: sid, Agent: "kagent/echo-b", Name: "echo-b-test", CreatedByProxy: true, Root: sid, Role: a2a.RoleExternal,
	}, ""); err != nil {
		t.Fatal(err)
	}
	// Known session, nothing held yet: an empty list.
	if q := getQueue(t, srv.URL, sid); len(q.Items) != 0 || q.SessionID != sid {
		t.Fatalf("empty queue = %+v", q)
	}

	fake.OnSendMessage(fakecontroller.Busy(), fakecontroller.Busy(),
		fakecontroller.Accept(fakecontroller.Completes(time.Second, fakecontroller.TextReply("one"))),
		fakecontroller.Accept(fakecontroller.Completes(time.Second, fakecontroller.TextReply("two"))),
		fakecontroller.Accept(fakecontroller.Completes(time.Second, fakecontroller.TextReply("three"))),
		// the automatic reply to "second" into the caller's session
		fakecontroller.Accept(fakecontroller.Completes(time.Second, fakecontroller.TextReply("thanks"))),
	)
	fake.AddAgent(fakecontroller.Agent{Namespace: "kagent", Name: "echo-a", UID: "uid-echo-a"})
	caller := a2a.Endpoint{Agent: "kagent/echo-a", Session: fake.AddSession("kagent", "echo-a", "echo-a-test", "").GetId()}
	if _, _, err := fwd.Provenance().Record(ctx, a2a.SessionRecord{SessionID: caller.Session, Agent: caller.Agent, Root: caller.Session, Role: a2a.RoleExternal}, ""); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i, body := range []string{"first", "second", "third"} {
		from := a2a.External
		if i == 1 {
			from = caller
		}
		m := a2a.Message{ID: uuid.New(), Kind: a2a.KindSend, From: from, To: a2a.Endpoint{Agent: "kagent/echo-b", Session: sid},
			Body: body, ReplyTo: from, Root: sid}
		if _, err := fwd.Enqueue(ctx, m); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID.String())
	}
	// The head was refused busy once; it and the two behind it are held.
	waitUntil(t, "the retry timer", func() bool { return clk.Timers() == 1 })
	q := getQueue(t, srv.URL, sid)
	if len(q.Items) != 3 {
		t.Fatalf("queue = %+v, want 3 items", q)
	}
	for i, it := range q.Items {
		if it.MessageID != ids[i] || it.Kind != "send" || it.TraceID == "" || len(it.TraceID) != 32 {
			t.Fatalf("item %d = %+v", i, it)
		}
	}
	if q.Items[0].Attempts != 1 || q.Items[1].Attempts != 0 || q.Items[0].Preview != "first" {
		t.Fatalf("items = %+v", q.Items)
	}
	if q.Items[0].From.Actor != liveview.ActorVisualizer || q.Items[1].From.Session != caller.Session || q.Items[1].From.Agent != caller.Agent {
		t.Fatalf("senders = %+v, %+v", q.Items[0].From, q.Items[1].From)
	}
	if s := snapshotSession(t, srv.URL, sid); s.QueueDepth != 3 || !s.Retrying {
		t.Fatalf("snapshot session queueDepth %d retrying %v, want 3 and true", s.QueueDepth, s.Retrying)
	}

	// Second busy, then accepted: the head leaves the queue.
	clk.Advance(3 * time.Second)
	waitUntil(t, "the second retry timer", func() bool { return clk.Timers() == 1 && getQueue(t, srv.URL, sid).Items[0].Attempts == 2 })
	clk.Advance(3 * time.Second)
	waitUntil(t, "the first delivery", func() bool { return len(getQueue(t, srv.URL, sid).Items) == 2 })
	if s := snapshotSession(t, srv.URL, sid); s.QueueDepth != 2 || s.Retrying || s.State != liveview.StateWorking {
		t.Fatalf("after the first delivery: %+v", s)
	}
	// Each turn ends at the watcher's next poll; the queue drains.
	for want := 1; want >= 0; want-- {
		waitUntil(t, "the watcher's poll", func() bool { return clk.Timers() == 1 })
		clk.Advance(2 * time.Second)
		waitUntil(t, "the next delivery", func() bool { return len(getQueue(t, srv.URL, sid).Items) == want })
	}
	if s := snapshotSession(t, srv.URL, sid); s.QueueDepth != 0 {
		t.Fatalf("drained queueDepth = %d", s.QueueDepth)
	}

	resp, body := do(t, http.MethodGet, srv.URL+"/ui/api/sessions/"+uuid.NewString()+"/queue", nil)
	if resp.StatusCode != http.StatusNotFound || decodeError(t, body).Code != admin.CodeNotFound {
		t.Fatalf("unknown session: %d %s", resp.StatusCode, body)
	}
}

func newClient(t *testing.T, fake *fakecontroller.Controller) a2a.Controller {
	t.Helper()
	client, err := kagent.New(kagent.Config{ControllerAddr: fake.Addr(), Owner: staticOwner{token: fake.OwnerToken()}, IdentityTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func getQueue(t *testing.T, base, sid string) liveview.Queue {
	t.Helper()
	resp, body := do(t, http.MethodGet, base+"/ui/api/sessions/"+sid+"/queue", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("queue %s: %d %s", sid, resp.StatusCode, body)
	}
	var q liveview.Queue
	if err := json.Unmarshal(body, &q); err != nil {
		t.Fatal(err)
	}
	if q.Items == nil {
		t.Fatalf("items is null: %s", body)
	}
	return q
}

func snapshotSession(t *testing.T, base, sid string) liveview.Session {
	t.Helper()
	resp, body := do(t, http.MethodGet, base+"/ui/api/snapshot", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("snapshot: %d %s", resp.StatusCode, body)
	}
	var snap liveview.Snapshot
	if err := json.Unmarshal(body, &snap); err != nil {
		t.Fatal(err)
	}
	for _, s := range snap.Sessions {
		if s.ID == sid {
			return s
		}
	}
	t.Fatalf("session %s not in the snapshot", sid)
	return liveview.Session{}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
