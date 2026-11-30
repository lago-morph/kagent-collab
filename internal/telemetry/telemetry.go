// Package telemetry is the proxy's own OpenTelemetry setup (observability.md
// "The proxy's own telemetry"): resource service.name=kagent-collab,
// service.namespace=kagent and service.version; traces, logs (through an slog
// bridge) and metrics over OTLP gRPC to telemetry.otlpEndpoint
// (collab-collector); the same logs as JSON on stdout; a 200 ms span and log
// batch delay and a 5 s metric interval. It also has the span and event.name
// log helpers the components use.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/global"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Resource values (glossary, observability.md).
const (
	ServiceName      = "kagent-collab"
	ServiceNamespace = "kagent"
	// ScopeName is the instrumentation scope of the proxy's tracer, meter and
	// logger.
	ScopeName = "kagent-collab/proxy"
)

// Export timing (observability.md).
const (
	BatchDelay     = 200 * time.Millisecond
	MetricInterval = 5 * time.Second
)

// Version is service.version. The image build sets it with
// -ldflags "-X kagent-collab/proxy/internal/telemetry.Version=<git sha>".
var Version = "dev"

// Options configures Setup.
type Options struct {
	// Endpoint is host:port of the OTLP gRPC receiver, without TLS
	// (config telemetry.otlpEndpoint).
	Endpoint string
	// Stdout receives the JSON log lines; nil means os.Stdout.
	Stdout io.Writer
}

// Telemetry holds the providers Setup installed.
type Telemetry struct {
	TracerProvider *sdktrace.TracerProvider
	MeterProvider  *sdkmetric.MeterProvider
	LoggerProvider *sdklog.LoggerProvider
	// Logger is also slog's default logger.
	Logger *slog.Logger
}

// Resource is the proxy's OTel resource.
func Resource() *resource.Resource {
	ours := resource.NewSchemaless(
		attribute.String("service.name", ServiceName),
		attribute.String("service.namespace", ServiceNamespace),
		attribute.String("service.version", Version),
	)
	// Ours last, so OTEL_SERVICE_NAME and friends can't rename the proxy.
	r, err := resource.Merge(resource.Default(), ours)
	if err != nil {
		return ours
	}
	return r
}

// Setup builds the OTLP exporters and installs the providers, the W3C trace
// context propagator and the slog default logger as globals. The gRPC
// exporters connect lazily: the proxy starts even when the collector is
// down, and its logs still reach stdout.
func Setup(ctx context.Context, opts Options) (*Telemetry, error) {
	if opts.Endpoint == "" {
		return nil, errors.New("telemetry: no OTLP endpoint")
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	res := Resource()

	spanExp, err := otlptracegrpc.New(ctx, otlptracegrpc.WithEndpoint(opts.Endpoint), otlptracegrpc.WithInsecure())
	if err != nil {
		return nil, fmt.Errorf("telemetry: trace exporter: %w", err)
	}
	metricExp, err := otlpmetricgrpc.New(ctx, otlpmetricgrpc.WithEndpoint(opts.Endpoint), otlpmetricgrpc.WithInsecure())
	if err != nil {
		return nil, fmt.Errorf("telemetry: metric exporter: %w", err)
	}
	logExp, err := otlploggrpc.New(ctx, otlploggrpc.WithEndpoint(opts.Endpoint), otlploggrpc.WithInsecure())
	if err != nil {
		return nil, fmt.Errorf("telemetry: log exporter: %w", err)
	}

	t := &Telemetry{
		TracerProvider: sdktrace.NewTracerProvider(
			sdktrace.WithResource(res),
			sdktrace.WithBatcher(spanExp, sdktrace.WithBatchTimeout(BatchDelay)),
		),
		MeterProvider: sdkmetric.NewMeterProvider(
			sdkmetric.WithResource(res),
			sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExp, sdkmetric.WithInterval(MetricInterval))),
		),
		LoggerProvider: sdklog.NewLoggerProvider(
			sdklog.WithResource(res),
			sdklog.WithProcessor(sdklog.NewBatchProcessor(logExp, sdklog.WithExportInterval(BatchDelay))),
		),
	}
	t.Logger = NewLogger(t.LoggerProvider, opts.Stdout)

	otel.SetTracerProvider(t.TracerProvider)
	otel.SetMeterProvider(t.MeterProvider)
	global.SetLoggerProvider(t.LoggerProvider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	slog.SetDefault(t.Logger)
	return t, nil
}

// Shutdown flushes and stops every provider.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	return errors.Join(
		t.TracerProvider.Shutdown(ctx),
		t.MeterProvider.Shutdown(ctx),
		t.LoggerProvider.Shutdown(ctx),
	)
}

// NewLogger is the proxy's slog logger: every record goes to the OTel log
// provider (with the trace context of the ctx passed to the *Context
// methods) and as a JSON line to stdout (with trace_id and span_id). Values
// registered with RegisterSecret are redacted from both.
func NewLogger(lp log.LoggerProvider, stdout io.Writer) *slog.Logger {
	json := &traceIDHandler{slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: slog.LevelInfo})}
	bridge := otelslog.NewHandler(ScopeName, otelslog.WithLoggerProvider(lp), otelslog.WithVersion(Version))
	return slog.New(&redactHandler{slog.NewMultiHandler(json, bridge)})
}
