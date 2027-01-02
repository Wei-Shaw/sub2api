package repository

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func poolTestCache(t *testing.T, server *miniredis.Miniredis, limit int) (*concurrencyCache, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() {
		require.NoError(t, mock.ExpectationsWereMet())
		_ = client.Close()
		_ = db.Close()
	})
	cfg := &config.Config{}
	cfg.Gateway.ConcurrencySlotTTLMinutes = 2
	cfg.Gateway.UserConcurrencyBorrowing = true
	cfg.Gateway.UserConcurrencyBorrowLimit = limit
	return ProvideConcurrencyCache(client, cfg, db).(*concurrencyCache), mock
}

func expectCapacity(mock sqlmock.Sqlmock, n int) {
	mock.ExpectQuery(`SELECT COALESCE\(SUM\(concurrency\), 0\) FROM users WHERE deleted_at IS NULL AND status = \$1 AND concurrency > 0`).
		WithArgs(service.StatusActive).WillReturnRows(sqlmock.NewRows([]string{"sum"}).AddRow(n))
}

func checkUserSlot(t *testing.T, c *concurrencyCache, user int64, quota int, id string, want bool) {
	t.Helper()
	ok, err := c.AcquireUserSlot(context.Background(), user, quota, id)
	require.NoError(t, err)
	require.Equal(t, want, ok, "user %d request %s", user, id)
}

func TestUserPoolOwnSlotsTakePriority(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	a, mock := poolTestCache(t, server, 0)
	b, _ := poolTestCache(t, server, 0)
	checkUserSlot(t, a, 1, 1, "first", true)
	expectCapacity(mock, 3)
	checkUserSlot(t, a, 1, 1, "second", true)
	checkUserSlot(t, a, 1, 1, "third", true)
	checkUserSlot(t, a, 1, 1, "fourth", false)
	checkUserSlot(t, a, 1, 1, "third", true) // retry at capacity
	// Another user reclaims both own slots without preempting the borrower.
	checkUserSlot(t, b, 2, 2, "first", true)
	checkUserSlot(t, b, 2, 2, "second", true)
	require.EqualValues(t, 5, a.rdb.ZCard(ctx, userPoolKey).Val())
	loads, err := a.GetUsersLoadBatch(ctx, []service.UserWithConcurrency{
		{ID: 1, MaxConcurrency: 1}, {ID: 2, MaxConcurrency: 2},
	})
	require.NoError(t, err)
	require.Equal(t, 2, loads[1].BorrowedConcurrency)
	require.Zero(t, loads[2].BorrowedConcurrency)
	for _, id := range []string{"first", "first", "third"} {
		require.NoError(t, a.ReleaseUserSlot(ctx, 1, id))
	}
	checkUserSlot(t, b, 2, 2, "waiting", false)
	require.NoError(t, a.ReleaseUserSlot(ctx, 1, "second"))
	checkUserSlot(t, b, 2, 2, "waiting", true)
}

func TestUserPoolConcurrentAdmissions(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	a, _ := poolTestCache(t, server, 0)
	b, _ := poolTestCache(t, server, 0)
	require.NoError(t, a.rdb.Set(ctx, userPoolCapacityKey, 3, 0).Err())
	checkUserSlot(t, a, 1, 1, "own", true)
	checkUserSlot(t, b, 2, 1, "own", true)
	var wg sync.WaitGroup
	results := make(chan bool, 48)
	for i := range cap(results) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := []*concurrencyCache{a, b}[i%2]
			ok, err := c.AcquireUserSlot(ctx, int64(i%2+1), 1, fmt.Sprint(i))
			if err != nil {
				t.Error(err)
			}
			results <- ok
		}()
	}
	wg.Wait()
	close(results)
	total := 0
	for ok := range results {
		if ok {
			total++
		}
	}
	require.Equal(t, 1, total)
	require.EqualValues(t, 3, a.rdb.ZCard(ctx, userPoolKey).Val())
}

func TestUserPoolRechecksCapacityAfterCacheMiss(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	a, mock := poolTestCache(t, server, 0)
	b, _ := poolTestCache(t, server, 0)
	checkUserSlot(t, a, 1, 1, "own", true)
	// Force a miss, then let the other user take the last slot before retry.
	keys := []string{userSlotKey(1), liveUserSlotKey(1), userPoolKey, liveUserPoolKey, userPoolCapacityKey}
	result, _, err := runScriptInt64Pair(ctx, a.rdb, acquireScript, keys, 1, a.slotTTLSeconds, "extra", 0, 1)
	require.NoError(t, err)
	require.EqualValues(t, poolCapacityMissing, result)
	require.EqualValues(t, 1, a.rdb.ZCard(ctx, userPoolKey).Val())
	checkUserSlot(t, b, 2, 1, "own", true)
	expectCapacity(mock, 2)
	checkUserSlot(t, a, 1, 1, "extra", false)
	server.FastForward(poolCapacityTTL)
	expectCapacity(mock, 3)
	checkUserSlot(t, a, 1, 1, "extra", true)
}

func TestUserPoolLimitAndDisabled(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	c, mock := poolTestCache(t, server, 2)
	expectCapacity(mock, 10)
	checkUserSlot(t, c, 1, 1, "a", true)
	checkUserSlot(t, c, 1, 1, "b", true)
	checkUserSlot(t, c, 1, 1, "c", false)
	for _, id := range []string{"a", "b", "c"} {
		checkUserSlot(t, c, 2, 3, id, true)
	}
	checkUserSlot(t, c, 2, 3, "d", false)
	ok, err := c.AcquireAccountSlot(ctx, 1, 1, "a")
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = c.AcquireAccountSlot(ctx, 1, 1, "b")
	require.NoError(t, err)
	require.False(t, ok)

	off := ProvideConcurrencyCache(c.rdb, &config.Config{}, nil).(*concurrencyCache)
	checkUserSlot(t, off, 3, 1, "a", true)
	checkUserSlot(t, off, 3, 1, "b", false)
	unlimited, err := service.NewConcurrencyService(c).AcquireUserSlot(ctx, 4, 0)
	require.NoError(t, err)
	require.True(t, unlimited.Acquired)
	unlimited.ReleaseFunc()
	require.EqualValues(t, 5, c.rdb.ZCard(ctx, userPoolKey).Val())
}

func TestUserPoolCapacityFailureAndInvalidation(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	c, mock := poolTestCache(t, server, 0)
	mock.ExpectQuery("SELECT COALESCE").WillReturnError(errors.New("database unavailable"))
	checkUserSlot(t, c, 1, 1, "own", true)
	checkUserSlot(t, c, 1, 1, "borrow", false)
	checkUserSlot(t, c, 1, 1, "borrow", false)
	checkUserSlot(t, c, 2, 1, "own", true)
	server.FastForward(2 * time.Second)
	expectCapacity(mock, 2)
	checkUserSlot(t, c, 1, 1, "borrow", false)
	c.InvalidateUserPoolCapacity(ctx)
	expectCapacity(mock, 3)
	checkUserSlot(t, c, 1, 1, "borrow", true)
}

func TestUserPoolLiveLeaseAccounting(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	now := time.Unix(1800000000, 0)
	server.SetTime(now)
	c, mock := poolTestCache(t, server, 0)
	expectCapacity(mock, 2)
	checkUserSlot(t, c, 1, 1, "own", true)
	checkUserSlot(t, c, 2, 1, "to-live", true)
	ok, err := c.AcquireLiveLease(ctx, 10, 5, 2, 1, 20, "live", true)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, c.ReleaseUserSlot(ctx, 2, "to-live"))
	ok, err = c.AcquireLiveLease(ctx, 10, 5, 2, 1, 20, "extra", false)
	require.NoError(t, err)
	require.False(t, ok)
	server.SetTime(now.Add(50 * time.Second))
	ok, err = c.RefreshLiveLease(ctx, 10, 2, 20, "live")
	require.NoError(t, err)
	require.True(t, ok)
	server.SetTime(now.Add(65 * time.Second))
	checkUserSlot(t, c, 1, 1, "borrow", false)
	require.NoError(t, c.ReleaseLiveLease(ctx, 10, 2, 20, "live"))
	ok, err = c.AcquireLiveLease(ctx, 10, 5, 3, 0, 20, "unlimited", false)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = c.RefreshLiveLease(ctx, 10, 3, 20, "unlimited")
	require.NoError(t, err)
	require.True(t, ok)
	checkUserSlot(t, c, 1, 1, "borrow", true)
}

func TestUserPoolRestartAndExpiry(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	now := time.Unix(1800000000, 0)
	server.SetTime(now)
	a, _ := poolTestCache(t, server, 0)
	b, mock := poolTestCache(t, server, 0)
	checkUserSlot(t, a, 1, 1, "old-1", true)
	waiting, err := a.IncrementWaitCount(ctx, 1, 2)
	require.NoError(t, err)
	require.True(t, waiting)
	ok, err := a.AcquireLiveLease(ctx, 10, 1, 2, 1, 20, "old-live", false)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, b.CleanupStaleProcessSlots(ctx, "new"))
	require.Equal(t, "1", a.rdb.Get(ctx, waitQueueKey(1)).Val())
	expectCapacity(mock, 2)
	checkUserSlot(t, b, 1, 1, "new-1", false)
	server.SetTime(now.Add(61 * time.Second))
	checkUserSlot(t, b, 1, 1, "new-1", true)
	server.SetTime(now.Add(120 * time.Second))
	require.NoError(t, b.CleanupStaleProcessSlots(ctx, "new"))
	require.EqualValues(t, 1, a.rdb.ZCard(ctx, userPoolKey).Val())
	checkUserSlot(t, b, 1, 1, "new-2", true)
}
