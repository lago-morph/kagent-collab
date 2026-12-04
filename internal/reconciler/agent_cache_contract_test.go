//go:build contract

// contract: crds/agent-cache (plans/phase-0.md T7): with a real API server
// (envtest) and kagent v1.0.1's Agent CRD, an Agent create, label change and
// delete are visible through GetAgentMeta within 2 s, and ListAll's order is
// stable. The informers-synced readiness input reports.
//
// envtest binaries: KUBEBUILDER_ASSETS if set, else envtest downloads
// Kubernetes 1.37.0 (the ai-sandbox kind pin) into setup-envtest's default
// directory, which hack/tool.sh keeps in its cache between runs.
package reconciler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"kagent-collab/proxy/internal/readiness"
)

const (
	envtestK8sVersion = "1.37.0"
	within            = 2 * time.Second
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..")
}

func startEnv(t *testing.T) (client.Client, Cache, *readiness.Gate) {
	t.Helper()
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join(repoRoot(t), "deploy", "crds", "kagent")},
		ErrorIfCRDPathMissing: true,
	}
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		dir, err := envtest.SetupEnvtestDefaultBinaryAssetsDirectory()
		if err != nil {
			t.Fatal(err)
		}
		env.DownloadBinaryAssets = true
		env.DownloadBinaryAssetsVersion = "v" + envtestK8sVersion
		env.BinaryAssetsDirectory = dir
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("envtest: %v", err)
	}
	t.Cleanup(func() { _ = env.Stop() })

	c, err := client.New(cfg, client.Options{})
	if err != nil {
		t.Fatal(err)
	}

	gate := readiness.New()
	m, err := New(cfg, gate.Register(readiness.InputInformersSynced))
	if err != nil {
		t.Fatal(err)
	}
	gate.Seal()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("manager: %v", err)
		}
	})
	return c, m.Cache(), gate
}

func agent(ns, name, desc string, labels map[string]string) *unstructured.Unstructured {
	u := newAgent()
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetLabels(labels)
	u.Object["spec"] = map[string]any{
		"harnessRef": map[string]any{"name": "claude"},
		"template":   map[string]any{"inline": map[string]any{"description": desc}},
	}
	return u
}

// eventually polls cond every 20 ms for up to 2 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not visible within %s", what, within)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAgentCache(t *testing.T) {
	c, cache, gate := startEnv(t)
	ctx := context.Background()

	eventually(t, "informers synced", gate.Ready)

	// Create.
	a := agent("default", "echo-a", "Echoes for phase 0.", map[string]string{"collab.kagent.dev/role": "specialist"})
	a.SetAnnotations(map[string]string{"collab.kagent.dev/access": "[]"})
	if err := c.Create(ctx, a); err != nil {
		t.Fatalf("create: %v", err)
	}
	var got Meta
	eventually(t, "create", func() bool {
		var err error
		got, err = cache.GetAgentMeta(ctx, "default", "echo-a")
		return err == nil
	})
	if got.Kind != KindAgent || got.UID != string(a.GetUID()) || got.UID == "" ||
		got.Description != "Echoes for phase 0." ||
		got.Labels["collab.kagent.dev/role"] != "specialist" ||
		got.Annotations["collab.kagent.dev/access"] != "[]" || got.ResourceVersion == "" {
		t.Fatalf("GetAgentMeta = %+v", got)
	}

	// Label change.
	a.SetLabels(map[string]string{"collab.kagent.dev/role": "responder"})
	if err := c.Update(ctx, a); err != nil {
		t.Fatalf("update: %v", err)
	}
	eventually(t, "label change", func() bool {
		m, err := cache.GetAgentMeta(ctx, "default", "echo-a")
		return err == nil && m.Labels["collab.kagent.dev/role"] == "responder"
	})

	// An Agent using template.ref has an empty description.
	ref := agent("default", "by-ref", "", nil)
	ref.Object["spec"].(map[string]any)["template"] = map[string]any{"ref": map[string]any{"name": "some-template"}}
	if err := c.Create(ctx, ref); err != nil {
		t.Fatalf("create by-ref: %v", err)
	}
	eventually(t, "template.ref Agent", func() bool {
		m, err := cache.GetAgentMeta(ctx, "default", "by-ref")
		return err == nil && m.Description == ""
	})

	// Delete.
	if err := c.Delete(ctx, a); err != nil {
		t.Fatalf("delete: %v", err)
	}
	eventually(t, "delete", func() bool {
		_, err := cache.GetAgentMeta(ctx, "default", "echo-a")
		return errors.Is(err, ErrNotFound)
	})
	if _, err := cache.GetAgentMeta(ctx, "default", "never-existed"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing Agent: %v, want ErrNotFound", err)
	}
}

func TestListAllOrder(t *testing.T) {
	c, cache, _ := startEnv(t)
	ctx := context.Background()

	for _, ns := range []string{"zeta", "alpha"} {
		if err := c.Create(ctx, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": ns},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	// Created out of order.
	for _, nn := range [][2]string{{"zeta", "b"}, {"default", "m"}, {"alpha", "z"}, {"zeta", "a"}, {"alpha", "c"}} {
		if err := c.Create(ctx, agent(nn[0], nn[1], "d", nil)); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"alpha/c", "alpha/z", "default/m", "zeta/a", "zeta/b"}
	names := func() []string {
		ms, err := cache.ListAll(ctx, KindAgent)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(ms))
		for _, m := range ms {
			out = append(out, m.Namespace+"/"+m.Name)
		}
		return out
	}
	eventually(t, "all five Agents", func() bool { return len(names()) == len(want) })
	for range 20 {
		if got := names(); !slices.Equal(got, want) {
			t.Fatalf("ListAll(Agent) = %v, want %v", got, want)
		}
	}

	for _, kind := range []string{KindChannel, KindKVStore, KindObjectStore} {
		ms, err := cache.ListAll(ctx, kind)
		if err != nil || len(ms) != 0 {
			t.Fatalf("ListAll(%s) = %v, %v; want empty (no CRD yet)", kind, ms, err)
		}
	}
	if _, err := cache.ListAll(ctx, "Foo"); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("ListAll(Foo): %v, want ErrUnknownKind", err)
	}
}
