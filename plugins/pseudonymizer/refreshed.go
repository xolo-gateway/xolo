package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
)

// refreshFailureDelay is the time before a value that could not be refreshed,
// or is missing a part, is refreshed again.
const refreshFailureDelay = 10 * time.Minute

// refreshed loads each value once, for every request that needs it, and keeps
// the most recently used ones. A request waits for the first load of its value
// only. Past the delay the load gave, the next request starts a refresh in the
// background and goes on with the value in use.
type refreshed[K comparable, V any] struct {
	mu      sync.Mutex
	values  *lru.Cache[K, refreshedValue[V]]
	loading map[K]*pendingLoad[V]
	timeout time.Duration
}

type refreshedValue[V any] struct {
	value     V
	refreshAt time.Time
}

type pendingLoad[V any] struct {
	done  chan struct{}
	value V
	err   error
}

// loader returns the value to keep and the delay before its refresh. current is
// the value in use, zero on the first load: a loader may return it unchanged.
type loader[V any] func(ctx context.Context, current V) (V, time.Duration, error)

func newRefreshed[K comparable, V any](size int, timeout time.Duration) *refreshed[K, V] {
	return &refreshed[K, V]{
		values:  newLRU[K, refreshedValue[V]](size),
		loading: map[K]*pendingLoad[V]{},
		timeout: timeout,
	}
}

// newLRU returns a cache of size entries. lru.New only fails on a size that is
// not positive.
func newLRU[K comparable, V any](size int) *lru.Cache[K, V] {
	cache, err := lru.New[K, V](size)
	if err != nil {
		panic(err)
	}
	return cache
}

// get returns the value of key, loading it on the first call. The load goes on
// when ctx ends, so that the next request finds it done; a failed first load is
// tried again by the next call.
func (r *refreshed[K, V]) get(ctx context.Context, key K, load loader[V]) (V, error) {
	r.mu.Lock()
	current, ok := r.values.Get(key)
	if ok && time.Now().Before(current.refreshAt) {
		r.mu.Unlock()
		return current.value, nil
	}
	pending, running := r.loading[key]
	if !running {
		pending = &pendingLoad[V]{done: make(chan struct{})}
		r.loading[key] = pending
		go r.run(context.WithoutCancel(ctx), key, current.value, load, pending)
	}
	r.mu.Unlock()
	if ok {
		return current.value, nil
	}

	select {
	case <-pending.done:
		return pending.value, pending.err
	case <-ctx.Done():
		var zero V
		return zero, ctx.Err()
	}
}

func (r *refreshed[K, V]) run(ctx context.Context, key K, current V, load loader[V], pending *pendingLoad[V]) {
	defer close(pending.done)
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	var delay time.Duration
	pending.value, delay, pending.err = load(ctx, current)

	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.loading, key)
	if pending.err == nil {
		r.values.Add(key, refreshedValue[V]{value: pending.value, refreshAt: time.Now().Add(delay)})
		return
	}
	if kept, ok := r.values.Peek(key); ok {
		kept.refreshAt = time.Now().Add(refreshFailureDelay)
		r.values.Add(key, kept)
		slog.WarnContext(ctx, "pseudonymizer: refresh failed, keeping what is in use", slog.Any("error", pending.err))
	}
}
