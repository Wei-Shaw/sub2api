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
