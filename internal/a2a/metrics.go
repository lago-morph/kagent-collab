package a2a

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"kagent-collab/proxy/internal/telemetry"
)

// The forwarder's metrics (observability.md: for Grafana dashboards only;
// the live view never reads them).
const (
	// MetricQueueDepth is a gauge: every message held in every session's
	// inbound queue, the heads being delivered or retried included. No
	// session label.
	MetricQueueDepth = "collab.queue.depth"
	// MetricDeliveries counts delivery attempts by collab.message_kind and
	// outcome (busy, accepted or failed: the a2a.attempt outcomes).
	MetricDeliveries = "collab.a2a.deliveries"
)

// metrics are the forwarder's instruments, from the proxy's meter.
type metrics struct {
	deliveries metric.Int64Counter
}

// newMetrics builds the instruments; the gauge reads the queues when the
// meter collects.
func (f *Forwarder) newMetrics(meter metric.Meter) (metrics, error) {
	if meter == nil {
		meter = telemetry.Meter()
	}
	deliveries, err := meter.Int64Counter(MetricDeliveries,
		metric.WithDescription("A2A delivery attempts, by message kind and outcome"))
	if err != nil {
		return metrics{}, fmt.Errorf("a2a: metric %s: %w", MetricDeliveries, err)
	}
	_, err = meter.Int64ObservableGauge(MetricQueueDepth,
		metric.WithDescription("Messages held in all per-session inbound queues"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			o.Observe(int64(f.heldMessages()))
			return nil
		}))
	if err != nil {
		return metrics{}, fmt.Errorf("a2a: metric %s: %w", MetricQueueDepth, err)
	}
	return metrics{deliveries: deliveries}, nil
}

// heldMessages is every message held in every queue.
func (f *Forwarder) heldMessages() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, q := range f.queues {
		n += len(q.items)
	}
	return n
}

// delivered counts one delivery attempt.
func (f *Forwarder) delivered(ctx context.Context, m Message, outcome string) {
	f.metrics.deliveries.Add(ctx, 1, metric.WithAttributes(
		attribute.String(AttrMessageKind, string(m.Kind)),
		attribute.String(AttrOutcome, outcome),
	))
}
