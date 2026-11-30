package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"kagent-collab/proxy/internal/readiness"
)

func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code, rec.Body.String()
}

func TestHealthz(t *testing.T) {
	gate := readiness.New() // never sealed: liveness doesn't care
	if code, body := get(t, newMux(gate), "/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Fatalf("GET /healthz = %d %q, want 200 \"ok\\n\"", code, body)
	}
}

// TestReadyz: /readyz stays 503 until every registered input reports, then
// 200, and later reports or outages don't flip it back.
func TestReadyz(t *testing.T) {
	gate := readiness.New()
	mux := newMux(gate)
	jwks := gate.Register(readiness.InputJWKS)
	owner := gate.Register(readiness.InputOwnerProbe)
	informers := gate.Register(readiness.InputInformersSynced)

	if code, _ := get(t, mux, "/readyz"); code != http.StatusServiceUnavailable {
		t.Fatalf("before Seal: %d, want 503", code)
	}
	gate.Seal()
	for _, in := range []readiness.Input{jwks, owner} {
		in.Done()
		if code, body := get(t, mux, "/readyz"); code != http.StatusServiceUnavailable {
			t.Fatalf("with inputs pending: %d %q, want 503", code, body)
		}
	}
	informers.Done()
	if code, body := get(t, mux, "/readyz"); code != http.StatusOK || body != "ready\n" {
		t.Fatalf("all inputs done: %d %q, want 200", code, body)
	}
	jwks.Done()
	if code, _ := get(t, mux, "/readyz"); code != http.StatusOK {
		t.Fatalf("after a repeated report: %d, want 200", code)
	}
	if code, _ := get(t, mux, "/healthz"); code != http.StatusOK {
		t.Fatalf("/healthz: %d", code)
	}
}

// TestServeComponentFailure: a component failure (the reconciler manager)
// ends serve with that error, so the proxy exits non-zero; a normal shutdown
// returns nil.
func TestServeComponentFailure(t *testing.T) {
	boom := errors.New("reconciler: boom")
	compErr := make(chan error, 1)
	compErr <- boom
	srv := &http.Server{Addr: "127.0.0.1:0", Handler: http.NewServeMux()}
	if err := serve(context.Background(), srv, compErr); !errors.Is(err, boom) {
		t.Fatalf("serve = %v, want %v", err, boom)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	srv = &http.Server{Addr: "127.0.0.1:0", Handler: http.NewServeMux()}
	if err := serve(ctx, srv, make(chan error)); err != nil {
		t.Fatalf("serve after shutdown = %v, want nil", err)
	}
}

func TestReadyzMethod(t *testing.T) {
	gate := readiness.New()
	gate.Seal()
	rec := httptest.NewRecorder()
	newMux(gate).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/readyz", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /readyz = %d, want 405", rec.Code)
	}
}
