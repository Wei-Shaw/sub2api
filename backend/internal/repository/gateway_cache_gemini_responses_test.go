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

func TestGatewayCacheGeminiResponsesState(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	cache, ok := NewGatewayCache(client).(service.GeminiResponsesStateCache)
	require.True(t, ok, "gatewayCache must implement GeminiResponsesStateCache")
	ctx := context.Background()

	_, err := cache.GetGeminiResponsesState(ctx, "resp_missing")
	require.ErrorIs(t, err, service.ErrGeminiResponsesStateNotFound)

	payload := []byte(`{"user_id":7,"api_key_id":11,"items":[{"type":"message","role":"user","content":"hi"}]}`)
	require.NoError(t, cache.SetGeminiResponsesState(ctx, "msg_01abc", payload, time.Minute))

	got, err := cache.GetGeminiResponsesState(ctx, "msg_01abc")
	require.NoError(t, err)
	require.Equal(t, payload, got)

	require.NoError(t, cache.SetGeminiResponsesState(ctx, "msg_01ttl", payload, 0))
	ttl := mr.TTL(geminiResponsesStatePrefix + "msg_01ttl")
	require.Greater(t, ttl, 23*time.Hour)
	require.LessOrEqual(t, ttl, geminiResponsesStateDefaultTTL)

	// Empty responseID or payload is a safe no-op.
	require.NoError(t, cache.SetGeminiResponsesState(ctx, "", payload, time.Minute))
	require.NoError(t, cache.SetGeminiResponsesState(ctx, "msg_01empty", nil, time.Minute))
	_, err = cache.GetGeminiResponsesState(ctx, "msg_01empty")
	require.ErrorIs(t, err, service.ErrGeminiResponsesStateNotFound)
}
