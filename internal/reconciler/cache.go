// Package reconciler is the proxy's controller-runtime manager and the
// read-only object cache the other components use (architecture/crds.md,
// "Reconciler behaviour"). Phase 0 (foundations) watches kagent Agents only
// (api.kagent.dev/v1alpha3); the collab CRDs (Channel, KVStore, ObjectStore)
// join from phase 2 (KV) on. The proxy never writes to an Agent.
package reconciler

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Kinds the cache knows (architecture/crds.md).
const (
	KindAgent       = "Agent"
	KindChannel     = "Channel"
	KindKVStore     = "KVStore"
	KindObjectStore = "ObjectStore"
)

// AgentGVK is kagent's Agent.
var AgentGVK = schema.GroupVersionKind{Group: "api.kagent.dev", Version: "v1alpha3", Kind: KindAgent}

var (
	// ErrNotFound: the object is not in the cache, or it is being deleted
	// (deletionTimestamp set). Tools map it to not_found.
	ErrNotFound = errors.New("not found")
	// ErrUnknownKind: ListAll was asked for a kind that isn't one of the four.
	// Tools map it to invalid_argument.
	ErrUnknownKind = errors.New("unknown kind")
)

// Meta is what the proxy reads from a cached object: its metadata, plus the
// description collab_list shows. For an Agent that is
// spec.template.inline.description (empty for an Agent using template.ref).
// Labels and Annotations are copies; callers may keep them.
type Meta struct {
	Kind            string
	Namespace       string
	Name            string
	UID             string
	ResourceVersion string
	Labels          map[string]string
	Annotations     map[string]string
	Description     string
}

// Cache is the read side of the reconciler (crds.md "Dependencies"). Later
// phases add GetChannel, GetKVStore and GetObjectStore.
type Cache interface {
	// GetAgentMeta returns one Agent, or ErrNotFound.
	GetAgentMeta(ctx context.Context, namespace, name string) (Meta, error)
	// ListAll returns every object of a kind in all namespaces, sorted by
	// namespace then name. Channel, KVStore and ObjectStore return an empty
	// list until their CRDs exist; any other kind is ErrUnknownKind.
	ListAll(ctx context.Context, kind string) ([]Meta, error)
}

// agentMeta converts a cached Agent.
func agentMeta(u *unstructured.Unstructured) Meta {
	desc, _, _ := unstructured.NestedString(u.Object, "spec", "template", "inline", "description")
	return Meta{
		Kind:            KindAgent,
		Namespace:       u.GetNamespace(),
		Name:            u.GetName(),
		UID:             string(u.GetUID()),
		ResourceVersion: u.GetResourceVersion(),
		Labels:          maps.Clone(u.GetLabels()),
		Annotations:     maps.Clone(u.GetAnnotations()),
		Description:     desc,
	}
}

// laterKind reports whether kind is a collab CRD that arrives in a later
// phase; it is valid but has no objects yet.
func laterKind(kind string) bool {
	return kind == KindChannel || kind == KindKVStore || kind == KindObjectStore
}

func sortMetas(ms []Meta) {
	slices.SortFunc(ms, func(a, b Meta) int {
		if c := strings.Compare(a.Namespace, b.Namespace); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
}

func unknownKind(kind string) error { return fmt.Errorf("%w %q", ErrUnknownKind, kind) }

// StaticCache is a fixed in-memory Cache for unit tests of the components
// that read the cache (mcp, liveview).
type StaticCache struct{ metas []Meta }

// NewStaticCache holds these objects. Kind defaults to Agent.
func NewStaticCache(metas ...Meta) *StaticCache {
	c := &StaticCache{}
	for _, m := range metas {
		if m.Kind == "" {
			m.Kind = KindAgent
		}
		c.metas = append(c.metas, m)
	}
	sortMetas(c.metas)
	return c
}

// GetAgentMeta implements Cache.
func (c *StaticCache) GetAgentMeta(_ context.Context, namespace, name string) (Meta, error) {
	for _, m := range c.metas {
		if m.Kind == KindAgent && m.Namespace == namespace && m.Name == name {
			return m, nil
		}
	}
	return Meta{}, ErrNotFound
}

// ListAll implements Cache.
func (c *StaticCache) ListAll(_ context.Context, kind string) ([]Meta, error) {
	if kind != KindAgent && !laterKind(kind) {
		return nil, unknownKind(kind)
	}
	out := []Meta{}
	for _, m := range c.metas {
		if m.Kind == kind {
			out = append(out, m)
		}
	}
	return out, nil
}
