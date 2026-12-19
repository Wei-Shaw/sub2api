package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestGatewayCacheCompareAndBindSessionAccountID(t *testing.T) {
	const (
		groupID    = int64(7)
		session    = "cas-session"
		account    = int64(9401)
		other      = int64(9499)
		neither    = int64(8123)
		bindTTL    = 10 * time.Minute
		initialTTL = 2 * time.Minute
	)
	for _, tt := range []struct {
		name        string
		current     int64 // 0 = 键不存在
		replaceable []int64
		write       bool
		// refresh keeps the value and only renews the TTL.
		refresh   bool
		wantValue int64
	}{
		{name: "missing key is written", write: true, wantValue: account},
		{name: "account itself only refreshes", current: account, refresh: true, wantValue: account},
		{name: "replaceable account is replaced", current: other, replaceable: []int64{neither, other}, write: true, wantValue: account},
		{name: "third account is left alone", current: other, replaceable: []int64{neither}, wantValue: other},
		{name: "third account without replaceables is left alone", current: other, wantValue: other},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mr := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			cache := NewGatewayCache(client)
			comparable, ok := cache.(service.GatewayStickySessionCompareCache)
			require.True(t, ok, "the Redis cache must expose the compare capability")
			ctx := context.Background()
			if tt.current != 0 {
				require.NoError(t, cache.SetSessionAccountID(ctx, groupID, session, tt.current, initialTTL))
			}

			bound, err := comparable.CompareAndBindSessionAccountID(ctx, groupID, session, account, tt.replaceable, bindTTL)
			require.NoError(t, err)
			require.Equal(t, tt.write || tt.refresh, bound, "the write must be decided on the current value alone")

			got, err := cache.GetSessionAccountID(ctx, groupID, session)
			require.NoError(t, err)
			require.Equal(t, tt.wantValue, got)
			ttl := mr.TTL(buildSessionKey(groupID, session))
			if tt.write || tt.refresh {
				require.Greater(t, ttl, bindTTL-time.Minute, "a write must carry the new TTL")
				require.LessOrEqual(t, ttl, bindTTL)
				return
			}
			require.Greater(t, ttl, initialTTL-time.Minute, "a left-alone key keeps its TTL")
			require.LessOrEqual(t, ttl, initialTTL)
		})
	}
}

func TestGatewayCacheCompareAndRollbackSessionAccountID(t *testing.T) {
	const (
		groupID     = int64(7)
		session     = "rollback-session"
		tentative   = int64(9499)
		original    = int64(9401)
		concurrent  = int64(8123)
		initialTTL  = 3 * time.Minute
		fallbackTTL = 10 * time.Minute
	)
	for _, tt := range []struct {
		name      string
		current   int64 // 0 = missing
		restore   int64 // 0 = delete
		wantActed bool
		wantValue int64 // 0 = expect missing
	}{
		{name: "matching tentative restores original", current: tentative, restore: original, wantActed: true, wantValue: original},
		{name: "matching tentative deletes when restore is zero", current: tentative, restore: 0, wantActed: true, wantValue: 0},
		{name: "concurrent rebind is left untouched on restore", current: concurrent, restore: original, wantActed: false, wantValue: concurrent},
		{name: "concurrent rebind is left untouched on delete", current: concurrent, restore: 0, wantActed: false, wantValue: concurrent},
		{name: "missing key is no-op", current: 0, restore: original, wantActed: false, wantValue: 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mr := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			cache := NewGatewayCache(client)
			rollbackable, ok := cache.(service.GatewayStickySessionRollbackCache)
			require.True(t, ok, "the Redis cache must expose the rollback capability")
			ctx := context.Background()
			if tt.current != 0 {
				require.NoError(t, cache.SetSessionAccountID(ctx, groupID, session, tt.current, initialTTL))
			}

			acted, err := rollbackable.CompareAndRollbackSessionAccountID(ctx, groupID, session, tentative, tt.restore, fallbackTTL)
			require.NoError(t, err)
			require.Equal(t, tt.wantActed, acted)

			got, err := cache.GetSessionAccountID(ctx, groupID, session)
			if tt.wantValue == 0 {
				require.ErrorIs(t, err, service.ErrStickySessionNotFound)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantValue, got)
			ttl := mr.TTL(buildSessionKey(groupID, session))
			require.Greater(t, ttl, initialTTL-time.Minute, "restored or untouched key preserves remaining TTL")
			require.LessOrEqual(t, ttl, initialTTL)
		})
	}

	t.Run("restoring a persisted key without TTL applies fallbackTTL", func(t *testing.T) {
		mr := miniredis.RunT(t)
		client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = client.Close() })
		cache := NewGatewayCache(client)
		rollbackable, ok := cache.(service.GatewayStickySessionRollbackCache)
		require.True(t, ok)
		ctx := context.Background()
		key := buildSessionKey(groupID, session)
		require.NoError(t, mr.Set(key, "9499"))

		acted, err := rollbackable.CompareAndRollbackSessionAccountID(ctx, groupID, session, tentative, original, fallbackTTL)
		require.NoError(t, err)
		require.True(t, acted)

		got, err := cache.GetSessionAccountID(ctx, groupID, session)
		require.NoError(t, err)
		require.Equal(t, original, got)
		ttl := mr.TTL(key)
		require.Greater(t, ttl, fallbackTTL-time.Minute)
		require.LessOrEqual(t, ttl, fallbackTTL)
	})
}
