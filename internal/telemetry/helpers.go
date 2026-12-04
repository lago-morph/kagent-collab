package telemetry

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// EventNameKey is the log attribute that names a proxy log event
// (observability.md, the event.name table).
const EventNameKey = "event.name"

// Tracer is the proxy's tracer, from the global provider.
func Tracer() trace.Tracer { return otel.Tracer(ScopeName) }

// Meter is the proxy's meter, from the global provider.
func Meter() metric.Meter { return otel.Meter(ScopeName) }

// StartSpan starts an INTERNAL span (unless opts set another kind) with
// these attributes, as a child of the span in ctx if there is one.
func StartSpan(ctx context.Context, name string, attrs []attribute.KeyValue, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	opts = append([]trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(attrs...)}, opts...)
	return Tracer().Start(ctx, name, opts...)
}

// EndSpan ends a span, first marking it failed if err is not nil. Pass only
// errors whose text is safe to export (no tokens or payloads).
func EndSpan(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}

// Event writes an INFO log record with event.name set to name (and the name
// as its message) through slog's default logger. Call it with the ctx of the
// span it belongs to, so the record carries that trace context.
func Event(ctx context.Context, name string, attrs ...slog.Attr) {
	slog.Default().LogAttrs(ctx, slog.LevelInfo, name, append([]slog.Attr{slog.String(EventNameKey, name)}, attrs...)...)
}
