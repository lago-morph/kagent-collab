package readiness

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func get(t *testing.T, g *Gate) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return rec.Code, rec.Body.String()
}

func TestReadyzTurnsTrueOnceEveryInputReports(t *testing.T) {
	g := New()
	jwks := g.Register(InputJWKS)
	owner := g.Register(InputOwnerProbe)
	informers := g.Register(InputInformersSynced)

	// Done before Seal counts, but the gate isn't ready until sealed.
	jwks.Done()
	if code, body := get(t, g); code != 503 || body != "not ready: starting\n" {
		t.Fatalf("before Seal: %d %q", code, body)
	}
	g.Seal()
	if code, body := get(t, g); code != 503 || body != "not ready: waiting for informers-synced, owner-probe\n" {
		t.Fatalf("after Seal: %d %q", code, body)
	}
	owner.Done()
	owner.Done() // repeated reports don't count twice
	if code, _ := get(t, g); code != 503 || g.Ready() {
		t.Fatalf("with informers pending: %d ready=%v", code, g.Ready())
	}
	informers.Done()
	if code, body := get(t, g); code != 200 || body != "ready\n" || !g.Ready() {
		t.Fatalf("all done: %d %q", code, body)
	}
	if p := g.Pending(); len(p) != 0 {
		t.Fatalf("Pending = %v", p)
	}
}

func TestNoInputsIsReadyAtSeal(t *testing.T) {
	g := New()
	if code, _ := get(t, g); code != 503 {
		t.Fatalf("unsealed gate: %d", code)
	}
	g.Seal()
	if code, _ := get(t, g); code != 200 {
		t.Fatalf("sealed gate with no inputs: %d", code)
	}
}

func TestRegisterAfterSealOrTwicePanics(t *testing.T) {
	mustPanic := func(name string, f func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s: no panic", name)
			}
		}()
		f()
	}
	g := New()
	g.Register("a")
	mustPanic("twice", func() { g.Register("a") })
	g.Seal()
	mustPanic("after Seal", func() { g.Register("b") })
}

func TestConcurrentDone(t *testing.T) {
	g := New()
	var inputs []Input
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		inputs = append(inputs, g.Register(n))
	}
	g.Seal()
	var wg sync.WaitGroup
	for _, in := range inputs {
		for range 4 {
			wg.Go(in.Done)
		}
		wg.Go(func() { get(t, g) })
	}
	wg.Wait()
	if !g.Ready() {
		t.Fatalf("not ready; pending %v", g.Pending())
	}
}
