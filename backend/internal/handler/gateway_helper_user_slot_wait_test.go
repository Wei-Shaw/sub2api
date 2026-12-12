package handler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAcquireUserSlotForAPIKeyWithWait_ImmediateAcquireSkipsWaitQueue(t *testing.T) {
	cache := &helperConcurrencyCacheStub{userSeq: []bool{true}}
	helper := NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second)

	release, err := helper.AcquireUserSlotForAPIKeyWithWait(context.Background(), 7, 3, 42, 0, time.Second)
	require.NoError(t, err)
	require.NotNil(t, release)
	release()

	require.Equal(t, 1, cache.userAcquireCalls)
	require.Zero(t, cache.waitIncrementCalls)
	require.Zero(t, cache.waitDecrementCalls)
	require.Equal(t, 1, cache.userReleaseCalls)
	require.Equal(t, []int64{42}, cache.apiKeyTrackIDs)
	require.Equal(t, 1, cache.apiKeyReleaseCalls)
}

func TestAcquireUserSlotForAPIKeyWithWait_WaitsForFreedSlot(t *testing.T) {
	cache := &helperConcurrencyCacheStub{
		userSeq:     []bool{false, false, true},
		waitAllowed: true,
	}
	helper := NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second)

	release, err := helper.AcquireUserSlotForAPIKeyWithWait(context.Background(), 7, 3, 42, 0, 2*time.Second)
	require.NoError(t, err)
	require.NotNil(t, release)

	require.Equal(t, 3, cache.userAcquireCalls)
	require.Equal(t, 1, cache.waitIncrementCalls)
	require.Equal(t, 1, cache.waitDecrementCalls, "the queue entry is released once the slot is acquired")
	require.Equal(t, service.CalculateMaxWait(3)-3, cache.waitMaxWait)

	release()
	require.Equal(t, 1, cache.userReleaseCalls)
	require.Equal(t, []int64{42}, cache.apiKeyTrackIDs)
	require.Equal(t, 1, cache.apiKeyReleaseCalls)
}

func TestAcquireUserSlotForAPIKeyWithWait_TimesOut(t *testing.T) {
	cache := &helperConcurrencyCacheStub{waitAllowed: true}
	helper := NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second)

	start := time.Now()
	release, err := helper.AcquireUserSlotForAPIKeyWithWait(context.Background(), 7, 3, 42, 0, 250*time.Millisecond)
	require.Nil(t, release)
	var concurrencyErr *ConcurrencyError
	require.ErrorAs(t, err, &concurrencyErr)
	require.True(t, concurrencyErr.IsTimeout)
	require.Equal(t, "user", concurrencyErr.SlotType)
	require.Less(t, time.Since(start), 2*time.Second)

	require.GreaterOrEqual(t, cache.userAcquireCalls, 2, "the slot is retried while waiting")
	require.Equal(t, 1, cache.waitDecrementCalls)
	require.Zero(t, cache.userReleaseCalls)
	require.Empty(t, cache.apiKeyTrackIDs)
}

func TestAcquireUserSlotForAPIKeyWithWait_QueueFull(t *testing.T) {
	cache := &helperConcurrencyCacheStub{waitAllowed: false}
	helper := NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second)

	release, err := helper.AcquireUserSlotForAPIKeyWithWait(context.Background(), 7, 3, 42, 0, time.Second)
	require.Nil(t, release)
	var queueFullErr *WaitQueueFullError
	require.ErrorAs(t, err, &queueFullErr)
	require.Equal(t, "user", queueFullErr.SlotType)

	require.Equal(t, 1, cache.userAcquireCalls, "a full queue fails without polling")
	require.Equal(t, 1, cache.waitIncrementCalls)
	require.Zero(t, cache.waitDecrementCalls)
}

func TestAcquireUserSlotForAPIKeyWithWait_StopsWhenContextEnds(t *testing.T) {
	cache := &helperConcurrencyCacheStub{waitAllowed: true}
	helper := NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(150*time.Millisecond, cancel)

	start := time.Now()
	release, err := helper.AcquireUserSlotForAPIKeyWithWait(ctx, 7, 3, 42, 0, 10*time.Second)
	require.Nil(t, release)
	require.True(t, errors.Is(err, context.Canceled), "got %v", err)
	require.Less(t, time.Since(start), 2*time.Second)
	require.Equal(t, 1, cache.waitDecrementCalls)
}
