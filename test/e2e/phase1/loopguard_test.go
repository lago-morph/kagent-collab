//go:build e2e

package phase1

import (
	"context"
	"fmt"
	"testing"
	"time"

	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/test/e2e/e2ekit"
)

// The cluster's loop guard (deploy/manifests/collab/config/config.yaml,
// plans/phase-1.md owner decision 2).
const (
	maxDepth   = 4
	relayStart = 6
	agentRelay = "kagent/echo-relay"
	// relayTimeout covers five echo-relay turns, one after another.
	relayTimeout = 4 * time.Minute
)

// testLoopGuard is e2e: P1/loop-guard. echo-relay with {"relay": 6} through
// the external entry relays to itself one hop per turn: hops 1 to 4 are
// delivered, and the send at hop 5 is refused with quota_exceeded,
// limit max_depth, found as a refused edge in the snapshot. Nothing is
// created at depth 5.
//
// Whether the chain gets that far is up to the model (each turn must call
// a2a_send), so a chain that stops early is retried once. The refusal and
// the provenance are the proxy's. The reply turns of echo-relay are not
// checked: they carry the callee's tool parts verbatim and kagent's Go ADK
// fails them (bead kc-dtf.17).
func testLoopGuard(t *testing.T) {
	c := begin(t)
	ctx := context.Background()
	p := c.Proxy()
	e2ekit.ModelRetry(t, "echo-relay relays to the loop guard", func(int) error {
		sent, rpcErr, err := p.Send(ctx, e2ekit.NSKagent, "echo-relay", fmt.Sprintf(`{"relay": %d}`, relayStart), "")
		if err != nil || rpcErr != nil {
			t.Fatalf("external entry: %v %v", rpcErr, err)
		}
		root := sent.SessionID
		var refused liveview.Edge
		snap, err := p.WaitSnapshot(ctx, relayTimeout, func(s *liveview.Snapshot) error {
			for _, e := range s.Edges {
				if e.Status == liveview.StatusRefused && e.LoopGuard != nil && e.LoopGuard.RootID == root {
					refused = e
					return nil
				}
			}
			return fmt.Errorf("no refused edge under root %s yet (deepest session %d)", root, deepest(s, root))
		})
		if err != nil {
			// The chain stopped before the guard: a turn didn't relay.
			return err
		}
		if tr, ok := e2ekit.SnapTurn(snap, sent.MessageID); ok {
			c.Action(tr.TraceID)
		}
		lg := refused.LoopGuard
		if refused.Kind != liveview.KindSend || refused.From.Agent != agentRelay || refused.To.Agent != agentRelay || refused.To.Session != "" ||
			lg.Limit != liveview.LimitMaxDepth || lg.Value != maxDepth+1 || lg.Max != maxDepth {
			t.Fatalf("refused edge %+v loopGuard %+v, want a send from and to echo-relay with no target session, max_depth, value %d, max %d",
				refused, *lg, maxDepth+1, maxDepth)
		}
		from, ok := e2ekit.SnapSession(snap, refused.From.Session)
		if !ok || from.Depth != maxDepth {
			t.Fatalf("the refused send came from session %+v, want depth %d", from, maxDepth)
		}
		// Hops 1..4: each a delivered send into a session at that depth,
		// created by a2a_send under the root, its parent one hop up.
		byID := map[string]liveview.Session{}
		for _, s := range snap.Sessions {
			if s.RootID == root {
				byID[s.ID] = s
			}
		}
		hops := map[int]string{}
		for _, e := range snap.Edges {
			to, ok := byID[e.To.Session]
			if e.Kind != liveview.KindSend || !ok || to.Depth == 0 {
				continue
			}
			if e.Status != liveview.StatusDelivered || to.CreatedBy != liveview.CreatedByA2ASend || to.Agent != agentRelay {
				t.Fatalf("hop %d: edge %+v into session %+v, want delivered into an echo-relay session created by a2a_send", to.Depth, e, to)
			}
			if parent := byID[to.ParentSessionID]; parent.Depth != to.Depth-1 || e.From.Session != to.ParentSessionID {
				t.Fatalf("hop %d: session %s parent %s at depth %d, sent from %s", to.Depth, to.ID, to.ParentSessionID, parent.Depth, e.From.Session)
			}
			hops[to.Depth] = e.ID
		}
		for d := 1; d <= maxDepth; d++ {
			if hops[d] == "" {
				t.Fatalf("no delivered send at hop %d under root %s (hops %v)", d, root, hops)
			}
		}
		if d := deepest(snap, root); d != maxDepth {
			t.Fatalf("the deepest session under root %s is at depth %d, want %d", root, d, maxDepth)
		}
		e2ekit.Record(t, "loop_guard", map[string]any{"root": root, "refused": refused.ID, "limit": lg.Limit, "value": lg.Value,
			"max": lg.Max, "sessions_under_root": len(byID), "trace": refused.TraceID})
		return nil
	})
}

// deepest is the largest depth of a session under root.
func deepest(s *liveview.Snapshot, root string) int {
	d := -1
	for _, ss := range s.Sessions {
		if ss.RootID == root && ss.Depth > d {
			d = ss.Depth
		}
	}
	return d
}
