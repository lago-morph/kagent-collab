// Package readiness is the proxy's /readyz gate (identity.md "Readiness").
// Components register their inputs while main wires them up (the first JWKS
// load, the owner probe, informers synced), main seals the gate, and /readyz
// turns true once every input has reported done. It never flips back: later
// outages show as degraded in the live view instead.
package readiness

import (
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// The phase 0 (foundations) inputs, registered by their components.
const (
	InputJWKS            = "jwks-loaded"      // identity: the first JWKS load succeeded
	InputOwnerProbe      = "owner-probe"      // identity: one owner ListSessions{limit: 1} succeeded
	InputInformersSynced = "informers-synced" // reconciler: the informers have synced
)

// Gate collects readiness inputs.
type Gate struct {
	mu     sync.Mutex
	inputs map[string]bool // name -> done
	sealed bool
	ready  bool
}

// New returns an open gate with no inputs.
func New() *Gate { return &Gate{inputs: map[string]bool{}} }

// Input is one registered readiness input.
type Input struct {
	g    *Gate
	name string
}

// Register adds an input. It must be called before Seal; registering after
// Seal, or the same name twice, is a programming error and panics.
func (g *Gate) Register(name string) Input {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sealed {
		panic(fmt.Sprintf("readiness: Register(%q) after Seal", name))
	}
	if _, dup := g.inputs[name]; dup {
		panic(fmt.Sprintf("readiness: input %q registered twice", name))
	}
	g.inputs[name] = false
	return Input{g: g, name: name}
}

// Done reports the input as done. Only the first call counts.
func (i Input) Done() {
	i.g.mu.Lock()
	if i.g.inputs[i.name] {
		i.g.mu.Unlock()
		return
	}
	i.g.inputs[i.name] = true
	fire := i.g.check()
	i.g.mu.Unlock()
	fire()
}

// Seal closes registration. From now on the gate is ready as soon as every
// registered input is done (at once if there are none).
func (g *Gate) Seal() {
	g.mu.Lock()
	g.sealed = true
	fire := g.check()
	g.mu.Unlock()
	fire()
}

// check latches ready; it returns the log call to make outside the lock.
func (g *Gate) check() func() {
	if g.ready || !g.sealed || len(g.pendingLocked()) > 0 {
		return func() {}
	}
	g.ready = true
	names := make([]string, 0, len(g.inputs))
	for n := range g.inputs {
		names = append(names, n)
	}
	slices.Sort(names)
	return func() {
		slog.Info("proxy ready", "inputs", names)
	}
}

// Ready reports whether the gate has turned ready.
func (g *Gate) Ready() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ready
}

// Pending lists the inputs not done yet, sorted.
func (g *Gate) Pending() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pendingLocked()
}

func (g *Gate) pendingLocked() []string {
	var out []string
	for n, done := range g.inputs {
		if !done {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// ServeHTTP is /readyz: 200 "ready" once ready, else 503 naming what is
// still pending.
func (g *Gate) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	g.mu.Lock()
	ready, sealed, pending := g.ready, g.sealed, g.pendingLocked()
	g.mu.Unlock()
	if ready {
		_, _ = w.Write([]byte("ready\n"))
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	if !sealed {
		_, _ = w.Write([]byte("not ready: starting\n"))
		return
	}
	_, _ = fmt.Fprintf(w, "not ready: waiting for %s\n", strings.Join(pending, ", "))
}
