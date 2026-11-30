//go:build e2e

package e2ekit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Case is one e2e test: the shared Env, the test's start time, the traces of
// its actions, and failure capture.
type Case struct {
	*Env
	T     *testing.T
	Start time.Time

	mu     sync.Mutex
	traces []string
}

// Begin starts a test case. If the test fails, it saves to
// test/e2e/out/<test>/ (test-strategy.md "On failure"): the /ui/api/snapshot
// JSON, the test window's Loki logs for namespaces kagent and ate-system, the
// traces of every action, and kubectl get events -A.
func Begin(t *testing.T) *Case {
	t.Helper()
	c := &Case{Env: Load(t), T: t, Start: time.Now()}
	t.Cleanup(func() {
		if t.Failed() {
			c.capture()
		}
	})
	return c
}

// Action remembers the trace of one action, for failure capture.
func (c *Case) Action(traceID string) {
	if traceID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.traces = append(c.traces, traceID)
}

func (c *Case) capture() {
	dir := c.OutDir(c.T)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		c.T.Logf("capture: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	write := func(name string, data []byte, err error) {
		if err != nil {
			data = []byte(fmt.Sprintf("capture error: %v\n", err))
		}
		if werr := os.WriteFile(filepath.Join(dir, name), data, 0o644); werr != nil {
			c.T.Logf("capture %s: %v", name, werr)
		}
	}

	snap, err := (&Proxy{URL: c.ProxyURL}).raw(ctx, "/ui/api/snapshot")
	write("snapshot.json", snap, err)

	end := time.Now().Add(5 * time.Second)
	for _, ns := range []string{NSKagent, "ate-system"} {
		lines, err := c.Loki().Query(ctx, fmt.Sprintf(`{k8s_namespace_name=%q}`, ns), c.Start.Add(-5*time.Second), end, 5000)
		var b strings.Builder
		for _, l := range lines {
			fmt.Fprintf(&b, "%s %s %s\n", l.Time.UTC().Format(time.RFC3339Nano), l.Labels["k8s_pod_name"], l.Line)
		}
		write("loki-"+ns+".log", []byte(b.String()), err)
	}

	c.mu.Lock()
	traces := append([]string(nil), c.traces...)
	c.mu.Unlock()
	for _, id := range traces {
		b, err := c.ServiceGet(ctx, NSObservability, ServiceOtelLGTM, TempoPort, "api/traces/"+id, url.Values{})
		write("trace-"+id+".json", b, err)
	}

	ev, err := c.Events(ctx)
	write("events.txt", []byte(ev), err)

	meta, _ := json.MarshalIndent(map[string]any{"test": c.T.Name(), "start": c.Start, "end": time.Now(), "traces": traces}, "", "  ")
	write("case.json", meta, nil)
	c.T.Logf("failure capture saved to %s", dir)
}
