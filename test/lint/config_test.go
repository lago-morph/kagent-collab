package lint

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"go.yaml.in/yaml/v3"

	"kagent-collab/proxy/internal/config"
)

const proxyConfig = "deploy/manifests/collab/config/config.yaml"

// The proxy config file leaves `phase` and `mcp.tools` to `make demo-up`, which
// writes `phase: <PHASE>` in front of it (hack/demo-up.sh render_proxy_config),
// so the served tool groups follow the phase (plans/phase-1.md §3, "Phase in
// the proxy config").
func TestProxyConfigLeavesPhaseToDemoUp(t *testing.T) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(read(t, proxyConfig)), &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["phase"]; ok {
		t.Errorf("%s sets phase; step proxy writes it from PHASE", proxyConfig)
	}
	if mcp, ok := doc["mcp"].(map[string]any); ok {
		if _, ok := mcp["tools"]; ok {
			t.Errorf("%s sets mcp.tools, which would win over the phase", proxyConfig)
		}
	}
}

// The rendered config parses for every phase, mcp.tools follows the phase, and
// the loop guard is the cluster's only one: max depth 4, fan-out 8 per root
// (plans/phase-1.md owner decision 2).
func TestRenderedProxyConfig(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(root, proxyConfig))
	if err != nil {
		t.Fatal(err)
	}
	for phase := 0; phase <= 7; phase++ {
		cfg, err := config.Parse(append([]byte("phase: "+strconv.Itoa(phase)+"\n"), data...))
		if err != nil {
			t.Fatalf("phase %d: %v", phase, err)
		}
		if cfg.Phase != phase {
			t.Errorf("phase %d: cfg.Phase = %d", phase, cfg.Phase)
		}
		if want := config.ToolsForPhase(phase); !slices.Equal(cfg.MCP.Tools, want) {
			t.Errorf("phase %d: mcp.tools = %v, want %v", phase, cfg.MCP.Tools, want)
		}
		if want := (config.LoopGuard{Enabled: true, MaxDepth: 4, MaxFanoutPerRoot: 8}); cfg.A2A.LoopGuard != want {
			t.Errorf("phase %d: a2a.loopGuard = %+v, want %+v", phase, cfg.A2A.LoopGuard, want)
		}
	}
	cfg, _ := config.Parse(append([]byte("phase: 1\n"), data...))
	if !slices.Equal(cfg.MCP.Tools, []string{config.GroupCore, config.GroupA2A}) {
		t.Errorf("phase 1: mcp.tools = %v, want [core a2a]", cfg.MCP.Tools)
	}
}
