//go:build e2e

package e2ekit

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Haiku prices in US dollars per million tokens (Anthropic's list price for
// claude-haiku-4-5, the model of ModelConfig collab-haiku).
const (
	HaikuInputPerMTok     = 1.00
	HaikuOutputPerMTok    = 5.00
	HaikuCacheReadPerMTok = 0.10
)

// Tokens is the model usage of a time window, summed from the runtime's
// generate_content spans (one per model call; the anthropic.messages.create
// child repeats the same numbers and is not counted).
type Tokens struct {
	Start, End     time.Time
	Calls          int              // generate_content spans
	Traces         int              // traces holding them
	Input          int64            // gen_ai.usage.input_tokens
	Output         int64            // gen_ai.usage.output_tokens
	CacheRead      int64            // gen_ai.usage.cache_read.input_tokens
	ByService      map[string]int64 // input + output per runtime service (Agent)
	Models         []string         // gen_ai.request.model values seen
	CostUSD        float64          // at the Haiku prices above
	MaxCallInput   int64
	MeanCallInput  int64
	MeanCallOutput int64
}

// generateContent is the runtime span name prefix of one model call
// ("generate_content claude-haiku-4-5").
const generateContent = "generate_content"

// Tokens sums the generate_content spans that started in [start, end]. It
// searches Tempo in 5-minute windows (so no search limit truncates a long
// run), fetches every trace found and counts each span once.
func (tc *Tempo) Tokens(ctx context.Context, start, end time.Time) (*Tokens, error) {
	ids := map[string]bool{}
	const step = 5 * time.Minute
	for from := start; from.Before(end); from = from.Add(step) {
		to := from.Add(step)
		if to.After(end) {
			to = end
		}
		got, err := tc.Search(ctx, `{ span.gen_ai.operation.name = "generate_content" }`, from, to, 10000)
		if err != nil {
			return nil, err
		}
		for _, id := range got {
			ids[id] = true
		}
	}
	t := &Tokens{Start: start, End: end, ByService: map[string]int64{}}
	models := map[string]bool{}
	seen := map[string]bool{}
	for id := range ids {
		tr, err := tc.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		counted := false
		for _, s := range tr.Spans {
			if !strings.HasPrefix(s.Name, generateContent) || s.Start.Before(start) || s.Start.After(end) || seen[s.ID] {
				continue
			}
			seen[s.ID] = true
			in, err1 := attrInt(s, "gen_ai.usage.input_tokens")
			out, err2 := attrInt(s, "gen_ai.usage.output_tokens")
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("trace %s span %s: %v %v", id, s.Name, err1, err2)
			}
			cache, _ := attrInt(s, "gen_ai.usage.cache_read.input_tokens")
			t.Calls++
			t.Input += in
			t.Output += out
			t.CacheRead += cache
			t.ByService[s.Service] += in + out
			if in > t.MaxCallInput {
				t.MaxCallInput = in
			}
			if m := s.Attrs["gen_ai.request.model"]; m != "" {
				models[m] = true
			}
			counted = true
		}
		if counted {
			t.Traces++
		}
	}
	for m := range models {
		t.Models = append(t.Models, m)
	}
	sort.Strings(t.Models)
	if t.Calls > 0 {
		t.MeanCallInput = t.Input / int64(t.Calls)
		t.MeanCallOutput = t.Output / int64(t.Calls)
	}
	t.CostUSD = (float64(t.Input)*HaikuInputPerMTok + float64(t.Output)*HaikuOutputPerMTok +
		float64(t.CacheRead)*HaikuCacheReadPerMTok) / 1e6
	return t, nil
}

// attrInt reads an integer span attribute; a missing one is 0.
func attrInt(s *Span, key string) (int64, error) {
	v, ok := s.Attrs[key]
	if !ok || v == "" {
		return 0, nil
	}
	return strconv.ParseInt(v, 10, 64)
}
