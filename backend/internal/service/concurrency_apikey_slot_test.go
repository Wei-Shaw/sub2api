//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAcquireAPIKeySlot_UnlimitedIsNoop(t *testing.T) {
	cache := &stubConcurrencyCacheForTest{}
	svc := NewConcurrencyService(cache)

	for _, limit := range []int{0, -1} {
		result, err := svc.AcquireAPIKeySlot(context.Background(), 42, limit)
		require.NoError(t, err)
		require.True(t, result.Acquired)
		require.NotNil(t, result.ReleaseFunc)
		result.ReleaseFunc()
	}

	require.Empty(t, cache.trackedAPIKeyIDs, "unlimited keys must not touch the Redis slot")
}

func TestAcquireAPIKeySlot_Rejected(t *testing.T) {
	cache := &stubConcurrencyCacheForTest{apiKeyAcquireResult: false}
	svc := NewConcurrencyService(cache)

	result, err := svc.AcquireAPIKeySlot(context.Background(), 42, 3)
	require.NoError(t, err)
	require.False(t, result.Acquired)
	require.Equal(t, []int64{42}, cache.trackedAPIKeyIDs)
	require.Empty(t, cache.releasedAPIKeyIDs, "a rejected acquire must not release anything")
}

func TestAcquireAPIKeySlot_ErrorIsPropagated(t *testing.T) {
	cache := &stubConcurrencyCacheForTest{apiKeyAcquireErr: context.DeadlineExceeded}
	svc := NewConcurrencyService(cache)

	result, err := svc.AcquireAPIKeySlot(context.Background(), 42, 3)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Nil(t, result)
}

func TestAcquireAPIKeySlot_ReleaseCallsCache(t *testing.T) {
	cache := &stubConcurrencyCacheForTest{apiKeyAcquireResult: true}
	svc := NewConcurrencyService(cache)

	result, err := svc.AcquireAPIKeySlot(context.Background(), 42, 3)
	require.NoError(t, err)
	require.True(t, result.Acquired)

	result.ReleaseFunc()

	require.Equal(t, []int64{42}, cache.releasedAPIKeyIDs)
	require.Len(t, cache.releasedAPIKeyRequestIDs, 1)
}

func TestAcquireUserAndAPIKeySlot_APIKeySaturated(t *testing.T) {
	cache := &stubConcurrencyCacheForTest{apiKeyAcquireResult: false}
	svc := NewConcurrencyService(cache)

	result, waitOn, err := svc.AcquireUserAndAPIKeySlot(context.Background(), 7, 10, 42, 3)
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, "api_key", waitOn)
}

func TestAcquireUserAndAPIKeySlot_ReleasesAPIKeyWhenUserSaturated(t *testing.T) {
	cache := &stubConcurrencyCacheForTest{
		apiKeyAcquireResult: true,
		acquireResult:       false, // user slot rejected
	}
	svc := NewConcurrencyService(cache)

	result, waitOn, err := svc.AcquireUserAndAPIKeySlot(context.Background(), 7, 10, 42, 3)
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, "user", waitOn)
	require.Equal(t, []int64{42}, cache.releasedAPIKeyIDs,
		"the API key slot must be released as soon as the user slot is unavailable")
}

func TestAcquireUserAndAPIKeySlot_SuccessReleasesBoth(t *testing.T) {
	cache := &stubConcurrencyCacheForTest{
		apiKeyAcquireResult: true,
		acquireResult:       true,
	}
	svc := NewConcurrencyService(cache)

	result, waitOn, err := svc.AcquireUserAndAPIKeySlot(context.Background(), 7, 10, 42, 3)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.Acquired)
	require.Empty(t, waitOn)

	result.ReleaseFunc()

	require.Equal(t, []int64{42}, cache.releasedAPIKeyIDs)
	require.Equal(t, 1, cache.userReleaseCalls, "user slot release must run exactly once")
}

func TestIncrementAPIKeyWaitCount_FailsOpenOnRedisError(t *testing.T) {
	cache := &stubConcurrencyCacheForTest{apiKeyWaitErr: context.DeadlineExceeded}
	svc := NewConcurrencyService(cache)

	allowed, err := svc.IncrementAPIKeyWaitCount(context.Background(), 42, 20)
	require.NoError(t, err)
	require.True(t, allowed, "wait counter errors must fail open, matching the user-level behaviour")
}
