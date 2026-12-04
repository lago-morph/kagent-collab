package telemetry

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/trace"
)

// Redacted replaces a registered secret in log output.
const Redacted = "[redacted]"

var secrets struct {
	mu     sync.RWMutex
	values []string
}

// RegisterSecret makes every logger from NewLogger replace v with
// "[redacted]" in messages and attribute values from now on. The owner token
// reader registers each token it loads. Empty values are ignored.
func RegisterSecret(v string) {
	if v == "" {
		return
	}
	secrets.mu.Lock()
	defer secrets.mu.Unlock()
	for _, s := range secrets.values {
		if s == v {
			return
		}
	}
	secrets.values = append(secrets.values, v)
}

func currentSecrets() []string {
	secrets.mu.RLock()
	defer secrets.mu.RUnlock()
	return secrets.values
}

func scrubString(s string, secs []string) string {
	for _, sec := range secs {
		if strings.Contains(s, sec) {
			s = strings.ReplaceAll(s, sec, Redacted)
		}
	}
	return s
}

func scrubAttr(a slog.Attr, secs []string) slog.Attr {
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return slog.String(a.Key, scrubString(v.String(), secs))
	case slog.KindGroup:
		group := v.Group()
		out := make([]any, len(group))
		for i, g := range group {
			out[i] = scrubAttr(g, secs)
		}
		return slog.Group(a.Key, out...)
	case slog.KindAny:
		// Errors, Stringers and structs: render them and keep the original
		// value unless the rendering holds a secret.
		if s := fmt.Sprint(v.Any()); scrubString(s, secs) != s {
			return slog.String(a.Key, scrubString(s, secs))
		}
	}
	return slog.Attr{Key: a.Key, Value: v}
}

// redactHandler removes registered secrets before any handler sees a record.
type redactHandler struct{ next slog.Handler }

func (h *redactHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.next.Enabled(ctx, l)
}

func (h *redactHandler) Handle(ctx context.Context, r slog.Record) error {
	secs := currentSecrets()
	if len(secs) == 0 {
		return h.next.Handle(ctx, r)
	}
	out := slog.NewRecord(r.Time, r.Level, scrubString(r.Message, secs), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(scrubAttr(a, secs))
		return true
	})
	return h.next.Handle(ctx, out)
}

func (h *redactHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	secs := currentSecrets()
	scrubbed := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		scrubbed[i] = scrubAttr(a, secs)
	}
	return &redactHandler{h.next.WithAttrs(scrubbed)}
}

func (h *redactHandler) WithGroup(name string) slog.Handler {
	return &redactHandler{h.next.WithGroup(name)}
}

// traceIDHandler adds trace_id and span_id from ctx to stdout lines, so
// `kubectl logs` lines can be matched to traces. (OTel log records carry the
// trace context natively.)
type traceIDHandler struct{ next slog.Handler }

func (h *traceIDHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.next.Enabled(ctx, l)
}

func (h *traceIDHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r = r.Clone()
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	return h.next.Handle(ctx, r)
}

func (h *traceIDHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &traceIDHandler{h.next.WithAttrs(attrs)}
}

func (h *traceIDHandler) WithGroup(name string) slog.Handler {
	return &traceIDHandler{h.next.WithGroup(name)}
}
