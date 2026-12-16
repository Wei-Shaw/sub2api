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

// 「一条渠道里最多同时探几个模型」的设置链路（2026-12-11 主人要求）。
func TestChannelMonitorTuning_ModelConcurrency(t *testing.T) {
	d := DefaultChannelMonitorTuning()
	require.Equal(t, ChannelMonitorModelConcurrencyDefault, d.ModelConcurrency)

	// 写 1 就读 1；写 0 回落默认；写 999 夹到上限。
	cases := []struct{ in, want int }{
		{0, d.ModelConcurrency},
		{1, 1},
		{3, 3},
		{999, ChannelMonitorModelConcurrencyMax},
	}
	for _, c := range cases {
		got := NormalizeChannelMonitorTuning(ChannelMonitorTuning{
			WorkerConcurrency:            d.WorkerConcurrency,
			ModelConcurrency:             c.in,
			ResponseHeaderTimeoutSeconds: d.ResponseHeaderTimeoutSeconds,
			IdleConnTimeoutSeconds:       d.IdleConnTimeoutSeconds,
			MaxIdleConnsPerHost:          d.MaxIdleConnsPerHost,
			RequestTimeoutSeconds:        d.RequestTimeoutSeconds,
		})
		require.Equal(t, c.want, got.ModelConcurrency, "输入 %d 应得到 %d", c.in, c.want)
	}
}

// 运行期结构要带上这个值（runner 每轮读的就是它）。
func TestApplyTuningToRuntime_CarriesModelConcurrency(t *testing.T) {
	rt := &ChannelMonitorRuntime{}
	applyTuningToRuntime(rt, ChannelMonitorTuning{WorkerConcurrency: 5, ModelConcurrency: 2})
	require.Equal(t, 2, rt.ModelConcurrency)
}
