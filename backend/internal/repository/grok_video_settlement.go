package repository

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

var _ service.GrokVideoSettlementQueue = (*gatewayCache)(nil)

const grokVideoDue = "grok_video_settlement:due"

// The member is the existing user:key:task identifier. Pricing and routing
// data have the same lifetime as the pending snapshot. Never scan the keyspace.
var scheduleGrokVideo = redis.NewScript(`
if redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2], 'NX') then
  redis.call('ZADD', KEYS[2], ARGV[3], ARGV[4])
end
return 1
`)

func (c *gatewayCache) ScheduleGrokVideoSettlement(ctx context.Context, key string, payload []byte, ttl time.Duration, at time.Time) error {
	return scheduleGrokVideo.Run(ctx, c.rdb, []string{grokVideoPendingBillingPrefix + key, grokVideoDue}, payload, ttl.Milliseconds(), at.UnixMilli(), key).Err()
}

// Move rather than pop. Another node can recover the work after a crash.
var leaseGrokVideos = redis.NewScript(`
local due = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', ARGV[1], 'LIMIT', 0, ARGV[3])
for _, k in ipairs(due) do
  redis.call('ZADD', KEYS[1], ARGV[2], k)
end
return due
`)

func (c *gatewayCache) LeaseGrokVideoSettlements(ctx context.Context, now, until time.Time, limit int) ([]string, error) {
	return leaseGrokVideos.Run(ctx, c.rdb, []string{grokVideoDue}, now.UnixMilli(), until.UnixMilli(), limit).StringSlice()
}

// A stale worker cannot revive an acknowledged job or change a newer lease.
var retryGrokVideo = redis.NewScript(`
if tonumber(redis.call('ZSCORE', KEYS[1], ARGV[1])) ~= tonumber(ARGV[2]) then return 0 end
if ARGV[3] == '0' then return redis.call('ZREM', KEYS[1], ARGV[1]) end
return redis.call('ZADD', KEYS[1], ARGV[3], ARGV[1])
`)

func (c *gatewayCache) RetryGrokVideoSettlement(ctx context.Context, key string, lease, next time.Time) error {
	var at int64
	if !next.IsZero() {
		at = next.UnixMilli()
	}
	return retryGrokVideo.Run(ctx, c.rdb, []string{grokVideoDue}, key, lease.UnixMilli(), at).Err()
}

// Use the existing poll/content claim key. A short owner token protects an
// in-flight write. Only a committed usage write gets the full dedup lifetime.
func (c *gatewayCache) ClaimGrokVideoSettlement(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	return c.rdb.SetNX(ctx, grokVideoBilledPrefix+key, token, ttl).Result()
}

var finishGrokVideo = redis.NewScript(`
if redis.call('GET', KEYS[1]) ~= ARGV[2] then return 0 end
if ARGV[3] == '0' then return redis.call('DEL', KEYS[1]) end
redis.call('SET', KEYS[1], '1', 'PX', ARGV[3])
redis.call('ZREM', KEYS[2], ARGV[1])
return 1
`)

func (c *gatewayCache) FinishGrokVideoSettlement(ctx context.Context, key, token string, billedTTL time.Duration) error {
	return finishGrokVideo.Run(ctx, c.rdb, []string{grokVideoBilledPrefix + key, grokVideoDue}, key, token, billedTTL.Milliseconds()).Err()
}
