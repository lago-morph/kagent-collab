//go:build e2e

package phase0

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/test/e2e/e2ekit"
)

// testCreateThenSend is e2e: P0/create-then-send: the proxy's external entry
// creates a session (gRPC CreateSession), then sends to it; a second request
// with that contextId goes to the same session. The session is visible to the
// owner in kagent ListSessions with its readable name, the live view streams
// it, and both tasks reach a terminal state. Every assertion is proxy-side or
// kagent-side, so nothing retries.
func testCreateThenSend(t *testing.T) {
	c := e2ekit.Begin(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := c.Proxy()
	events, err := p.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}

	first, rpcErr, err := p.Send(ctx, "kagent", "echo-b", "Answer with one word: first.", "")
	if err != nil || rpcErr != nil {
		t.Fatalf("external entry, no contextId: %v %v", rpcErr, err)
	}
	turn1, err := p.WaitTurn(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	c.Action(turn1.TraceID)
	wantName := "echo-b-" + first.MessageID[:8]
	if turn1.Session.ID != first.SessionID || turn1.Session.Name != wantName || turn1.Session.Agent != "kagent/echo-b" || turn1.Session.CreatedBy != "visualizer" {
		t.Fatalf("snapshot session = %+v, want id %s name %s agent kagent/echo-b created by visualizer", turn1.Session, first.SessionID, wantName)
	}

	// The trace: CreateSession ends before the delivery starts.
	tr, err := c.Tempo().Wait(ctx, turn1.TraceID, 30*time.Second, func(tr *e2ekit.Trace) error {
		if len(tr.Named("kagent-collab", "a2a.deliver")) == 0 || len(tr.Named("kagent-collab", "kagent.api.v1.SessionService/CreateSession")) == 0 {
			return fmt.Errorf("no CreateSession or a2a.deliver yet")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	create, _ := tr.One("kagent-collab", "kagent.api.v1.SessionService/CreateSession")
	deliver, _ := tr.One("kagent-collab", "a2a.deliver")
	if create == nil || deliver == nil || create.End.After(deliver.Start) {
		t.Fatalf("trace %s: CreateSession %v must end before a2a.deliver %v starts", tr.ID, create, deliver)
	}

	// Send again into the same session.
	second, rpcErr, err := p.Send(ctx, "kagent", "echo-b", "Answer with one word: second.", first.SessionID)
	if err != nil || rpcErr != nil {
		t.Fatalf("external entry with contextId: %v %v", rpcErr, err)
	}
	if second.SessionID != first.SessionID || second.MessageID == first.MessageID {
		t.Fatalf("second send went to session %s message %s, want session %s and a new message", second.SessionID, second.MessageID, first.SessionID)
	}
	turn2, err := p.WaitTurn(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if turn2.TaskID == turn1.TaskID {
		t.Fatalf("second send ran in task %s again, want a new task", turn2.TaskID)
	}
	c.Action(turn2.TraceID)

	// The owner sees the session in ListSessions, with its readable name.
	k := c.Kagent()
	var listed *apiv1.Session
	for token, pages := "", 0; pages < 50; pages++ {
		resp, err := k.Sessions.ListSessions(k.OwnerCtx(ctx), &apiv1.ListSessionsRequest{AllCreators: true,
			Agent: &apiv1.ResourceReference{Namespace: "kagent", Name: "echo-b"}, Page: &apiv1.PageRequest{Limit: 100, PageToken: token}})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range resp.GetSessions() {
			if s.GetId() == first.SessionID {
				listed = s
			}
		}
		token = resp.GetPage().GetNextPageToken()
		if listed != nil || token == "" {
			break
		}
	}
	if listed == nil {
		t.Fatalf("owner ListSessions does not list session %s", first.SessionID)
	}
	if listed.GetName() != wantName || listed.GetCreator() != k.OwnerPrincipalID(t) {
		t.Fatalf("listed session name %q creator %q, want %q and the owner", listed.GetName(), listed.GetCreator(), wantName)
	}

	// Both tasks terminal, as the owner reads them.
	for _, tk := range []string{turn1.TaskID, turn2.TaskID} {
		task, err := k.GetTask(ctx, "kagent", "echo-b", tk)
		if err != nil {
			t.Fatal(err)
		}
		if !task.Status.State.Terminal() {
			t.Fatalf("task %s is %s after the watcher saw it end", tk, task.Status.State)
		}
	}

	// The live view streamed the session and both turns' ends.
	seenSession, turnEnds := false, map[string]bool{}
	deadline := time.After(5 * time.Second)
	for !(seenSession && turnEnds[turn1.TaskID] && turnEnds[turn2.TaskID]) {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatal("SSE stream ended")
			}
			var d struct {
				ID      string          `json:"id"`
				Session string          `json:"session"`
				TaskID  string          `json:"taskId"`
				End     json.RawMessage `json:"end"`
			}
			_ = json.Unmarshal(ev.Data, &d)
			switch {
			case ev.Event == "session" && d.ID == first.SessionID:
				seenSession = true
			case ev.Event == "turn" && d.Session == first.SessionID && len(d.End) > 0 && string(d.End) != "null":
				turnEnds[d.TaskID] = true
			}
		case <-deadline:
			t.Fatalf("SSE: session event %v, turn ends %v", seenSession, turnEnds)
		}
	}
	e2ekit.Record(t, "session", map[string]any{"id": first.SessionID, "name": listed.GetName(), "states": []string{turn1.State, turn2.State},
		"traces": []string{turn1.TraceID, turn2.TraceID}, "create_ms": create.End.Sub(create.Start).Milliseconds()})
}
