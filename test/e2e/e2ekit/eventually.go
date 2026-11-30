//go:build e2e

package e2ekit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"testing"
	"time"
)

// Eventually calls cond every `every` until it returns nil or the timeout
// passes; it returns cond's last error, wrapped with the timeout. Tests poll
// for outcomes with a clear deadline; product code never retries.
func Eventually(ctx context.Context, timeout, every time.Duration, cond func() error) error {
	deadline := time.Now().Add(timeout)
	for {
		err := cond()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("after %s: %w", timeout, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (last: %v)", ctx.Err(), err)
		case <-time.After(every):
		}
	}
}

// ModelRetry runs a model-driven attempt and, if it fails, runs it once more
// from a clean state (a fresh session): test-strategy.md "One retry for model
// variance". A pass on the second try is reported as flaky-model. attempt
// returns an error for model-driven failures; proxy-side failures inside it
// must call t.Fatal, which never retries.
func ModelRetry(t *testing.T, what string, attempt func(try int) error) {
	t.Helper()
	err := attempt(1)
	if err == nil {
		return
	}
	t.Logf("flaky-model: %s failed on try 1, retrying once from a fresh session: %v", what, err)
	if err2 := attempt(2); err2 != nil {
		t.Fatalf("%s failed twice (model variance is retried once only): try 1: %v; try 2: %v", what, err, err2)
	}
	t.Logf("flaky-model: %s passed on try 2", what)
	Record(t, "flaky-model", what)
}

// --- results ---

var (
	resultsMu sync.Mutex
	results   = map[string]map[string]any{}
)

// Record keeps one measured result of a test (trace ids, latencies, counts)
// and logs it. hack/e2e.sh prints test/e2e/out/results.json after the run;
// the numbers go into ai/spikes/observability.md and the bead notes.
func Record(t testing.TB, key string, value any) {
	t.Helper()
	resultsMu.Lock()
	defer resultsMu.Unlock()
	m := results[t.Name()]
	if m == nil {
		m = map[string]any{}
		results[t.Name()] = m
	}
	if prev, ok := m[key]; ok {
		// Repeated keys (5 runs) become a list.
		list, isList := prev.([]any)
		if !isList {
			list = []any{prev}
		}
		m[key] = append(list, value)
	} else {
		m[key] = value
	}
	b, _ := json.Marshal(value)
	t.Logf("RESULT %s: %s", key, b)
}

// WriteResults writes every recorded result to test/e2e/out/results.json.
// Call it from TestMain after m.Run.
func WriteResults(root string) error {
	resultsMu.Lock()
	defer resultsMu.Unlock()
	names := make([]string, 0, len(results))
	for n := range results {
		names = append(names, n)
	}
	sort.Strings(names)
	ordered := make([]map[string]any, 0, len(names))
	for _, n := range names {
		ordered = append(ordered, map[string]any{"test": n, "results": results[n]})
	}
	b, err := json.MarshalIndent(ordered, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Join(root, "test", "e2e", "out")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "results.json"), append(b, '\n'), 0o644)
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// OutDir is test/e2e/out/<test>/ for a test name.
func (e *Env) OutDir(t testing.TB) string {
	return filepath.Join(e.Root, "test", "e2e", "out", unsafeName.ReplaceAllString(t.Name(), "_"))
}
