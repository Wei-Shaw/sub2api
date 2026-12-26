package handler

import (
	"context"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"golang.org/x/sync/semaphore"
)

// Key by the authenticated user, not a client-supplied search/session ID.
// Each gateway process has its own queue.
type alphaSearchLimiter struct {
	limit int
	wait  time.Duration
	mu    sync.Mutex
	users map[int64]*alphaSearchSlots
}

type alphaSearchSlots struct {
	sem  *semaphore.Weighted
	refs int // active and queued requests
}

func newAlphaSearchLimiter(cfg config.AlphaSearchConfig) *alphaSearchLimiter {
	if cfg.MaxConcurrentPerUser <= 0 {
		return nil
	}
	return &alphaSearchLimiter{
		limit: cfg.MaxConcurrentPerUser,
		wait:  time.Duration(cfg.WaitTimeoutSeconds) * time.Second,
		users: make(map[int64]*alphaSearchSlots),
	}
}

// acquire returns nil on cancellation, timeout or queue overflow.
func (l *alphaSearchLimiter) acquire(ctx context.Context, userID int64) func() {
	l.mu.Lock()
	slots := l.users[userID]
	if slots == nil {
		slots = &alphaSearchSlots{sem: semaphore.NewWeighted(int64(l.limit))}
		l.users[userID] = slots
	}
	// Bound retained request bodies to one active and two waiting batches.
	if slots.refs >= 3*l.limit {
		l.mu.Unlock()
		return nil
	}
	slots.refs++
	l.mu.Unlock()

	unref := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		slots.refs--
		if slots.refs == 0 {
			delete(l.users, userID)
		}
	}

	waitCtx, cancel := context.WithTimeout(ctx, l.wait)
	defer cancel()
	if err := slots.sem.Acquire(waitCtx, 1); err != nil {
		unref()
		return nil
	}
	return sync.OnceFunc(func() {
		slots.sem.Release(1)
		unref()
	})
}
