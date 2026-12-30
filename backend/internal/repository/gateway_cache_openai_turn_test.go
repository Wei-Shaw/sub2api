package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestGatewayCacheOpenAITurnState(t *testing.T) {
	mr := miniredis.RunT(t)
	newCache := func() *gatewayCache {
		client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = client.Close() })
		return NewGatewayCache(client).(*gatewayCache)
	}
	a, b := newCache(), newCache()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const key = "1\x002\x00client-session"
	const ttl = time.Minute
	id := "resp_1"
	var wg sync.WaitGroup
	var idErr, stateErr error
	wg.Go(func() {
		idErr = a.UpdateOpenAICompatSession(ctx, key, service.OpenAICompatSessionUpdate{ResponseID: &id}, ttl)
	})
	wg.Go(func() {
		stateErr = b.UpdateOpenAICompatSession(ctx, key, service.OpenAICompatSessionUpdate{TurnState: "turn"}, ttl)
	})
	wg.Wait()
	require.NoError(t, idErr)
	require.NoError(t, stateErr)
	got, remaining, err := b.GetOpenAICompatSession(ctx, key)
	require.NoError(t, err)
	require.Equal(t, service.OpenAICompatSessionState{ResponseID: id, TurnState: "turn"}, got)
	require.Equal(t, ttl, remaining)
	mr.FastForward(30 * time.Second)
	require.NoError(t, a.UpdateOpenAICompatSession(ctx, key, service.OpenAICompatSessionUpdate{ResponseID: new(string)}, ttl))
	got, remaining, err = b.GetOpenAICompatSession(ctx, key)
	require.NoError(t, err)
	require.Equal(t, service.OpenAICompatSessionState{TurnState: "turn"}, got)
	require.Equal(t, ttl, remaining)
	require.NoError(t, a.UpdateOpenAICompatSession(ctx, key, service.OpenAICompatSessionUpdate{ResponseID: &id}, ttl))
	require.NoError(t, b.UpdateOpenAICompatSession(ctx, key, service.OpenAICompatSessionUpdate{DisableContinuation: true}, ttl))
	require.NoError(t, a.UpdateOpenAICompatSession(ctx, key, service.OpenAICompatSessionUpdate{ResponseID: &id}, ttl))
	got, _, err = a.GetOpenAICompatSession(ctx, key)
	require.NoError(t, err)
	require.Equal(t, service.OpenAICompatSessionState{ContinuationDisabled: true, TurnState: "turn"}, got)

	ws := service.OpenAIWSTurnState{AccountID: 41, TurnState: "blob"}
	require.NoError(t, a.SetOpenAIWSTurnState(ctx, key, ws, ttl))
	require.NoError(t, b.DeleteOpenAIWSTurnState(ctx, key))
	state, _, err := a.GetOpenAIWSTurnState(ctx, key)
	require.NoError(t, err)
	require.Zero(t, state)
	require.NoError(t, a.SetOpenAIWSTurnState(ctx, key, ws, ttl))
	require.NoError(t, a.SetOpenAICodexTurnStateOrigin(ctx, key, 42, ttl))
	require.Len(t, mr.Keys(), 3)
	for _, k := range mr.Keys() {
		require.NotContains(t, k, "client-session")
	}
	mr.FastForward(10 * time.Second)
	state, remaining, err = b.GetOpenAIWSTurnState(ctx, key)
	require.NoError(t, err)
	require.Equal(t, ws, state)
	require.Equal(t, 50*time.Second, remaining)
	origin, remaining, err := b.GetOpenAICodexTurnStateOrigin(ctx, key)
	require.NoError(t, err)
	require.Equal(t, int64(42), origin)
	require.Equal(t, 50*time.Second, remaining)
	mr.FastForward(50 * time.Second)
	require.Empty(t, mr.Keys())
	got, _, err = b.GetOpenAICompatSession(ctx, key)
	require.NoError(t, err)
	require.Zero(t, got)
	origin, _, err = b.GetOpenAICodexTurnStateOrigin(ctx, key)
	require.NoError(t, err)
	require.Zero(t, origin)
}
