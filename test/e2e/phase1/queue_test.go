//go:build e2e

package phase1

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"

	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/test/e2e/e2ekit"
)

// nextDeliveryGap is how soon after the watcher saw a turn end the next held
// message must be accepted: the queue sends it at once (a2a.md "Per-session
// inbound queue"), so the gap is one SendMessage (about 0.5 s) plus slack,
// well under the 3 s busy retry.
const nextDeliveryGap = 2 * time.Second

// testQueueOrder is e2e: P1/queue-order. Three sends to one busy session give
// three deliveries in send order, at least one busy retry, none dropped, and
// each next delivery as soon as the watcher sees the previous turn end.
//
// The session is made busy by a turn the proxy did not start: a SendMessage
// straight to the controller through kagent-edge (as the owner), so the
// proxy's first attempt meets kagent's busy signal and retries every 3 s.
// Messages 2 and 3 then wait for the proxy's own turns to end. Everything
// asserted is the proxy's (edges, turns, its queue, SSE), so nothing retries.
func testQueueOrder(t *testing.T) {
	c := begin(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := c.Proxy()
	k := c.Kagent()

	// An echo-b session the proxy knows.
	first, err := c.RunTurn("echo-b", "Answer with one word: ready.")
	if err != nil {
		t.Fatal(err)
	}
	sid := first.SessionID

	events, err := p.Events(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// The outside turn: echo-b calls collab_whoami, a turn of two model calls.
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "SendMessage", "params": map[string]any{
		"message": map[string]any{"messageId": uuid.NewString(), "role": "ROLE_USER", "contextId": sid,
			"parts": []any{map[string]any{"text": "Call the collab_whoami tool."}}},
		"configuration": map[string]any{"returnImmediately": true}}})
	var res struct {
		Task *a2a.Task `json:"task"`
	}
	rpcErr, err := e2ekit.RPC(ctx, k.AgentURL("kagent", "echo-b"), k.A2AHeaders(), body, &res)
	if err != nil || rpcErr != nil || res.Task == nil {
		t.Fatalf("outside SendMessage through kagent-edge: %v %v", rpcErr, err)
	}

	// Three sends through the external entry into the busy session.
	var sent []*e2ekit.Sent
	for i := 1; i <= 3; i++ {
		s, rpcErr, err := p.Send(ctx, "kagent", "echo-b", fmt.Sprintf("Answer with one word: q%d.", i), sid)
		if err != nil || rpcErr != nil {
			t.Fatalf("send %d: %v %v", i, rpcErr, err)
		}
		sent = append(sent, s)
	}
	var mu sync.Mutex // guards outsideEnd, maxDepth, retrying
	outsideEnd := time.Time{}
	go func() {
		_ = e2ekit.Eventually(ctx, stepTimeout, time.Second, func() error {
			task, err := k.GetTask(ctx, "kagent", "echo-b", string(res.Task.ID))
			if err != nil {
				return err
			}
			if !task.Status.State.Terminal() {
				return fmt.Errorf("outside task %s", task.Status.State)
			}
			mu.Lock()
			outsideEnd = time.Now()
			mu.Unlock()
			return nil
		})
	}()

	// SSE: the session's queue depth and retrying flag as they change.
	maxDepth, retrying := 0, false
	go func() {
		for ev := range events {
			if ev.Event != liveview.EventSession {
				continue
			}
			var s liveview.Session
			if json.Unmarshal(ev.Data, &s) != nil || s.ID != sid {
				continue
			}
			mu.Lock()
			if s.QueueDepth > maxDepth {
				maxDepth = s.QueueDepth
			}
			retrying = retrying || s.Retrying
			mu.Unlock()
		}
	}()

	snap, err := p.WaitSnapshot(ctx, stepTimeout, func(s *liveview.Snapshot) error {
		for i, m := range sent {
			if tr, ok := e2ekit.SnapTurn(s, m.MessageID); !ok || tr.End == nil {
				return fmt.Errorf("the turn of send %d (%s) has not ended", i+1, m.MessageID)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var edges []liveview.Edge
	var turns []liveview.Turn
	for i, m := range sent {
		e, ok := e2ekit.SnapEdge(snap, m.MessageID)
		if !ok || e.Status != liveview.StatusDelivered || e.To.Session != sid {
			t.Fatalf("send %d (%s): edge %+v, want delivered to %s", i+1, m.MessageID, e, sid)
		}
		tr, _ := e2ekit.SnapTurn(snap, m.MessageID)
		c.Action(tr.TraceID)
		edges, turns = append(edges, e), append(turns, tr)
	}
	// At least one busy retry: the first send met the outside turn.
	if edges[0].Attempts < 2 {
		t.Fatalf("send 1 was accepted on attempt %d; the outside turn should have made it retry at least once", edges[0].Attempts)
	}
	// Send order, and each next delivery at once after the previous turn end.
	var gaps []int64
	for i := 1; i < 3; i++ {
		prevEnd, start := time.Time(*turns[i-1].End), time.Time(turns[i].Start)
		if !start.After(prevEnd) {
			t.Fatalf("send %d's turn started %s, before send %d's turn ended %s", i+1, start, i, prevEnd)
		}
		if gap := start.Sub(prevEnd); gap > nextDeliveryGap {
			t.Fatalf("send %d was accepted %s after send %d's turn ended, want ≤ %s (sent at once on turn end)", i+1, gap, i, nextDeliveryGap)
		}
		gaps = append(gaps, start.Sub(prevEnd).Milliseconds())
		if !time.Time(*edges[i].DeliveredAt).After(time.Time(*edges[i-1].DeliveredAt)) {
			t.Fatalf("send %d delivered before send %d", i+1, i)
		}
	}
	// None dropped, nothing left held.
	q, err := p.Queue(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Items) != 0 {
		t.Fatalf("session %s still holds %d messages", sid, len(q.Items))
	}
	if s, _ := e2ekit.SnapSession(snap, sid); s.QueueDepth != 0 {
		t.Fatalf("session %s queueDepth %d after the run", sid, s.QueueDepth)
	}
	positions := []int{sent[0].Position, sent[1].Position, sent[2].Position}
	cancel()
	mu.Lock()
	defer mu.Unlock()
	e2ekit.Record(t, "queue", map[string]any{"session": sid, "attempts": []int{edges[0].Attempts, edges[1].Attempts, edges[2].Attempts},
		"queue_positions": positions, "queued": []bool{sent[0].Queued, sent[1].Queued, sent[2].Queued},
		"turn_end_to_next_delivery_ms": gaps, "sse_max_queue_depth": maxDepth, "sse_retrying_seen": retrying,
		"outside_task_end_to_first_delivery_ms": time.Time(turns[0].Start).Sub(outsideEnd).Milliseconds()})
}
