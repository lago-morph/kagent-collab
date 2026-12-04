//go:build contract

package liveview_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"kagent-collab/proxy/internal/liveview"
)

// contract: liveview/sse

// frame is one SSE block: an event, or a retry/comment line on its own.
type frame struct {
	ID, Event, Data, Comment string
	Retry                    string
}

type stream struct {
	resp *http.Response
	r    *bufio.Reader
}

func open(t *testing.T, url string, header http.Header) *stream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	for k, vs := range header {
		req.Header[k] = vs
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d content-type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	return &stream{resp: resp, r: bufio.NewReader(resp.Body)}
}

// next reads one frame, or returns io.EOF when the server ended the stream.
func (s *stream) next(t *testing.T) (frame, error) {
	t.Helper()
	var f frame
	got := false
	for {
		line, err := s.r.ReadString('\n')
		if err != nil {
			return f, io.EOF
		}
		line = strings.TrimSuffix(line, "\n")
		if line == "" {
			if got {
				return f, nil
			}
			continue
		}
		got = true
		switch {
		case strings.HasPrefix(line, ":"):
			f.Comment = strings.TrimSpace(line[1:])
		case strings.HasPrefix(line, "id: "):
			f.ID = line[4:]
		case strings.HasPrefix(line, "event: "):
			f.Event = line[7:]
		case strings.HasPrefix(line, "data: "):
			f.Data = line[6:]
		case strings.HasPrefix(line, "retry: "):
			f.Retry = line[7:]
		default:
			t.Fatalf("unexpected SSE line %q", line)
		}
	}
}

func (s *stream) mustNext(t *testing.T) frame {
	t.Helper()
	f, err := s.next(t)
	if err != nil {
		t.Fatal("stream ended early")
	}
	return f
}

// nextEvent skips heartbeats.
func (s *stream) nextEvent(t *testing.T) frame {
	t.Helper()
	for {
		f := s.mustNext(t)
		if f.Comment == "" {
			return f
		}
	}
}

func serve(t *testing.T, opts liveview.Options) (*liveview.View, string) {
	t.Helper()
	v := liveview.New(opts)
	srv := httptest.NewServer(v)
	t.Cleanup(srv.Close)
	return v, srv.URL
}

func TestSSERetryFirstThenEventsWithIDs(t *testing.T) {
	v, url := serve(t, liveview.Options{})
	v.Session(liveview.Session{ID: "s1", Agent: "kagent/echo-a", State: liveview.StateStarting})
	s := open(t, url+"?since=0", nil)
	if f := s.mustNext(t); f.Retry != "2000" {
		t.Fatalf("first frame = %+v, want retry: 2000", f)
	}
	f := s.nextEvent(t)
	if f.ID != v.Epoch()+".1" || f.Event != liveview.EventSession {
		t.Fatalf("frame = %+v", f)
	}
	var got liveview.Session
	if err := json.Unmarshal([]byte(f.Data), &got); err != nil || got.ID != "s1" || got.State != "starting" {
		t.Fatalf("data %s: %+v %v", f.Data, got, err)
	}
	v.Edge(liveview.Edge{ID: "m1", Kind: liveview.KindSend, Status: liveview.StatusQueued})
	if f := s.nextEvent(t); f.ID != v.Epoch()+".2" || f.Event != liveview.EventEdge || !strings.Contains(f.Data, `"id":"m1"`) {
		t.Fatalf("frame = %+v", f)
	}
}

func TestSSESinceReplaysFromRing(t *testing.T) {
	v, url := serve(t, liveview.Options{})
	for i := range 5 {
		v.Edge(liveview.Edge{ID: fmt.Sprint(i)})
	}
	s := open(t, url+"?since=2", nil)
	s.mustNext(t) // retry
	for want := 3; want <= 5; want++ {
		if f := s.nextEvent(t); f.ID != fmt.Sprintf("%s.%d", v.Epoch(), want) {
			t.Fatalf("got %s, want seq %d", f.ID, want)
		}
	}
}

func TestSSELastEventIDWinsOverSince(t *testing.T) {
	v, url := serve(t, liveview.Options{})
	for i := range 5 {
		v.Edge(liveview.Edge{ID: fmt.Sprint(i)})
	}
	s := open(t, url+"?since=1", http.Header{"Last-Event-ID": {v.Epoch() + ".4"}})
	s.mustNext(t)
	if f := s.nextEvent(t); f.ID != v.Epoch()+".5" {
		t.Fatalf("got %s, want seq 5", f.ID)
	}
}

func expectResync(t *testing.T, s *stream, reason string) {
	t.Helper()
	if f := s.mustNext(t); f.Retry != "2000" {
		t.Fatalf("first frame = %+v", f)
	}
	f := s.mustNext(t)
	if f.Event != liveview.EventResync || f.ID != "" || f.Data != fmt.Sprintf(`{"reason":%q}`, reason) {
		t.Fatalf("frame = %+v, want resync %s with no id", f, reason)
	}
	if _, err := s.next(t); err != io.EOF {
		t.Fatal("stream did not end after resync")
	}
}

func TestSSEResyncOnOldSeq(t *testing.T) {
	v, url := serve(t, liveview.Options{RingSize: 3})
	for i := range 6 {
		v.Edge(liveview.Edge{ID: fmt.Sprint(i)})
	}
	expectResync(t, open(t, url+"?since=1", nil), liveview.ResyncExpired)
	expectResync(t, open(t, url, http.Header{"Last-Event-ID": {v.Epoch() + ".2"}}), liveview.ResyncExpired)
	expectResync(t, open(t, url+"?since=99", nil), liveview.ResyncInvalid)
	expectResync(t, open(t, url+"?since=abc", nil), liveview.ResyncInvalid)
}

func TestSSEResyncOnWrongEpoch(t *testing.T) {
	_, url := serve(t, liveview.Options{})
	old := liveview.New(liveview.Options{}) // a previous proxy start
	expectResync(t, open(t, url, http.Header{"Last-Event-ID": {old.Epoch() + ".0"}}), liveview.ResyncEpoch)
}

func TestSSEHeartbeat(t *testing.T) {
	_, url := serve(t, liveview.Options{HeartbeatInterval: 50 * time.Millisecond})
	s := open(t, url, nil)
	s.mustNext(t)
	for range 2 {
		if f := s.mustNext(t); f.Comment != "hb" {
			t.Fatalf("frame = %+v, want : hb", f)
		}
	}
	if liveview.HeartbeatInterval != 15*time.Second {
		t.Fatalf("default heartbeat %s", liveview.HeartbeatInterval)
	}
}

func TestSSEManySubscribers(t *testing.T) {
	v, url := serve(t, liveview.Options{})
	const subs, events = 20, 50
	streams := make([]*stream, subs)
	for i := range streams {
		streams[i] = open(t, url+"?since=0", nil)
		streams[i].mustNext(t)
	}
	go func() {
		for i := range events {
			v.Edge(liveview.Edge{ID: fmt.Sprint(i)})
		}
	}()
	var wg sync.WaitGroup
	errs := make(chan string, subs)
	for i, s := range streams {
		wg.Go(func() {
			for want := 1; want <= events; want++ {
				f, err := s.next(t)
				if err != nil || f.ID != fmt.Sprintf("%s.%d", v.Epoch(), want) {
					errs <- fmt.Sprintf("subscriber %d: got %+v (%v), want seq %d", i, f, err, want)
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
}

func TestSSESlowSubscriberDroppedWithoutBlockingOthers(t *testing.T) {
	v, url := serve(t, liveview.Options{SubscriberBuffer: 8})
	slow := open(t, url+"?since=0", nil) // never read until the end
	fast := open(t, url+"?since=0", nil)
	fast.mustNext(t)

	// Big events fill the slow stream's socket buffers, so its writer blocks
	// and its channel overflows.
	const events = 600
	big := strings.Repeat("x", 32<<10)
	// The fast reader acks each event, and the publisher waits for the ack
	// before the next one, so the fast subscriber is never more than one
	// event behind and is never dropped itself, however slow the machine.
	acks := make(chan struct{})
	go func() {
		defer close(acks)
		for range events {
			if _, err := fast.next(t); err != nil {
				return // the fast stream ended: the publisher sees acks close
			}
			acks <- struct{}{}
		}
	}()
	done := make(chan int, 1)
	go func() {
		for i := range events {
			v.Message(liveview.Message{ID: fmt.Sprint(i)})
			v.Edge(liveview.Edge{ID: fmt.Sprint(i), Preview: big})
			if _, ok := <-acks; !ok {
				done <- i
				return
			}
		}
		done <- events
	}()
	select {
	case n := <-done:
		if n != events {
			t.Fatalf("fast subscriber got %d of %d events", n, events)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("publishing blocked on the slow subscriber")
	}
	// The slow stream ends before it has every event.
	slow.mustNext(t) // retry
	n := 0
	for {
		if _, err := slow.next(t); err != nil {
			break
		}
		n++
	}
	if n >= events {
		t.Fatalf("slow subscriber got all %d events; it should have been dropped", n)
	}
	t.Logf("slow subscriber dropped after %d of %d events", n, events)
}
