//go:build e2e

package phase0

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kagent-collab/proxy/test/e2e/e2ekit"
)

// spikeRecord maps one phase-0 spike in owner-decisions.md ("Phase-0 spikes")
// to the file and row (or section) that records its result, or to the bead of
// the later phase the owner moved it to (plans/phase-0.md §9).
type spikeRecord struct {
	spike string
	file  string   // under ai/
	needs []string // every string must be in the file (the row's start and its verdict)
}

var phase0Spikes = []spikeRecord{
	{"trusted-proxy works with the UI and the proxy", "spikes/README.md",
		[]string{"| `trusted-proxy` auth mode", "| kagent UI behind a token-injecting front (Playwright, headless Chromium) | **Pass.**"}},
	{"ResolveAgentIdentity over h2c on :8083", "spikes/README.md",
		[]string{"| `ResolveAgentIdentity` with the forwarded token | **Pass.**"}},
	{"RustFS presigned download from a session", "spikes/README.md",
		[]string{"| Presigned RustFS GET in a session (busybox `wget -O`, `collab-rustfs` port 80) | **Pass**"}},
	{"RustFS upload through the proxy", "spikes/README.md",
		[]string{"| base64 upload with `wget --post-file` | **Pass**"}},
	{"proxy events cover every widget (written map; live check moved)", "spikes/observability.md",
		[]string{"## S-OBS-7: live-view coverage, the written map", "**Verdict (written map): no widget needs logs or traces.**", "kc-fd5.6"}},
	{"trace continuity across proxy-delivered A2A (phase-0 form; full chain moved)", "spikes/observability.md",
		[]string{"## S-OBS-2 (phase-0 form): one trace per external-entry request", "**Pass", "kc-dtf.6"}},
	{"S-OBS-1 export reachability, agentgateway included", "spikes/observability.md",
		[]string{"## S-OBS-1: export reachability", "**Pass"}},
	{"S-OBS-3 turn-end lag", "spikes/observability.md",
		[]string{"## S-OBS-3: turn-end lag", "**Pass"}},
	{"S-OBS-6 central logs", "spikes/observability.md",
		[]string{"## S-OBS-6: central logs", "**Pass"}},
	{"gVisor on WSL2", "spikes/README.md",
		[]string{"| gVisor session actors on WSL2 | **Pass.**"}},
	{"CreateSession then SendMessage", "spikes/README.md",
		[]string{"| `CreateSession` (gRPC h2c on :8083, trusted-proxy bearer), then `SendMessage` to it | **Pass.**"}},
	{"busy session and turn-end detection", "spikes/README.md",
		[]string{"| Busy session and turn end | **Pass.**"}},
	{"kagent's kind feature gates on Kubernetes 1.37", "spikes/README.md",
		[]string{"| kind config on Kubernetes 1.37.0 (ai-sandbox image) | **Pass.**"}},
	{"peak memory during both scenarios (moved to phase 5 (objects))", "plans/phase-0.md",
		[]string{"`kc-i4u.7`"}},
	{"phase-0 memory of kagent-collab-p0 (idle and during e2e)", "spikes/README.md",
		[]string{"## Phase 0 (foundations) e2e run on `kagent-collab-p0`", "idle"}},
}

// testSpikesRecorded is e2e: P0/spikes-recorded. Checked by the runner, not a model.
func testSpikesRecorded(t *testing.T) {
	env := e2ekit.Load(t)
	for _, s := range phase0Spikes {
		b, err := os.ReadFile(filepath.Join(env.Root, "ai", s.file))
		if err != nil {
			t.Errorf("%s: %v", s.spike, err)
			continue
		}
		for _, n := range s.needs {
			if !strings.Contains(string(b), n) {
				t.Errorf("spike %q: ai/%s lacks %q", s.spike, s.file, n)
			}
		}
	}
	e2ekit.Record(t, "spikes", len(phase0Spikes))
}
