//go:build contract

// contract: telemetry/attributes, the phase 0 (foundations) skeleton part
// (plans/phase-0.md T4, observability.md "Tests"): the resource attributes
// reach an OTLP gRPC receiver on all three signals, every log event carries
// trace context, and no record contains a registered secret value.
package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log/global"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/grpc"

	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

// sink is an in-process OTLP gRPC receiver.
type sink struct {
	coltracepb.UnimplementedTraceServiceServer

	mu      sync.Mutex
	traces  []*coltracepb.ExportTraceServiceRequest
	logs    []*collogspb.ExportLogsServiceRequest
	metrics []*colmetricspb.ExportMetricsServiceRequest
}

func (s *sink) Export(ctx context.Context, r *coltracepb.ExportTraceServiceRequest) (*coltracepb.ExportTraceServiceResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.traces = append(s.traces, r)
	return &coltracepb.ExportTraceServiceResponse{}, nil
}

type logsSink struct {
	collogspb.UnimplementedLogsServiceServer
	*sink
}

func (s logsSink) Export(ctx context.Context, r *collogspb.ExportLogsServiceRequest) (*collogspb.ExportLogsServiceResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs = append(s.logs, r)
	return &collogspb.ExportLogsServiceResponse{}, nil
}

type metricsSink struct {
	colmetricspb.UnimplementedMetricsServiceServer
	*sink
}

func (s metricsSink) Export(ctx context.Context, r *colmetricspb.ExportMetricsServiceRequest) (*colmetricspb.ExportMetricsServiceResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.metrics = append(s.metrics, r)
	return &colmetricspb.ExportMetricsServiceResponse{}, nil
}

func startSink(t *testing.T) (*sink, string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &sink{}
	srv := grpc.NewServer()
	coltracepb.RegisterTraceServiceServer(srv, s)
	collogspb.RegisterLogsServiceServer(srv, logsSink{sink: s})
	colmetricspb.RegisterMetricsServiceServer(srv, metricsSink{sink: s})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return s, lis.Addr().String()
}

// restoreGlobals puts back the OTel and slog globals that Setup replaces.
func restoreGlobals(t *testing.T) {
	tp, mp, lp, prop, lg := otel.GetTracerProvider(), otel.GetMeterProvider(), global.GetLoggerProvider(), otel.GetTextMapPropagator(), slog.Default()
	t.Cleanup(func() {
		otel.SetTracerProvider(tp)
		otel.SetMeterProvider(mp)
		global.SetLoggerProvider(lp)
		otel.SetTextMapPropagator(prop)
		slog.SetDefault(lg)
	})
}

func resourceAttrs(r *resourcepb.Resource) map[string]string {
	out := map[string]string{}
	for _, kv := range r.GetAttributes() {
		out[kv.GetKey()] = kv.GetValue().GetStringValue()
	}
	return out
}

func checkResource(t *testing.T, signal string, r *resourcepb.Resource) {
	t.Helper()
	got := resourceAttrs(r)
	want := map[string]string{"service.name": "kagent-collab", "service.namespace": "kagent", "service.version": "test-1234"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s resource %s = %q, want %q (all: %v)", signal, k, got[k], v, got)
		}
	}
}

// TestAttributesResourceOverOTLP runs Setup against an OTLP gRPC receiver and
// checks the resource on traces, logs and metrics, the log record's trace
// context, the stdout JSON copy, and the 200 ms batch delay.
func TestAttributesResourceOverOTLP(t *testing.T) {
	restoreGlobals(t)
	prevVersion := Version
	Version = "test-1234"
	t.Cleanup(func() { Version = prevVersion })
	t.Setenv("OTEL_SERVICE_NAME", "something-else") // must not win

	s, addr := startSink(t)
	var stdout bytes.Buffer
	tel, err := Setup(context.Background(), Options{Endpoint: addr, Stdout: &stdout})
	if err != nil {
		t.Fatal(err)
	}

	ctx, span := StartSpan(context.Background(), "test.span", []attribute.KeyValue{attribute.String("collab.session_id", "s-1")})
	Event(ctx, "collab.test.event", slog.String("collab.agent", "kagent/echo-a"))
	EndSpan(span, nil)
	counter, err := Meter().Int64Counter("collab.test.calls")
	if err != nil {
		t.Fatal(err)
	}
	counter.Add(ctx, 1)

	// The batch delay is 200 ms: spans and logs arrive without a flush.
	// The SDK defaults (5 s for spans, 1 s for logs) would miss this deadline.
	deadline := time.Now().Add(900 * time.Millisecond)
	for {
		s.mu.Lock()
		n, m := len(s.traces), len(s.logs)
		s.mu.Unlock()
		if n > 0 && m > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after 900 ms: %d trace and %d log exports, want both (batch delay %s)", n, m, BatchDelay)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Metrics export every 5 s; Shutdown flushes them.
	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.metrics) == 0 {
		t.Fatal("no metric export")
	}
	var spanTraceID, spanID []byte
	for _, req := range s.traces {
		for _, rs := range req.GetResourceSpans() {
			checkResource(t, "traces", rs.GetResource())
			for _, ss := range rs.GetScopeSpans() {
				if ss.GetScope().GetName() != ScopeName {
					t.Errorf("span scope = %q, want %q", ss.GetScope().GetName(), ScopeName)
				}
				for _, sp := range ss.GetSpans() {
					if sp.GetName() == "test.span" {
						spanTraceID, spanID = sp.GetTraceId(), sp.GetSpanId()
					}
				}
			}
		}
	}
	if spanTraceID == nil {
		t.Fatal("span test.span not exported")
	}
	found := false
	for _, req := range s.logs {
		for _, rl := range req.GetResourceLogs() {
			checkResource(t, "logs", rl.GetResource())
			for _, sl := range rl.GetScopeLogs() {
				for _, lr := range sl.GetLogRecords() {
					if attrString(lr.GetAttributes(), "event.name") != "collab.test.event" {
						continue
					}
					found = true
					if !bytes.Equal(lr.GetTraceId(), spanTraceID) || !bytes.Equal(lr.GetSpanId(), spanID) {
						t.Errorf("log record trace context %x/%x, want %x/%x", lr.GetTraceId(), lr.GetSpanId(), spanTraceID, spanID)
					}
				}
			}
		}
	}
	if !found {
		t.Error("log event collab.test.event not exported")
	}
	for _, req := range s.metrics {
		for _, rm := range req.GetResourceMetrics() {
			checkResource(t, "metrics", rm.GetResource())
		}
	}

	// The same event as a JSON line on stdout, with the trace IDs.
	line := findJSONLine(t, stdout.String(), "collab.test.event")
	if line["trace_id"] != fmt.Sprintf("%x", spanTraceID) || line["span_id"] != fmt.Sprintf("%x", spanID) {
		t.Errorf("stdout line trace_id/span_id = %v/%v, want %x/%x", line["trace_id"], line["span_id"], spanTraceID, spanID)
	}
	if line["collab.agent"] != "kagent/echo-a" || line["level"] != "INFO" {
		t.Errorf("stdout line = %v", line)
	}
}

func attrString(kvs []*commonpb.KeyValue, key string) string {
	for _, kv := range kvs {
		if kv.GetKey() == key {
			return kv.GetValue().GetStringValue()
		}
	}
	return ""
}

func findJSONLine(t *testing.T, out, event string) map[string]any {
	t.Helper()
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("stdout line is not JSON: %q: %v", l, err)
		}
		if m["event.name"] == event {
			return m
		}
	}
	t.Fatalf("no stdout line with event.name %q in:\n%s", event, out)
	return nil
}

// TestAttributesEveryLogEventCarriesTraceContext logs through every path a
// component uses (Event, the default logger, a derived logger, a group) inside
// a span, and checks each record's trace and span IDs.
func TestAttributesEveryLogEventCarriesTraceContext(t *testing.T) {
	restoreGlobals(t)
	rec := spanrecorder.New(t)
	rec.Install(t)
	var stdout bytes.Buffer
	slog.SetDefault(NewLogger(rec.LoggerProvider, &stdout))

	ctx, span := StartSpan(context.Background(), "mcp.tool/collab_whoami", nil)
	Event(ctx, "collab.policy.decision", slog.String("collab.mode", "open"), slog.Bool("allowed", true))
	slog.InfoContext(ctx, "plain message")
	slog.Default().With("component", "identity").WarnContext(ctx, "derived logger")
	slog.Default().WithGroup("g").ErrorContext(ctx, "grouped", "k", "v")
	child, childSpan := StartSpan(ctx, "identity.resolve", nil)
	Event(child, "collab.test.child")
	childSpan.End()
	span.End()

	parent := rec.Span(t, "mcp.tool/collab_whoami")
	childRO := rec.Span(t, "identity.resolve")
	records := rec.Logs.Records()
	if len(records) != 5 {
		t.Fatalf("got %d log records, want 5", len(records))
	}
	for _, r := range records {
		want := parent
		if spanrecorder.EventName(r) == "collab.test.child" {
			want = childRO
		}
		spanrecorder.AssertLogInSpan(t, r, want)
		if !r.TraceID().IsValid() || !r.SpanID().IsValid() {
			t.Errorf("record %q has no trace context", r.Body().AsString())
		}
	}
	decision := rec.LogEvent(t, "collab.policy.decision")
	spanrecorder.AssertLogAttr(t, decision, "collab.mode", "open")
	spanrecorder.AssertLogAttr(t, decision, "allowed", true)

	// Every stdout line carries the IDs too.
	for _, l := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		tid, _ := m["trace_id"].(string)
		if g, ok := m["g"].(map[string]any); ok && tid == "" {
			tid, _ = g["trace_id"].(string)
		}
		if tid != parent.SpanContext().TraceID().String() {
			t.Errorf("stdout line without the trace ID: %s", l)
		}
	}
}

type tokenHolder struct{ Token string }

// TestAttributesNoRecordContainsSecret registers a secret (as the owner token
// reader does) and logs it in every shape a mistake could take; neither the
// OTel records nor stdout may contain it.
func TestAttributesNoRecordContainsSecret(t *testing.T) {
	restoreGlobals(t)
	rec := spanrecorder.New(t)
	rec.Install(t)
	var stdout bytes.Buffer
	logger := NewLogger(rec.LoggerProvider, &stdout)
	slog.SetDefault(logger)

	const secret = "eyJhbGciOiJub25lIn0.eyJzdWIiOiJhZG1pbkBrYWdlbnQuZGV2In0.owner-token-T4"
	// Bound before registration: a logger built earlier still redacts at
	// Handle time for message and record attributes.
	early := logger.With("early", "ok")
	RegisterSecret(secret)
	RegisterSecret("") // ignored, or everything would be redacted

	ctx, span := StartSpan(context.Background(), "test.secret", nil)
	slog.InfoContext(ctx, "token is "+secret)
	slog.InfoContext(ctx, "attr", "authorization", "Bearer "+secret)
	slog.InfoContext(ctx, "error", "err", errors.New("refused token "+secret))
	slog.InfoContext(ctx, "stringer", "v", tokenHolder{Token: secret})
	slog.InfoContext(ctx, "group", slog.Group("owner", slog.String("token", secret), slog.Int("n", 1)))
	logger.With("bound", secret).InfoContext(ctx, "bound attr")
	early.InfoContext(ctx, "early logger "+secret)
	Event(ctx, "collab.test.secret", slog.String("token", secret))
	slog.InfoContext(ctx, "harmless", "n", 7, "s", "no secret here")
	span.End()

	records := rec.Logs.Records()
	if len(records) != 9 {
		t.Fatalf("got %d records, want 9", len(records))
	}
	redactedSeen := 0
	for _, r := range records {
		var b strings.Builder
		fmt.Fprintf(&b, "%v", r.Body().AsInterface())
		r.WalkAttributes(func(kv attribute.KeyValue) bool {
			fmt.Fprintf(&b, " %s=%v", kv.Key, kv.Value.AsInterface())
			return true
		})
		text := b.String()
		if strings.Contains(text, secret) {
			t.Errorf("OTel record contains the secret: %s", text)
		}
		if strings.Contains(text, Redacted) {
			redactedSeen++
		}
	}
	if redactedSeen != 8 {
		t.Errorf("%d records show %q, want 8", redactedSeen, Redacted)
	}
	if strings.Contains(stdout.String(), secret) {
		t.Errorf("stdout contains the secret:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "no secret here") || !strings.Contains(stdout.String(), `"early":"ok"`) {
		t.Errorf("redaction removed ordinary content:\n%s", stdout.String())
	}
}
