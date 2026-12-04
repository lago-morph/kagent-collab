//go:build contract

package admin_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kagent-collab/proxy/internal/admin"
	"kagent-collab/proxy/internal/liveview"
)

// contract: ui/types (Go half). The Go structs in internal/liveview and
// internal/admin are the source of ui/src/api/types.ts. This test writes
// sample JSON for the snapshot, every SSE event type, health, a session's
// queue, the demo controls' answers, a message and an error body into test/fixtures/ui-types/, and fails
// if the committed files differ (drift). T11's Vitest half parses the same files with the TS
// types and runtime guards. Regenerate after a deliberate change with
//
//	hack/tool.sh go test -tags contract -run TestUITypes ./internal/admin/ -args -update-ui-fixtures
//
// Event files are {"id","event","data"}: the SSE frame's three fields, with
// data parsed. The resync frame has no id ("").

var updateFixtures = flag.Bool("update-ui-fixtures", false, "rewrite test/fixtures/ui-types/")

const fixtureEpoch = "0123456789abcdef"

var (
	t0      = liveview.At(time.Date(2026, 11, 30, 17, 4, 11, 123000000, time.UTC))
	t1      = liveview.At(time.Date(2026, 11, 30, 17, 4, 14, 456000000, time.UTC))
	traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	sessA   = "3f2a9c1e-0b7d-4e2a-9f10-6c1d2e3f4a5b"
	sessB   = "8d4e2b6a-1c3f-4a5b-8e9d-0f1a2b3c4d5e"
)

func sample() (liveview.Session, liveview.Edge, liveview.Turn, liveview.KvStoreView, []liveview.ObjectEntry,
	liveview.Review, liveview.Denial, liveview.DemoCaches, liveview.Policy, liveview.Warning, liveview.RecentTrace) {
	bytesN := int64(18234)
	return liveview.Session{
			ID: sessA, Agent: "kagent/pr-reviewer", Name: "pr-A-3f2a9c1e", CreatedBy: liveview.CreatedByVisualizer,
			Depth: 0, RootID: sessA, State: liveview.StateWorking, QueueDepth: 1, Retrying: true,
			CreatedAt: t0, LastTurnAt: t1.Ptr(), LastTraceID: traceID,
		},
		liveview.Edge{
			ID: "msg-0001", Kind: liveview.KindReply,
			From: liveview.Endpoint{Session: sessA, Agent: "kagent/pr-reviewer"}, To: liveview.Endpoint{Actor: liveview.ActorVisualizer},
			InReplyTo: "msg-0000", TaskID: "task-0001", Status: liveview.StatusDelivered, Attempts: 2,
			Preview: "Looks good. One nit: ", At: t0, DeliveredAt: t1.Ptr(), TraceID: traceID,
		},
		liveview.Turn{Session: sessA, TaskID: "task-0001", MessageID: "msg-0000", State: "TASK_STATE_COMPLETED", Start: t0, End: t1.Ptr(), TraceID: traceID},
		liveview.KvStoreView{Store: "kagent/pr-tips", Revision: 3, Entries: []liveview.KVEntry{
			{Key: "seed-style", Value: "Prefer small PRs.", Version: 1, UpdatedBy: nil, UpdatedAt: t0, TraceID: ""},
			{Key: "3f2a9c1e-tip", Value: "Check error wrapping.", Version: 2, UpdatedBy: &liveview.KVWriter{Agent: "kagent/pr-reviewer", SessionID: sessA}, UpdatedAt: t1, TraceID: traceID},
		}},
		[]liveview.ObjectEntry{
			{SessionID: sessA, Agent: "kagent/pr-reviewer", Store: "kagent/pr-context", Object: "repo-a-snapshot", Direction: "fetch", State: "issued", IssuedAt: t0, TraceID: traceID},
			{SessionID: sessB, Agent: "kagent/kubernetes-specialist", Store: "kagent/incident-reports", Object: "inc-0001-kubernetes", Direction: "upload", State: "uploaded",
				SHA256: "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", Bytes: &bytesN, IssuedAt: t1, TraceID: traceID},
		},
		liveview.Review{ID: "msg-0001", Repo: "A", PR: 101, SessionID: sessA, Text: "Reviewed PR #101 in repo A.", At: t1, TraceID: traceID},
		liveview.Denial{ID: "deny-0001", Subject: liveview.DenialSubject{Agent: "kagent/security-specialist", SessionID: sessB}, Verb: "write",
			Primitive: "kv", Object: "kagent/incident-registry", Rule: "kagent/incident-registry spec.access", Reason: "no rule grants write", At: t1, TraceID: traceID},
		liveview.DemoCaches{Repos: map[string]*string{"A": &sessA, "B": nil}, Responders: map[string]*string{"kagent/platform-incident-responder": &sessB, "kagent/edge-incident-responder": nil}},
		liveview.Policy{A2A: "enforce", Channel: "enforce", KV: "enforce", Object: "open"},
		liveview.Warning{Code: "collab.policy.invalid", Message: "kagent/pr-reviewer: collab.kagent.dev/access: yaml: line 2: bad indentation", At: t0},
		liveview.RecentTrace{TraceID: traceID, Root: "POST /agents/kagent/echo-a", Start: t0, Error: false}
}

func TestUITypes(t *testing.T) {
	files := map[string]any{}

	// Every event type, through a real View and its SSE frames.
	v := liveview.New(liveview.Options{})
	s, e, tu, kv, objs, rv, dn, ca, po, wa, tr := sample()
	v.Session(s)
	v.Edge(e)
	v.Turn(tu)
	v.KV(kv)
	v.Objects(objs)
	v.Review(rv)
	v.Denial(dn)
	v.Caches(ca)
	v.Policy(po)
	v.Warning(wa)
	v.Trace(tr)
	frames := sseFrames(t, v, "?since=0", len(liveview.EventTypes)-1)
	frames = append(frames, sseFrames(t, v, "?since=999", 1)...) // resync
	seen := map[string]bool{}
	for _, f := range frames {
		f.ID = strings.Replace(f.ID, v.Epoch(), fixtureEpoch, 1)
		files["event-"+f.Event+".json"] = f
		seen[f.Event] = true
	}
	for _, typ := range liveview.EventTypes {
		if !seen[typ] {
			t.Fatalf("no sample for event %q", typ)
		}
	}

	// A send the loop guard refused: a refused edge with its limit, in the
	// snapshot (the edge event's shape is the same Edge).
	v.Edge(liveview.Edge{
		ID: "msg-0002", Kind: liveview.KindSend,
		From: liveview.Endpoint{Session: sessB, Agent: "kagent/echo-relay"}, To: liveview.Endpoint{Agent: "kagent/echo-relay"},
		Status: liveview.StatusRefused, LoopGuard: &liveview.LoopGuard{Limit: liveview.LimitMaxDepth, Value: 9, Max: 8, RootID: sessA},
		Preview: `{"relay": 1}`, At: t1, TraceID: traceID,
	})

	// The snapshot, filled as admin serves it.
	snap := v.Snapshot()
	snap.Epoch = fixtureEpoch
	snap.Phase = 4
	snap.Catalog = liveview.Catalog{
		Agents:       []string{"kagent/echo-a", "kagent/pr-reviewer"},
		Channels:     []liveview.CatalogChannel{{Name: "kagent/platform-incidents", Writer: "kagent/platform-incident-responder", Listeners: []string{"kagent/kubernetes-specialist", "kagent/security-specialist"}}},
		KVStores:     []string{"kagent/pr-tips"},
		ObjectStores: []string{"kagent/pr-context"},
	}
	snap.Scenarios = liveview.Scenarios{
		PR:       liveview.PRScenario{Agent: "kagent/pr-reviewer", Repos: []string{"A", "B"}, KVStore: "kagent/pr-tips", ObjectStore: "kagent/pr-context"},
		Incident: liveview.IncidentScenario{Alerts: []liveview.Alert{{ID: "gateway-controller-crashed", Label: "Gateway API controller crashed", Responder: "kagent/platform-incident-responder"}}, KVStore: "kagent/incident-registry"},
	}
	snap.Rules = []liveview.Rule{{Kind: "KVStore", Name: "kagent/pr-tips", YAML: "- verbs: [read, write]\n  subjects: [{kind: Agent, name: pr-reviewer}]\n"}}
	snap.Build = liveview.Build{Proxy: "1a2b3c4d", Kagent: admin.KagentVersion}
	files["snapshot.json"] = snap

	// The empty phase-0 snapshot shape, as a fresh proxy serves it.
	empty := liveview.New(liveview.Options{}).Snapshot()
	empty.Epoch = fixtureEpoch
	empty.Build = liveview.Build{Proxy: "1a2b3c4d", Kagent: admin.KagentVersion}
	files["snapshot-empty.json"] = empty

	files["health.json"] = admin.HealthResponse{Epoch: fixtureEpoch, OK: false, GrafanaBaseURL: "http://localhost:3000/grafana", Checks: map[string]admin.CheckResult{
		"proxy": {OK: true, CheckedAt: t1}, "controller": {OK: true, CheckedAt: t0}, "agentgateway": {OK: true, CheckedAt: t0},
		"collector": {OK: true, CheckedAt: t0}, "otelLgtm": {OK: false, Detail: "GET http://otel-lgtm.observability.svc:3000/grafana/api/health: 503 Service Unavailable", CheckedAt: t0},
	}}
	files["queue.json"] = liveview.Queue{SessionID: sessA, Items: []liveview.QueueItem{
		{MessageID: "msg-0002", Kind: liveview.KindSend, From: liveview.Endpoint{Actor: liveview.ActorVisualizer},
			Preview: `{"repo":"A","pr":102,"title":"Fix retry jitter","author":"dana"}`, EnqueuedAt: t0, Attempts: 2, TraceID: traceID},
		{MessageID: "msg-0003", Kind: liveview.KindReply, From: liveview.Endpoint{Session: sessB, Agent: "kagent/echo-b"},
			Preview: "done", EnqueuedAt: t1, Attempts: 0, TraceID: traceID},
	}}
	// The demo controls' answers (phase 1, A2A).
	files["demo-pr.json"] = admin.DemoPRResponse{ActionID: "7c9e6679-7425-40de-944b-e07fc1f90ae7", TraceID: traceID, MessageID: "msg-0002",
		Repo: "A", PR: 102, SessionID: sessA, Created: false, Queued: true, Position: 1}
	files["demo-forget-sessions.json"] = admin.ForgetSessionsResponse{Caches: liveview.DemoCaches{
		Repos: map[string]*string{"A": nil, "B": nil}, Responders: map[string]*string{}}}
	files["message.json"] = liveview.Message{ID: "msg-0001", Text: "Looks good.\n\n- nit: wrap errors", TraceID: traceID}
	rec := httptest.NewRecorder()
	admin.WriteError(rec, admin.CodeNotFound, "message not found (the proxy keeps the newest 2,000)")
	var errBody any
	_ = json.Unmarshal(rec.Body.Bytes(), &errBody)
	files["error.json"] = errBody

	dir := filepath.Join("..", "..", "test", "fixtures", "ui-types")
	update := *updateFixtures
	if update {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, val := range files {
		want, err := json.MarshalIndent(val, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, '\n')
		path := filepath.Join(dir, name)
		if update {
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s drifted from the Go types (or is missing: %v); rerun with -args -update-ui-fixtures and update ui/src/api/types.ts\nwant:\n%s", path, err, want)
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, ent := range entries {
		if _, ok := files[ent.Name()]; !ok && !update {
			t.Errorf("stale fixture %s", ent.Name())
		}
	}
}

// fixtureFrame is one SSE frame with its data parsed.
type fixtureFrame struct {
	ID    string          `json:"id"`
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

// sseFrames reads n event frames from the view's SSE handler.
func sseFrames(t *testing.T, v *liveview.View, query string, n int) []fixtureFrame {
	t.Helper()
	srv := httptest.NewServer(v)
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + query)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out []fixtureFrame
	var cur fixtureFrame
	buf := make([]byte, 0, 1<<16)
	rd := resp.Body
	chunk := make([]byte, 4096)
	for len(out) < n {
		k, err := rd.Read(chunk)
		buf = append(buf, chunk[:k]...)
		for {
			i := bytes.Index(buf, []byte("\n\n"))
			if i < 0 {
				break
			}
			block := string(buf[:i])
			buf = buf[i+2:]
			cur = fixtureFrame{}
			for _, line := range strings.Split(block, "\n") {
				switch {
				case strings.HasPrefix(line, "id: "):
					cur.ID = line[4:]
				case strings.HasPrefix(line, "event: "):
					cur.Event = line[7:]
				case strings.HasPrefix(line, "data: "):
					cur.Data = json.RawMessage(line[6:])
				}
			}
			if cur.Event != "" {
				out = append(out, cur)
			}
		}
		if err != nil {
			break
		}
	}
	if len(out) != n {
		t.Fatalf("read %d frames, want %d", len(out), n)
	}
	return out
}
