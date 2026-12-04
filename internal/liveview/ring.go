package liveview

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// subscriber is one SSE stream. ch is closed when the subscriber is dropped
// (it fell SubscriberBuffer events behind) or unsubscribed.
type subscriber struct {
	ch chan Event
}

// publishLocked gives data the next seq, keeps it in the ring and hands it to
// every subscriber without blocking: a subscriber whose buffer is full is
// dropped. v.mu must be held.
func (v *View) publishLocked(typ string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		// Every value here is a plain struct; this can't happen.
		panic(fmt.Sprintf("liveview: marshal %s: %v", typ, err))
	}
	v.seq++
	ev := Event{Seq: v.seq, Type: typ, Data: raw}
	v.ring = append(v.ring, ev)
	if len(v.ring) > v.ringSize {
		v.ring = v.ring[1:] // append reallocates now and then, freeing the head
	}
	for s := range v.subs {
		select {
		case s.ch <- ev:
		default:
			delete(v.subs, s)
			close(s.ch)
		}
	}
}

// Cursor is where a stream resumes: from Last-Event-ID ("<epoch>.<seq>"),
// which wins, or from ?since=<seq>. The zero Cursor means "live only".
type Cursor struct {
	// LastEventID is the raw Last-Event-ID header ("" when absent).
	LastEventID string
	// Since is the ?since value; HasSince says whether it was given.
	Since    uint64
	HasSince bool
}

// Subscription is the result of Subscribe. If Resync is set, the stream must
// send only the resync event and end; Backlog and Events are nil.
type Subscription struct {
	Resync  string
	Backlog []Event
	Events  <-chan Event
	cancel  func()
}

// Close unsubscribes. It is safe to call more than once.
func (s *Subscription) Close() {
	if s.cancel != nil {
		s.cancel()
	}
}

// Subscribe opens a stream at cur. Backlog holds the ring's events after the
// cursor; Events then carries every later event, with no gap and no repeat.
// Events is closed if the subscriber falls behind.
func (v *View) Subscribe(cur Cursor) *Subscription {
	v.mu.Lock()
	defer v.mu.Unlock()

	since, from := uint64(0), false
	if cur.LastEventID != "" {
		epoch, seqStr, ok := strings.Cut(cur.LastEventID, ".")
		seq, err := strconv.ParseUint(seqStr, 10, 64)
		switch {
		case !ok || err != nil:
			return &Subscription{Resync: ResyncInvalid}
		case epoch != v.epoch:
			return &Subscription{Resync: ResyncEpoch}
		}
		since, from = seq, true
	} else if cur.HasSince {
		since, from = cur.Since, true
	}

	var backlog []Event
	if from {
		if reason := v.checkSinceLocked(since); reason != "" {
			return &Subscription{Resync: reason}
		}
		for _, ev := range v.ring {
			if ev.Seq > since {
				backlog = append(backlog, ev)
			}
		}
	}
	s := &subscriber{ch: make(chan Event, v.subBuf)}
	v.subs[s] = struct{}{}
	return &Subscription{Backlog: backlog, Events: s.ch, cancel: func() { v.unsubscribe(s) }}
}

// checkSinceLocked returns a resync reason if events after since can't all be
// replayed: since is ahead of the server, or event since+1 left the ring.
func (v *View) checkSinceLocked(since uint64) string {
	if since > v.seq {
		return ResyncInvalid
	}
	if since == v.seq {
		return ""
	}
	if len(v.ring) == 0 || v.ring[0].Seq > since+1 {
		return ResyncExpired
	}
	return ""
}

func (v *View) unsubscribe(s *subscriber) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, ok := v.subs[s]; ok {
		delete(v.subs, s)
		close(s.ch)
	}
}

// subscribers is the number of open streams (tests).
func (v *View) subscribers() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.subs)
}
