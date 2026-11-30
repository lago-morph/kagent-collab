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

	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/readiness"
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
	gate.Seal()

	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	slog.Info("collab-proxy listening", "addr", addr, "phase", cfg.Phase, "version", telemetry.Version,
		"otlp_endpoint", cfg.Telemetry.OTLPEndpoint, "controller_addr", cfg.Kagent.ControllerAddr)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
