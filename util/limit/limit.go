// Package limit counts how often something is asked for, per key, in fixed
// windows. The counts are this process's own.
package limit

import (
	"sync"
	"time"
)

type Limiter struct {
	max   int
	every time.Duration

	mu    sync.Mutex
	since time.Time
	seen  map[string]int
}

// New allows max calls per key in each window of every.
func New(max int, every time.Duration) *Limiter {
	return &Limiter{max: max, every: every, seen: map[string]int{}}
}

// Allow counts one call for key and reports whether it is within the limit.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now := time.Now(); now.Sub(l.since) >= l.every {
		l.since, l.seen = now, map[string]int{}
	}
	l.seen[key]++
	return l.seen[key] <= l.max
}
