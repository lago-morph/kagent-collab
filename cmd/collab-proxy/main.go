// Command collab-proxy is the kagent-collab proxy. Phase 0 (foundations) T4,
// the skeleton: it loads the config, sets up telemetry, and serves /healthz
// and /readyz on one HTTP server (:8090). Later tasks register their readiness
// inputs and routes in run, before the gate is sealed.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"

	"kagent-collab/proxy/internal/a2a"
	"kagent-collab/proxy/internal/admin"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/identity"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/mcp"
	"kagent-collab/proxy/internal/policy"
	"kagent-collab/proxy/internal/readiness"
	"kagent-collab/proxy/internal/reconciler"
	"kagent-collab/proxy/internal/telemetry"
)

// newMux has the routes every phase serves. /healthz is liveness only;
// /readyz is the readiness gate (identity.md "Readiness").
func newMux(gate *readiness.Gate) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.Handle("GET /readyz", gate)
	return mux
}

func main() {
	configPath := flag.String("config", config.DefaultPath, "proxy config file")
	addr := flag.String("addr", ":8090", "HTTP listen address")
	flag.Parse()
	if err := run(*configPath, *addr); err != nil {
		fmt.Fprintln(os.Stderr, "collab-proxy:", err)
		os.Exit(1)
	}
}

func run(configPath, addr string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	tel, err := telemetry.Setup(ctx, telemetry.Options{Endpoint: cfg.Telemetry.OTLPEndpoint})
	if err != nil {
		return err
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tel.Shutdown(sctx)
	}()

	gate := readiness.New()
	mux := newMux(gate)
	// Later tasks wire their components here: each registers its readiness
	// input (readiness.InputJWKS, InputOwnerProbe, InputInformersSynced) and
	// its routes on mux before Seal.
	ident, err := identity.Setup(ctx, cfg, gate) // registers InputJWKS and InputOwnerProbe
	if err != nil {
		return err
	}
	defer func() { _ = ident.Close() }()

	// T7: the controller-runtime manager (Agent informer) and the policy
	// engine. A manager failure ends run with that error (non-zero exit);
	// there is no restart loop.
	restCfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("kubernetes config: %w", err)
	}
	recon, err := reconciler.New(restCfg, gate.Register(readiness.InputInformersSynced))
	if err != nil {
		return err
	}
	engine, err := policy.New(cfg.Policy.Mode, recon.Cache())
	if err != nil {
		return err
	}
	// T9: the live view (the forwarder and task watcher get view as their
	// liveview.Sink) and /ui, /ui/api. The health controller check is the
	// owner's ListSessions{limit: 1} through identity's kagent client.
	view := liveview.New(liveview.Options{})
	health := admin.NewHealth(admin.HealthOptions{Epoch: view.Epoch(), GrafanaBaseURL: cfg.GrafanaBaseURL, Controller: ident.Kagent})
	go health.Run(ctx)
	// The A2A forwarder (per-session queues, task watcher, automatic replies)
	// and its external entry POST /agents/{namespace}/{name}, as the owner,
	// reporting to the live view. /ui/api/sessions/{id}/queue reads its
	// queues.
	entry, err := a2a.New(ctx, a2a.Deps{Config: cfg.A2A, Controller: ident.Kagent, Sessions: ident.Directory, Agents: recon.Cache(), Policy: engine, Sink: view})
	if err != nil {
		return err
	}
	// T8: the MCP layer at POST /mcp. The forwarder is its mcp.TurnContexts,
	// so a tool call without traceparent parents on the caller's running turn
	// (collab.parent_source=session_turn).
	mcpServer, err := mcp.New(mcp.Deps{Config: cfg, Resolver: ident.Resolver, Cache: recon.Cache(), Policy: engine, Turns: entry.Forwarder(), A2A: entry.Forwarder()})
	if err != nil {
		return err
	}
	mux.Handle(mcp.Path, mcpServer)

	// The demo controls (POST /ui/api/demo/*) call the entry in-process and
	// hear pr-reviewer's automatic replies through the forwarder.
	admin.Register(mux, admin.Options{View: view, Cache: recon.Cache(), Config: cfg, Health: health, Queues: entry.Forwarder(),
		Entry: entry, Replies: entry.Forwarder()})
	mux.Handle(a2a.Route, entry)
	compErr := make(chan error, 1) // the first component failure ends run with it
	go func() {
		if err := recon.Start(ctx); err != nil {
			compErr <- err
		}
	}()

	gate.Seal()

	// The actor-JWT accident guard covers /ui/api/* and /v1/* (ui.md).
	srv := &http.Server{Addr: addr, Handler: admin.Guard(cfg.Identity.Issuer, mux), ReadHeaderTimeout: 10 * time.Second}
	slog.Info("collab-proxy listening", "addr", addr, "phase", cfg.Phase, "version", telemetry.Version,
		"otlp_endpoint", cfg.Telemetry.OTLPEndpoint, "controller_addr", cfg.Kagent.ControllerAddr)
	return serve(ctx, srv, compErr)
}

// serve runs srv until ctx ends (nil), the server fails, or a component
// reports a failure on compErr; then it shuts srv down and returns that error.
func serve(ctx context.Context, srv *http.Server, compErr <-chan error) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	var failed error
	select {
	case err := <-errc:
		return err
	case failed = <-compErr:
		slog.Error("component failed; shutting down", "error", failed)
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return errors.Join(failed, err)
	}
	return failed
}
