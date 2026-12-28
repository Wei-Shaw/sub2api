//go:build unit

package repository

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func newTestLivenessCache(t *testing.T) (*miniredis.Miniredis, *redis.Client, *concurrencyCache) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	cache, ok := NewConcurrencyCache(rdb, 15, 300).(*concurrencyCache)
	require.True(t, ok)
	return mr, rdb, cache
}

func TestCleanupStaleProcessSlotsWithLiveness_PreservesLegacyRollingUpgradeState(t *testing.T) {
	ctx := context.Background()
	_, rdb, cache := newTestLivenessCache(t)

	now, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)

	accountID := int64(101)
	userID := int64(202)
	// Legacy v0.2.23/v0.2.24 instance wrote no heartbeat in concurrency:process:heartbeat.
	require.NoError(t, rdb.ZAdd(ctx, accountSlotKey(accountID), redis.Z{Score: float64(now), Member: "rlegacy-1"}).Err())
	require.NoError(t, rdb.ZAdd(ctx, userSlotKey(userID), redis.Z{Score: float64(now), Member: "rlegacy-2"}).Err())
	require.NoError(t, rdb.Set(ctx, accountWaitKey(accountID), 1, time.Minute).Err())
	require.NoError(t, rdb.Set(ctx, waitQueueKey(userID), 1, time.Minute).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountActiveIndexKey, redis.Z{Score: float64(now + 60), Member: strconv.FormatInt(accountID, 10)}).Err())
	require.NoError(t, rdb.ZAdd(ctx, userActiveIndexKey, redis.Z{Score: float64(now + 60), Member: strconv.FormatInt(userID, 10)}).Err())

	// Also seed an unindexed legacy wait key without setting legacyWaitSweepMarkerKey.
	unindexedWaitKey := accountWaitKey(999)
	require.NoError(t, rdb.Set(ctx, unindexedWaitKey, 2, time.Minute).Err())

	// New pod starts on a different hostname during K8s rolling update.
	require.NoError(t, cache.RegisterProcessHeartbeat(ctx, "rnewpod", "pod-new"))
	require.NoError(t, cache.CleanupStaleProcessSlotsWithLiveness(ctx, "rnewpod", "pod-new", 60*time.Second))

	accountMembers, err := rdb.ZRange(ctx, accountSlotKey(accountID), 0, -1).Result()
	require.NoError(t, err)
	require.Equal(t, []string{"rlegacy-1"}, accountMembers, "legacy account slot must survive first rolling upgrade")

	userMembers, err := rdb.ZRange(ctx, userSlotKey(userID), 0, -1).Result()
	require.NoError(t, err)
	require.Equal(t, []string{"rlegacy-2"}, userMembers, "legacy user slot must survive first rolling upgrade")

	accountWait, err := rdb.Get(ctx, accountWaitKey(accountID)).Int()
	require.NoError(t, err)
	require.Equal(t, 1, accountWait, "legacy account wait counter must survive first rolling upgrade")

	userWait, err := rdb.Get(ctx, waitQueueKey(userID)).Int()
	require.NoError(t, err)
	require.Equal(t, 1, userWait, "legacy user wait counter must survive first rolling upgrade")

	unindexedWait, err := rdb.Get(ctx, unindexedWaitKey).Int()
	require.NoError(t, err)
	require.Equal(t, 2, unindexedWait, "global legacy wait sweep must not run during liveness-aware startup")

	// Concurrency limit of 1 must still be enforced against the legacy pod's active slot.
	acquired, err := cache.AcquireAccountSlot(ctx, accountID, 1, "rnewpod-1")
	require.NoError(t, err)
	require.False(t, acquired)
}

func TestCleanupStaleProcessSlotsWithLiveness_PreservesWaiterOnlyPeers(t *testing.T) {
	ctx := context.Background()
	_, rdb, cache := newTestLivenessCache(t)

	// Case 1: legacy waiter-only (no slot, no heartbeat)
	legacyAccountID := int64(301)
	ok, err := cache.IncrementAccountWaitCount(ctx, legacyAccountID, 10)
	require.NoError(t, err)
	require.True(t, ok)

	// Case 2: heartbeating peer waiter-only (no slot, fresh heartbeat)
	peerAccountID := int64(302)
	ok, err = cache.IncrementAccountWaitCount(ctx, peerAccountID, 10)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, cache.RegisterProcessHeartbeat(ctx, "rpeer", "pod-peer"))

	// New pod starts on another host.
	require.NoError(t, cache.RegisterProcessHeartbeat(ctx, "rnew", "pod-new"))
	require.NoError(t, cache.CleanupStaleProcessSlotsWithLiveness(ctx, "rnew", "pod-new", 60*time.Second))

	for _, id := range []int64{legacyAccountID, peerAccountID} {
		val, err := rdb.Get(ctx, accountWaitKey(id)).Int()
		require.NoError(t, err, "wait counter for account %d must survive", id)
		require.Equal(t, 1, val)

		_, err = rdb.ZScore(ctx, accountActiveIndexKey, strconv.FormatInt(id, 10)).Result()
		require.NoError(t, err, "active index entry for account %d with live waiter must remain", id)
	}
}

func TestCleanupStaleProcessSlotsWithLiveness_CleansConfirmedDeadAndReapsExpiredLegacy(t *testing.T) {
	ctx := context.Background()
	_, rdb, cache := newTestLivenessCache(t)

	now, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)

	// 1. Same-hostname previous incarnation (crash + restart on pod-a): remove slot and wait counter.
	sameHostAccount := int64(401)
	require.NoError(t, rdb.ZAdd(ctx, processHeartbeatKey, redis.Z{Score: float64(now), Member: "roldhost@pod-a"}).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountSlotKey(sameHostAccount), redis.Z{Score: float64(now), Member: "roldhost-1"}).Err())
	require.NoError(t, rdb.Set(ctx, accountWaitKey(sameHostAccount), 2, time.Minute).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountActiveIndexKey, redis.Z{Score: float64(now + 60), Member: strconv.FormatInt(sameHostAccount, 10)}).Err())

	// 2. Expired heartbeat on another host (crashed pod-b): remove slot and wait counter.
	expiredHostAccount := int64(402)
	require.NoError(t, rdb.ZAdd(ctx, processHeartbeatKey, redis.Z{Score: float64(now - 120), Member: "rexpired@pod-b"}).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountSlotKey(expiredHostAccount), redis.Z{Score: float64(now), Member: "rexpired-1"}).Err())
	require.NoError(t, rdb.Set(ctx, accountWaitKey(expiredHostAccount), 3, time.Minute).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountActiveIndexKey, redis.Z{Score: float64(now + 60), Member: strconv.FormatInt(expiredHostAccount, 10)}).Err())

	// 3. Legacy account with one expired slot and one active slot: reap only the expired one, keep wait counter.
	mixedLegacyAccount := int64(403)
	require.NoError(t, rdb.ZAdd(ctx, accountSlotKey(mixedLegacyAccount),
		redis.Z{Score: float64(now - int64(cache.slotTTLSeconds) - 10), Member: "rlegacy-old"},
		redis.Z{Score: float64(now), Member: "rlegacy-live"},
	).Err())
	require.NoError(t, rdb.Set(ctx, accountWaitKey(mixedLegacyAccount), 1, time.Minute).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountActiveIndexKey, redis.Z{Score: float64(now + 60), Member: strconv.FormatInt(mixedLegacyAccount, 10)}).Err())

	// New pod restarts on pod-a (no other live peers).
	require.NoError(t, cache.RegisterProcessHeartbeat(ctx, "rnew", "pod-a"))
	require.NoError(t, cache.CleanupStaleProcessSlotsWithLiveness(ctx, "rnew", "pod-a", 60*time.Second))

	for _, id := range []int64{sameHostAccount, expiredHostAccount} {
		exists, err := rdb.Exists(ctx, accountSlotKey(id)).Result()
		require.NoError(t, err)
		require.Zero(t, exists, "dead slot key for account %d should be deleted", id)

		waitExists, err := rdb.Exists(ctx, accountWaitKey(id)).Result()
		require.NoError(t, err)
		require.Zero(t, waitExists, "wait counter for account %d should be deleted when no live/unknown peers exist", id)

		_, err = rdb.ZScore(ctx, accountActiveIndexKey, strconv.FormatInt(id, 10)).Result()
		require.ErrorIs(t, err, redis.Nil)
	}

	members, err := rdb.ZRange(ctx, accountSlotKey(mixedLegacyAccount), 0, -1).Result()
	require.NoError(t, err)
	require.Equal(t, []string{"rlegacy-live"}, members)
	waitVal, err := rdb.Get(ctx, accountWaitKey(mixedLegacyAccount)).Int()
	require.NoError(t, err)
	require.Equal(t, 1, waitVal)
}

func TestCleanupStaleProcessSlotsWithLiveness_DeadAndLivePeerOnSameAccount(t *testing.T) {
	ctx := context.Background()
	_, rdb, cache := newTestLivenessCache(t)

	now, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)

	accountID := int64(501)
	// Prefix "r1" is dead; prefix "r10" is live (tests exact prefix boundary matching too).
	require.NoError(t, rdb.ZAdd(ctx, processHeartbeatKey,
		redis.Z{Score: float64(now - 120), Member: "r1@pod-dead"},
		redis.Z{Score: float64(now), Member: "r10@pod-live"},
	).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountSlotKey(accountID),
		redis.Z{Score: float64(now), Member: "r1-abc"},
		redis.Z{Score: float64(now), Member: "r10-xyz"},
	).Err())
	require.NoError(t, rdb.Set(ctx, accountWaitKey(accountID), 2, time.Minute).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountActiveIndexKey, redis.Z{Score: float64(now + 60), Member: strconv.FormatInt(accountID, 10)}).Err())

	require.NoError(t, cache.RegisterProcessHeartbeat(ctx, "rnew", "pod-new"))
	require.NoError(t, cache.CleanupStaleProcessSlotsWithLiveness(ctx, "rnew", "pod-new", 60*time.Second))

	members, err := rdb.ZRange(ctx, accountSlotKey(accountID), 0, -1).Result()
	require.NoError(t, err)
	require.Equal(t, []string{"r10-xyz"}, members, "only dead prefix r1 should be removed; r10 must stay")

	waitVal, err := rdb.Get(ctx, accountWaitKey(accountID)).Int()
	require.NoError(t, err)
	require.Equal(t, 2, waitVal, "wait counter must stay when a live peer exists")
}

func TestCleanupStaleProcessSlotsWithLiveness_SupportsDashedPrefixes(t *testing.T) {
	ctx := context.Background()
	_, rdb, cache := newTestLivenessCache(t)

	now, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)

	accountID := int64(601)
	require.NoError(t, rdb.ZAdd(ctx, processHeartbeatKey,
		redis.Z{Score: float64(now - 120), Member: "pod-dead-a@host-dead"},
		redis.Z{Score: float64(now), Member: "pod-live-b@host-live"},
	).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountSlotKey(accountID),
		redis.Z{Score: float64(now), Member: "pod-dead-a-1"},
		redis.Z{Score: float64(now), Member: "pod-live-b-1"},
		redis.Z{Score: float64(now), Member: "pod-legacy-c-1"},
	).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountActiveIndexKey, redis.Z{Score: float64(now + 60), Member: strconv.FormatInt(accountID, 10)}).Err())

	require.NoError(t, cache.RegisterProcessHeartbeat(ctx, "pod-new-d", "host-new"))
	require.NoError(t, cache.CleanupStaleProcessSlotsWithLiveness(ctx, "pod-new-d", "host-new", 60*time.Second))

	members, err := rdb.ZRange(ctx, accountSlotKey(accountID), 0, -1).Result()
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"pod-live-b-1", "pod-legacy-c-1"}, members)
}
