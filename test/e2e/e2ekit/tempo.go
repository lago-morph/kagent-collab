//go:build e2e

package e2ekit

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Tempo queries Tempo (otel-lgtm :3200) through the API server's service proxy.
type Tempo struct{ env *Env }

// Tempo returns the Tempo client.
func (e *Env) Tempo() *Tempo { return &Tempo{env: e} }

// Span is one span of a trace, flattened.
type Span struct {
	Service string
	Scope   string
	Name    string
	Kind    string
	ID      string // hex
	Parent  string // hex, "" for a root
	Start   time.Time
	End     time.Time
	Attrs   map[string]string
	Status  string // STATUS_CODE_ERROR etc., "" when unset
	Events  []string
}

// Trace is one trace from Tempo.
type Trace struct {
	ID    string
	Spans []*Span
}

type otlpValue struct {
	StringValue *string         `json:"stringValue"`
	IntValue    json.RawMessage `json:"intValue"`
	BoolValue   *bool           `json:"boolValue"`
	DoubleValue *float64        `json:"doubleValue"`
	ArrayValue  *struct {
		Values []otlpValue `json:"values"`
	} `json:"arrayValue"`
}

func (v otlpValue) String() string {
	switch {
	case v.StringValue != nil:
		return *v.StringValue
	case len(v.IntValue) > 0:
		return strings.Trim(string(v.IntValue), `"`)
	case v.BoolValue != nil:
		return strconv.FormatBool(*v.BoolValue)
	case v.DoubleValue != nil:
		return strconv.FormatFloat(*v.DoubleValue, 'f', -1, 64)
	case v.ArrayValue != nil:
		var s []string
		for _, x := range v.ArrayValue.Values {
			s = append(s, x.String())
		}
		return strings.Join(s, ",")
	}
	return ""
}

type otlpKV struct {
	Key   string    `json:"key"`
	Value otlpValue `json:"value"`
}

type otlpTrace struct {
	// Tempo's /api/traces answers "batches"; OTLP JSON calls them resourceSpans.
	Batches       []otlpResourceSpans `json:"batches"`
	ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
}

type otlpResourceSpans struct {
	Resource struct {
		Attributes []otlpKV `json:"attributes"`
	} `json:"resource"`
	ScopeSpans []struct {
		Scope struct {
			Name string `json:"name"`
		} `json:"scope"`
		Spans []struct {
			TraceID      string   `json:"traceId"`
			SpanID       string   `json:"spanId"`
			ParentSpanID string   `json:"parentSpanId"`
			Name         string   `json:"name"`
			Kind         string   `json:"kind"`
			Start        string   `json:"startTimeUnixNano"`
			End          string   `json:"endTimeUnixNano"`
			Attributes   []otlpKV `json:"attributes"`
			Status       struct {
				Code string `json:"code"`
			} `json:"status"`
			Events []struct {
				Name string `json:"name"`
			} `json:"events"`
		} `json:"spans"`
	} `json:"scopeSpans"`
}

// b64hex turns Tempo's base64 span ids into hex.
func b64hex(s string) string {
	if s == "" {
		return ""
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return s
	}
	return hex.EncodeToString(b)
}

func nanos(s string) time.Time {
	n, _ := strconv.ParseInt(s, 10, 64)
	return time.Unix(0, n)
}

// Get fetches a trace by id. A trace Tempo doesn't have yet is an error.
func (tc *Tempo) Get(ctx context.Context, id string) (*Trace, error) {
	b, err := tc.env.ServiceGet(ctx, NSObservability, ServiceOtelLGTM, TempoPort, "api/traces/"+id, url.Values{})
	if err != nil {
		return nil, fmt.Errorf("Tempo trace %s: %w", id, err)
	}
	var raw otlpTrace
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("Tempo trace %s: %w", id, err)
	}
	tr := &Trace{ID: id}
	for _, rs := range append(raw.Batches, raw.ResourceSpans...) {
		svc := ""
		for _, kv := range rs.Resource.Attributes {
			if kv.Key == "service.name" {
				svc = kv.Value.String()
			}
		}
		for _, ss := range rs.ScopeSpans {
			for _, s := range ss.Spans {
				sp := &Span{Service: svc, Scope: ss.Scope.Name, Name: s.Name, Kind: s.Kind, ID: b64hex(s.SpanID),
					Parent: b64hex(s.ParentSpanID), Start: nanos(s.Start), End: nanos(s.End), Attrs: map[string]string{}, Status: s.Status.Code}
				for _, kv := range s.Attributes {
					sp.Attrs[kv.Key] = kv.Value.String()
				}
				for _, ev := range s.Events {
					sp.Events = append(sp.Events, ev.Name)
				}
				tr.Spans = append(tr.Spans, sp)
			}
		}
	}
	if len(tr.Spans) == 0 {
		return nil, fmt.Errorf("Tempo has no spans for trace %s yet", id)
	}
	sort.Slice(tr.Spans, func(i, j int) bool { return tr.Spans[i].Start.Before(tr.Spans[j].Start) })
	return tr, nil
}

// Wait polls Tempo until the trace satisfies cond (nil error), within timeout.
func (tc *Tempo) Wait(ctx context.Context, id string, timeout time.Duration, cond func(*Trace) error) (*Trace, error) {
	var tr *Trace
	err := Eventually(ctx, timeout, time.Second, func() error {
		got, err := tc.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := cond(got); err != nil {
			return err
		}
		tr = got
		return nil
	})
	return tr, err
}

// Search runs a TraceQL query over a time window and returns trace ids.
func (tc *Tempo) Search(ctx context.Context, q string, start, end time.Time, limit int) ([]string, error) {
	b, err := tc.env.ServiceGet(ctx, NSObservability, ServiceOtelLGTM, TempoPort, "api/search", url.Values{
		"q": {q}, "start": {strconv.FormatInt(start.Unix(), 10)}, "end": {strconv.FormatInt(end.Unix()+1, 10)},
		"limit": {strconv.Itoa(limit)},
	})
	if err != nil {
		return nil, fmt.Errorf("Tempo search %s: %w", q, err)
	}
	var res struct {
		Traces []struct {
			TraceID string `json:"traceID"`
		} `json:"traces"`
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return nil, err
	}
	var ids []string
	for _, t := range res.Traces {
		ids = append(ids, t.TraceID)
	}
	return ids, nil
}

// --- trace helpers ---

// Services lists the service names in the trace, sorted.
func (tr *Trace) Services() []string {
	set := map[string]bool{}
	for _, s := range tr.Spans {
		set[s.Service] = true
	}
	var out []string
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// Named returns the spans with this name (and service, if not "").
func (tr *Trace) Named(service, name string) []*Span {
	var out []*Span
	for _, s := range tr.Spans {
		if s.Name == name && (service == "" || s.Service == service) {
			out = append(out, s)
		}
	}
	return out
}

// One returns the single span with this name, or an error.
func (tr *Trace) One(service, name string) (*Span, error) {
	got := tr.Named(service, name)
	if len(got) != 1 {
		return nil, fmt.Errorf("trace %s: %d span(s) %q of service %q, want 1 (services %v)", tr.ID, len(got), name, service, tr.Services())
	}
	return got[0], nil
}

// ByID finds a span by id.
func (tr *Trace) ByID(id string) *Span {
	for _, s := range tr.Spans {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// Roots are the spans with no parent at all.
func (tr *Trace) Roots() []*Span {
	var out []*Span
	for _, s := range tr.Spans {
		if s.Parent == "" {
			out = append(out, s)
		}
	}
	return out
}

// Dangling are spans whose parent id is set but not in the trace: their
// parent is a span that was not exported (Substrate's egress and router hops,
// head-sampled at 1%; observability.md "Substrate"). They are still in the
// trace, joined by the trace id; they are not roots.
func (tr *Trace) Dangling() []*Span {
	var out []*Span
	for _, s := range tr.Spans {
		if s.Parent != "" && tr.ByID(s.Parent) == nil {
			out = append(out, s)
		}
	}
	return out
}

// IsAncestor reports whether a is an ancestor of s through recorded parents.
func (tr *Trace) IsAncestor(a, s *Span) bool {
	for cur := s; cur != nil && cur.Parent != ""; {
		if cur.Parent == a.ID {
			return true
		}
		cur = tr.ByID(cur.Parent)
	}
	return false
}

// Within reports whether s runs inside a's time window.
func Within(a, s *Span) bool {
	return !s.Start.Before(a.Start) && !s.End.After(a.End)
}
