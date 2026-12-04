package liveview

import (
	"fmt"
	"testing"
)

// unit: liveview/sse-ring

func seqs(evs []Event) []uint64 {
	out := make([]uint64, 0, len(evs))
	for _, e := range evs {
		out = append(out, e.Seq)
	}
	return out
}

func publishN(v *View, n int) {
	for i := range n {
		v.Edge(Edge{ID: fmt.Sprint(i)})
	}
}

func TestRingSinceReplaysAfterSeq(t *testing.T) {
	v := New(Options{RingSize: 10})
	publishN(v, 6)
	sub := v.Subscribe(Cursor{Since: 3, HasSince: true})
	defer sub.Close()
	if sub.Resync != "" || fmt.Sprint(seqs(sub.Backlog)) != "[4 5 6]" {
		t.Fatalf("resync %q backlog %v, want [4 5 6]", sub.Resync, seqs(sub.Backlog))
	}
	v.Edge(Edge{ID: "next"})
	if ev := <-sub.Events; ev.Seq != 7 || ev.Type != EventEdge {
		t.Fatalf("live event = %+v", ev)
	}
}

func TestRingSinceCurrentSeqIsLiveOnly(t *testing.T) {
	v := New(Options{RingSize: 10})
	publishN(v, 3)
	sub := v.Subscribe(Cursor{Since: 3, HasSince: true})
	defer sub.Close()
	if sub.Resync != "" || len(sub.Backlog) != 0 {
		t.Fatalf("resync %q backlog %v", sub.Resync, seqs(sub.Backlog))
	}
	// since=0 on a fresh view is fine too.
	fresh := New(Options{}).Subscribe(Cursor{HasSince: true})
	defer fresh.Close()
	if fresh.Resync != "" {
		t.Fatalf("fresh since=0: resync %q", fresh.Resync)
	}
}

func TestRingNoCursorStartsWithNextEvent(t *testing.T) {
	v := New(Options{RingSize: 10})
	publishN(v, 3)
	sub := v.Subscribe(Cursor{})
	defer sub.Close()
	if sub.Resync != "" || len(sub.Backlog) != 0 {
		t.Fatalf("resync %q backlog %v", sub.Resync, seqs(sub.Backlog))
	}
}

func TestRingKeepsNewestAndExpiresOlder(t *testing.T) {
	v := New(Options{RingSize: 5})
	publishN(v, 12) // ring holds 8..12
	if sub := v.Subscribe(Cursor{Since: 7, HasSince: true}); sub.Resync != "" || fmt.Sprint(seqs(sub.Backlog)) != "[8 9 10 11 12]" {
		t.Fatalf("since 7: resync %q backlog %v", sub.Resync, seqs(sub.Backlog))
	}
	if sub := v.Subscribe(Cursor{Since: 6, HasSince: true}); sub.Resync != ResyncExpired {
		t.Fatalf("since 6: resync %q, want %q (event 7 left the ring)", sub.Resync, ResyncExpired)
	}
	if sub := v.Subscribe(Cursor{HasSince: true}); sub.Resync != ResyncExpired {
		t.Fatalf("since 0: resync %q", sub.Resync)
	}
	if sub := v.Subscribe(Cursor{Since: 13, HasSince: true}); sub.Resync != ResyncInvalid {
		t.Fatalf("since 13 (ahead): resync %q", sub.Resync)
	}
}

func TestRingDefaultSizeIs5000(t *testing.T) {
	v := New(Options{})
	publishN(v, RingSize+1)
	if sub := v.Subscribe(Cursor{Since: 1, HasSince: true}); sub.Resync != "" || len(sub.Backlog) != RingSize {
		t.Fatalf("since 1: resync %q backlog %d", sub.Resync, len(sub.Backlog))
	}
	if sub := v.Subscribe(Cursor{HasSince: true}); sub.Resync != ResyncExpired {
		t.Fatalf("since 0: resync %q", sub.Resync)
	}
}

func TestRingLastEventIDWinsAndChecksEpoch(t *testing.T) {
	v := New(Options{RingSize: 10})
	publishN(v, 5)
	sub := v.Subscribe(Cursor{LastEventID: v.Epoch() + ".4", Since: 1, HasSince: true})
	if sub.Resync != "" || fmt.Sprint(seqs(sub.Backlog)) != "[5]" {
		t.Fatalf("Last-Event-ID: resync %q backlog %v, want [5]", sub.Resync, seqs(sub.Backlog))
	}
	sub.Close()
	if sub := v.Subscribe(Cursor{LastEventID: "0123456789abcdef.4"}); sub.Resync != ResyncEpoch {
		t.Fatalf("other epoch: resync %q", sub.Resync)
	}
	for _, bad := range []string{"nodot", v.Epoch() + ".x", v.Epoch() + ".-1"} {
		if sub := v.Subscribe(Cursor{LastEventID: bad}); sub.Resync != ResyncInvalid {
			t.Fatalf("%q: resync %q", bad, sub.Resync)
		}
	}
}

func TestRingSlowSubscriberDroppedOthersUnaffected(t *testing.T) {
	v := New(Options{RingSize: 100, SubscriberBuffer: 4})
	slow := v.Subscribe(Cursor{})
	fast := v.Subscribe(Cursor{})
	defer fast.Close()
	for i := range 20 { // Publish never blocks, although slow never reads.
		v.Edge(Edge{ID: fmt.Sprint(i)})
		if ev, ok := <-fast.Events; !ok || ev.Seq != uint64(i+1) {
			t.Fatalf("fast: event %+v ok=%v, want seq %d", ev, ok, i+1)
		}
	}
	n := 0
	for range slow.Events { // closed after its 4 buffered events
		n++
	}
	if n != 4 {
		t.Fatalf("slow got %d buffered events before the drop, want 4", n)
	}
	if v.subscribers() != 1 {
		t.Fatalf("subscribers = %d, want 1", v.subscribers())
	}
	slow.Close() // safe after the drop
}

func TestRingCloseUnsubscribes(t *testing.T) {
	v := New(Options{})
	sub := v.Subscribe(Cursor{})
	sub.Close()
	sub.Close()
	if v.subscribers() != 0 {
		t.Fatalf("subscribers = %d", v.subscribers())
	}
	if _, ok := <-sub.Events; ok {
		t.Fatal("events channel still open")
	}
}
