package reconciler

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"kagent-collab/proxy/internal/readiness"
)

// Manager is the one controller-runtime manager in the proxy: one replica, no
// leader election, no metrics or probe listeners of its own (the proxy serves
// /healthz and /readyz). It owns the Agent informer.
type Manager struct {
	mgr    manager.Manager
	cache  *informerCache
	synced readiness.Input
}

// New builds the manager and registers the Agent informer. synced is the
// readiness.InputInformersSynced input; Start reports it once the informers
// have synced. Pass the rest.Config from ctrl.GetConfig() in the proxy, or
// envtest's in tests.
func New(cfg *rest.Config, synced readiness.Input) (*Manager, error) {
	ctrl.SetLogger(logr.FromSlogHandler(slog.Default().Handler()))
	mgr, err := manager.New(cfg, manager.Options{
		Scheme:                 runtime.NewScheme(), // unstructured only: no Go types needed
		LeaderElection:         false,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		Cache:                  cache.Options{DefaultTransform: cache.TransformStripManagedFields()},
	})
	if err != nil {
		return nil, fmt.Errorf("reconciler: %w", err)
	}
	// Registering the informer now means mgr.Start starts it, and
	// WaitForCacheSync waits for it.
	if _, err := mgr.GetCache().GetInformer(context.Background(), newAgent()); err != nil {
		return nil, fmt.Errorf("reconciler: Agent informer: %w", err)
	}
	return &Manager{mgr: mgr, cache: &informerCache{r: mgr.GetCache()}, synced: synced}, nil
}

// Start runs the manager until ctx ends. It reports the readiness input once
// the informers have synced. It returns an error if the manager fails.
func (m *Manager) Start(ctx context.Context) error {
	go func() {
		if m.mgr.GetCache().WaitForCacheSync(ctx) {
			slog.Info("reconciler informers synced", "kinds", []string{KindAgent})
			m.synced.Done()
		}
	}()
	if err := m.mgr.Start(ctx); err != nil {
		return fmt.Errorf("reconciler: %w", err)
	}
	return nil
}

// Cache is the read side, backed by the informers.
func (m *Manager) Cache() Cache { return m.cache }

func newAgent() *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(AgentGVK)
	return u
}

// informerCache reads from the manager's informer cache directly (not from
// mgr.GetClient(), which reads unstructured objects live from the API server).
type informerCache struct{ r cache.Cache }

func (c *informerCache) GetAgentMeta(ctx context.Context, namespace, name string) (Meta, error) {
	u := newAgent()
	if err := c.r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, u); err != nil {
		if apierrors.IsNotFound(err) {
			return Meta{}, ErrNotFound
		}
		return Meta{}, fmt.Errorf("reconciler: get Agent %s/%s: %w", namespace, name, err)
	}
	if u.GetDeletionTimestamp() != nil {
		return Meta{}, ErrNotFound
	}
	return agentMeta(u), nil
}

func (c *informerCache) ListAll(ctx context.Context, kind string) ([]Meta, error) {
	switch {
	case laterKind(kind):
		return []Meta{}, nil
	case kind != KindAgent:
		return nil, unknownKind(kind)
	}
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(AgentGVK.GroupVersion().WithKind(KindAgent + "List"))
	if err := c.r.List(ctx, list); err != nil {
		return nil, fmt.Errorf("reconciler: list Agents: %w", err)
	}
	out := make([]Meta, 0, len(list.Items))
	for i := range list.Items {
		if list.Items[i].GetDeletionTimestamp() != nil {
			continue
		}
		out = append(out, agentMeta(&list.Items[i]))
	}
	sortMetas(out)
	return out, nil
}
