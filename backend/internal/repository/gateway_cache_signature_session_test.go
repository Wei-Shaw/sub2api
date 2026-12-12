package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestRejectedThinkingSharedUntilExpiry(t *testing.T) {
	server := miniredis.RunT(t)
	cache := func() service.ClaudeSignatureSessionCache {
		client := redis.NewClient(&redis.Options{Addr: server.Addr()})
		t.Cleanup(func() { _ = client.Close() })
		cache, ok := NewGatewayCache(client).(service.ClaudeSignatureSessionCache)
		require.True(t, ok, "gateway cache must support Claude signature sessions")
		return cache
	}
	writer, reader := cache(), cache()
	ctx := t.Context()
	require.NoError(t, writer.SetRejectedThinkingBlock(ctx, "session", "fingerprint", time.Hour))
	got, err := reader.GetRejectedThinkingBlock(ctx, "session")
	require.NoError(t, err)
	require.Equal(t, "fingerprint", got)
	server.FastForward(time.Hour)
	got, err = reader.GetRejectedThinkingBlock(ctx, "session")
	require.NoError(t, err)
	require.Empty(t, got)
}
