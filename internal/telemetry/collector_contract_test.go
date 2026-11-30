//go:build contract

// contract: telemetry/collector (architecture/observability.md, "Integration
// tests"). Runs the pinned otelcol-contrib image as a testcontainer against the
// repo's collab-collector config (deploy/manifests/observability/collector/config.yaml):
// `otelcol validate` passes; a span and recorded CRI pod-log lines reach a fake
// OTLP sink; the Go ADK's tool-payload attributes are deleted; JSON log lines get
// their trace context, severity, Substrate labels and pod resource attributes;
// the collector's own pod log is excluded.
//
// The test overrides only what a test needs (listen addresses on free ports, the
// exporter pointed at the sink, filelog reading from the beginning) and leaves
// k8sattributes out of the logs pipeline: it needs a Kubernetes API. Everything
// else runs as deployed. Run through `make test-contract` (hack/tool.sh --docker):
// host networking, so the collector and the sink meet on 127.0.0.1.
package telemetry_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Must match deploy/manifests/observability/collab-collector.yaml.
const collectorImage = "otel/opentelemetry-collector-contrib:0.141.0@sha256:b14234c4bc1b7364629af272e564913bb57bdc9736d45b8b6db5ab3417dc75f9"

const (
	configPath = "../../deploy/manifests/observability/collector/config.yaml"
	podName    = "collab-collector-test"
	traceID    = "4bf92f3577b34da6a3ce929d0e0e4736"
	spanID     = "00f067aa0ba902b7"
)

// OTLP/JSON, only the fields the assertions read.
type kv struct {
	Key   string `json:"key"`
	Value struct {
		StringValue *string `json:"stringValue"`
	} `json:"value"`
}

type attrs []kv

func (a attrs) get(key string) (string, bool) {
	for _, x := range a {
		if x.Key == key && x.Value.StringValue != nil {
			return *x.Value.StringValue, true
		}
	}
	return "", false
}

func (a attrs) has(key string) bool {
	for _, x := range a {
		if x.Key == key {
			return true
		}
	}
	return false
}

type resource struct {
	Attributes attrs `json:"attributes"`
}

type traceExport struct {
	ResourceSpans []struct {
		Resource   resource `json:"resource"`
		ScopeSpans []struct {
			Spans []struct {
				Name       string `json:"name"`
				TraceID    string `json:"traceId"`
				Attributes attrs  `json:"attributes"`
			} `json:"spans"`
		} `json:"scopeSpans"`
	} `json:"resourceSpans"`
}

type logRecord struct {
	Resource       resource
	TraceID        string `json:"traceId"`
	SpanID         string `json:"spanId"`
	SeverityNumber int    `json:"severityNumber"`
	Body           struct {
		StringValue string `json:"stringValue"`
	} `json:"body"`
	Attributes attrs `json:"attributes"`
}

type logExport struct {
	ResourceLogs []struct {
		Resource  resource `json:"resource"`
		ScopeLogs []struct {
			LogRecords []logRecord `json:"logRecords"`
		} `json:"scopeLogs"`
	} `json:"resourceLogs"`
}

// sink is a fake OTLP/HTTP receiver that keeps every JSON export.
type sink struct {
	mu     sync.Mutex
	traces []traceExport
	logs   []logRecord
}

func (s *sink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.URL.Path {
	case "/v1/traces":
		var t traceExport
		if json.Unmarshal(body, &t) == nil {
			s.traces = append(s.traces, t)
		}
	case "/v1/logs":
		var l logExport
		if json.Unmarshal(body, &l) == nil {
			for _, rl := range l.ResourceLogs {
				for _, sl := range rl.ScopeLogs {
					for _, rec := range sl.LogRecords {
						rec.Resource = rl.Resource
						s.logs = append(s.logs, rec)
					}
				}
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte("{}"))
}

func (s *sink) snapshot() ([]traceExport, []logRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]traceExport(nil), s.traces...), append([]logRecord(nil), s.logs...)
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// criLine is one line as the kubelet writes it under /var/log/pods.
func criLine(msg string) string {
	return time.Now().UTC().Format(time.RFC3339Nano) + " stdout F " + msg + "\n"
}

func collectorRequest(cfg, override []byte, cmd []string, files map[string]string, ws wait.Strategy) testcontainers.GenericContainerRequest {
	cfs := []testcontainers.ContainerFile{
		{Reader: strings.NewReader(string(cfg)), ContainerFilePath: "/conf/config.yaml", FileMode: 0o644},
	}
	if override != nil {
		cfs = append(cfs, testcontainers.ContainerFile{Reader: strings.NewReader(string(override)), ContainerFilePath: "/conf/override.yaml", FileMode: 0o644})
	}
	for path, content := range files {
		cfs = append(cfs, testcontainers.ContainerFile{Reader: strings.NewReader(content), ContainerFilePath: path, FileMode: 0o644})
	}
	return testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image: collectorImage,
			Cmd:   cmd,
			Env:   map[string]string{"K8S_POD_NAME": podName, "K8S_NODE_NAME": "contract-node"},
			Files: cfs,
			HostConfigModifier: func(hc *container.HostConfig) {
				hc.NetworkMode = "host"
			},
			WaitingFor: ws,
		},
		Started: true,
	}
}

func TestCollectorValidate(t *testing.T) {
	cfg, err := os.ReadFile(configPath)
	require.NoError(t, err)
	ctx := context.Background()
	c, err := testcontainers.GenericContainer(ctx, collectorRequest(cfg, nil,
		[]string{"validate", "--config=/conf/config.yaml"}, nil, wait.ForExit().WithExitTimeout(60*time.Second)))
	testcontainers.CleanupContainer(t, c)
	require.NoError(t, err)
	state, err := c.State(ctx)
	require.NoError(t, err)
	if state.ExitCode != 0 {
		logs, _ := c.Logs(ctx)
		out, _ := io.ReadAll(logs)
		t.Fatalf("otelcol validate exited %d:\n%s", state.ExitCode, out)
	}
}

func TestCollectorPipelines(t *testing.T) {
	cfg, err := os.ReadFile(configPath)
	require.NoError(t, err)

	sk := &sink{}
	srv := httptest.NewServer(sk) // 127.0.0.1, reachable from the host-network container
	defer srv.Close()

	grpcPort, httpPort, healthPort := freePort(t), freePort(t), freePort(t)
	override := fmt.Sprintf(`
extensions:
  health_check: {endpoint: "127.0.0.1:%d"}
receivers:
  otlp:
    protocols:
      grpc: {endpoint: "127.0.0.1:%d"}
      http: {endpoint: "127.0.0.1:%d"}
  filelog:
    start_at: beginning
    poll_interval: 100ms
exporters:
  otlphttp/sink:
    endpoint: %s
    encoding: json
    compression: none
service:
  pipelines:
    traces: {exporters: [otlphttp/sink]}
    metrics: {exporters: [otlphttp/sink]}
    logs:
      processors: [memory_limiter, transform/lift_ate_labels, resource/service_name, batch]
      exporters: [otlphttp/sink]
`, healthPort, grpcPort, httpPort, srv.URL)

	jsonLine := fmt.Sprintf(`{"time":"2026-11-30T10:00:00Z","level":"INFO","msg":"contract-json-line","trace_id":"%s","span_id":"%s","trace_flags":"01","labels":{"ate.actor.name":"session-abc","ate.atespace":"kagent"}}`, traceID, spanID)
	files := map[string]string{
		// a kagent controller line (JSON, with trace context) and a plain-text line
		"/var/log/pods/kagent_kagent-controller-abc_1111/controller/0.log": criLine(jsonLine) + criLine("contract-plain-line"),
		// the collector's own pod: excluded, to avoid a loop
		"/var/log/pods/observability_" + podName + "_2222/otelcol/0.log": criLine("contract-own-line"),
		// another observability pod is still collected
		"/var/log/pods/observability_otel-lgtm-xyz_3333/lgtm/0.log": criLine("contract-lgtm-line"),
	}

	ctx := context.Background()
	c, err := testcontainers.GenericContainer(ctx, collectorRequest(cfg, []byte(override),
		[]string{"--config=/conf/config.yaml", "--config=/conf/override.yaml"}, files,
		wait.ForLog("Everything is ready").WithStartupTimeout(60*time.Second)))
	testcontainers.CleanupContainer(t, c)
	require.NoError(t, err)

	// health_check answers
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", healthPort))
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode, "health_check")

	// a span with the Go ADK's tool payload attributes
	now := time.Now().UnixNano()
	span := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"echo-a"}}]},
"scopeSpans":[{"scope":{"name":"gcp.vertex.agent"},"spans":[{"traceId":"%s","spanId":"%s","name":"execute_tool bash","kind":1,
"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[
{"key":"gen_ai.tool.name","value":{"stringValue":"bash"}},
{"key":"gcp.vertex.agent.tool_call_args","value":{"stringValue":"{\"command\":\"secret\"}"}},
{"key":"gcp.vertex.agent.tool_response","value":{"stringValue":"secret-output"}},
{"key":"gcp.vertex.agent.llm_request","value":{"stringValue":"secret-prompt"}}]}]}]}]}`,
		traceID, spanID, now-int64(time.Millisecond), now)
	resp, err = http.Post(fmt.Sprintf("http://127.0.0.1:%d/v1/traces", httpPort), "application/json", strings.NewReader(span))
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, "OTLP/HTTP span accepted")

	type found struct {
		span                 bool
		spanAttrs            attrs
		jsonRec, plainRec    *logRecord
		lgtmRec, ownRec      *logRecord
	}
	look := func() found {
		var f found
		traces, logs := sk.snapshot()
		for _, te := range traces {
			for _, rs := range te.ResourceSpans {
				for _, ss := range rs.ScopeSpans {
					for _, sp := range ss.Spans {
						if sp.Name == "execute_tool bash" {
							f.span, f.spanAttrs = true, sp.Attributes
						}
					}
				}
			}
		}
		for i := range logs {
			rec := &logs[i]
			msg, _ := rec.Attributes.get("msg")
			switch {
			case msg == "contract-json-line":
				f.jsonRec = rec
			case rec.Body.StringValue == "contract-plain-line":
				f.plainRec = rec
			case rec.Body.StringValue == "contract-lgtm-line":
				f.lgtmRec = rec
			case rec.Body.StringValue == "contract-own-line":
				f.ownRec = rec
			}
		}
		return f
	}

	var f found
	require.Eventually(t, func() bool {
		f = look()
		return f.span && f.jsonRec != nil && f.plainRec != nil && f.lgtmRec != nil
	}, 30*time.Second, 200*time.Millisecond, "span and pod-log lines reach the sink")

	// traces: payloads deleted, other attributes kept
	v, ok := f.spanAttrs.get("gen_ai.tool.name")
	assert.True(t, ok && v == "bash", "gen_ai.tool.name kept")
	for _, k := range []string{"gcp.vertex.agent.tool_call_args", "gcp.vertex.agent.tool_response", "gcp.vertex.agent.llm_request"} {
		assert.False(t, f.spanAttrs.has(k), "%s must be deleted", k)
	}

	// JSON pod-log line: trace context, severity, lifted Substrate labels, pod resource
	j := f.jsonRec
	assert.Equal(t, traceID, strings.ToLower(j.TraceID), "trace_id moved onto the record")
	assert.Equal(t, spanID, strings.ToLower(j.SpanID), "span_id moved onto the record")
	assert.Equal(t, 9, j.SeverityNumber, "level INFO -> severity INFO")
	actor, _ := j.Attributes.get("ate.actor.name")
	assert.Equal(t, "session-abc", actor, "labels.ate.* lifted")
	assert.False(t, j.Attributes.has("labels"), "the labels map is removed after lifting")
	for k, want := range map[string]string{
		"k8s.namespace.name": "kagent",
		"k8s.pod.name":       "kagent-controller-abc",
		"k8s.pod.uid":        "1111",
		"k8s.container.name": "controller",
		"service.name":       "controller",
	} {
		got, _ := j.Resource.Attributes.get(k)
		assert.Equal(t, want, got, "resource %s", k)
	}

	// plain-text line: passes through unparsed, still with its pod resource
	ns, _ := f.plainRec.Resource.Attributes.get("k8s.namespace.name")
	assert.Equal(t, "kagent", ns)
	assert.Empty(t, f.plainRec.TraceID)

	// own pod excluded (checked after the other lines from the same poll arrived)
	time.Sleep(time.Second)
	assert.Nil(t, look().ownRec, "the collector's own pod log must be excluded")
}
