//go:build e2e

// Package spend measures what a test run cost on the model (test-strategy.md
// "Spend cap"; plans/phase-1.md owner decision 4): it sums
// gen_ai.usage.input_tokens and output_tokens of the runtime's
// generate_content spans that started in a time window, from Tempo, and
// prices them at Haiku's list price. There is no billing API.
//
// hack/spend.sh runs it after `make e2e` and `make acceptance` with the
// run's window:
//
//	E2E_SPEND_SINCE  unix seconds, the run's start (required)
//	E2E_SPEND_UNTIL  unix seconds, the run's end (default now)
//	E2E_SPEND_LABEL  a name for the run, for example "acceptance PHASE=1"
//
// The result is printed and written to test/e2e/out/spend-<label>.json.
package spend

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"kagent-collab/proxy/test/e2e/e2ekit"
)

func unix(t *testing.T, name string, def time.Time) time.Time {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		if def.IsZero() {
			t.Skipf("%s is not set (hack/spend.sh sets it)", name)
		}
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		t.Fatalf("%s=%q: %v", name, v, err)
	}
	return time.Unix(n, 0)
}

func TestSpend(t *testing.T) {
	env := e2ekit.Load(t)
	since := unix(t, "E2E_SPEND_SINCE", time.Time{})
	until := unix(t, "E2E_SPEND_UNTIL", time.Now())
	label := os.Getenv("E2E_SPEND_LABEL")
	if label == "" {
		label = "run"
	}
	// Spans reach Tempo in batches, a few seconds after the turn.
	if wait := 15*time.Second - time.Since(until); wait > 0 {
		time.Sleep(wait)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	tok, err := env.Tempo().Tokens(ctx, since, until)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{
		"label": label, "since": since.UTC(), "until": until.UTC(), "minutes": until.Sub(since).Round(time.Second).Minutes(),
		"model_calls": tok.Calls, "traces": tok.Traces, "input_tokens": tok.Input, "output_tokens": tok.Output,
		"cache_read_input_tokens": tok.CacheRead, "mean_call_input_tokens": tok.MeanCallInput,
		"mean_call_output_tokens": tok.MeanCallOutput, "max_call_input_tokens": tok.MaxCallInput,
		"tokens_by_agent": tok.ByService, "models": tok.Models, "cost_usd": tok.CostUSD,
		"prices_usd_per_mtok": map[string]float64{"input": e2ekit.HaikuInputPerMTok, "output": e2ekit.HaikuOutputPerMTok, "cache_read": e2ekit.HaikuCacheReadPerMTok},
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	t.Logf("SPEND %s", b)
	dir := filepath.Join(env.Root, "test", "e2e", "out")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "spend-" + regexp.MustCompile(`[^A-Za-z0-9._-]+`).ReplaceAllString(label, "_") + ".json"
	if err := os.WriteFile(filepath.Join(dir, name), append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}
