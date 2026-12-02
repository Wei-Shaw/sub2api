package handler

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func newWSSlotHandler(cache *concurrencyCacheMock) *OpenAIGatewayHandler {
	return &OpenAIGatewayHandler{
		concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second),
	}
}

func newWSSlotLogger() (*zap.Logger, *observer.ObservedLogs) {
	core, logs := observer.New(zap.InfoLevel)
	return zap.New(core), logs
}

func TestAcquireOpenAIWSAccountSlot_ImmediateHitSkipsWaitQueue(t *testing.T) {
	cache := &concurrencyCacheMock{
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := newWSSlotHandler(cache)
	logger, logs := newWSSlotLogger()

	release, err := h.acquireOpenAIWSAccountSlot(context.Background(), logger, 3, 77, 5, 3, 30*time.Second)
	require.NoError(t, err)
	require.NotNil(t, release)

	// 绝大多数 turn 走这条路。入队/离队合计约 6 次 Redis 往返，为一次没发生的
	// 等待付出去是纯浪费，也会让账号反复进出活跃索引。
	require.Zero(t, atomic.LoadInt32(&cache.incrementAccountWait), "首次即命中时不该入队")
	require.Zero(t, atomic.LoadInt32(&cache.decrementAccountWait))
	require.Zero(t, logs.Len(), "没等过就不该记等待日志")
}

func TestAcquireOpenAIWSAccountSlot_WaitsAndLeavesQueue(t *testing.T) {
	var attempts int32
	cache := &concurrencyCacheMock{
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) {
			// 第一次 miss 触发排队，之后放行。
			return atomic.AddInt32(&attempts, 1) > 2, nil
		},
	}
	h := newWSSlotHandler(cache)
	logger, logs := newWSSlotLogger()

	release, err := h.acquireOpenAIWSAccountSlot(context.Background(), logger, 7, 77, 5, 3, 5*time.Second)
	require.NoError(t, err)
	require.NotNil(t, release)

	require.Equal(t, int32(1), atomic.LoadInt32(&cache.incrementAccountWait), "真的要等时必须入队，否则等待者对 HTTP 准入和调度选号不可见")
	require.Equal(t, int32(1), atomic.LoadInt32(&cache.decrementAccountWait), "等待结束必须离队")

	entries := logs.FilterMessage("openai.websocket_account_slot_waited").All()
	require.Len(t, entries, 1, "等到了也要留痕，否则无从判断等待窗口是否起作用")
	require.Equal(t, int64(7), entries[0].ContextMap()["turn"])
}

func TestAcquireOpenAIWSAccountSlot_QueueFullFailsFast(t *testing.T) {
	cache := &concurrencyCacheMock{
		acquireAccountSlotFn:   func(context.Context, int64, int, string) (bool, error) { return false, nil },
		incrementAccountWaitFn: func(context.Context, int64, int) (bool, error) { return false, nil },
	}
	h := newWSSlotHandler(cache)
	logger, logs := newWSSlotLogger()

	start := time.Now()
	release, err := h.acquireOpenAIWSAccountSlot(context.Background(), logger, 2, 77, 5, 3, 30*time.Second)
	require.ErrorIs(t, err, errOpenAIWSAccountWaitQueueFull)
	require.Nil(t, release)
	require.Less(t, time.Since(start), time.Second, "队列满要立刻放弃，而不是再等满超时窗口")

	require.Zero(t, atomic.LoadInt32(&cache.decrementAccountWait), "没入队就不该出队，否则减掉的是别人的计数")
	require.Len(t, logs.FilterMessage("openai.websocket_account_wait_queue_full").All(), 1)
	require.True(t, openAIWSAccountSlotErrorIsBusy(context.Background(), err), "队列满对客户端是「稍后重试」而非内部错误")
}

func TestAcquireOpenAIWSAccountSlot_ZeroTimeoutKeepsTryOnce(t *testing.T) {
	cache := &concurrencyCacheMock{
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return false, nil },
	}
	h := newWSSlotHandler(cache)

	// turn_slot_wait_timeout_seconds 设 0 表示显式关掉等待，回到旧行为。
	release, err := h.acquireOpenAIWSAccountSlot(context.Background(), zap.NewNop(), 4, 77, 5, 3, 0)
	require.Nil(t, release)
	var concurrencyErr *ConcurrencyError
	require.ErrorAs(t, err, &concurrencyErr)
	require.Zero(t, atomic.LoadInt32(&cache.incrementAccountWait), "不等就不该入队")
}

func TestAcquireOpenAIWSAccountSlot_SkipsQueueWithoutLimit(t *testing.T) {
	var attempts int32
	cache := &concurrencyCacheMock{
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) {
			return atomic.AddInt32(&attempts, 1) > 1, nil
		},
	}
	h := newWSSlotHandler(cache)

	// Lua 脚本以 current >= maxWait 判拒，maxWaiting=0 照传会把所有等待一律拒掉。
	release, err := h.acquireOpenAIWSAccountSlot(context.Background(), zap.NewNop(), 5, 77, 5, 0, 5*time.Second)
	require.NoError(t, err)
	require.NotNil(t, release)
	require.Zero(t, atomic.LoadInt32(&cache.incrementAccountWait))
	require.Zero(t, atomic.LoadInt32(&cache.decrementAccountWait))
}

func TestAcquireOpenAIWSAccountSlot_TimeoutLeavesQueueAndClassifiesBusy(t *testing.T) {
	cache := &concurrencyCacheMock{
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return false, nil },
	}
	h := newWSSlotHandler(cache)
	logger, logs := newWSSlotLogger()

	release, err := h.acquireOpenAIWSAccountSlot(context.Background(), logger, 9, 77, 5, 3, 150*time.Millisecond)
	require.Error(t, err)
	require.Nil(t, release)
	require.True(t, openAIWSAccountSlotErrorIsBusy(context.Background(), err))

	require.Equal(t, int32(1), atomic.LoadInt32(&cache.decrementAccountWait), "等满超时也必须离队，否则计数器泄漏")
	require.Len(t, logs.FilterMessage("openai.websocket_account_slot_wait_failed").All(), 1)
}

func TestOpenAIWSAccountSlotErrorIsBusy_SeparatesInternalFailures(t *testing.T) {
	require.False(t, openAIWSAccountSlotErrorIsBusy(context.Background(), errors.New("redis down")),
		"底层故障应当走内部错误，而不是让客户端以为账号忙")

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	require.True(t, openAIWSAccountSlotErrorIsBusy(cancelled, errors.New("redis down")),
		"对端已经走了就不必再区分原因")
}

func TestBoundOpenAIWSWaitByDeadline(t *testing.T) {
	const cap = 30 * time.Second

	require.Equal(t, cap, boundOpenAIWSWaitByDeadline(cap, time.Time{}),
		"没有截止时间就只受 WS 上限约束")

	require.Equal(t, cap, boundOpenAIWSWaitByDeadline(cap, time.Now().Add(time.Hour)),
		"截止时间很远时不该缩短等待")

	bounded := boundOpenAIWSWaitByDeadline(cap, time.Now().Add(2*time.Second))
	require.Greater(t, bounded, time.Duration(0))
	require.LessOrEqual(t, bounded, 2*time.Second, "等待不能越过重试本身的有效期")

	require.LessOrEqual(t, boundOpenAIWSWaitByDeadline(cap, time.Now().Add(-time.Second)), time.Duration(0),
		"截止时间已过应当退化成 try-once，而不是再等满一个窗口")
}

func TestAcquireOpenAIWSUserSlot_ImmediateHitSkipsWaitQueue(t *testing.T) {
	cache := &concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := newWSSlotHandler(cache)
	logger, logs := newWSSlotLogger()

	release, err := h.acquireOpenAIWSUserSlot(context.Background(), logger, 1, 501, 5, 88, 30*time.Second)
	require.NoError(t, err)
	require.NotNil(t, release)
	release()

	require.Zero(t, atomic.LoadInt32(&cache.incrementUserWait), "首次即命中时不该入队")
	require.Zero(t, atomic.LoadInt32(&cache.decrementUserWait))
	require.Zero(t, logs.Len(), "没等过就不该记等待日志")
	require.Equal(t, int32(1), atomic.LoadInt32(&cache.releaseUserCalled))
}

func TestAcquireOpenAIWSUserSlot_WaitsAndLeavesQueue(t *testing.T) {
	var attempts int32
	cache := &concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
			return atomic.AddInt32(&attempts, 1) > 2, nil
		},
	}
	h := newWSSlotHandler(cache)
	logger, logs := newWSSlotLogger()

	release, err := h.acquireOpenAIWSUserSlot(context.Background(), logger, 4, 502, 5, 88, 5*time.Second)
	require.NoError(t, err)
	require.NotNil(t, release)
	release()

	require.Equal(t, int32(1), atomic.LoadInt32(&cache.incrementUserWait), "等待用户槽时必须入队，使 HTTP 和 WS 共享同一用户等待计数")
	require.Equal(t, int32(1), atomic.LoadInt32(&cache.decrementUserWait), "等待结束必须离队")

	entries := logs.FilterMessage("openai.websocket_user_slot_waited").All()
	require.Len(t, entries, 1)
	require.Equal(t, int64(4), entries[0].ContextMap()["turn"])
}

func TestAcquireOpenAIWSUserSlot_QueueFullFailsFast(t *testing.T) {
	cache := &concurrencyCacheMock{
		acquireUserSlotFn:   func(context.Context, int64, int, string) (bool, error) { return false, nil },
		incrementUserWaitFn: func(context.Context, int64, int) (bool, error) { return false, nil },
	}
	h := newWSSlotHandler(cache)
	logger, logs := newWSSlotLogger()

	start := time.Now()
	release, err := h.acquireOpenAIWSUserSlot(context.Background(), logger, 2, 503, 5, 88, 30*time.Second)
	require.ErrorIs(t, err, errOpenAIWSUserWaitQueueFull)
	require.Nil(t, release)
	require.Less(t, time.Since(start), time.Second)

	require.Zero(t, atomic.LoadInt32(&cache.decrementUserWait))
	require.Len(t, logs.FilterMessage("openai.websocket_user_wait_queue_full").All(), 1)
	require.True(t, openAIWSSlotErrorIsBusy(context.Background(), err))
}

func TestAcquireOpenAIWSUserSlot_ZeroTimeoutKeepsTryOnce(t *testing.T) {
	cache := &concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) { return false, nil },
	}
	h := newWSSlotHandler(cache)

	release, err := h.acquireOpenAIWSUserSlot(context.Background(), zap.NewNop(), 3, 504, 5, 88, 0)
	require.Nil(t, release)
	var concurrencyErr *ConcurrencyError
	require.ErrorAs(t, err, &concurrencyErr)
	require.Equal(t, "user", concurrencyErr.SlotType)
	require.Zero(t, atomic.LoadInt32(&cache.incrementUserWait))
}

func TestAcquireOpenAIWSTurnSlots_UserBusyDoesNotHoldAccountSlot(t *testing.T) {
	var userAttempts int32
	var accountAttempts int32
	cache := &concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
			// 前 3 次模拟个人并发满，第 4 次释放出槽位。
			return atomic.AddInt32(&userAttempts, 1) >= 4, nil
		},
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) {
			// 在用户槽还没拿到之前，绝不应该提前抢占公共账号槽。
			require.GreaterOrEqual(t, atomic.LoadInt32(&userAttempts), int32(4), "等待用户槽期间不应占用账号槽")
			atomic.AddInt32(&accountAttempts, 1)
			return true, nil
		},
	}
	h := newWSSlotHandler(cache)

	userRel, accRel, failedSlot, err := h.acquireOpenAIWSTurnSlots(
		context.Background(), zap.NewNop(), 2,
		601, 5, 88,
		77, 5, 3,
		5*time.Second, 5*time.Second,
	)
	require.NoError(t, err)
	require.Empty(t, failedSlot)
	require.NotNil(t, userRel)
	require.NotNil(t, accRel)
	require.Equal(t, int32(1), atomic.LoadInt32(&accountAttempts))
	require.Equal(t, int32(1), atomic.LoadInt32(&cache.incrementUserWait))
	require.Equal(t, int32(1), atomic.LoadInt32(&cache.decrementUserWait))
	require.Zero(t, atomic.LoadInt32(&cache.incrementAccountWait))

	userRel()
	accRel()
	require.Equal(t, int32(1), atomic.LoadInt32(&cache.releaseUserCalled))
	require.Equal(t, int32(1), atomic.LoadInt32(&cache.releaseAccountCalled))
}

func TestAcquireOpenAIWSTurnSlots_AccountBusyReleasesUserSlotWhileWaiting(t *testing.T) {
	var userHeld int32
	var accountAttempts int32
	var cache *concurrencyCacheMock
	cache = &concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
			atomic.AddInt32(&userHeld, 1)
			return true, nil
		},
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) {
			n := atomic.AddInt32(&accountAttempts, 1)
			if n == 1 {
				// 第一次来自快路径：此时持有 user 槽，返回 false 触发释放 user 槽再等 account 槽。
				return false, nil
			}
			// 后续进入账号槽等待阶段时，user 槽必须已经释放，不能在等账号槽时自堵。
			require.Equal(t, int32(0), atomic.LoadInt32(&userHeld)-atomic.LoadInt32(&cache.releaseUserCalled),
				"等待账号槽期间不得继续持有用户槽")
			return n >= 3, nil
		},
	}
	h := newWSSlotHandler(cache)

	userRel, accRel, failedSlot, err := h.acquireOpenAIWSTurnSlots(
		context.Background(), zap.NewNop(), 3,
		602, 5, 88,
		77, 5, 3,
		5*time.Second, 5*time.Second,
	)
	require.NoError(t, err)
	require.Empty(t, failedSlot)
	require.NotNil(t, userRel)
	require.NotNil(t, accRel)
	require.Equal(t, int32(1), atomic.LoadInt32(&cache.incrementAccountWait))
	require.Equal(t, int32(1), atomic.LoadInt32(&cache.decrementAccountWait))

	userRel()
	accRel()
	require.Equal(t, atomic.LoadInt32(&userHeld), atomic.LoadInt32(&cache.releaseUserCalled))
	require.Equal(t, int32(1), atomic.LoadInt32(&cache.releaseAccountCalled))
}

func TestAcquireOpenAIWSTurnSlots_BothContendedConvergesWithoutLeak(t *testing.T) {
	var userCalls int32
	var accountCalls int32
	cache := &concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
			n := atomic.AddInt32(&userCalls, 1)
			// 第 1 次（快路径）miss -> 进 waitUser；第 2 次拿到 user -> 撞上 account miss 后释放 user；
			// 等 account 拿到后第 3 次（tryUser）再次 miss -> 释放 account 回 waitUser；第 4 次起稳定成功。
			return n == 2 || n >= 4, nil
		},
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) {
			n := atomic.AddInt32(&accountCalls, 1)
			// 第 1 次（拿到 user 后 tryAccount）miss -> 转 waitAccount；第 2 次起稳定成功。
			return n >= 2, nil
		},
	}
	h := newWSSlotHandler(cache)

	userRel, accRel, failedSlot, err := h.acquireOpenAIWSTurnSlots(
		context.Background(), zap.NewNop(), 5,
		603, 5, 88,
		77, 5, 3,
		5*time.Second, 5*time.Second,
	)
	require.NoError(t, err)
	require.Empty(t, failedSlot)
	require.NotNil(t, userRel)
	require.NotNil(t, accRel)

	userRel()
	accRel()
	// 每次成功获取的临时槽都必须成对释放：user 成功过 2 次（第 2、4 次），account 成功过 2 次（第 2、3 次）。
	require.Equal(t, int32(2), atomic.LoadInt32(&cache.releaseUserCalled))
	require.Equal(t, int32(2), atomic.LoadInt32(&cache.releaseAccountCalled))
	require.Equal(t, atomic.LoadInt32(&cache.incrementUserWait), atomic.LoadInt32(&cache.decrementUserWait))
	require.Equal(t, atomic.LoadInt32(&cache.incrementAccountWait), atomic.LoadInt32(&cache.decrementAccountWait))
}

func TestAcquireOpenAIWSTurnSlots_TimeoutReturnsFailedSlotWithoutLeak(t *testing.T) {
	cache := &concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
			return false, nil
		},
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) {
			t.Fatal("user slot timed out, account slot should not be touched")
			return false, nil
		},
	}
	h := newWSSlotHandler(cache)

	userRel, accRel, failedSlot, err := h.acquireOpenAIWSTurnSlots(
		context.Background(), zap.NewNop(), 6,
		604, 5, 88,
		77, 5, 3,
		150*time.Millisecond, 5*time.Second,
	)
	require.Error(t, err)
	require.Nil(t, userRel)
	require.Nil(t, accRel)
	require.Equal(t, openAIWSTurnSlotKindUser, failedSlot)
	require.True(t, openAIWSSlotErrorIsBusy(context.Background(), err))
	require.Equal(t, int32(1), atomic.LoadInt32(&cache.decrementUserWait))
}
