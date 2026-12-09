//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 2026-11-16 实测教训：gemini 的请求先挑中 #10 codex 组，被"渠道模型限制"拒掉；
// 主人的 key 又关着智能切换 → 直接报"没有可用账号"。所以候选必须先按这条筛。
func TestFilterSystemDefaultMembersByChannelRestriction(t *testing.T) {
	codex := Group{ID: 10, Name: "codex-官方0.1折", Platform: PlatformOpenAI}
	gemini := Group{ID: 33, Name: "Gemini-谷歌-官方1折", Platform: PlatformOpenAI}
	claude := Group{ID: 19, Name: "Claude-官方0.2折", Platform: PlatformAnthropic}

	t.Run("被渠道限制掉的成员不再进候选", func(t *testing.T) {
		got := filterSystemDefaultMembersByChannelRestriction(
			[]Group{codex, gemini, claude},
			func(id int64) bool { return id == codex.ID },
		)
		require.Equal(t, []int64{33, 19}, []int64{got[0].ID, got[1].ID})
	})

	t.Run("一个都不剩时原样返回（让调度给出真实报错）", func(t *testing.T) {
		got := filterSystemDefaultMembersByChannelRestriction(
			[]Group{codex, gemini},
			func(int64) bool { return true },
		)
		require.Len(t, got, 2)
	})

	t.Run("只有一个成员或没有判定函数时不动它", func(t *testing.T) {
		require.Len(t, filterSystemDefaultMembersByChannelRestriction([]Group{codex}, func(int64) bool { return true }), 1)
		require.Len(t, filterSystemDefaultMembersByChannelRestriction([]Group{codex, gemini}, nil), 2)
	})
}
