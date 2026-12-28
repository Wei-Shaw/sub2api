//go:build integration

package repository

import (
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func (s *ConcurrencyCacheSuite) TestCleanupStaleProcessSlotsWithLiveness_PreservesLegacyAndLivePeers() {
	now, err := s.rawCache.redisUnixSeconds(s.ctx)
	require.NoError(s.T(), err)

	legacyAccountID := int64(1901)
	legacyUserID := int64(1902)
	deadAccountID := int64(1903)
	peerWaiterAccountID := int64(1904)

	// Legacy instance (v0.2.23/v0.2.24) writes no heartbeat.
	require.NoError(s.T(), s.rdb.ZAdd(s.ctx, accountSlotKey(legacyAccountID), redis.Z{Score: float64(now), Member: "rlegacy-1"}).Err())
	require.NoError(s.T(), s.rdb.ZAdd(s.ctx, userSlotKey(legacyUserID), redis.Z{Score: float64(now), Member: "rlegacy-2"}).Err())
	require.NoError(s.T(), s.rdb.Set(s.ctx, accountWaitKey(legacyAccountID), 1, time.Minute).Err())
	require.NoError(s.T(), s.rdb.Set(s.ctx, waitQueueKey(legacyUserID), 1, time.Minute).Err())
	require.NoError(s.T(), s.rdb.ZAdd(s.ctx, accountActiveIndexKey, redis.Z{Score: float64(now + 60), Member: strconv.FormatInt(legacyAccountID, 10)}).Err())
	require.NoError(s.T(), s.rdb.ZAdd(s.ctx, userActiveIndexKey, redis.Z{Score: float64(now + 60), Member: strconv.FormatInt(legacyUserID, 10)}).Err())

	// Confirmed-dead peer (expired heartbeat).
	require.NoError(s.T(), s.rdb.ZAdd(s.ctx, processHeartbeatKey, redis.Z{Score: float64(now - 120), Member: "rdead@pod-dead"}).Err())
	require.NoError(s.T(), s.rdb.ZAdd(s.ctx, accountSlotKey(deadAccountID), redis.Z{Score: float64(now), Member: "rdead-1"}).Err())
	require.NoError(s.T(), s.rdb.Set(s.ctx, accountWaitKey(deadAccountID), 1, time.Minute).Err())
	require.NoError(s.T(), s.rdb.ZAdd(s.ctx, accountActiveIndexKey, redis.Z{Score: float64(now + 60), Member: strconv.FormatInt(deadAccountID, 10)}).Err())

	// Live waiter-only peer (fresh heartbeat, zero slots).
	require.NoError(s.T(), s.rawCache.RegisterProcessHeartbeat(s.ctx, "rpeer", "pod-peer"))
	ok, err := s.rawCache.IncrementAccountWaitCount(s.ctx, peerWaiterAccountID, 10)
	require.NoError(s.T(), err)
	require.True(s.T(), ok)

	// New pod starts up during rolling upgrade.
	require.NoError(s.T(), s.rawCache.RegisterProcessHeartbeat(s.ctx, "rnew", "pod-new"))
	require.NoError(s.T(), s.rawCache.CleanupStaleProcessSlotsWithLiveness(s.ctx, "rnew", "pod-new", 60*time.Second))

	legacyAccMembers, err := s.rdb.ZRange(s.ctx, accountSlotKey(legacyAccountID), 0, -1).Result()
	require.NoError(s.T(), err)
	require.Equal(s.T(), []string{"rlegacy-1"}, legacyAccMembers)

	legacyUserMembers, err := s.rdb.ZRange(s.ctx, userSlotKey(legacyUserID), 0, -1).Result()
	require.NoError(s.T(), err)
	require.Equal(s.T(), []string{"rlegacy-2"}, legacyUserMembers)

	legacyAccWait, err := s.rdb.Get(s.ctx, accountWaitKey(legacyAccountID)).Int()
	require.NoError(s.T(), err)
	require.Equal(s.T(), 1, legacyAccWait)

	legacyUserWait, err := s.rdb.Get(s.ctx, waitQueueKey(legacyUserID)).Int()
	require.NoError(s.T(), err)
	require.Equal(s.T(), 1, legacyUserWait)

	deadExists, err := s.rdb.Exists(s.ctx, accountSlotKey(deadAccountID)).Result()
	require.NoError(s.T(), err)
	require.Zero(s.T(), deadExists, "expired peer's dead slot should be removed")

	peerWait, err := s.rdb.Get(s.ctx, accountWaitKey(peerWaiterAccountID)).Int()
	require.NoError(s.T(), err)
	require.Equal(s.T(), 1, peerWait, "live waiter-only peer's wait counter must remain")

	// Because a live peer exists, the aggregate wait counter on deadAccountID is also kept conservatively.
	deadWait, err := s.rdb.Get(s.ctx, accountWaitKey(deadAccountID)).Int()
	require.NoError(s.T(), err)
	require.Equal(s.T(), 1, deadWait)
}
