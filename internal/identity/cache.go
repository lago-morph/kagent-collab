package identity

import (
	"context"
	"sync"
	"time"
)

// ttlCache holds positive results until their expiry and runs at most one
// fill per key at a time (single-flight). Failures are never stored
// (identity.md "Caching").
type ttlCache[V any] struct {
	now func() time.Time

	mu       sync.Mutex
	entries  map[string]cacheEntry[V]
	inflight map[string]*flight[V]
}

type cacheEntry[V any] struct {
	value   V
	expires time.Time
}

type flight[V any] struct {
	done  chan struct{}
	value V
	err   error
}

func newTTLCache[V any](now func() time.Time) *ttlCache[V] {
	return &ttlCache[V]{now: now, entries: map[string]cacheEntry[V]{}, inflight: map[string]*flight[V]{}}
}

// get returns a stored value that has not expired.
func (c *ttlCache[V]) get(key string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		var zero V
		return zero, false
	}
	if !c.now().Before(e.expires) {
		delete(c.entries, key)
		var zero V
		return zero, false
	}
	return e.value, true
}

// fill runs fn once for all concurrent callers of the same key. fn returns the
// value and its expiry; a nil error stores it. fn runs without the first
// caller's cancellation, so one caller giving up doesn't fail the others; each
// caller still stops waiting when its own ctx ends.
func (c *ttlCache[V]) fill(ctx context.Context, key string, fn func(ctx context.Context) (V, time.Time, error)) (V, error) {
	c.mu.Lock()
	f, ok := c.inflight[key]
	if !ok {
		f = &flight[V]{done: make(chan struct{})}
		c.inflight[key] = f
		go c.run(context.WithoutCancel(ctx), key, f, fn)
	}
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.value, f.err
	case <-ctx.Done():
		var zero V
		return zero, ctx.Err()
	}
}

func (c *ttlCache[V]) run(ctx context.Context, key string, f *flight[V], fn func(ctx context.Context) (V, time.Time, error)) {
	value, expires, err := fn(ctx)
	c.mu.Lock()
	if err == nil && c.now().Before(expires) {
		c.entries[key] = cacheEntry[V]{value: value, expires: expires}
	}
	delete(c.inflight, key)
	c.mu.Unlock()
	f.value, f.err = value, err
	close(f.done)
}
