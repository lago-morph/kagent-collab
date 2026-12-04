package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/telemetry"
)

// The demo controls (architecture/ui.md "Demo-control endpoints"): the
// visualizer's buttons, which play the webhook handler (scenario A) and the
// alert sender (scenario C). Every button that sends something sends a real
// message through the external entry's in-process call (a2a.Entry.Submit),
// so session creation and the per-session queue happen in the forwarder, and
// the automatic reply comes back to the proxy. The demo caches live here, in
// the proxy, so a reload and a second viewer see the same state.
//
// Phase 1 (A2A) serves POST /ui/api/demo/pr and
// POST /ui/api/demo/forget-sessions; the incident alert arrives in phase 3
// (channels).

// DemoNamespace is the namespace of the demo Agents.
const DemoNamespace = "kagent"

// Demo scenarios (the forget-sessions body, collab.demo.action values).
const (
	ScenarioPR       = "pr"
	ScenarioIncident = "incident"
)

// Demo actions (collab.demo.action; the span is demo.action/<action>).
const (
	ActionPR             = "pr"
	ActionForgetSessions = "forget-sessions"
)

// Telemetry names of the demo controls (glossary "Telemetry names";
// observability.md "Spans the proxy adds").
const (
	// SpanDemoActionPrefix + action is the root SERVER span of a button press.
	SpanDemoActionPrefix = "demo.action/"
	AttrDemoAction       = "collab.demo.action"
	AttrDemoRepo         = "collab.demo.repo"
	AttrErrorCode        = "error.code"
	// EventDemoCacheChanged is logged when a demo cache changes.
	EventDemoCacheChanged = "collab.demo.cache.changed"
)

// maxDemoBody caps a demo-control request body.
const maxDemoBody = 4096

// DemoEntry is the external entry's in-process call (a2a.Entry.Submit).
type DemoEntry interface {
	Submit(ctx context.Context, req a2a.SubmitRequest) (a2a.SubmitResult, error)
}

// ExternalReplies is where the demo controls hear automatic replies to
// external-entry sends (a2a.Forwarder.OnExternalReply).
type ExternalReplies interface {
	OnExternalReply(fn func(ctx context.Context, r a2a.ExternalReply))
}

// ForgetSessionsResponse is the answer to POST /ui/api/demo/forget-sessions.
type ForgetSessionsResponse struct {
	Caches liveview.DemoCaches `json:"caches"`
}

// demo is the demo controls' state.
type demo struct {
	entry DemoEntry
	sink  liveview.Sink

	// pr is scenario A's mutex. A click holds it from the PR number to the
	// cache update, so two first clicks on a repo create one session (the
	// second waits for the first's CreateSession) and PR numbers are
	// enqueued in order.
	pr      sync.Mutex
	prNext  map[string]int    // the next PR number per repo
	prCache map[string]string // repo -> session ID

	// cachesMu guards caches, the DemoCaches the live view last got, so
	// every caches event is the whole, current value.
	cachesMu sync.Mutex
	caches   liveview.DemoCaches

	// reqMu guards prRequests: message_id -> the PR request it carried,
	// until its automatic reply arrives.
	reqMu      sync.Mutex
	prRequests map[string]prRequest
}

type prRequest struct {
	repo string
	pr   int
}

func newDemo(entry DemoEntry, replies ExternalReplies, sink liveview.Sink) *demo {
	d := &demo{
		entry: entry, sink: sink,
		prNext:     map[string]int{},
		prCache:    map[string]string{},
		caches:     liveview.DemoCaches{Repos: map[string]*string{}, Responders: map[string]*string{}},
		prRequests: map[string]prRequest{},
	}
	for _, r := range prRepos {
		d.prNext[r.name] = r.firstPR
		d.caches.Repos[r.name] = nil
	}
	if replies != nil {
		replies.OnExternalReply(d.onExternalReply)
	}
	return d
}

// register adds the demo-control routes to the /ui/api mux.
func (d *demo) register(api *http.ServeMux) {
	api.HandleFunc("POST /ui/api/demo/pr", d.handlePR)
	api.HandleFunc("POST /ui/api/demo/forget-sessions", d.handleForgetSessions)
}

// action is one button press: its root span and recent-trace entry.
type action struct {
	ctx     context.Context
	span    trace.Span
	id      string
	name    string
	start   time.Time
	traceID string
	sink    liveview.Sink
}

// startAction opens demo.action/<name>, a new root SERVER span (not a child
// of the request's otelhttp span: a button press is a root of the proxy's
// own), and adds its trace to the live view's recent traces.
func (d *demo) startAction(r *http.Request, name string) *action {
	spanName := SpanDemoActionPrefix + name
	start := time.Now()
	ctx, span := telemetry.StartSpan(r.Context(), spanName, []attribute.KeyValue{attribute.String(AttrDemoAction, name)},
		trace.WithNewRoot(), trace.WithSpanKind(trace.SpanKindServer))
	a := &action{ctx: ctx, span: span, id: uuid.NewString(), name: spanName, start: start,
		traceID: span.SpanContext().TraceID().String(), sink: d.sink}
	d.sink.Trace(liveview.RecentTrace{TraceID: a.traceID, Root: spanName, Start: liveview.At(start)})
	return a
}

// fail ends the action with an error code and writes the error body.
func (a *action) fail(w http.ResponseWriter, code, message string) {
	a.span.SetAttributes(attribute.String(AttrErrorCode, code))
	a.span.SetStatus(codes.Error, message)
	a.span.End()
	a.sink.Trace(liveview.RecentTrace{TraceID: a.traceID, Root: a.name, Start: liveview.At(a.start), Error: true})
	WriteError(w, code, message)
}

// failErr ends the action with a Submit error: an *a2a.EntryError keeps its
// code, anything else is internal.
func (a *action) failErr(w http.ResponseWriter, err error) {
	var ee *a2a.EntryError
	if errors.As(err, &ee) {
		a.fail(w, ee.Code, ee.Message)
		return
	}
	a.fail(w, CodeInternal, err.Error())
}

// decodeBody reads a small JSON body into v.
func decodeBody(r *http.Request, v any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxDemoBody+1))
	if err != nil {
		return errors.New("could not read the request body")
	}
	if len(body) > maxDemoBody {
		return errors.New("request body too large")
	}
	if err := json.Unmarshal(body, v); err != nil {
		return errors.New("request body is not a JSON object: " + err.Error())
	}
	return nil
}

// handleForgetSessions is POST /ui/api/demo/forget-sessions
// {scenario: "pr"|"incident"}: it clears that scenario's demo cache and
// emits caches. Nothing is sent to kagent; the sessions stay in the view
// model and in kagent (normal expiry). "incident" is accepted and does
// nothing until phase 3 (channels), which adds the responder cache.
func (d *demo) handleForgetSessions(w http.ResponseWriter, r *http.Request) {
	a := d.startAction(r, ActionForgetSessions)
	var req struct {
		Scenario string `json:"scenario"`
	}
	if err := decodeBody(r, &req); err != nil {
		a.fail(w, CodeInvalidArgument, err.Error())
		return
	}
	switch req.Scenario {
	case ScenarioPR:
		d.pr.Lock()
		clear(d.prCache)
		caches := d.setCaches(a.ctx, ActionForgetSessions, func(c *liveview.DemoCaches) {
			for repo := range c.Repos {
				c.Repos[repo] = nil
			}
		})
		d.pr.Unlock()
		a.span.End()
		WriteJSON(w, ForgetSessionsResponse{Caches: caches})
	case ScenarioIncident:
		a.span.End()
		WriteJSON(w, ForgetSessionsResponse{Caches: d.currentCaches()})
	default:
		a.fail(w, CodeInvalidArgument, `scenario must be "pr" or "incident"`)
	}
}

// setCaches changes the demo caches, emits the whole value as a caches event
// and logs collab.demo.cache.changed. It returns the new value.
func (d *demo) setCaches(ctx context.Context, action string, change func(*liveview.DemoCaches), attrs ...slog.Attr) liveview.DemoCaches {
	d.cachesMu.Lock()
	defer d.cachesMu.Unlock()
	change(&d.caches)
	d.sink.Caches(d.caches)
	telemetry.Event(ctx, EventDemoCacheChanged, append([]slog.Attr{slog.String(AttrDemoAction, action)}, attrs...)...)
	return copyCaches(d.caches)
}

func (d *demo) currentCaches() liveview.DemoCaches {
	d.cachesMu.Lock()
	defer d.cachesMu.Unlock()
	return copyCaches(d.caches)
}

func copyCaches(c liveview.DemoCaches) liveview.DemoCaches {
	out := liveview.DemoCaches{Repos: map[string]*string{}, Responders: map[string]*string{}}
	for k, v := range c.Repos {
		if v != nil {
			s := *v
			v = &s
		}
		out.Repos[k] = v
	}
	for k, v := range c.Responders {
		if v != nil {
			s := *v
			v = &s
		}
		out.Responders[k] = v
	}
	return out
}
