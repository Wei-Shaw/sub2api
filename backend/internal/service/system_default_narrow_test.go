//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 按模型收窄候选分组：claude 的请求不该去撞最便宜的 Grok/Codex 组。
func TestNarrowSystemDefaultMembersByPlatform(t *testing.T) {
	claudeGroup := Group{ID: 19, Name: "Claude-官方0.2折", Platform: PlatformAnthropic, Status: StatusActive}
	codexGroup := Group{ID: 10, Name: "codex-官方0.1折", Platform: PlatformOpenAI, Status: StatusActive}
	grokGroup := Group{ID: 34, Name: "Grok-xAI-官方0.1折", Platform: PlatformGrok, Status: StatusActive}
	openaiButExplicitClaude := Group{
		ID: 77, Name: "openai 组但白名单点名了 claude", Platform: PlatformOpenAI, Status: StatusActive,
		ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"claude-fable-5-2"}},
	}

	t.Run("claude 只留 anthropic（+ 显式点名它的组）", func(t *testing.T) {
		got := NarrowSystemDefaultMembersByPlatform(
			[]Group{codexGroup, claudeGroup, grokGroup, openaiButExplicitClaude},
			"claude-fable-5-2",
		)
		require.Equal(t, []int64{19, 77}, []int64{got[0].ID, got[1].ID})
	})

	t.Run("gpt 只留 openai 系", func(t *testing.T) {
		got := NarrowSystemDefaultMembersByPlatform([]Group{claudeGroup, codexGroup, grokGroup}, "gpt-6.1-sol")
		require.Len(t, got, 1)
		require.Equal(t, int64(10), got[0].ID)
	})

	t.Run("认不出来的模型名不做收窄", func(t *testing.T) {
		all := []Group{claudeGroup, codexGroup, grokGroup}
		require.Len(t, NarrowSystemDefaultMembersByPlatform(all, "some-vendor-mystery-model"), 3)
		require.Len(t, NarrowSystemDefaultMembersByPlatform(all, ""), 3)
	})

	t.Run("收窄后一个不剩时也原样返回（交给正常流程报错）", func(t *testing.T) {
		all := []Group{codexGroup, grokGroup}
		require.Len(t, NarrowSystemDefaultMembersByPlatform(all, "claude-fable-5-2"), 2)
	})
}
