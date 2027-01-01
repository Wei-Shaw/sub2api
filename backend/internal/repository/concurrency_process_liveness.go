package repository

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/redis/go-redis/v9"
)

const (
	processHeartbeatKey        = "concurrency:process:heartbeat"
	minProcessHeartbeatKeyTTL  = 120 // seconds
	minDeadHeartbeatRetentionS = 60  // seconds beyond slot/wait TTL
)

var (
	// registerProcessHeartbeatScript records a process heartbeat using Redis TIME
	// so multi-instance clock skew cannot distort liveness windows.
	// KEYS[1] = processHeartbeatKey
	// ARGV[1] = member (<prefix>@<host>)
	// ARGV[2] = key TTL (seconds)
	registerProcessHeartbeatScript = redis.NewScript(`
		redis.replicate_commands()
		local now = tonumber(redis.call('TIME')[1])
		redis.call('ZADD', KEYS[1], now, ARGV[1])
		redis.call('EXPIRE', KEYS[1], tonumber(ARGV[2]))
		return now
	`)

	// startupCleanupSlotWithLivenessScript cleans one slot ZSET while sparing
	// current-process slots, live peers, and unknown (legacy heartbeat-less)
	// prefixes. Only expired slots and slots belonging to confirmed-dead
	// prefixes (expired heartbeat or same container hostname) are removed.
	//
	// KEYS[1] = slot ZSET key
	// ARGV[1] = activePrefix (without trailing '-')
	// ARGV[2] = slotTTL (seconds)
	// ARGV[3] = deadPrefixCount
	// ARGV[4..] = confirmed-dead prefixes (without trailing '-')
	//
	// Returns {deadRemoved, keptForeign, remaining}.
	startupCleanupSlotWithLivenessScript = redis.NewScript(`
		redis.replicate_commands()
		local key = KEYS[1]
		local activePrefix = ARGV[1]
		local slotTTL = tonumber(ARGV[2])
		local deadCount = tonumber(ARGV[3])

		local dead = {}
		for i = 1, deadCount do
			dead[ARGV[3 + i]] = true
		end

		local function extract_prefix(member)
			local last_dash = nil
			local pos = 1
			while true do
				local found = string.find(member, '-', pos, true)
				if found == nil then
					break
				end
				last_dash = found
				pos = found + 1
			end
			if last_dash == nil then
				return member
			end
			return string.sub(member, 1, last_dash - 1)
		end

		local now = tonumber(redis.call('TIME')[1])
		local expireBefore = now - slotTTL
		redis.call('ZREMRANGEBYSCORE', key, '-inf', expireBefore)

		local deadRemoved = 0
		local keptForeign = 0
		local members = redis.call('ZRANGE', key, 0, -1)
		for _, member in ipairs(members) do
			local prefix = extract_prefix(member)
			if prefix == activePrefix then
				-- Keep current process's own slots.
			elseif dead[prefix] then
				deadRemoved = deadRemoved + redis.call('ZREM', key, member)
			else
				-- Spare live peers and unknown (legacy heartbeat-less) prefixes.
				keptForeign = keptForeign + 1
			end
		end

		local remaining = redis.call('ZCARD', key)
		if remaining == 0 then
			redis.call('DEL', key)
		else
			redis.call('EXPIRE', key, slotTTL)
		end
		return {deadRemoved, keptForeign, remaining}
	`)
)

func normalizeProcessPrefix(prefix string) string {
	return strings.TrimSuffix(prefix, "-")
}

func formatProcessHeartbeatMember(prefix, host string) string {
	return normalizeProcessPrefix(prefix) + "@" + host
}

func parseProcessHeartbeatMember(member string) (prefix, host string, ok bool) {
	prefix, host, ok = strings.Cut(member, "@")
	if !ok || prefix == "" {
		return "", "", false
	}
	return normalizeProcessPrefix(prefix), host, true
}

func (c *concurrencyCache) processHeartbeatKeyTTL() int {
	ttl := c.slotTTLSeconds
	if c.waitQueueTTLSeconds > ttl {
		ttl = c.waitQueueTTLSeconds
	}
	ttl = ttl*2 + minDeadHeartbeatRetentionS
	if ttl < minProcessHeartbeatKeyTTL {
		ttl = minProcessHeartbeatKeyTTL
	}
	return ttl
}

// RegisterProcessHeartbeat records the calling process as alive in Redis.
func (c *concurrencyCache) RegisterProcessHeartbeat(ctx context.Context, prefix string, host string) error {
	normalized := normalizeProcessPrefix(prefix)
	if normalized == "" {
		return nil
	}
	member := formatProcessHeartbeatMember(normalized, host)
	return registerProcessHeartbeatScript.Run(ctx, c.rdb, []string{processHeartbeatKey}, member, c.processHeartbeatKeyTTL()).Err()
}

type processLivenessSnapshot struct {
	deadPrefixes []string
	hasLivePeer  bool
	pruneBefore  int64
}

func (c *concurrencyCache) classifyProcessHeartbeats(
	entries []redis.Z,
	activePrefix string,
	currentHost string,
	now int64,
	heartbeatTTL time.Duration,
) processLivenessSnapshot {
	heartbeatTTLSeconds := int64(heartbeatTTL.Seconds())
	if heartbeatTTLSeconds <= 0 {
		heartbeatTTLSeconds = 60
	}

	retentionSeconds := int64(c.slotTTLSeconds)
	if int64(c.waitQueueTTLSeconds) > retentionSeconds {
		retentionSeconds = int64(c.waitQueueTTLSeconds)
	}
	retentionSeconds += heartbeatTTLSeconds + minDeadHeartbeatRetentionS

	livePrefixes := make(map[string]struct{})
	deadCandidates := make(map[string]struct{})

	for _, entry := range entries {
		member, ok := entry.Member.(string)
		if !ok {
			continue
		}
		prefix, host, ok := parseProcessHeartbeatMember(member)
		if !ok || prefix == activePrefix {
			continue
		}
		score := int64(entry.Score)
		isSameHost := currentHost != "" && host == currentHost
		isExpired := now-score > heartbeatTTLSeconds
		if isSameHost || isExpired {
			deadCandidates[prefix] = struct{}{}
			continue
		}
		livePrefixes[prefix] = struct{}{}
	}

	// Never treat a prefix as dead if any fresh heartbeat exists for it.
	deadPrefixes := make([]string, 0, len(deadCandidates))
	for prefix := range deadCandidates {
		if _, alive := livePrefixes[prefix]; !alive {
			deadPrefixes = append(deadPrefixes, prefix)
		}
	}

	return processLivenessSnapshot{
		deadPrefixes: deadPrefixes,
		hasLivePeer:  len(livePrefixes) > 0,
		pruneBefore:  now - retentionSeconds,
	}
}

// CleanupStaleProcessSlotsWithLiveness removes only expired slots and slots
// belonging to confirmed-dead processes (expired heartbeat or same hostname).
// Live peers and unknown/legacy heartbeat-less prefixes (e.g. during a first
// rolling upgrade from v0.2.23/v0.2.24) are preserved and left to normal
// release or slot TTL expiration.
//
// Aggregate wait counters have no per-process owner and are deleted only when
// confirmed-dead slots were removed from that key, no foreign slots remain, and
// no other live peer heartbeat exists.
func (c *concurrencyCache) CleanupStaleProcessSlotsWithLiveness(
	ctx context.Context,
	activeRequestPrefix string,
	host string,
	heartbeatTTL time.Duration,
) error {
	activePrefix := normalizeProcessPrefix(activeRequestPrefix)
	if activePrefix == "" {
		return nil
	}

	now, err := c.redisUnixSeconds(ctx)
	if err != nil {
		return err
	}
	entries, err := c.rdb.ZRangeWithScores(ctx, processHeartbeatKey, 0, -1).Result()
	if err != nil {
		return fmt.Errorf("read process heartbeats: %w", err)
	}
	snapshot := c.classifyProcessHeartbeats(entries, activePrefix, host, now, heartbeatTTL)

	accountMembers, err := c.allIndexMembers(ctx, accountActiveIndexKey)
	if err != nil {
		return err
	}
	if err := c.cleanupSlotsWithLivenessForIndex(ctx, accountSlotIndex, accountMembers, activePrefix, snapshot, now); err != nil {
		return err
	}

	userMembers, err := c.allIndexMembers(ctx, userActiveIndexKey)
	if err != nil {
		return err
	}
	if err := c.cleanupSlotsWithLivenessForIndex(ctx, userSlotIndex, userMembers, activePrefix, snapshot, now); err != nil {
		return err
	}

	// Prune ancient heartbeat records only after cleanup has consulted them.
	if err := c.rdb.ZRemRangeByScore(ctx, processHeartbeatKey, "-inf", strconv.FormatInt(snapshot.pruneBefore, 10)).Err(); err != nil {
		logger.LegacyPrintf("repository.concurrency", "Warning: prune expired process heartbeats failed: %v", err)
	}
	return nil
}

func runScriptInt64Triple(ctx context.Context, rdb *redis.Client, script *redis.Script, keys []string, args ...any) (int64, int64, int64, error) {
	raw, err := script.Run(ctx, rdb, keys, args...).Result()
	if err != nil {
		return 0, 0, 0, err
	}
	first, err := redisScriptInt64At(raw, 0)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse script value 0: %w", err)
	}
	second, err := redisScriptInt64At(raw, 1)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse script value 1: %w", err)
	}
	third, err := redisScriptInt64At(raw, 2)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse script value 2: %w", err)
	}
	return first, second, third, nil
}

func (c *concurrencyCache) cleanupSlotsWithLivenessForIndex(
	ctx context.Context,
	spec slotIndexSpec,
	members []string,
	activePrefix string,
	snapshot processLivenessSnapshot,
	now int64,
) error {
	scriptArgs := make([]any, 0, 3+len(snapshot.deadPrefixes))
	scriptArgs = append(scriptArgs, activePrefix, c.slotTTLSeconds, len(snapshot.deadPrefixes))
	for _, prefix := range snapshot.deadPrefixes {
		scriptArgs = append(scriptArgs, prefix)
	}

	staleMembers := make([]string, 0)
	refreshed := make([]redis.Z, 0)
	for _, member := range members {
		id, err := strconv.ParseInt(member, 10, 64)
		if err != nil || id <= 0 {
			staleMembers = append(staleMembers, member)
			continue
		}

		deadRemoved, keptForeign, remaining, err := runScriptInt64Triple(
			ctx, c.rdb, startupCleanupSlotWithLivenessScript, []string{spec.slotKey(id)}, scriptArgs...,
		)
		if err != nil {
			return fmt.Errorf("cleanup stale process slots %s: %w", spec.slotKey(id), err)
		}

		// Delete the aggregate wait counter only when we positively know this key
		// held confirmed-dead slots and no live/unknown process can share it.
		waitActive := false
		if deadRemoved > 0 && keptForeign == 0 && !snapshot.hasLivePeer {
			if err := c.rdb.Del(ctx, spec.waitKey(id)).Err(); err != nil {
				return fmt.Errorf("delete stale wait key %s: %w", spec.waitKey(id), err)
			}
		} else {
			exists, err := c.rdb.Exists(ctx, spec.waitKey(id)).Result()
			if err != nil {
				return fmt.Errorf("check wait key %s: %w", spec.waitKey(id), err)
			}
			waitActive = exists > 0
		}

		if remaining > 0 || waitActive {
			ttl := c.activeIndexTTL(int(remaining), boolToInt(waitActive))
			if ttl > 0 {
				refreshed = append(refreshed, redis.Z{
					Score:  float64(now + int64(ttl)),
					Member: member,
				})
			}
		} else {
			staleMembers = append(staleMembers, member)
		}
	}

	if len(refreshed) > 0 {
		if err := c.rdb.ZAdd(ctx, spec.indexKey, refreshed...).Err(); err != nil {
			logger.LegacyPrintf("repository.concurrency", "Warning: refresh %d active index members in %s failed: %v", len(refreshed), spec.indexKey, err)
		}
	}
	c.removeActiveIndexMembers(ctx, spec.indexKey, staleMembers)
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
