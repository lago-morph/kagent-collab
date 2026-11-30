package admin

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/kagent/apiv1"
	"kagent-collab/proxy/internal/liveview"
)

// Health check names, the keys of HealthResponse.Checks.
const (
	CheckProxy        = "proxy"
	CheckController   = "controller"
	CheckAgentgateway = "agentgateway"
	CheckCollector    = "collector"
	CheckOtelLgtm     = "otelLgtm"
)

// HealthChecks lists every check, in footer order.
var HealthChecks = []string{CheckProxy, CheckController, CheckAgentgateway, CheckCollector, CheckOtelLgtm}

// Health check defaults (ui.md "GET /ui/api/health", deployment-spec.md).
const (
	DefaultAgentgatewayAddr = "kagent-edge.kagent.svc:8080"
	DefaultCollectorURL     = "http://collab-collector.observability.svc:13133/"
	DefaultOtelLgtmURL      = "http://otel-lgtm.observability.svc:3000/grafana/api/health"
	DefaultHealthInterval   = 5 * time.Second
	DefaultHealthTimeout    = 2 * time.Second
)

// SessionLister is the owner's ListSessions, the controller check.
// *kagent.Client satisfies it once it has the owner credential (T6).
type SessionLister interface {
	ListSessions(ctx context.Context, req kagent.ListSessionsRequest) ([]*apiv1.Session, string, error)
}

// HealthOptions configures Health. Zero values take the defaults.
type HealthOptions struct {
	// Epoch is the live view's epoch, echoed in the response.
	Epoch string
	// GrafanaBaseURL is config grafanaBaseUrl.
	GrafanaBaseURL string
	// Controller runs the controller check: ListSessions{limit: 1} as the
	// owner. Nil until the owner credential is wired; the check then fails
	// with "owner credential not wired".
	Controller SessionLister
	// AgentgatewayAddr is TCP-connected (host:port).
	AgentgatewayAddr string
	// CollectorURL and OtelLgtmURL are fetched with GET; 2xx is ok.
	CollectorURL string
	OtelLgtmURL  string
	// Interval between check rounds, and Timeout of each check.
	Interval time.Duration
	Timeout  time.Duration
}

// CheckResult is one check.
type CheckResult struct {
	OK        bool          `json:"ok"`
	Detail    string        `json:"detail,omitempty"`
	CheckedAt liveview.Time `json:"checkedAt"`
}

// HealthResponse is GET /ui/api/health. OK is true when every check is.
type HealthResponse struct {
	Epoch          string                 `json:"epoch"`
	OK             bool                   `json:"ok"`
	GrafanaBaseURL string                 `json:"grafanaBaseUrl"`
	Checks         map[string]CheckResult `json:"checks"`
}

// Health runs the backend checks every Interval in Run and serves the latest
// results. It is not on SSE, so it works when SSE is broken; the UI polls it
// every 10 s.
type Health struct {
	o      HealthOptions
	client *http.Client

	mu     sync.Mutex
	checks map[string]CheckResult
}

// NewHealth builds a Health; nothing is checked until Run (or CheckOnce).
func NewHealth(o HealthOptions) *Health {
	if o.AgentgatewayAddr == "" {
		o.AgentgatewayAddr = DefaultAgentgatewayAddr
	}
	if o.CollectorURL == "" {
		o.CollectorURL = DefaultCollectorURL
	}
	if o.OtelLgtmURL == "" {
		o.OtelLgtmURL = DefaultOtelLgtmURL
	}
	if o.Interval <= 0 {
		o.Interval = DefaultHealthInterval
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultHealthTimeout
	}
	h := &Health{o: o, client: &http.Client{Timeout: o.Timeout}, checks: map[string]CheckResult{}}
	now := liveview.Now()
	for _, name := range HealthChecks[1:] {
		h.checks[name] = CheckResult{OK: false, Detail: "not checked yet", CheckedAt: now}
	}
	return h
}

// Run checks at once and then every Interval until ctx ends.
func (h *Health) Run(ctx context.Context) {
	t := time.NewTicker(h.o.Interval)
	defer t.Stop()
	for {
		h.CheckOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// CheckOnce runs every check once, in parallel, and stores the results.
func (h *Health) CheckOnce(ctx context.Context) {
	checks := map[string]func(context.Context) error{
		CheckController:   h.checkController,
		CheckAgentgateway: h.checkAgentgateway,
		CheckCollector:    func(ctx context.Context) error { return h.checkGET(ctx, h.o.CollectorURL) },
		CheckOtelLgtm:     func(ctx context.Context) error { return h.checkGET(ctx, h.o.OtelLgtmURL) },
	}
	var wg sync.WaitGroup
	for name, check := range checks {
		wg.Go(func() {
			cctx, cancel := context.WithTimeout(ctx, h.o.Timeout)
			defer cancel()
			err := check(cctx)
			res := CheckResult{OK: err == nil, CheckedAt: liveview.Now()}
			if err != nil {
				res.Detail = err.Error()
			}
			h.mu.Lock()
			h.checks[name] = res
			h.mu.Unlock()
		})
	}
	wg.Wait()
}

func (h *Health) checkController(ctx context.Context) error {
	if h.o.Controller == nil {
		return fmt.Errorf("owner credential not wired")
	}
	_, _, err := h.o.Controller.ListSessions(ctx, kagent.ListSessionsRequest{Limit: 1})
	return err
}

func (h *Health) checkAgentgateway(ctx context.Context) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", h.o.AgentgatewayAddr)
	if err != nil {
		return err
	}
	return conn.Close()
}

func (h *Health) checkGET(ctx context.Context, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return nil
}

// Current returns the latest results, with the proxy check (always ok: it
// answered) at the current time.
func (h *Health) Current() HealthResponse {
	resp := HealthResponse{Epoch: h.o.Epoch, OK: true, GrafanaBaseURL: h.o.GrafanaBaseURL, Checks: map[string]CheckResult{}}
	resp.Checks[CheckProxy] = CheckResult{OK: true, CheckedAt: liveview.Now()}
	h.mu.Lock()
	for name, res := range h.checks {
		resp.Checks[name] = res
	}
	h.mu.Unlock()
	for _, res := range resp.Checks {
		resp.OK = resp.OK && res.OK
	}
	return resp
}

// ServeHTTP serves GET /ui/api/health.
func (h *Health) ServeHTTP(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, h.Current()) }
