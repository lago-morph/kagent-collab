// Package spanrecorder captures a component's spans and log records in memory
// for contract tests (ai/architecture/test-strategy.md, "Shared fakes and
// containers"): an OTel tracetest.SpanRecorder and an in-memory log exporter,
// both synchronous, with assertion helpers for span names, parents, links,
// events and attributes, and log event names.
package spanrecorder

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log/global"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// Recorder holds a TracerProvider and a LoggerProvider that record in memory.
type Recorder struct {
	Spans          *tracetest.SpanRecorder
	Logs           *LogExporter
	TracerProvider *sdktrace.TracerProvider
	LoggerProvider *sdklog.LoggerProvider

	ended *endSignal
}

// WaitTimeout bounds WaitSpan and WaitNamed.
const WaitTimeout = 10 * time.Second

// New builds a recorder; its providers shut down when the test ends. Pass the
// providers to the code under test, or call Install.
func New(t testing.TB) *Recorder {
	t.Helper()
	r := &Recorder{Spans: tracetest.NewSpanRecorder(), Logs: &LogExporter{}, ended: newEndSignal()}
	// Processors run in order: a span is in r.Spans before r.ended fires.
	r.TracerProvider = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(r.Spans), sdktrace.WithSpanProcessor(r.ended))
	r.LoggerProvider = sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(r.Logs)))
	t.Cleanup(func() {
		_ = r.TracerProvider.Shutdown(context.Background())
		_ = r.LoggerProvider.Shutdown(context.Background())
	})
	return r
}

// Install makes the recorder's providers the OTel globals for the rest of the
// test and restores the previous ones afterwards. Tests that call Install must
// not run in parallel.
func (r *Recorder) Install(t testing.TB) {
	t.Helper()
	prevTP, prevLP := otel.GetTracerProvider(), global.GetLoggerProvider()
	otel.SetTracerProvider(r.TracerProvider)
	global.SetLoggerProvider(r.LoggerProvider)
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		global.SetLoggerProvider(prevLP)
	})
}

// Reset forgets the spans and log records recorded so far.
func (r *Recorder) Reset() {
	r.Spans.Reset()
	r.Logs.Reset()
}

// Ended returns the ended spans, in end order.
func (r *Recorder) Ended() []sdktrace.ReadOnlySpan { return r.Spans.Ended() }

// Named returns the ended spans with this name.
func (r *Recorder) Named(name string) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, s := range r.Spans.Ended() {
		if s.Name() == name {
			out = append(out, s)
		}
	}
	return out
}

// Span returns the one ended span with this name; zero or several fail the
// test.
func (r *Recorder) Span(t testing.TB, name string) sdktrace.ReadOnlySpan {
	t.Helper()
	spans := r.Named(name)
	if len(spans) != 1 {
		t.Fatalf("spanrecorder: want exactly 1 span %q, got %d (ended: %v)", name, len(spans), r.names())
	}
	return spans[0]
}

// WaitNamed waits until at least n spans with this name have ended and
// returns them all. Use it for spans that end after the code under test has
// answered, such as mcp.tool/<name>, which the HTTP layer ends once the
// response is written. It fails the test after WaitTimeout.
func (r *Recorder) WaitNamed(t testing.TB, name string, n int) []sdktrace.ReadOnlySpan {
	t.Helper()
	timeout := time.NewTimer(WaitTimeout)
	defer timeout.Stop()
	for {
		next := r.ended.next() // before the check, so no end is missed
		if spans := r.Named(name); len(spans) >= n {
			return spans
		}
		select {
		case <-next:
		case <-timeout.C:
			t.Fatalf("spanrecorder: want %d spans %q, got %d after %s (ended: %v)", n, name, len(r.Named(name)), WaitTimeout, r.names())
		}
	}
}

// WaitSpan waits until a span with this name has ended, then returns it as
// Span does: zero or several fail the test.
func (r *Recorder) WaitSpan(t testing.TB, name string) sdktrace.ReadOnlySpan {
	t.Helper()
	r.WaitNamed(t, name, 1)
	return r.Span(t, name)
}

// endSignal is a SpanProcessor that wakes waiters each time a span ends.
type endSignal struct {
	mu sync.Mutex
	ch chan struct{}
}

func newEndSignal() *endSignal { return &endSignal{ch: make(chan struct{})} }

// next returns a channel that is closed when the next span ends.
func (e *endSignal) next() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.ch
}

func (e *endSignal) OnStart(context.Context, sdktrace.ReadWriteSpan) {}

func (e *endSignal) OnEnd(sdktrace.ReadOnlySpan) {
	e.mu.Lock()
	defer e.mu.Unlock()
	close(e.ch)
	e.ch = make(chan struct{})
}

func (e *endSignal) Shutdown(context.Context) error   { return nil }
func (e *endSignal) ForceFlush(context.Context) error { return nil }

// NoSpan fails the test if a span with this name ended.
func (r *Recorder) NoSpan(t testing.TB, name string) {
	t.Helper()
	if n := len(r.Named(name)); n > 0 {
		t.Errorf("spanrecorder: want no span %q, got %d", name, n)
	}
}

func (r *Recorder) names() []string {
	var out []string
	for _, s := range r.Spans.Ended() {
		out = append(out, s.Name())
	}
	return out
}

// Attr returns a span attribute and whether it is set.
func Attr(s sdktrace.ReadOnlySpan, key string) (attribute.Value, bool) {
	for _, kv := range s.Attributes() {
		if string(kv.Key) == key {
			return kv.Value, true
		}
	}
	return attribute.Value{}, false
}

// AssertAttr checks that a span attribute equals want (compared with its
// Go value: string, bool, int64, float64 or a slice of them; ints are widened
// to int64).
func AssertAttr(t testing.TB, s sdktrace.ReadOnlySpan, key string, want any) {
	t.Helper()
	got, ok := Attr(s, key)
	if !ok {
		t.Errorf("spanrecorder: span %q has no attribute %q", s.Name(), key)
		return
	}
	if !equalValue(got.AsInterface(), want) {
		t.Errorf("spanrecorder: span %q attribute %q = %v, want %v", s.Name(), key, got.AsInterface(), want)
	}
}

// AssertNoAttr checks that a span does not carry an attribute.
func AssertNoAttr(t testing.TB, s sdktrace.ReadOnlySpan, key string) {
	t.Helper()
	if v, ok := Attr(s, key); ok {
		t.Errorf("spanrecorder: span %q has attribute %q = %v, want none", s.Name(), key, v.AsInterface())
	}
}

func equalValue(got, want any) bool {
	switch w := want.(type) {
	case int:
		want = int64(w)
	case int32:
		want = int64(w)
	}
	return fmt.Sprint(got) == fmt.Sprint(want) && fmt.Sprintf("%T", got) == fmt.Sprintf("%T", want)
}

// AssertParent checks that child's parent is parent (same trace).
func AssertParent(t testing.TB, child, parent sdktrace.ReadOnlySpan) {
	t.Helper()
	if child.Parent().SpanID() != parent.SpanContext().SpanID() || child.SpanContext().TraceID() != parent.SpanContext().TraceID() {
		t.Errorf("spanrecorder: span %q is not a child of %q", child.Name(), parent.Name())
	}
}

// AssertRoot checks that a span has no parent.
func AssertRoot(t testing.TB, s sdktrace.ReadOnlySpan) {
	t.Helper()
	if s.Parent().IsValid() {
		t.Errorf("spanrecorder: span %q has a parent, want a root", s.Name())
	}
}

// AssertSameTrace checks that all spans share one trace ID.
func AssertSameTrace(t testing.TB, spans ...sdktrace.ReadOnlySpan) {
	t.Helper()
	for _, s := range spans[1:] {
		if s.SpanContext().TraceID() != spans[0].SpanContext().TraceID() {
			t.Errorf("spanrecorder: span %q is in another trace than %q", s.Name(), spans[0].Name())
		}
	}
}

// AssertLinked checks that s has a link to target's span context.
func AssertLinked(t testing.TB, s sdktrace.ReadOnlySpan, target trace.SpanContext) {
	t.Helper()
	for _, l := range s.Links() {
		if l.SpanContext.TraceID() == target.TraceID() && l.SpanContext.SpanID() == target.SpanID() {
			return
		}
	}
	t.Errorf("spanrecorder: span %q has no link to %s/%s", s.Name(), target.TraceID(), target.SpanID())
}

// Event returns the first span event with this name and whether there is one.
func Event(s sdktrace.ReadOnlySpan, name string) (sdktrace.Event, bool) {
	for _, e := range s.Events() {
		if e.Name == name {
			return e, true
		}
	}
	return sdktrace.Event{}, false
}

// AssertEvent checks that a span has an event with this name and returns it.
func AssertEvent(t testing.TB, s sdktrace.ReadOnlySpan, name string) sdktrace.Event {
	t.Helper()
	e, ok := Event(s, name)
	if !ok {
		t.Errorf("spanrecorder: span %q has no event %q", s.Name(), name)
	}
	return e
}

// LogExporter is an sdklog.Exporter that keeps clones of every record.
type LogExporter struct {
	mu      sync.Mutex
	records []sdklog.Record
}

var _ sdklog.Exporter = (*LogExporter)(nil)

// Export implements sdklog.Exporter.
func (e *LogExporter) Export(_ context.Context, records []sdklog.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range records {
		e.records = append(e.records, r.Clone())
	}
	return nil
}

// Shutdown implements sdklog.Exporter.
func (e *LogExporter) Shutdown(context.Context) error { return nil }

// ForceFlush implements sdklog.Exporter.
func (e *LogExporter) ForceFlush(context.Context) error { return nil }

// Records returns every record so far.
func (e *LogExporter) Records() []sdklog.Record {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]sdklog.Record(nil), e.records...)
}

// Reset forgets the records.
func (e *LogExporter) Reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.records = nil
}

// EventName is a record's event name: the record's EventName, or else its
// "event.name" attribute.
func EventName(r sdklog.Record) string {
	if n := r.EventName(); n != "" {
		return n
	}
	name := ""
	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		if kv.Key == "event.name" {
			name = kv.Value.AsString()
			return false
		}
		return true
	})
	return name
}

// LogAttr returns a log record attribute and whether it is set.
func LogAttr(r sdklog.Record, key string) (attribute.Value, bool) {
	var v attribute.Value
	found := false
	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		if string(kv.Key) == key {
			v, found = kv.Value, true
			return false
		}
		return true
	})
	return v, found
}

// LogEvents returns the records with this event name.
func (r *Recorder) LogEvents(name string) []sdklog.Record {
	var out []sdklog.Record
	for _, rec := range r.Logs.Records() {
		if EventName(rec) == name {
			out = append(out, rec)
		}
	}
	return out
}

// LogEvent returns the one record with this event name; zero or several fail
// the test.
func (r *Recorder) LogEvent(t testing.TB, name string) sdklog.Record {
	t.Helper()
	recs := r.LogEvents(name)
	if len(recs) != 1 {
		t.Fatalf("spanrecorder: want exactly 1 log event %q, got %d", name, len(recs))
	}
	return recs[0]
}

// AssertLogAttr checks that a log record attribute equals want (as AssertAttr).
func AssertLogAttr(t testing.TB, rec sdklog.Record, key string, want any) {
	t.Helper()
	got, ok := LogAttr(rec, key)
	if !ok {
		t.Errorf("spanrecorder: log event %q has no attribute %q", EventName(rec), key)
		return
	}
	if !equalValue(got.AsInterface(), want) {
		t.Errorf("spanrecorder: log event %q attribute %q = %v, want %v", EventName(rec), key, got.AsInterface(), want)
	}
}

// AssertLogInSpan checks that a log record carries the span's trace and span IDs.
func AssertLogInSpan(t testing.TB, rec sdklog.Record, s sdktrace.ReadOnlySpan) {
	t.Helper()
	if rec.TraceID() != s.SpanContext().TraceID() || rec.SpanID() != s.SpanContext().SpanID() {
		t.Errorf("spanrecorder: log event %q is not in span %q", EventName(rec), s.Name())
	}
}
