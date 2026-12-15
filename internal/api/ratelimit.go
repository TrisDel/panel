package api

import (
	"sync"
	"time"
)

// rateLimiter is a fixed-window counter keyed by string, used to slow down
// password guessing from one address. Account lockout in the store handles the
// per-account case; this handles the spray-across-accounts case.
type rateLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	seen   map[string]*bucket
}

type bucket struct {
	count int
	reset time.Time
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{limit: limit, window: window, seen: map[string]*bucket{}}
}

// allow records an attempt and reports whether it is within the limit.
func (r *rateLimiter) allow(key string) bool {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()

	b, ok := r.seen[key]
	if !ok || now.After(b.reset) {
		r.seen[key] = &bucket{count: 1, reset: now.Add(r.window)}
		return true
	}
	b.count++
	return b.count <= r.limit
}

func (r *rateLimiter) sweep() {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, b := range r.seen {
		if now.After(b.reset) {
			delete(r.seen, k)
		}
	}
}
