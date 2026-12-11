//go:build unit

package service

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// 「探测并发数」这个设置到底有没有生效（2026-12-11 主人要求实测）。
//
// 它管的是**同一时刻允许几条监控在跑**（全局闸门），不是「一条监控里同时打几个模型」。
// 这里把两层都钉住：
//  1. 设置值要真的被读成 runtime.WorkerConcurrency（否则改了等于没改）；
//  2. 闸门本身要按 limit 拒绝/放行（否则设置读对了也不起作用）。
func TestChannelMonitorWorkerSlot_EnforcesLimit(t *testing.T) {
	runner := &ChannelMonitorRunner{}

	// limit = 1：第一个占住，第二个必须被拒。
	require.True(t, runner.tryAcquireWorkerSlot(1), "limit=1 时第一个应该拿到槽")
	require.False(t, runner.tryAcquireWorkerSlot(1), "limit=1 时第二个必须被拒（这就是「串行」）")
	runner.releaseWorkerSlot()
	require.True(t, runner.tryAcquireWorkerSlot(1), "释放后应该能再拿到")

	// limit = 2：两个都放行，第三个拒。
	runner2 := &ChannelMonitorRunner{}
	require.True(t, runner2.tryAcquireWorkerSlot(2))
	require.True(t, runner2.tryAcquireWorkerSlot(2))
	require.False(t, runner2.tryAcquireWorkerSlot(2), "limit=2 时第三个必须被拒")

	// limit < 1（脏配置）：回落默认值，不能把整条链路锁死。
	runner3 := &ChannelMonitorRunner{}
	require.True(t, runner3.tryAcquireWorkerSlot(0), "limit<1 要回落默认值，不能永远拒绝")
}

// 设置值 → tuning 的解析：写 1 就必须读到 1（管理员改完 60 秒内生效靠的就是这条链路）。
func TestChannelMonitorTuning_WorkerConcurrencyFromSetting(t *testing.T) {
	d := DefaultChannelMonitorTuning()
	for _, want := range []int{1, 2, 5, 10} {
		got := NormalizeChannelMonitorTuning(ChannelMonitorTuning{
			WorkerConcurrency:            parsePositiveInt(strconv.Itoa(want), d.WorkerConcurrency),
			ResponseHeaderTimeoutSeconds: d.ResponseHeaderTimeoutSeconds,
			IdleConnTimeoutSeconds:       d.IdleConnTimeoutSeconds,
			MaxIdleConnsPerHost:          d.MaxIdleConnsPerHost,
			RequestTimeoutSeconds:        d.RequestTimeoutSeconds,
		})
		require.Equal(t, want, got.WorkerConcurrency, "设置写 %d 就必须读到 %d", want, want)
	}
}
