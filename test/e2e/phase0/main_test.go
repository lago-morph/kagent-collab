//go:build e2e

// Package phase0 holds the phase 0 (foundations) e2e acceptance tests
// (plans/phase-0.md §6, architecture/test-strategy.md "Phase 0"). They run
// against kagent-collab-p<n> with real Haiku, serially, through
// `make e2e PHASE=0` (hack/e2e.sh). Each test ID `e2e: P0/<case>` is the
// subtest TestP0/<case>.
//
// Assertions read the proxy's own records (/ui/api/snapshot, its spans and
// logs), kagent's records as the owner (ListSessions, GetTask tool-result
// parts) and Tempo/Loki for trace continuity, never the model's wording.
// Model-driven steps retry once (flaky-model); proxy-side ones never retry.
package phase0

import (
	"fmt"
	"os"
	"testing"

	"kagent-collab/proxy/test/e2e/e2ekit"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if env, err := loadRoot(); err == nil {
		if werr := e2ekit.WriteResults(env); werr != nil {
			fmt.Fprintln(os.Stderr, "write results:", werr)
		}
	}
	os.Exit(code)
}

func loadRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	// The package directory is test/e2e/phase0.
	return wd + "/../../..", nil
}

// TestP0 runs the phase 0 acceptance checks in a fixed order.
func TestP0(t *testing.T) {
	cases := []struct {
		name string
		fn   func(*testing.T)
	}{
		{"spikes-recorded", testSpikesRecorded},
		{"proxy-ready", testProxyReady},
		{"edge-routing", testEdgeRouting},
		{"fake-fidelity", testFakeFidelity},
		{"create-then-send", testCreateThenSend},
		{"whoami", testWhoami},
		{"telemetry", testTelemetry},
		{"turn-end-lag", testTurnEndLag},
		{"identity-one-audience", testIdentityOneAudience},
	}
	for _, c := range cases {
		t.Run(c.name, c.fn)
	}
}
