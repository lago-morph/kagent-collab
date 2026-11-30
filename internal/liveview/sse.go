package liveview

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// ServeHTTP serves GET /ui/api/events, the SSE stream (ui.md
// "GET /ui/api/events"):
//
//   - it sends "retry: 2000" first, then a comment line ": hb" every 15 s;
//   - each event is "id: <epoch>.<seq>", "event: <type>", "data: <JSON>";
//   - it resumes after Last-Event-ID, which wins over ?since=<seq>; with
//     neither, the stream starts with the next event;
//   - if the cursor's epoch isn't this one, or its seq is older than the ring
//     or ahead of the server, it sends one "resync" event (no id) and ends the
//     response. The client then closes its EventSource, refetches the
//     snapshot and opens a new stream with the snapshot's seq;
//   - a subscriber that falls SubscriberBuffer events behind is dropped: its
//     response ends, and the browser's EventSource reconnects with
//     Last-Event-ID and replays from the ring.
func (v *View) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	cur := Cursor{LastEventID: r.Header.Get("Last-Event-ID")}
	if s := r.URL.Query().Get("since"); s != "" && cur.LastEventID == "" {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			cur.LastEventID = "invalid" // no dot: resync with reason invalid
		} else {
			cur.Since, cur.HasSince = n, true
		}
	}
	sub := v.Subscribe(cur)
	defer sub.Close()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	bw := bufio.NewWriter(w)
	flush := func() bool {
		if bw.Flush() != nil {
			return false
		}
		return rc.Flush() == nil
	}
	fmt.Fprintf(bw, "retry: %d\n\n", RetryMillis)

	if sub.Resync != "" {
		data, _ := json.Marshal(Resync{Reason: sub.Resync})
		fmt.Fprintf(bw, "event: %s\ndata: %s\n\n", EventResync, data)
		flush()
		return
	}
	for _, ev := range sub.Backlog {
		v.writeEvent(bw, ev)
	}
	if !flush() {
		return
	}

	hb := time.NewTicker(v.heartbeat)
	defer hb.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-sub.Events:
			if !ok {
				return // dropped as too slow
			}
			v.writeEvent(bw, ev)
			// Write whatever else is already queued before one flush.
			for drained := false; !drained; {
				select {
				case ev, ok := <-sub.Events:
					if !ok {
						flush()
						return
					}
					v.writeEvent(bw, ev)
				default:
					drained = true
				}
			}
			if !flush() {
				return
			}
		case <-hb.C:
			fmt.Fprint(bw, ": hb\n\n")
			if !flush() {
				return
			}
		}
	}
}

func (v *View) writeEvent(bw *bufio.Writer, ev Event) {
	fmt.Fprintf(bw, "id: %s.%d\nevent: %s\ndata: %s\n\n", v.epoch, ev.Seq, ev.Type, ev.Data)
}
