package policy

import (
	"context"

	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/reconciler"
)

// openEngine is open mode (policy.md "Modes"): rules are ignored, every call
// on an existing target is allowed, and every verb is reported.
type openEngine struct {
	cache reconciler.Cache
}

// Decide follows policy.md "Decision procedure" steps 2 and 3.
func (e *openEngine) Decide(ctx context.Context, req Request) (Decision, error) {
	if _, err := check(req); err != nil {
		return Decision{}, err
	}
	if err := e.lookup(ctx, req.Kind, req.Namespace, req.Name); err != nil {
		return Decision{}, err
	}
	d := Decision{Allowed: true, Mode: config.ModeOpen, RuleIndex: -1, Reason: ReasonOpen}
	record(ctx, req, d)
	return d, nil
}

// Verbs reports every verb of the kind.
func (e *openEngine) Verbs(_ context.Context, _ Subject, kind, _, _ string) []string {
	return KindVerbs(kind)
}

// lookup finds the target in the cache. Only Agents exist in phase 0
// (foundations); the collab CRDs arrive from phase 2 (KV), so their targets
// are not found yet.
func (e *openEngine) lookup(ctx context.Context, kind, namespace, name string) error {
	if kind != reconciler.KindAgent {
		return ErrNotFound
	}
	_, err := e.cache.GetAgentMeta(ctx, namespace, name)
	return err
}
