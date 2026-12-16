//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 广场健康度白名单的裁剪（2026-12-10 主人：「每个模型加一个开关，打开之后才会在
// 模型广场对应的卡片里显示健康度」）。
//
// 这个函数只做一件事：把前端提交的模型名修剪成「这条渠道真的在测的那些」。
// 三条规矩都要钉住 —— 少一条就会出现「已删除的模型还在对外展示健康度」或者
// 「改个开关把整次渠道保存弄失败」。
func TestNormalizePlazaHealthModels(t *testing.T) {
	monitor := &ChannelMonitor{
		PrimaryModel: "gpt-6.2-sol",
		ExtraModels:  []string{"gpt-5.5", " gpt-5.6-terra "},
		ModelProbes:  []ModelProbe{{Model: "gpt-6-luna"}},
	}

	t.Run("只留渠道里真的有的模型，顺序照提交的", func(t *testing.T) {
		got := normalizePlazaHealthModels(
			[]string{"gpt-5.6-terra", "not-in-channel", "gpt-6.2-sol", "gpt-6-luna"},
			monitor,
		)
		require.Equal(t, []string{"gpt-5.6-terra", "gpt-6.2-sol", "gpt-6-luna"}, got)
	})

	t.Run("去空格、去重、丢空串", func(t *testing.T) {
		got := normalizePlazaHealthModels(
			[]string{"  gpt-5.5  ", "gpt-5.5", "", "   "},
			monitor,
		)
		require.Equal(t, []string{"gpt-5.5"}, got)
	})

	t.Run("一个都不合法 → 空数组（不是 nil）", func(t *testing.T) {
		got := normalizePlazaHealthModels([]string{"nope"}, monitor)
		require.NotNil(t, got, "nil 会被 repo 当成「不更新」，语义就变了")
		require.Empty(t, got)
	})

	t.Run("空输入 / 空监控都不炸", func(t *testing.T) {
		require.Empty(t, normalizePlazaHealthModels(nil, monitor))
		require.Empty(t, normalizePlazaHealthModels([]string{"gpt-6.2-sol"}, nil))
	})
}

// 打开总开关时自动启用的模型清单（2026-12-11 主人要求）：
// 「只有跟随渠道的模型才会被一同打开；设置为专属的模型不打开、也不探」。
func TestAutoEnableFollowChannelModels(t *testing.T) {
	monitor := &ChannelMonitor{
		PrimaryModel: "gpt-6.2-sol",
		ExtraModels:  []string{"gpt-5.4", "gpt-5.5", "gpt-6.1-sol"},
		// gpt-5.5 配了专属探针（以前建过）→ 不该被自动打开
		ModelProbes: []ModelProbe{{Model: "gpt-5.5", Endpoint: "https://api.a6api.vip"}},
	}

	got := autoEnableFollowChannelModels(monitor)

	require.Equal(t, []string{"gpt-6.2-sol", "gpt-5.4", "gpt-6.1-sol"}, got,
		"主模型 + 跟随渠道的扩展模型；专属探针的 gpt-5.5 不自动开")
	require.NotContains(t, got, "gpt-5.5")

	t.Run("已经手动打开过的模型要保留", func(t *testing.T) {
		m := *monitor
		m.PlazaHealthModels = []string{"gpt-6-luna"} // 渠道模型清单里没有，但管理员开过
		got := autoEnableFollowChannelModels(&m)
		require.Contains(t, got, "gpt-6-luna", "手动开过的不能因为一次总开关被清掉")
	})

	t.Run("空监控不炸", func(t *testing.T) {
		require.Empty(t, autoEnableFollowChannelModels(nil))
	})
}
