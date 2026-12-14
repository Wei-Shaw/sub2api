//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 主人 2026-11-13 22:41 的原话：「打开智能切换之后可以显示分组策略……
// 关闭智能切换之后就不会显示分组策略，自然也就没有这个选倍率的」。
//
// 这条口径在代码里的落点就是 EffectiveGroupStrategy：**关掉智能切换后，
// 库里即使还留着上次选的高倍率优先，也必须按默认（低倍率优先）执行** ——
// 否则会出现"用户明明关掉了切换，却还在按高倍率挑分组"这种界面与行为不一致。
func TestAPIKeyEffectiveGroupStrategy(t *testing.T) {
	cases := []struct {
		name string
		key  *APIKey
		want string
	}{
		{"智能切换开 + 高倍率优先", &APIKey{SmartSwitch: true, GroupStrategy: GroupStrategyHighestRate}, GroupStrategyHighestRate},
		{"智能切换开 + 低倍率优先", &APIKey{SmartSwitch: true, GroupStrategy: GroupStrategyLowestRate}, GroupStrategyLowestRate},
		{"智能切换开 + 库里是空值", &APIKey{SmartSwitch: true, GroupStrategy: ""}, GroupStrategyLowestRate},
		{"智能切换开 + 库里是垃圾值", &APIKey{SmartSwitch: true, GroupStrategy: "cheapest!!!"}, GroupStrategyLowestRate},
		// 关键一条：开关关掉 → 一律默认
		{"智能切换关 + 库里留着高倍率优先", &APIKey{SmartSwitch: false, GroupStrategy: GroupStrategyHighestRate}, GroupStrategyLowestRate},
		{"nil 密钥也不能炸", nil, GroupStrategyLowestRate},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.key.EffectiveGroupStrategy())
		})
	}
}
