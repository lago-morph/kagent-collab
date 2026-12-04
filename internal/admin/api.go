// Package admin serves the visualizer: the static SPA at /ui/ (embedded in
// the proxy binary) and its backend, /ui/api/* (architecture/ui.md). The view
// model is internal/liveview; this package turns it into HTTP.
//
// Routes (phase 0, foundations):
//
//	GET /ui                      308 to /ui/
//	GET /ui/assets/*             hashed files, Cache-Control immutable
//	GET /ui/*                    index.html, Cache-Control no-cache (SPA fallback)
//	GET /ui/api/snapshot         liveview.Snapshot
//	GET /ui/api/events           SSE (liveview.View.ServeHTTP)
//	GET /ui/api/health           Health
//	GET /ui/api/messages/{id}    liveview.Message, or not_found
//	GET /ui/api/sessions/{id}/queue  liveview.Queue, or not_found (phase 1, A2A)
//	POST /ui/api/demo/pr             DemoPRResponse, 202 (phase 1, A2A; demo.go)
//	POST /ui/api/demo/forget-sessions  ForgetSessionsResponse (phase 1, A2A)
//	any other /ui/api/*          JSON not_found, never HTML
//
// Every /ui/api/* error has one body shape, {"error":{"code","message"}},
// with the shared codes. Guard is the actor-JWT accident guard for /ui/api/*
// and /v1/*.
package admin

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/reconciler"
	"kagent-collab/proxy/internal/telemetry"
)

// KagentVersion is the kagent release the demo runs (snapshot build.kagent).
const KagentVersion = "v1.0.1"

// Error codes (glossary "Error codes") and their HTTP statuses (ui.md
// "Serving at /ui").
const (
	CodeInvalidArgument    = "invalid_argument"
	CodeUnauthenticated    = "unauthenticated"
	CodePermissionDenied   = "permission_denied"
	CodeNotFound           = "not_found"
	CodeConflict           = "conflict"
	CodeFailedPrecondition = "failed_precondition"
	CodeInternal           = "internal"
	CodeUnavailable        = "unavailable"
)

var codeStatus = map[string]int{
	CodeInvalidArgument:    http.StatusBadRequest,
	CodeUnauthenticated:    http.StatusUnauthorized,
	CodePermissionDenied:   http.StatusForbidden,
	CodeNotFound:           http.StatusNotFound,
	CodeConflict:           http.StatusConflict,
	CodeFailedPrecondition: http.StatusPreconditionFailed,
	CodeInternal:           http.StatusInternalServerError,
	CodeUnavailable:        http.StatusServiceUnavailable,
}

// ErrorBody is the one error shape of every endpoint.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail is ErrorBody.error.
type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// WriteError writes the error body with the code's HTTP status. Later
// handlers (/v1/*, demo controls) use it too.
func WriteError(w http.ResponseWriter, code, message string) {
	status, ok := codeStatus[code]
	if !ok {
		status = http.StatusInternalServerError
	}
	writeJSON(w, status, ErrorBody{Error: ErrorDetail{Code: code, Message: message}})
}

// WriteJSON writes v as JSON with status 200.
func WriteJSON(w http.ResponseWriter, v any) { writeJSON(w, http.StatusOK, v) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("admin: write response", "error", err)
	}
}

// Options wires the admin routes.
type Options struct {
	// View is the live view (required).
	View *liveview.View
	// Cache is the reconciler's cache, for the catalog (required).
	Cache reconciler.Cache
	// Config gives phase and policy modes.
	Config config.Config
	// Health serves /ui/api/health (required). Its Run loop is the caller's.
	Health *Health
	// UI is the built SPA (index.html, assets/...). Nil means the embedded
	// uidist.
	UI UIFiles
	// Queues reads the forwarder's per-session queues for
	// GET /ui/api/sessions/{id}/queue. Nil leaves the route out (not_found).
	Queues Queues
	// Entry is the external entry's in-process call, for the demo controls
	// (POST /ui/api/demo/*). Nil leaves those routes out (not_found).
	Entry DemoEntry
	// Replies is where the demo controls hear automatic replies to their
	// messages, to turn pr-reviewer's into reviews. Nil: no reviews.
	Replies ExternalReplies
}

// Queues is the part of the A2A forwarder the queue endpoint reads
// (a2a.Forwarder.Queue): the held messages of one session, or false for a
// session the forwarder doesn't know.
type Queues interface {
	Queue(sessionID string) (liveview.Queue, bool)
}

// Register adds the /ui and /ui/api routes to mux, each request inside an
// otelhttp span, and sets the view's policy from the config (event "policy").
// Wrap the whole server handler with Guard as well.
func Register(mux *http.ServeMux, o Options) {
	o.View.Policy(policyOf(o.Config))
	ui := o.UI
	if ui == nil {
		ui = Embedded()
	}
	api := http.NewServeMux()
	api.HandleFunc("GET /ui/api/snapshot", func(w http.ResponseWriter, r *http.Request) {
		snap, err := snapshot(r.Context(), o)
		if err != nil {
			WriteError(w, CodeInternal, "snapshot: "+err.Error())
			return
		}
		WriteJSON(w, snap)
	})
	api.Handle("GET /ui/api/events", o.View)
	api.Handle("GET /ui/api/health", o.Health)
	api.HandleFunc("GET /ui/api/messages/{id}", func(w http.ResponseWriter, r *http.Request) {
		m, ok := o.View.GetMessage(r.PathValue("id"))
		if !ok {
			WriteError(w, CodeNotFound, "message not found (the proxy keeps the newest 2,000)")
			return
		}
		WriteJSON(w, m)
	})
	if o.Queues != nil {
		api.HandleFunc("GET /ui/api/sessions/{id}/queue", func(w http.ResponseWriter, r *http.Request) {
			q, ok := o.Queues.Queue(r.PathValue("id"))
			if !ok {
				WriteError(w, CodeNotFound, "session not known to the proxy")
				return
			}
			WriteJSON(w, q)
		})
	}
	if o.Entry != nil {
		newDemo(o.Entry, o.Replies, o.View).register(api)
	}
	api.HandleFunc("/ui/api/", func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, CodeNotFound, "no such endpoint: "+r.Method+" "+r.URL.Path)
	})

	mux.Handle("/ui/api/", traced(api))
	mux.Handle("GET /ui", http.RedirectHandler("/ui/", http.StatusPermanentRedirect))
	mux.Handle("/ui/", traced(staticHandler(ui)))
}

// traced wraps h in an otelhttp SERVER span named "<method> <path>" (ui.md:
// each request gets an otelhttp span).
func traced(h http.Handler) http.Handler {
	return otelhttp.NewHandler(h, "ui", otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
		return r.Method + " " + r.URL.Path
	}))
}

func policyOf(c config.Config) liveview.Policy {
	m := c.Policy.Mode
	return liveview.Policy{A2A: m.A2A, Channel: m.Channel, KV: m.KV, Object: m.Object}
}

// snapshot is the view's live state plus the parts admin owns: phase, the
// catalog from the reconciler's cache, scenarios, rules and build. Phase 0
// (foundations) has Agents only; scenario A (scenarios.pr) shows from phase
// 1 (A2A); the rest are empty lists until their phase.
func snapshot(ctx context.Context, o Options) (liveview.Snapshot, error) {
	snap := o.View.Snapshot()
	snap.Phase = o.Config.Phase
	agents, err := refs(ctx, o.Cache, reconciler.KindAgent)
	if err != nil {
		return snap, err
	}
	kvs, err := refs(ctx, o.Cache, reconciler.KindKVStore)
	if err != nil {
		return snap, err
	}
	stores, err := refs(ctx, o.Cache, reconciler.KindObjectStore)
	if err != nil {
		return snap, err
	}
	snap.Catalog.Agents, snap.Catalog.KVStores, snap.Catalog.ObjectStores = agents, kvs, stores
	if o.Config.Phase >= 1 {
		snap.Scenarios.PR = liveview.PRScenario{Agent: DemoNamespace + "/" + PRReviewer, Repos: prRepoNames()}
	}
	snap.Build = liveview.Build{Proxy: telemetry.Version, Kagent: KagentVersion}
	return snap, nil
}

// refs lists a kind as "namespace/name", in the cache's stable order.
func refs(ctx context.Context, c reconciler.Cache, kind string) ([]string, error) {
	metas, err := c.ListAll(ctx, kind)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(metas))
	for _, m := range metas {
		out = append(out, m.Namespace+"/"+m.Name)
	}
	return out, nil
}
