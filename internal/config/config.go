// Package config loads the proxy's config file, /etc/collab/config.yaml
// (ConfigMap kagent-collab). The keys and defaults are the glossary's
// "Config keys"; this file has the ones phases 0 (foundations) and 1 (A2A)
// use, and later phases add theirs. The file is read once at start. A key the proxy doesn't know is an error, so a typo
// fails at startup instead of silently taking a default.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"go.yaml.in/yaml/v3"
)

// DefaultPath is where the Deployment mounts ConfigMap kagent-collab.
const DefaultPath = "/etc/collab/config.yaml"

// Policy modes (policy.md "Modes").
const (
	ModeOpen    = "open"
	ModeEnforce = "enforce"
)

// MCP tool groups (mcp-layer.md "Tools").
const (
	GroupCore    = "core"
	GroupA2A     = "a2a"
	GroupKV      = "kv"
	GroupChannel = "channel"
	GroupObject  = "object"
)

// Config is the whole proxy config.
type Config struct {
	// Phase is the demo phase being shown, 0..7.
	Phase          int       `yaml:"phase"`
	GrafanaBaseURL string    `yaml:"grafanaBaseUrl"`
	Telemetry      Telemetry `yaml:"telemetry"`
	Identity       Identity  `yaml:"identity"`
	Owner          Owner     `yaml:"owner"`
	Kagent         Kagent    `yaml:"kagent"`
	MCP            MCP       `yaml:"mcp"`
	Policy         Policy    `yaml:"policy"`
	A2A            A2A       `yaml:"a2a"`
}

// Telemetry is telemetry.*.
type Telemetry struct {
	// OTLPEndpoint is host:port of the OTLP gRPC receiver (no TLS).
	OTLPEndpoint string `yaml:"otlpEndpoint"`
}

// Identity is identity.* (identity.md).
type Identity struct {
	Issuer            string        `yaml:"issuer"`
	CAFile            string        `yaml:"caFile"`
	Audience          string        `yaml:"audience"`
	ClockLeeway       time.Duration `yaml:"clockLeeway"`
	CacheTTL          time.Duration `yaml:"cacheTTL"`
	ControllerTimeout time.Duration `yaml:"controllerTimeout"`
}

// Owner is owner.*: the trusted-proxy owner credential. There is no other
// owner mode (plans/phase-0.md §9, decision 9).
type Owner struct {
	TokenFile string `yaml:"tokenFile"`
}

// Kagent is kagent.*.
type Kagent struct {
	ControllerAddr string `yaml:"controllerAddr"`
}

// MCP is mcp.* (mcp-layer.md).
type MCP struct {
	// Tools lists the enabled tool groups. When the file doesn't set it, it
	// follows Phase (ToolsForPhase).
	Tools           []string      `yaml:"tools"`
	CallTimeout     time.Duration `yaml:"callTimeout"`
	MaxRequestBytes int64         `yaml:"maxRequestBytes"`
}

// Policy is policy.*.
type Policy struct {
	Mode Modes `yaml:"mode"`
}

// Modes is policy.mode.{a2a,channel,kv,object}: open or enforce.
type Modes struct {
	A2A     string `yaml:"a2a"`
	Channel string `yaml:"channel"`
	KV      string `yaml:"kv"`
	Object  string `yaml:"object"`
}

// A2A is a2a.* (a2a.md "Config keys"). The proxy reads it once at start:
// there is no hot reload, and a change is a ConfigMap edit plus a restart
// (plans/phase-1.md, owner decision 2).
type A2A struct {
	Queue         Queue         `yaml:"queue"`
	SendTimeout   time.Duration `yaml:"sendTimeout"`
	CreateTimeout time.Duration `yaml:"createTimeout"`
	Watch         Watch         `yaml:"watch"`
	LoopGuard     LoopGuard     `yaml:"loopGuard"`
}

// Queue is a2a.queue.*: the per-session inbound queue.
type Queue struct {
	// RetryInterval is the wait after a busy rejection, measured from the end
	// of the attempt.
	RetryInterval time.Duration `yaml:"retryInterval"`
	// WarnDepth is the queue depth above which the forwarder logs a warning
	// and the live view flags the session. Nothing is ever dropped.
	WarnDepth int `yaml:"warnDepth"`
}

// Watch is a2a.watch.*.
type Watch struct {
	PollInterval time.Duration `yaml:"pollInterval"`
}

// LoopGuard is a2a.loopGuard.*: the spend limits (a2a.md "Loop guard").
type LoopGuard struct {
	// Enabled is the single off switch.
	Enabled bool `yaml:"enabled"`
	// MaxDepth is the highest hop a send or channel message may have.
	MaxDepth int `yaml:"maxDepth"`
	// MaxFanoutPerRoot is the most sessions the proxy creates under one root.
	MaxFanoutPerRoot int `yaml:"maxFanoutPerRoot"`
}

// Defaults returns the glossary defaults. MCP.Tools is left nil: Parse fills
// it from Phase when the file doesn't set it.
func Defaults() Config {
	return Config{
		Phase:          0,
		GrafanaBaseURL: "http://localhost:3000/grafana",
		Telemetry:      Telemetry{OTLPEndpoint: "collab-collector.observability.svc:4317"},
		Identity: Identity{
			Issuer:            "https://idp.ate-system.svc",
			Audience:          "kagent-collab",
			ClockLeeway:       30 * time.Second,
			CacheTTL:          60 * time.Second,
			ControllerTimeout: 5 * time.Second,
		},
		Owner:  Owner{TokenFile: "/etc/collab/identity/token"},
		Kagent: Kagent{ControllerAddr: "kagent-controller.kagent:8083"},
		MCP: MCP{
			CallTimeout:     25 * time.Second,
			MaxRequestBytes: 1 << 20,
		},
		Policy: Policy{Mode: Modes{A2A: ModeOpen, Channel: ModeOpen, KV: ModeOpen, Object: ModeOpen}},
		A2A: A2A{
			Queue:         Queue{RetryInterval: 3 * time.Second, WarnDepth: 20},
			SendTimeout:   15 * time.Second,
			CreateTimeout: 20 * time.Second,
			Watch:         Watch{PollInterval: 2 * time.Second},
			LoopGuard:     LoopGuard{Enabled: true, MaxDepth: 8, MaxFanoutPerRoot: 64},
		},
	}
}

// ToolsForPhase is the mcp.tools default for a phase: core in phase 0
// (foundations), a2a from 1 (A2A), kv from 2 (KV), channel from 3 (channels)
// and object from 5 (objects).
func ToolsForPhase(phase int) []string {
	tools := []string{GroupCore}
	if phase >= 1 {
		tools = append(tools, GroupA2A)
	}
	if phase >= 2 {
		tools = append(tools, GroupKV)
	}
	if phase >= 3 {
		tools = append(tools, GroupChannel)
	}
	if phase >= 5 {
		tools = append(tools, GroupObject)
	}
	return tools
}

// Load reads and parses the config file at path.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, nil
}

// Parse applies a YAML document over the defaults and validates the result.
// Unknown keys, wrong types and invalid values are errors. An empty document
// gives the defaults.
func Parse(data []byte) (Config, error) {
	cfg := Defaults()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("want one YAML document")
	}
	if cfg.MCP.Tools == nil {
		cfg.MCP.Tools = ToolsForPhase(cfg.Phase)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate checks the values Parse can't check by type.
func (c Config) Validate() error {
	var errs []error
	if c.Phase < 0 || c.Phase > 7 {
		errs = append(errs, fmt.Errorf("phase: %d is not 0..7", c.Phase))
	}
	nonEmpty := map[string]string{
		"grafanaBaseUrl":         c.GrafanaBaseURL,
		"telemetry.otlpEndpoint": c.Telemetry.OTLPEndpoint,
		"identity.issuer":        c.Identity.Issuer,
		"identity.audience":      c.Identity.Audience,
		"owner.tokenFile":        c.Owner.TokenFile,
		"kagent.controllerAddr":  c.Kagent.ControllerAddr,
	}
	for _, key := range sortedKeys(nonEmpty) {
		if nonEmpty[key] == "" {
			errs = append(errs, fmt.Errorf("%s: must be set", key))
		}
	}
	positive := map[string]time.Duration{
		"identity.clockLeeway":       c.Identity.ClockLeeway,
		"identity.cacheTTL":          c.Identity.CacheTTL,
		"identity.controllerTimeout": c.Identity.ControllerTimeout,
		"mcp.callTimeout":            c.MCP.CallTimeout,
		"a2a.watch.pollInterval":     c.A2A.Watch.PollInterval,
		"a2a.createTimeout":          c.A2A.CreateTimeout,
		"a2a.sendTimeout":            c.A2A.SendTimeout,
		"a2a.queue.retryInterval":    c.A2A.Queue.RetryInterval,
	}
	for _, key := range sortedKeys(positive) {
		if positive[key] <= 0 {
			errs = append(errs, fmt.Errorf("%s: %s is not positive", key, positive[key]))
		}
	}
	positiveInts := map[string]int64{
		"mcp.maxRequestBytes":            c.MCP.MaxRequestBytes,
		"a2a.queue.warnDepth":            int64(c.A2A.Queue.WarnDepth),
		"a2a.loopGuard.maxDepth":         int64(c.A2A.LoopGuard.MaxDepth),
		"a2a.loopGuard.maxFanoutPerRoot": int64(c.A2A.LoopGuard.MaxFanoutPerRoot),
	}
	for _, key := range sortedKeys(positiveInts) {
		if positiveInts[key] <= 0 {
			errs = append(errs, fmt.Errorf("%s: %d is not positive", key, positiveInts[key]))
		}
	}
	groups := []string{GroupCore, GroupA2A, GroupKV, GroupChannel, GroupObject}
	for _, g := range c.MCP.Tools {
		if !slices.Contains(groups, g) {
			errs = append(errs, fmt.Errorf("mcp.tools: unknown group %q (want %v)", g, groups))
		}
	}
	modes := map[string]string{
		"policy.mode.a2a":     c.Policy.Mode.A2A,
		"policy.mode.channel": c.Policy.Mode.Channel,
		"policy.mode.kv":      c.Policy.Mode.KV,
		"policy.mode.object":  c.Policy.Mode.Object,
	}
	for _, key := range sortedKeys(modes) {
		if m := modes[key]; m != ModeOpen && m != ModeEnforce {
			errs = append(errs, fmt.Errorf("%s: %q is not open or enforce", key, m))
		}
	}
	return errors.Join(errs...)
}

// ToolEnabled reports whether an MCP tool group is enabled.
func (c Config) ToolEnabled(group string) bool { return slices.Contains(c.MCP.Tools, group) }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
