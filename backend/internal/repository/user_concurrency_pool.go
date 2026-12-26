package repository

import (
	"context"
	"database/sql"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"golang.org/x/sync/singleflight"
)

const (
	// Keep the two lease classes separate because they have different TTLs.
	userPoolKey         = "concurrency:pool:users"
	liveUserPoolKey     = "concurrency:pool:live_users"
	userPoolCapacityKey = "concurrency:pool:capacity"
	poolCapacityMissing = 2
	poolCapacityTTL     = 5 * time.Second
)

type userConcurrencyPool struct {
	db      *sql.DB
	limit   int
	refresh singleflight.Group
}

// Only a request above its own limit needs a capacity estimate. The common
// path reads it inside acquireScript, in the same transaction as admission.
func (c *concurrencyCache) refreshPoolCapacity(ctx context.Context) error {
	result := c.pool.refresh.DoChan(userPoolCapacityKey, func() (any, error) {
		// One canceled waiter must not cancel the refresh for its peers.
		queryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		exists, err := c.rdb.Exists(queryCtx, userPoolCapacityKey).Result()
		if err != nil || exists > 0 {
			return nil, err
		}
		var capacity int64
		err = c.pool.db.QueryRowContext(queryCtx, `
			SELECT COALESCE(SUM(concurrency), 0) FROM users
			WHERE deleted_at IS NULL AND status = $1 AND concurrency > 0
		`, service.StatusActive).Scan(&capacity)
		ttl := poolCapacityTTL
		if err != nil {
			// Degrade to own slots and avoid retrying SQL on every queue poll.
			logger.LegacyPrintf("service.concurrency", "Cannot refresh borrowing capacity: %v", err)
			capacity = 0
			ttl = time.Second
		}
		writeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		return nil, c.rdb.SetNX(writeCtx, userPoolCapacityKey, capacity, ttl).Err()
	})
	select {
	case <-ctx.Done():
		return ctx.Err()
	case r := <-result:
		return r.Err
	}
}

// InvalidateUserPoolCapacity is also called for user status and limit changes.
// The short TTL covers new users and changes made outside this process.
func (c *concurrencyCache) InvalidateUserPoolCapacity(ctx context.Context) {
	if c.pool != nil {
		c.rdb.Del(ctx, userPoolCapacityKey)
	}
}

func (c *concurrencyCache) pruneBorrowingPool(ctx context.Context) error {
	now, err := c.redisUnixSeconds(ctx)
	if err != nil {
		return err
	}
	pipe := c.rdb.Pipeline()
	pipe.ZRemRangeByScore(ctx, userPoolKey, "-inf", strconv.FormatInt(now-int64(c.slotTTLSeconds), 10))
	pipe.ZRemRangeByScore(ctx, liveUserPoolKey, "-inf", strconv.FormatInt(now-liveLeaseTTLSeconds, 10))
	_, err = pipe.Exec(ctx)
	return err
}
