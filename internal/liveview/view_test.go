package liveview

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// unit: liveview/reducers

func TestReducersUpsertByID(t *testing.T) {
	v := New(Options{})
	v.Session(Session{ID: "s1", Agent: "kagent/echo-a", State: StateStarting})
	v.Session(Session{ID: "s2", Agent: "kagent/echo-b", State: StateStarting})
	v.Session(Session{ID: "s1", Agent: "kagent/echo-a", State: StateWorking, QueueDepth: 2})

	v.Edge(Edge{ID: "m1", Kind: KindSend, Status: StatusQueued})
	v.Edge(Edge{ID: "m1", Kind: KindSend, Status: StatusDelivered, Attempts: 2})

	v.Turn(Turn{Session: "s1", TaskID: "t1", State: "TASK_STATE_WORKING"})
	v.Turn(Turn{Session: "s2", TaskID: "t1", State: "TASK_STATE_WORKING"}) // same task ID, other session
	v.Turn(Turn{Session: "s1", TaskID: "t1", State: "TASK_STATE_COMPLETED", End: Now().Ptr()})

	v.Trace(RecentTrace{TraceID: "a", Root: "POST /agents/kagent/echo-a"})
	v.Trace(RecentTrace{TraceID: "a", Root: "POST /agents/kagent/echo-a", Error: true})

	snap := v.Snapshot()
	if snap.Seq != 10 {
		t.Fatalf("seq = %d, want 10 (one per Sink call)", snap.Seq)
	}
	if len(snap.Sessions) != 2 || snap.Sessions[0].ID != "s1" || snap.Sessions[0].State != StateWorking || snap.Sessions[0].QueueDepth != 2 {
		t.Fatalf("sessions = %+v, want s1 updated in place, then s2", snap.Sessions)
	}
	if len(snap.Edges) != 1 || snap.Edges[0].Status != StatusDelivered || snap.Edges[0].Attempts != 2 {
		t.Fatalf("edges = %+v", snap.Edges)
	}
	if len(snap.Turns) != 2 || snap.Turns[0].State != "TASK_STATE_COMPLETED" || snap.Turns[0].End == nil || snap.Turns[1].Session != "s2" {
		t.Fatalf("turns = %+v, want upsert by session+taskId", snap.Turns)
	}
	if len(snap.RecentTraces) != 1 || !snap.RecentTraces[0].Error {
		t.Fatalf("recentTraces = %+v", snap.RecentTraces)
	}
}

func TestReducersReplaceWhole(t *testing.T) {
	v := New(Options{})
	v.KV(KvStoreView{Store: "kagent/pr-tips", Revision: 1, Entries: []KVEntry{{Key: "a", Value: "1"}}})
	v.KV(KvStoreView{Store: "kagent/incident-registry", Revision: 1})
	v.KV(KvStoreView{Store: "kagent/pr-tips", Revision: 2})
	v.Objects([]ObjectEntry{{Object: "x"}, {Object: "y"}})
	v.Objects([]ObjectEntry{{Object: "z"}})
	a := "s-a"
	v.Caches(DemoCaches{Repos: map[string]*string{"A": &a, "B": nil}, Responders: map[string]*string{}})
	a = "changed after the call"
	v.Policy(Policy{A2A: "enforce", Channel: "open", KV: "open", Object: "open"})
	v.Warning(Warning{Code: "collab.policy.invalid", Message: "bad"})
	v.Warning(Warning{Code: "collab.policy.invalid", Message: "bad again"})
	v.Review(Review{ID: "r1", Repo: "A", PR: 1})
	v.Denial(Denial{ID: "d1", Verb: "send"})

	snap := v.Snapshot()
	if len(snap.KV) != 2 || snap.KV[0].Store != "kagent/pr-tips" || snap.KV[0].Revision != 2 || snap.KV[0].Entries == nil || len(snap.KV[0].Entries) != 0 {
		t.Fatalf("kv = %+v, want pr-tips replaced in place with [] entries", snap.KV)
	}
	if len(snap.Objects) != 1 || snap.Objects[0].Object != "z" {
		t.Fatalf("objects = %+v", snap.Objects)
	}
	if got := snap.Caches.Repos["A"]; got == nil || *got != "s-a" {
		t.Fatalf("caches.repos.A = %v, want the value at the call", got)
	}
	if snap.Policy.A2A != "enforce" || len(snap.Warnings) != 2 || len(snap.Reviews) != 1 || len(snap.Denials) != 1 {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestReducersCaps(t *testing.T) {
	v := New(Options{})
	for i := range MaxEdges + 5 {
		id := fmt.Sprint(i)
		v.Message(Message{ID: id, Text: "text " + id})
		v.Edge(Edge{ID: id})
		v.Turn(Turn{Session: "s", TaskID: id})
	}
	for i := range MaxRecentTraces + 3 {
		v.Trace(RecentTrace{TraceID: fmt.Sprint(i)})
	}
	snap := v.Snapshot()
	if len(snap.Edges) != MaxEdges || snap.Edges[0].ID != "5" || snap.Edges[MaxEdges-1].ID != fmt.Sprint(MaxEdges+4) {
		t.Fatalf("edges: %d, first %s, want the newest %d, oldest dropped first", len(snap.Edges), snap.Edges[0].ID, MaxEdges)
	}
	if len(snap.Turns) != MaxTurns || snap.Turns[0].TaskID != "5" {
		t.Fatalf("turns: %d, first %s", len(snap.Turns), snap.Turns[0].TaskID)
	}
	if _, ok := v.GetMessage("4"); ok {
		t.Fatal("message 4 should have been dropped")
	}
	if m, ok := v.GetMessage("5"); !ok || m.Text != "text 5" {
		t.Fatalf("message 5 = %+v %v", m, ok)
	}
	if len(snap.RecentTraces) != MaxRecentTraces || snap.RecentTraces[0].TraceID != "3" {
		t.Fatalf("recentTraces: %d, first %s", len(snap.RecentTraces), snap.RecentTraces[0].TraceID)
	}
	// An upsert of a kept edge doesn't move it or drop another.
	v.Edge(Edge{ID: "5", Status: StatusDelivered})
	snap = v.Snapshot()
	if len(snap.Edges) != MaxEdges || snap.Edges[0].ID != "5" || snap.Edges[0].Status != StatusDelivered {
		t.Fatalf("after upsert: %d, first %+v", len(snap.Edges), snap.Edges[0])
	}
}

func TestSnapshotEmptyListsAreArrays(t *testing.T) {
	snap := New(Options{}).Snapshot()
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	// The only nulls are the uncached repos (DemoCaches: null = no session).
	if strings.Count(string(raw), "null") != 2 || !strings.Contains(string(raw), `"repos":{"A":null,"B":null}`) {
		t.Fatalf("empty snapshot has a null list: %s", raw)
	}
	if snap.Seq != 0 || len(snap.Epoch) != 16 || strings.Contains(snap.Epoch, ".") {
		t.Fatalf("epoch %q seq %d", snap.Epoch, snap.Seq)
	}
	if New(Options{}).Epoch() == snap.Epoch {
		t.Fatal("two views share an epoch")
	}
}

func TestSnapshotSeqMatchesContents(t *testing.T) {
	v := New(Options{})
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			for i := range 200 {
				v.Edge(Edge{ID: fmt.Sprintf("%d-%d", w, i)})
			}
		})
	}
	for range 50 {
		snap := v.Snapshot()
		if uint64(len(snap.Edges)) != snap.Seq {
			t.Fatalf("snapshot seq %d but %d edges", snap.Seq, len(snap.Edges))
		}
	}
	wg.Wait()
}

func TestPreview(t *testing.T) {
	if got := Preview("short"); got != "short" {
		t.Fatalf("Preview = %q", got)
	}
	long := strings.Repeat("ä", PreviewChars+10)
	if got := Preview(long); len([]rune(got)) != PreviewChars {
		t.Fatalf("Preview runes = %d, want %d", len([]rune(got)), PreviewChars)
	}
}

func TestDisplayTextJoinsTextPartsOnly(t *testing.T) {
	parts := []*a2a.Part{
		a2a.NewTextPart("Looks "),
		a2a.NewDataPart(map[string]any{"name": "kv_get"}),
		nil,
		a2a.NewTextPart("good.\n"),
	}
	if got := DisplayText(parts); got != "Looks good.\n" {
		t.Fatalf("DisplayText = %q", got)
	}
	if parts[0].Text() != "Looks " || parts[3].Text() != "good.\n" {
		t.Fatal("DisplayText changed the parts")
	}
}

func TestTimeJSON(t *testing.T) {
	at := At(time.Date(2026, 11, 30, 17, 4, 11, 123456789, time.FixedZone("x", 3600)))
	raw, _ := json.Marshal(at)
	if string(raw) != `"2026-11-30T16:04:11.123Z"` {
		t.Fatalf("Time JSON = %s", raw)
	}
	var back Time
	if err := json.Unmarshal(raw, &back); err != nil || !time.Time(back).Equal(time.Date(2026, 11, 30, 16, 4, 11, 123000000, time.UTC)) {
		t.Fatalf("round trip = %v, %v", time.Time(back), err)
	}
}
