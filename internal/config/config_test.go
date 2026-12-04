package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDefaults(t *testing.T) {
	for name, doc := range map[string]string{"empty file": "", "empty map": "{}\n", "comment only": "# nothing\n"} {
		t.Run(name, func(t *testing.T) {
			cfg, err := Parse([]byte(doc))
			if err != nil {
				t.Fatal(err)
			}
			want := Defaults()
			want.MCP.Tools = []string{"core"}
			if !reflect.DeepEqual(cfg, want) {
				t.Fatalf("Parse(%q) =\n%+v\nwant\n%+v", doc, cfg, want)
			}
		})
	}
	// The glossary values, spelled out.
	cfg, _ := Parse(nil)
	checks := map[string][2]any{
		"phase":                          {cfg.Phase, 0},
		"grafanaBaseUrl":                 {cfg.GrafanaBaseURL, "http://localhost:3000/grafana"},
		"telemetry.otlpEndpoint":         {cfg.Telemetry.OTLPEndpoint, "collab-collector.observability.svc:4317"},
		"identity.issuer":                {cfg.Identity.Issuer, "https://idp.ate-system.svc"},
		"identity.caFile":                {cfg.Identity.CAFile, ""},
		"identity.audience":              {cfg.Identity.Audience, "kagent-collab"},
		"identity.clockLeeway":           {cfg.Identity.ClockLeeway, 30 * time.Second},
		"identity.cacheTTL":              {cfg.Identity.CacheTTL, 60 * time.Second},
		"identity.controllerTimeout":     {cfg.Identity.ControllerTimeout, 5 * time.Second},
		"owner.tokenFile":                {cfg.Owner.TokenFile, "/etc/collab/identity/token"},
		"kagent.controllerAddr":          {cfg.Kagent.ControllerAddr, "kagent-controller.kagent:8083"},
		"mcp.callTimeout":                {cfg.MCP.CallTimeout, 25 * time.Second},
		"mcp.maxRequestBytes":            {cfg.MCP.MaxRequestBytes, int64(1048576)},
		"policy.mode.a2a":                {cfg.Policy.Mode.A2A, "open"},
		"policy.mode.channel":            {cfg.Policy.Mode.Channel, "open"},
		"policy.mode.kv":                 {cfg.Policy.Mode.KV, "open"},
		"policy.mode.object":             {cfg.Policy.Mode.Object, "open"},
		"a2a.watch.pollInterval":         {cfg.A2A.Watch.PollInterval, 2 * time.Second},
		"a2a.createTimeout":              {cfg.A2A.CreateTimeout, 20 * time.Second},
		"a2a.sendTimeout":                {cfg.A2A.SendTimeout, 15 * time.Second},
		"a2a.queue.retryInterval":        {cfg.A2A.Queue.RetryInterval, 3 * time.Second},
		"a2a.queue.warnDepth":            {cfg.A2A.Queue.WarnDepth, 20},
		"a2a.loopGuard.enabled":          {cfg.A2A.LoopGuard.Enabled, true},
		"a2a.loopGuard.maxDepth":         {cfg.A2A.LoopGuard.MaxDepth, 8},
		"a2a.loopGuard.maxFanoutPerRoot": {cfg.A2A.LoopGuard.MaxFanoutPerRoot, 64},
	}
	for key, c := range checks {
		if c[0] != c[1] {
			t.Errorf("%s = %v, want %v", key, c[0], c[1])
		}
	}
	if !cfg.ToolEnabled("core") || cfg.ToolEnabled("a2a") {
		t.Errorf("phase 0 tools = %v, want [core]", cfg.MCP.Tools)
	}
}

func TestToolsFollowPhase(t *testing.T) {
	want := map[int][]string{
		0: {"core"},
		1: {"core", "a2a"},
		2: {"core", "a2a", "kv"},
		3: {"core", "a2a", "kv", "channel"},
		4: {"core", "a2a", "kv", "channel"},
		5: {"core", "a2a", "kv", "channel", "object"},
		7: {"core", "a2a", "kv", "channel", "object"},
	}
	for phase, tools := range want {
		cfg, err := Parse([]byte("phase: " + string(rune('0'+phase)) + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(cfg.MCP.Tools, tools) {
			t.Errorf("phase %d: mcp.tools = %v, want %v", phase, cfg.MCP.Tools, tools)
		}
	}
	// An explicit list wins over the phase default.
	cfg, err := Parse([]byte("phase: 3\nmcp:\n  tools: [core]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.MCP.Tools, []string{"core"}) {
		t.Errorf("mcp.tools = %v, want [core]", cfg.MCP.Tools)
	}
}

const fullDoc = `
phase: 4
grafanaBaseUrl: https://demo.example/grafana
telemetry:
  otlpEndpoint: localhost:14317
identity:
  issuer: https://idp.example
  caFile: /etc/collab/ca/ca.crt
  audience: aud-x
  clockLeeway: 60s
  cacheTTL: 2m
  controllerTimeout: 1500ms
owner:
  tokenFile: /tmp/owner-token
kagent:
  controllerAddr: 127.0.0.1:18083
mcp:
  tools: [core, a2a, kv]
  callTimeout: 10s
  maxRequestBytes: 2048
policy:
  mode:
    a2a: enforce
    channel: enforce
    kv: enforce
    object: open
a2a:
  queue:
    retryInterval: 250ms
    warnDepth: 5
  sendTimeout: 4s
  watch:
    pollInterval: 500ms
  createTimeout: 7s
  loopGuard:
    enabled: false
    maxDepth: 4
    maxFanoutPerRoot: 8
`

func TestOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(fullDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Phase:          4,
		GrafanaBaseURL: "https://demo.example/grafana",
		Telemetry:      Telemetry{OTLPEndpoint: "localhost:14317"},
		Identity: Identity{
			Issuer: "https://idp.example", CAFile: "/etc/collab/ca/ca.crt", Audience: "aud-x",
			ClockLeeway: 60 * time.Second, CacheTTL: 2 * time.Minute, ControllerTimeout: 1500 * time.Millisecond,
		},
		Owner:  Owner{TokenFile: "/tmp/owner-token"},
		Kagent: Kagent{ControllerAddr: "127.0.0.1:18083"},
		MCP:    MCP{Tools: []string{"core", "a2a", "kv"}, CallTimeout: 10 * time.Second, MaxRequestBytes: 2048},
		Policy: Policy{Mode: Modes{A2A: "enforce", Channel: "enforce", KV: "enforce", Object: "open"}},
		A2A: A2A{
			Queue:         Queue{RetryInterval: 250 * time.Millisecond, WarnDepth: 5},
			SendTimeout:   4 * time.Second,
			CreateTimeout: 7 * time.Second,
			Watch:         Watch{PollInterval: 500 * time.Millisecond},
			LoopGuard:     LoopGuard{Enabled: false, MaxDepth: 4, MaxFanoutPerRoot: 8},
		},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("Load =\n%+v\nwant\n%+v", cfg, want)
	}

	// A partial override keeps the other defaults.
	cfg, err = Parse([]byte("identity:\n  clockLeeway: 60s\n"))
	if err != nil {
		t.Fatal(err)
	}
	d := Defaults()
	if cfg.Identity.ClockLeeway != 60*time.Second || cfg.Identity.Issuer != d.Identity.Issuer || cfg.Identity.CacheTTL != d.Identity.CacheTTL {
		t.Errorf("partial identity override: %+v", cfg.Identity)
	}

	// The e2e cluster's loop-guard values (plans/phase-1.md, owner decision
	// 2) keep the switch on and the other a2a defaults.
	cfg, err = Parse([]byte("a2a:\n  loopGuard:\n    maxDepth: 4\n    maxFanoutPerRoot: 8\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := (LoopGuard{Enabled: true, MaxDepth: 4, MaxFanoutPerRoot: 8}); cfg.A2A.LoopGuard != want {
		t.Errorf("loop guard = %+v, want %+v", cfg.A2A.LoopGuard, want)
	}
	if cfg.A2A.Queue != d.A2A.Queue || cfg.A2A.SendTimeout != d.A2A.SendTimeout {
		t.Errorf("a2a defaults lost: %+v", cfg.A2A)
	}

	// The off switch alone leaves the limits at their defaults.
	cfg, err = Parse([]byte("a2a:\n  loopGuard:\n    enabled: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := (LoopGuard{Enabled: false, MaxDepth: 8, MaxFanoutPerRoot: 64}); cfg.A2A.LoopGuard != want {
		t.Errorf("loop guard = %+v, want %+v", cfg.A2A.LoopGuard, want)
	}
}

func TestErrors(t *testing.T) {
	cases := map[string]struct{ doc, want string }{
		"unknown top-level key":     {"phse: 1\n", "field phse not found"},
		"unknown nested key":        {"identity:\n  issuerr: x\n", "field issuerr not found"},
		"unknown deep key":          {"a2a:\n  watch:\n    interval: 1s\n", "field interval not found"},
		"later-phase key not yet":   {"limits:\n  objects:\n    maxBytes: 1\n", "field limits not found"},
		"no hot reload key":         {"a2a:\n  loopGuard:\n    reload: true\n", "field reload not found"},
		"zero retryInterval":        {"a2a:\n  queue:\n    retryInterval: 0s\n", "a2a.queue.retryInterval: 0s is not positive"},
		"negative sendTimeout":      {"a2a:\n  sendTimeout: -1s\n", "a2a.sendTimeout: -1s is not positive"},
		"zero warnDepth":            {"a2a:\n  queue:\n    warnDepth: 0\n", "a2a.queue.warnDepth: 0 is not positive"},
		"zero maxDepth":             {"a2a:\n  loopGuard:\n    maxDepth: 0\n", "a2a.loopGuard.maxDepth: 0 is not positive"},
		"negative fan-out":          {"a2a:\n  loopGuard:\n    maxFanoutPerRoot: -3\n", "a2a.loopGuard.maxFanoutPerRoot: -3 is not positive"},
		"enabled not a bool":        {"a2a:\n  loopGuard:\n    enabled: maybe\n", "into bool"},
		"insecure owner mode":       {"owner:\n  mode: insecure\n", "field mode not found"},
		"duration without unit":     {"mcp:\n  callTimeout: 25\n", "line 2: cannot unmarshal !!int `25` into time.Duration"},
		"bad duration":              {"a2a:\n  createTimeout: soon\n", "into time.Duration"},
		"wrong type":                {"phase: zero\n", "line 1: cannot unmarshal !!str `zero` into int"},
		"phase out of range":        {"phase: 8\n", "phase: 8 is not 0..7"},
		"unknown mode":              {"policy:\n  mode:\n    kv: audit\n", `policy.mode.kv: "audit" is not open or enforce`},
		"unknown tool group":        {"mcp:\n  tools: [core, blobs]\n", `mcp.tools: unknown group "blobs"`},
		"empty required":            {"owner:\n  tokenFile: \"\"\n", "owner.tokenFile: must be set"},
		"zero timeout":              {"identity:\n  controllerTimeout: 0s\n", "identity.controllerTimeout: 0s is not positive"},
		"negative maxRequestBytes":  {"mcp:\n  maxRequestBytes: -1\n", "mcp.maxRequestBytes: -1 is not positive"},
		"two documents":             {"phase: 1\n---\nphase: 2\n", "want one YAML document"},
		"not a map":                 {"- a\n", "cannot unmarshal"},
		"telemetry endpoint empty":  {"telemetry:\n  otlpEndpoint: ''\n", "telemetry.otlpEndpoint: must be set"},
		"several errors are joined": {"phase: 9\npolicy:\n  mode:\n    a2a: x\n", "policy.mode.a2a"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(c.doc))
			if err == nil {
				t.Fatalf("Parse(%q) = nil error, want %q", c.doc, c.want)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Parse(%q) error = %q, want it to contain %q", c.doc, err, c.want)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("Load(missing) error = %v", err)
	}
}

func TestLoadErrorNamesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("bogus: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("Load error = %v, want the path and the key", err)
	}
}
