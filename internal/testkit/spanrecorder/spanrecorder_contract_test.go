//go:build contract

package spanrecorder_test

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/global"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/testkit/spanrecorder"
)

func TestRecorder(t *testing.T) {
	r := spanrecorder.New(t)
	r.Install(t)
	tracer := otel.Tracer("test")
	logger := global.Logger("test")

	ctx, root := tracer.Start(context.Background(), "a2a.deliver", trace.WithAttributes(attribute.String("collab.session.id", "s-1"), attribute.Int("collab.attempt", 2)))
	linked := root.SpanContext()
	cctx, child := tracer.Start(ctx, "mcp.tool/collab_whoami", trace.WithLinks(trace.Link{SpanContext: linked}))
	child.AddEvent("collab.cache.miss")
	var rec otellog.Record
	rec.SetEventName("collab.turn.ended")
	rec.AddAttributes(attribute.String("collab.task.id", "t-1"))
	logger.Emit(cctx, rec)
	var old otellog.Record
	old.AddAttributes(attribute.String("event.name", "collab.legacy"))
	logger.Emit(ctx, old)
	child.End()
	root.End()

	p := r.Span(t, "a2a.deliver")
	c := r.Span(t, "mcp.tool/collab_whoami")
	spanrecorder.AssertRoot(t, p)
	spanrecorder.AssertParent(t, c, p)
	spanrecorder.AssertSameTrace(t, p, c)
	spanrecorder.AssertLinked(t, c, linked)
	spanrecorder.AssertEvent(t, c, "collab.cache.miss")
	spanrecorder.AssertAttr(t, p, "collab.session.id", "s-1")
	spanrecorder.AssertAttr(t, p, "collab.attempt", 2)
	spanrecorder.AssertNoAttr(t, c, "collab.session.id")
	r.NoSpan(t, "absent")

	ended := r.LogEvent(t, "collab.turn.ended")
	spanrecorder.AssertLogAttr(t, ended, "collab.task.id", "t-1")
	spanrecorder.AssertLogInSpan(t, ended, c)
	r.LogEvent(t, "collab.legacy")

	r.Reset()
	if len(r.Ended()) != 0 || len(r.Logs.Records()) != 0 {
		t.Fatal("Reset kept data")
	}
}

// WaitNamed and WaitSpan return once spans that end on another goroutine,
// after the caller has moved on, have ended.
func TestRecorderWaits(t *testing.T) {
	r := spanrecorder.New(t)
	tracer := r.TracerProvider.Tracer("test")
	_, early := tracer.Start(context.Background(), "mcp.tool/collab_list")
	early.End()
	start := make(chan struct{})
	go func() {
		<-start
		for range 2 {
			_, s := tracer.Start(context.Background(), "mcp.tool/collab_list")
			s.End()
		}
		_, s := tracer.Start(context.Background(), "mcp.tool/collab_whoami")
		s.End()
	}()
	if got := r.WaitNamed(t, "mcp.tool/collab_list", 1); len(got) != 1 {
		t.Fatalf("WaitNamed(1) = %d spans before the others started", len(got))
	}
	close(start)
	if got := r.WaitNamed(t, "mcp.tool/collab_list", 3); len(got) != 3 {
		t.Fatalf("WaitNamed(3) = %d spans", len(got))
	}
	r.WaitSpan(t, "mcp.tool/collab_whoami")
}
