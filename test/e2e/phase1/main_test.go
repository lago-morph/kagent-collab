//go:build e2e

// Package phase1 holds the phase 1 (A2A) e2e acceptance tests
// (plans/phase-1.md §6, architecture/test-strategy.md "Phase 1 (A2A)"). They
// run against kagent-collab-p<n> with real Haiku, serially, through
// `make e2e PHASE=1` (hack/e2e.sh), which also runs phase 0 (foundations)
// first under `make acceptance PHASE=1`. Each test ID `e2e: P1/<case>` is the
// subtest TestP1/<case>.
//
// Assertions read the proxy's own records (/ui/api/snapshot edges, turns,
// sessions, reviews and caches; /ui/api/messages/{id}; the SSE stream; the
// demo controls' answers), kagent's records as the owner (GetTask tool-result
// parts, ListSessions) and Tempo for trace continuity, never the model's
// wording. Exact counts are asserted only where the proxy decides. A step
// that depends on what the model chose to do (call a2a_send, relay the
// countdown) returns an error and is retried once from a fresh session
// (flaky-model); proxy-side assertions call t.Fatal and never retry.
//
// Known limitation (bead kc-dtf.17): an automatic reply forwards the callee's
// tool-call and tool-result data parts verbatim, and kagent's Go ADK fails the
// caller's reply turn when those parts name calls its own history lacks. No
// test here asserts that a reply turn after a tool-using callee succeeds:
// echo-b calls no tool, so echo-a's reply turns are checked; echo-relay's are
// not.
package phase1

import (
	"fmt"
	"os"
	"testing"

	"kagent-collab/proxy/test/e2e/e2ekit"
)

func TestMain(m *testing.M) {
	code := m.Run()
	wd, err := os.Getwd()
	if err == nil {
		// The package directory is test/e2e/phase1.
		if werr := e2ekit.WriteResults(wd + "/../../.."); werr != nil {
			fmt.Fprintln(os.Stderr, "write results:", werr)
		}
	}
	os.Exit(code)
}

// TestP1 runs the phase 1 acceptance checks in a fixed order.
func TestP1(t *testing.T) {
	cases := []struct {
		name string
		fn   func(*testing.T)
	}{
		{"async-send", testAsyncSend},
		{"automatic-reply", testAutomaticReply},
		{"no-reply-to-reply", testNoReplyToReply},
		{"fan-out-replies", testFanOutReplies},
		{"envelope", testEnvelope},
		{"create-waits", testCreateWaits},
		{"queue-order", testQueueOrder},
		{"loop-guard", testLoopGuard},
		{"pr-first-and-cached", testPRFirstAndCached},
		{"pr-rapid-clicks", testPRRapidClicks},
		{"pr-two-repos", testPRTwoRepos},
		{"one-trace-per-click", testOneTracePerClick},
		{"s-obs-2-chain", testSObs2Chain},
	}
	for _, c := range cases {
		t.Run(c.name, c.fn)
	}
}

// begin starts a test case: failure capture, then forget-sessions for pr
// (test-strategy.md "Isolation"; the PR numbers are fresh on every click).
func begin(t *testing.T) *e2ekit.Case {
	t.Helper()
	c := e2ekit.Begin(t)
	c.ForgetPR()
	return c
}
