//go:build e2e

package e2ekit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"time"
)

// Loki queries Loki (otel-lgtm :3100) through the API server's service proxy.
type Loki struct{ env *Env }

// Loki returns the Loki client.
func (e *Env) Loki() *Loki { return &Loki{env: e} }

// Line is one log line with its stream labels (including structured metadata).
type Line struct {
	Time   time.Time
	Labels map[string]string
	Line   string
}

// Query runs a LogQL range query, oldest first.
func (l *Loki) Query(ctx context.Context, q string, start, end time.Time, limit int) ([]Line, error) {
	b, err := l.env.ServiceGet(ctx, NSObservability, ServiceOtelLGTM, LokiPort, "loki/api/v1/query_range", url.Values{
		"query": {q}, "start": {strconv.FormatInt(start.UnixNano(), 10)}, "end": {strconv.FormatInt(end.UnixNano(), 10)},
		"limit": {strconv.Itoa(limit)}, "direction": {"forward"},
	})
	if err != nil {
		return nil, fmt.Errorf("Loki %s: %w", q, err)
	}
	var res struct {
		Data struct {
			Result []struct {
				Stream map[string]string `json:"stream"`
				Values [][2]string       `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return nil, fmt.Errorf("Loki %s: %w", q, err)
	}
	var out []Line
	for _, r := range res.Data.Result {
		for _, v := range r.Values {
			n, _ := strconv.ParseInt(v[0], 10, 64)
			out = append(out, Line{Time: time.Unix(0, n), Labels: r.Stream, Line: v[1]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, nil
}

// Wait polls a query until it returns at least one line matching keep (nil
// keeps every line), within timeout.
func (l *Loki) Wait(ctx context.Context, q string, start time.Time, timeout time.Duration, keep func(Line) bool) ([]Line, error) {
	var got []Line
	err := Eventually(ctx, timeout, Poll, func() error {
		lines, err := l.Query(ctx, q, start, time.Now().Add(time.Minute), 1000)
		if err != nil {
			return err
		}
		got = got[:0]
		for _, ln := range lines {
			if keep == nil || keep(ln) {
				got = append(got, ln)
			}
		}
		if len(got) == 0 {
			return fmt.Errorf("no Loki lines for %s", q)
		}
		return nil
	})
	return got, err
}
