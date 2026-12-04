package liveview

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// Caps (ui.md, observability.md "Live view data flow"). Sessions are all kept.
const (
	// MaxEdges, MaxTurns and MaxMessages: the newest are kept, the oldest
	// dropped first.
	MaxEdges    = 2000
	MaxTurns    = 2000
	MaxMessages = 2000
	// MaxRecentTraces is the newest proxy root spans in the snapshot.
	MaxRecentTraces = 50
	// RingSize is the newest events kept for SSE replay.
	RingSize = 5000
	// PreviewChars is the length of Edge.Preview, in characters.
	PreviewChars = 200
)

// SSE timing (ui.md "GET /ui/api/events").
const (
	// RetryMillis is sent first as "retry: 2000": the browser's reconnect delay.
	RetryMillis = 2000
	// HeartbeatInterval is the gap between ": hb" comment lines.
	HeartbeatInterval = 15 * time.Second
	// SubscriberBuffer is how many events one subscriber may fall behind
	// before it is dropped; its EventSource then reconnects and replays from
	// the ring.
	SubscriberBuffer = 256
)

// Sink is how the proxy's components hand facts to the live view, in-process,
// as they happen. Each call updates the view model and emits one SSE event
// (except Message). Calls are safe from any goroutine and never block on a
// slow browser. Values are copied in; callers keep ownership of theirs.
type Sink interface {
	// Session upserts a session by ID (event "session").
	Session(Session)
	// Edge upserts a message edge by ID (event "edge").
	Edge(Edge)
	// Message records a message's full text for GET /ui/api/messages/{id}
	// (no event). Record it before the edge that names it.
	Message(Message)
	// Turn upserts a turn by Session and TaskID (event "turn").
	Turn(Turn)
	// KV replaces one store's view (event "kv").
	KV(KvStoreView)
	// Objects replaces the object list (event "objects").
	Objects([]ObjectEntry)
	// Review upserts a review by ID (event "review").
	Review(Review)
	// Denial upserts a denial by ID (event "denial").
	Denial(Denial)
	// Caches replaces the demo caches (event "caches").
	Caches(DemoCaches)
	// Policy sets the policy modes (event "policy").
	Policy(Policy)
	// Warning appends a warning (event "warning").
	Warning(Warning)
	// Trace upserts a recent trace by TraceID (event "trace").
	Trace(RecentTrace)
}

// Event is one SSE event: id "<epoch>.<seq>", event Type, data Data (JSON).
type Event struct {
	Seq  uint64
	Type string
	Data json.RawMessage
}

// Options tunes a View. Zero values take the package defaults; tests shrink
// them.
type Options struct {
	RingSize          int
	SubscriberBuffer  int
	HeartbeatInterval time.Duration
}

// View is the live view: the view model, the event ring and the SSE
// subscribers, under one lock so a snapshot's seq and its contents agree.
// It implements Sink.
type View struct {
	epoch     string
	ringSize  int
	subBuf    int
	heartbeat time.Duration

	mu       sync.Mutex
	seq      uint64
	ring     []Event // oldest first, at most ringSize
	subs     map[*subscriber]struct{}
	sessions *ordered[Session]
	edges    *ordered[Edge]
	turns    *ordered[Turn]
	messages *ordered[Message]
	kv       *ordered[KvStoreView]
	objects  []ObjectEntry
	reviews  *ordered[Review]
	denials  *ordered[Denial]
	caches   DemoCaches
	policy   Policy
	warnings []Warning
	traces   *ordered[RecentTrace]
}

var _ Sink = (*View)(nil)

// New starts a view with a new random epoch and seq 0.
func New(opts Options) *View {
	if opts.RingSize <= 0 {
		opts.RingSize = RingSize
	}
	if opts.SubscriberBuffer <= 0 {
		opts.SubscriberBuffer = SubscriberBuffer
	}
	if opts.HeartbeatInterval <= 0 {
		opts.HeartbeatInterval = HeartbeatInterval
	}
	return &View{
		epoch:     newEpoch(),
		ringSize:  opts.RingSize,
		subBuf:    opts.SubscriberBuffer,
		heartbeat: opts.HeartbeatInterval,
		subs:      map[*subscriber]struct{}{},
		sessions:  newOrdered[Session](0),
		edges:     newOrdered[Edge](MaxEdges),
		turns:     newOrdered[Turn](MaxTurns),
		messages:  newOrdered[Message](MaxMessages),
		kv:        newOrdered[KvStoreView](0),
		reviews:   newOrdered[Review](0),
		denials:   newOrdered[Denial](0),
		traces:    newOrdered[RecentTrace](MaxRecentTraces),
		caches:    DemoCaches{Repos: map[string]*string{"A": nil, "B": nil}, Responders: map[string]*string{}},
		policy:    Policy{A2A: "open", Channel: "open", KV: "open", Object: "open"},
	}
}

func newEpoch() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("liveview: epoch: %v", err))
	}
	return hex.EncodeToString(b)
}

// Epoch is this proxy start's random ID (16 hex characters, no dot).
func (v *View) Epoch() string { return v.epoch }

// Seq is the last event's seq (0 before the first event).
func (v *View) Seq() uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.seq
}

// GetMessage returns a recorded message's full text, if it is still among the
// newest MaxMessages.
func (v *View) GetMessage(id string) (Message, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.messages.get(id)
}

// Snapshot returns the live parts of GET /ui/api/snapshot (epoch, seq,
// policy, sessions, edges, turns, kv, objects, reviews, denials, caches,
// warnings, recentTraces) in one consistent read. Every list is non-nil.
// The caller fills phase, catalog, scenarios, rules and build.
func (v *View) Snapshot() Snapshot {
	v.mu.Lock()
	defer v.mu.Unlock()
	return Snapshot{
		Epoch:        v.epoch,
		Seq:          v.seq,
		Policy:       v.policy,
		Catalog:      Catalog{Agents: []string{}, Channels: []CatalogChannel{}, KVStores: []string{}, ObjectStores: []string{}},
		Scenarios:    Scenarios{PR: PRScenario{Repos: []string{}}, Incident: IncidentScenario{Alerts: []Alert{}}},
		Sessions:     v.sessions.values(),
		Edges:        v.edges.values(),
		Turns:        v.turns.values(),
		KV:           v.kv.values(),
		Objects:      append([]ObjectEntry{}, v.objects...),
		Reviews:      v.reviews.values(),
		Denials:      v.denials.values(),
		Caches:       cloneCaches(v.caches),
		Warnings:     append([]Warning{}, v.warnings...),
		Rules:        []Rule{},
		RecentTraces: v.traces.values(),
	}
}

// Session implements Sink.
func (v *View) Session(s Session) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.sessions.upsert(s.ID, s)
	v.publishLocked(EventSession, s)
}

// Edge implements Sink.
func (v *View) Edge(e Edge) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.edges.upsert(e.ID, e)
	v.publishLocked(EventEdge, e)
}

// Message implements Sink.
func (v *View) Message(m Message) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.messages.upsert(m.ID, m)
}

// Turn implements Sink.
func (v *View) Turn(t Turn) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.turns.upsert(t.Session+"\x00"+t.TaskID, t)
	v.publishLocked(EventTurn, t)
}

// KV implements Sink.
func (v *View) KV(s KvStoreView) {
	if s.Entries == nil {
		s.Entries = []KVEntry{}
	} else {
		s.Entries = append([]KVEntry{}, s.Entries...)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.kv.upsert(s.Store, s)
	v.publishLocked(EventKV, s)
}

// Objects implements Sink.
func (v *View) Objects(list []ObjectEntry) {
	list = append([]ObjectEntry{}, list...)
	v.mu.Lock()
	defer v.mu.Unlock()
	v.objects = list
	v.publishLocked(EventObjects, list)
}

// Review implements Sink.
func (v *View) Review(r Review) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.reviews.upsert(r.ID, r)
	v.publishLocked(EventReview, r)
}

// Denial implements Sink.
func (v *View) Denial(d Denial) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.denials.upsert(d.ID, d)
	v.publishLocked(EventDenial, d)
}

// Caches implements Sink.
func (v *View) Caches(c DemoCaches) {
	c = cloneCaches(c)
	v.mu.Lock()
	defer v.mu.Unlock()
	v.caches = c
	v.publishLocked(EventCaches, c)
}

// Policy implements Sink.
func (v *View) Policy(p Policy) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.policy = p
	v.publishLocked(EventPolicy, p)
}

// Warning implements Sink.
func (v *View) Warning(w Warning) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.warnings = append(v.warnings, w)
	v.publishLocked(EventWarning, w)
}

// Trace implements Sink.
func (v *View) Trace(t RecentTrace) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.traces.upsert(t.TraceID, t)
	v.publishLocked(EventTrace, t)
}

func cloneCaches(c DemoCaches) DemoCaches {
	out := DemoCaches{Repos: map[string]*string{}, Responders: map[string]*string{}}
	for k, p := range c.Repos {
		out.Repos[k] = cloneStr(p)
	}
	for k, p := range c.Responders {
		out.Responders[k] = cloneStr(p)
	}
	return out
}

func cloneStr(p *string) *string {
	if p == nil {
		return nil
	}
	s := *p
	return &s
}

// Preview is Edge.Preview: the first PreviewChars characters of a message's
// text.
func Preview(text string) string {
	if utf8.RuneCountInString(text) <= PreviewChars {
		return text
	}
	r := []rune(text)
	return string(r[:PreviewChars])
}

// DisplayText joins the text parts of a message, in order and with no
// separator, for display only (a2a.md "Reply parts and display"). Data and
// file parts are skipped. The stored and delivered message keeps its parts
// unchanged; never send this string on.
func DisplayText(parts []*a2a.Part) string {
	var b strings.Builder
	for _, p := range parts {
		if p != nil {
			b.WriteString(p.Text())
		}
	}
	return b.String()
}

// ordered is an insertion-ordered map with an optional cap: an upsert of a
// known key replaces the value in place; a new key goes last, and past the
// cap the oldest key is dropped.
type ordered[T any] struct {
	max  int // 0: no cap
	keys []string
	m    map[string]T
}

func newOrdered[T any](max int) *ordered[T] {
	return &ordered[T]{max: max, m: map[string]T{}}
}

func (o *ordered[T]) upsert(key string, v T) {
	if _, ok := o.m[key]; !ok {
		o.keys = append(o.keys, key)
		if o.max > 0 && len(o.keys) > o.max {
			delete(o.m, o.keys[0])
			o.keys = o.keys[1:]
		}
	}
	o.m[key] = v
}

func (o *ordered[T]) get(key string) (T, bool) {
	v, ok := o.m[key]
	return v, ok
}

func (o *ordered[T]) values() []T {
	out := make([]T, 0, len(o.keys))
	for _, k := range o.keys {
		out = append(out, o.m[k])
	}
	return out
}
