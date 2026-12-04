//go:build contract

package a2a_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/liveview"
)

// guardEnv is the forwarder core without a controller: records, provenance
// reported to a recording Sink, and the loop guard.
type guardEnv struct {
	t       *testing.T
	records *a2a.Records
	prov    *a2a.Provenance
	guard   *a2a.LoopGuard
	sink    *recordingSink
}

func newGuardEnv(t *testing.T, cfg config.LoopGuard) *guardEnv {
	records := a2a.NewRecords()
	sink := &recordingSink{}
	return &guardEnv{t: t, records: records, prov: a2a.NewProvenance(records, sink), guard: a2a.NewLoopGuard(cfg, records), sink: sink}
}

var defaultGuard = config.Defaults().A2A.LoopGuard

// externalRoot plays the external entry: a new root session with a running
// turn at hop 0.
func (g *guardEnv) externalRoot(agent string) a2a.Endpoint {
	g.t.Helper()
	id := uuid.NewString()
	if _, _, err := g.prov.Record(context.Background(), a2a.SessionRecord{
		SessionID: id, Agent: ns + "/" + agent, CreatedByProxy: true, Root: id, Role: a2a.RoleExternal,
	}, ""); err != nil {
		g.t.Fatal(err)
	}
	g.records.StartTurn(id, a2a.Turn{MessageID: uuid.NewString(), Root: id, Hop: 0, Deliver: spanContext()})
	return a2a.Endpoint{Agent: ns + "/" + agent, Session: id}
}

// sendNew plays a2a_send without session_id, in the order of a2a.md: chain,
// depth check, fan-out reserved at CreateSession time, provenance. It
// returns the new session, with its turn started as the queue would on an
// accepted delivery.
func (g *guardEnv) sendNew(from a2a.Endpoint, agent string, createFails bool) (a2a.Endpoint, a2a.Message, error) {
	g.t.Helper()
	c := g.guard.Chain(from)
	m := a2a.Message{ID: uuid.New(), Kind: a2a.KindSend, From: from, ReplyTo: from, Body: "go", Hop: c.Hop, Root: c.Root}
	if err := g.guard.CheckDepth(m); err != nil {
		return a2a.Endpoint{}, m, err
	}
	release, err := g.guard.ReserveFanout(c.Root, 1)
	if err != nil {
		return a2a.Endpoint{}, m, err
	}
	if createFails {
		release()
		release() // safe twice
		return a2a.Endpoint{}, m, errors.New("CreateSession failed")
	}
	to := a2a.Endpoint{Agent: ns + "/" + agent, Session: uuid.NewString()}
	if _, _, err := g.prov.Record(context.Background(), a2a.SessionRecord{
		SessionID: to.Session, Agent: to.Agent, CreatedByProxy: true, Parent: from.Session,
		Root: c.Root, Depth: g.prov.ChildDepth(from.Session), Role: a2a.RoleCallee,
	}, ""); err != nil {
		g.t.Fatal(err)
	}
	m.To = to
	if err := m.Validate(); err != nil {
		g.t.Fatal(err)
	}
	g.records.StartTurn(to.Session, a2a.Turn{MessageID: m.ID.String(), Root: m.Root, Hop: m.Hop, Deliver: spanContext()})
	return to, m, nil
}

func spanContext() trace.SpanContext {
	var tid trace.TraceID
	var sid trace.SpanID
	u := uuid.New()
	copy(tid[:], u[:])
	copy(sid[:], u[8:])
	return trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled})
}

func quota(t *testing.T, err error, limit string, value, max int, root string) {
	t.Helper()
	var qe *a2a.QuotaError
	if !errors.As(err, &qe) {
		t.Fatalf("error %v, want a QuotaError", err)
	}
	if qe.Limit != limit || qe.Value != value || qe.Max != max || qe.RootID != root || qe.Code() != "quota_exceeded" {
		t.Fatalf("QuotaError %+v, want limit %s value %d max %d root %s", qe, limit, value, max, root)
	}
	d := qe.Details()
	if len(d) != 3 || d["limit"] != limit || d["value"] != value || d["root_id"] != root {
		t.Fatalf("details %v", d)
	}
}

// contract: a2a/loop-guard. A chain A→B→C… stops at maxDepth + 1 with
// quota_exceeded, details.limit = max_depth. Hop and root are inherited from
// the sender's running turn, and each session's depth is its parent's + 1.
func TestLoopGuardChainStopsAtMaxDepth(t *testing.T) {
	cfg := config.LoopGuard{Enabled: true, MaxDepth: 4, MaxFanoutPerRoot: 64}
	g := newGuardEnv(t, cfg)
	root := g.externalRoot("echo-relay")
	from := root
	for hop := 1; hop <= cfg.MaxDepth; hop++ {
		to, m, err := g.sendNew(from, "echo-relay", false)
		if err != nil {
			t.Fatalf("hop %d refused: %v", hop, err)
		}
		if m.Hop != hop || m.Root != root.Session {
			t.Fatalf("hop %d: message hop %d root %s", hop, m.Hop, m.Root)
		}
		rec, _ := g.records.Session(to.Session)
		if rec.Depth != hop || rec.Parent != from.Session || rec.Root != root.Session || !rec.CreatedByProxy || rec.Role != a2a.RoleCallee {
			t.Fatalf("hop %d: record %+v", hop, rec)
		}
		if rec.View.CreatedBy != liveview.CreatedByA2ASend || rec.View.Depth != hop || rec.View.RootID != root.Session || rec.View.ParentSessionID != from.Session {
			t.Fatalf("hop %d: view %+v", hop, rec.View)
		}
		from = to
	}
	_, _, err := g.sendNew(from, "echo-relay", false)
	quota(t, err, a2a.LimitMaxDepth, cfg.MaxDepth+1, cfg.MaxDepth, root.Session)
	// The refused send created nothing.
	if rr, _ := g.records.Root(root.Session); rr.SessionsCreated != cfg.MaxDepth {
		t.Fatalf("sessions under the root = %d, want %d", rr.SessionsCreated, cfg.MaxDepth)
	}
	// Every created session was reported to the live view before its turn.
	if n := len(sinkOf[liveview.Session](g.sink, "session")); n != cfg.MaxDepth+1 {
		t.Fatalf("%d session events, want %d", n, cfg.MaxDepth+1)
	}
}

// contract: a2a/loop-guard. Creates under one root stop at maxFanoutPerRoot;
// sends to existing sessions don't count; a failed create gives its count
// back; another root has its own count.
func TestLoopGuardFanoutPerRoot(t *testing.T) {
	cfg := config.LoopGuard{Enabled: true, MaxDepth: 8, MaxFanoutPerRoot: 3}
	g := newGuardEnv(t, cfg)
	root := g.externalRoot("pr-reviewer")
	var callee a2a.Endpoint
	for i := range cfg.MaxFanoutPerRoot {
		to, _, err := g.sendNew(root, "echo-b", false)
		if err != nil {
			t.Fatalf("create %d refused: %v", i+1, err)
		}
		callee = to
	}
	_, _, err := g.sendNew(root, "echo-b", false)
	quota(t, err, a2a.LimitMaxFanoutPerRoot, cfg.MaxFanoutPerRoot+1, cfg.MaxFanoutPerRoot, root.Session)

	// A send to an existing session: chain and depth check, no reservation.
	c := g.guard.Chain(root)
	m := a2a.Message{ID: uuid.New(), Kind: a2a.KindSend, From: root, To: callee, ReplyTo: root, Hop: c.Hop, Root: c.Root}
	if err := g.guard.CheckDepth(m); err != nil {
		t.Fatalf("send to an existing session refused: %v", err)
	}
	if rr, _ := g.records.Root(root.Session); rr.SessionsCreated != cfg.MaxFanoutPerRoot {
		t.Fatalf("count %d after a send to an existing session, want %d", rr.SessionsCreated, cfg.MaxFanoutPerRoot)
	}

	// A failed create releases its count.
	g2 := newGuardEnv(t, config.LoopGuard{Enabled: true, MaxDepth: 8, MaxFanoutPerRoot: 1})
	root2 := g2.externalRoot("echo-a")
	if _, _, err := g2.sendNew(root2, "echo-b", true); err == nil || errors.As(err, new(*a2a.QuotaError)) {
		t.Fatalf("failed create: %v", err)
	}
	if rr, _ := g2.records.Root(root2.Session); rr.SessionsCreated != 0 {
		t.Fatalf("count %d after a failed create, want 0", rr.SessionsCreated)
	}
	if _, _, err := g2.sendNew(root2, "echo-b", false); err != nil {
		t.Fatalf("create after a released one refused: %v", err)
	}

	// Channel setup reserves all its sessions at once: it fits or nothing.
	g3 := newGuardEnv(t, config.LoopGuard{Enabled: true, MaxDepth: 8, MaxFanoutPerRoot: 3})
	if _, err := g3.guard.ReserveFanout("writer-root", 4); err == nil {
		t.Fatal("a reservation of 4 under a limit of 3 passed")
	}
	if rr, _ := g3.records.Root("writer-root"); rr.SessionsCreated != 0 {
		t.Fatalf("a refused reservation counted %d", rr.SessionsCreated)
	}
	if _, err := g3.guard.ReserveFanout("writer-root", 3); err != nil {
		t.Fatalf("a reservation of 3 under a limit of 3: %v", err)
	}
}

// contract: a2a/loop-guard. With enabled: false neither limit applies (the
// count still runs, so the records stay true).
func TestLoopGuardOff(t *testing.T) {
	cfg := config.LoopGuard{Enabled: false, MaxDepth: 2, MaxFanoutPerRoot: 2}
	g := newGuardEnv(t, cfg)
	root := g.externalRoot("echo-relay")
	from := root
	for hop := 1; hop <= 5; hop++ {
		to, m, err := g.sendNew(from, "echo-relay", false)
		if err != nil {
			t.Fatalf("hop %d refused with the guard off: %v", hop, err)
		}
		if m.Hop != hop {
			t.Fatalf("hop %d: message hop %d", hop, m.Hop)
		}
		from = to
	}
	if rr, _ := g.records.Root(root.Session); rr.SessionsCreated != 5 {
		t.Fatalf("count %d, want 5", rr.SessionsCreated)
	}
}

// contract: a2a/loop-guard. A reply at (and past) the depth limit is still
// built and never checked; it carries the hop and root of the message it
// answers.
func TestLoopGuardReplyNotChecked(t *testing.T) {
	cfg := config.LoopGuard{Enabled: true, MaxDepth: 2, MaxFanoutPerRoot: 64}
	g := newGuardEnv(t, cfg)
	root := g.externalRoot("echo-a")
	b, _, err := g.sendNew(root, "echo-b", false)
	if err != nil {
		t.Fatal(err)
	}
	_, m2, err := g.sendNew(b, "echo-c", false)
	if err != nil || m2.Hop != cfg.MaxDepth {
		t.Fatalf("send at the limit: hop %d, %v", m2.Hop, err)
	}
	reply, err := a2a.NewReply(m2, "task-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Hop != m2.Hop || reply.Root != m2.Root || reply.To != b {
		t.Fatalf("reply hop %d root %s to %+v", reply.Hop, reply.Root, reply.To)
	}
	if err := reply.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := g.guard.CheckDepth(reply); err != nil {
		t.Fatalf("reply checked: %v", err)
	}
	past := reply
	past.Hop = cfg.MaxDepth + 5
	if err := g.guard.CheckDepth(past); err != nil {
		t.Fatalf("reply past the limit checked: %v", err)
	}
}

// contract: a2a/loop-guard. A sender with no running turn tracked by the
// proxy (a kagent UI chat) sends at hop 1 and becomes the root; the external
// entry is hop 0 with the root left to its target.
func TestLoopGuardChainBase(t *testing.T) {
	g := newGuardEnv(t, defaultGuard)
	chat := a2a.Endpoint{Agent: ns + "/echo-a", Session: uuid.NewString()}
	if c := g.guard.Chain(chat); c.Hop != 1 || c.Root != chat.Session {
		t.Fatalf("chain from an untracked session = %+v", c)
	}
	if c := g.guard.Chain(a2a.External); c != (a2a.Chain{}) {
		t.Fatalf("chain from the external entry = %+v", c)
	}
	// Once the turn ends, the session's sends start a new chain.
	root := g.externalRoot("echo-a")
	t1, _ := g.records.Turn(root.Session)
	g.records.EndTurn(root.Session, t1.Deliver)
	if c := g.guard.Chain(root); c.Hop != 1 || c.Root != root.Session {
		t.Fatalf("chain after the turn ended = %+v", c)
	}
}
