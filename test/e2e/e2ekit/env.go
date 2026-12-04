//go:build e2e

// Package e2ekit is the shared kit of the e2e tier (architecture/test-strategy.md
// "E2E acceptance tests on real Haiku"; plans/phase-0.md T14): a client for the
// proxy (/ui/api/*, SSE, the external entry), a kagent client acting as the
// owner (A2A through kagent-edge, gRPC through an in-process port-forward),
// Tempo and Loki query clients, Eventually, the one model retry, and failure
// capture to test/e2e/out/<test>/.
//
// The tests run from the host (in the pinned Go image with host networking,
// hack/tool.sh) against the demo port-forwards and the cluster's API server.
// Every Kubernetes call names the cluster's own kubeconfig file and context.
// The owner token is read from Secret kagent/kagent-collab-identity into
// memory and is never logged or written to disk.
package e2ekit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Namespaces and names of the demo stack (deployment-spec.md, glossary).
const (
	NSKagent        = "kagent"
	NSObservability = "observability"
	IdentitySecret  = "kagent-collab-identity"
	ProxyApp        = "kagent-collab"
	ServiceProxy    = "kagent-collab"
	ServiceOtelLGTM = "otel-lgtm"
	ServiceCtrl     = "kagent-controller"
	TempoPort       = "3200"
	LokiPort        = "3100"
	ControllerPort  = 8083
)

// Timeouts from test-strategy.md: one turn ≤ 90 s, polled every 2 s.
const (
	TurnTimeout = 90 * time.Second
	Poll        = 2 * time.Second
)

// Env is the test environment, built once per test binary.
type Env struct {
	Phase      int
	Cluster    string
	Context    string
	ProxyURL   string // the proxy's port-forward (unit kagent-collab-pf@collab)
	EdgeURL    string // kagent-edge's port-forward
	Root       string // the repo root
	RestConfig *rest.Config
	Kube       kubernetes.Interface
	Dynamic    dynamic.Interface

	tokenOnce sync.Once
	token     string
	tokenErr  error
}

var (
	envOnce sync.Once
	env     *Env
	envErr  error
)

// Load returns the shared Env, failing the test if it can't be built.
// Variables (set by hack/e2e.sh): E2E_PHASE, E2E_CLUSTER, KUBECONFIG,
// E2E_PROXY_URL (default http://localhost:8090), E2E_EDGE_URL (default
// http://localhost:8088).
func Load(t testing.TB) *Env {
	t.Helper()
	envOnce.Do(func() { env, envErr = load() })
	if envErr != nil {
		t.Fatalf("e2e environment: %v", envErr)
	}
	return env
}

func load() (*Env, error) {
	e := &Env{
		Cluster:  getenv("E2E_CLUSTER", "kagent-collab-p0"),
		ProxyURL: getenv("E2E_PROXY_URL", "http://localhost:8090"),
		EdgeURL:  getenv("E2E_EDGE_URL", "http://localhost:8088"),
	}
	phase, err := strconv.Atoi(getenv("E2E_PHASE", "0"))
	if err != nil {
		return nil, fmt.Errorf("E2E_PHASE: %w", err)
	}
	e.Phase = phase
	e.Context = "kind-" + e.Cluster
	if e.Root, err = repoRoot(); err != nil {
		return nil, err
	}
	kubeconfig := os.Getenv("KUBECONFIG")
	if kubeconfig == "" {
		return nil, fmt.Errorf("KUBECONFIG is not set (hack/e2e.sh mounts the cluster's own kubeconfig file)")
	}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		&clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfig},
		&clientcmd.ConfigOverrides{CurrentContext: e.Context}).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("kubeconfig %s context %s: %w", kubeconfig, e.Context, err)
	}
	cfg.QPS, cfg.Burst = 50, 100
	// JSON, not protobuf: the service proxy passes Accept on to Tempo, which
	// answers protobuf when asked for it.
	cfg.AcceptContentTypes, cfg.ContentType = "application/json", "application/json"
	e.RestConfig = cfg
	if e.Kube, err = kubernetes.NewForConfig(cfg); err != nil {
		return nil, err
	}
	if e.Dynamic, err = dynamic.NewForConfig(cfg); err != nil {
		return nil, err
	}
	return e, nil
}

// OwnerToken is the shared owner JWT (Secret kagent-collab-identity, key
// token), the same bearer the proxy and kagent-front use. Never log it.
func (e *Env) OwnerToken(t testing.TB) string {
	t.Helper()
	e.tokenOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		s, err := e.Kube.CoreV1().Secrets(NSKagent).Get(ctx, IdentitySecret, metav1GetOptions)
		if err != nil {
			e.tokenErr = fmt.Errorf("read Secret %s/%s: %w", NSKagent, IdentitySecret, err)
			return
		}
		e.token = string(s.Data["token"])
		if e.token == "" {
			e.tokenErr = fmt.Errorf("Secret %s/%s has no key token", NSKagent, IdentitySecret)
		}
	})
	if e.tokenErr != nil {
		t.Fatal(e.tokenErr)
	}
	return e.token
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// repoRoot walks up from the working directory to the directory with go.mod.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod above the working directory")
		}
		dir = parent
	}
}
