//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeGroupStrategy(t *testing.T) {
	require.Equal(t, GroupStrategyLowestRate, NormalizeGroupStrategy(""))
	require.Equal(t, GroupStrategyLowestRate, NormalizeGroupStrategy("lowest_rate"))
	require.Equal(t, GroupStrategyLowestRate, NormalizeGroupStrategy("LOWEST"))
	require.Equal(t, GroupStrategyHighestRate, NormalizeGroupStrategy("highest_rate"))
	require.Equal(t, GroupStrategyHighestRate, NormalizeGroupStrategy(" High "))
	// 认不出来就走默认：策略是路由输入，不能因为一个拼写错误把请求卡住
	require.Equal(t, GroupStrategyLowestRate, NormalizeGroupStrategy("cheapest!!!"))
}

// 主人原文：某个模型有多个分组、多个倍率时，默认"优先调用低倍率的分组"。
func TestOrderSystemDefaultRoutingCandidates_LowestRateFirstByDefault(t *testing.T) {
	candidates := []SystemDefaultRoutingCandidate{
		{GroupID: 30, GroupName: "C", RateMultiplier: 0.5, SupportsModel: true},
		{GroupID: 10, GroupName: "A", RateMultiplier: 1.0, SupportsModel: true},
		{GroupID: 20, GroupName: "B", RateMultiplier: 0.15, SupportsModel: true},
	}

	ordered := OrderSystemDefaultRoutingCandidates(candidates, "")
	require.Equal(t, []int64{20, 30, 10}, []int64{ordered[0].GroupID, ordered[1].GroupID, ordered[2].GroupID})

	high := OrderSystemDefaultRoutingCandidates(candidates, GroupStrategyHighestRate)
	require.Equal(t, []int64{10, 30, 20}, []int64{high[0].GroupID, high[1].GroupID, high[2].GroupID})
}

// 倍率打平时必须按分组 ID 升序定序：否则同一请求会在两个分组间来回跳，
// 客户看到"同样的调用忽快忽慢、扣费忽多忽少"。
func TestOrderSystemDefaultRoutingCandidates_TieBreaksByGroupID(t *testing.T) {
	candidates := []SystemDefaultRoutingCandidate{
		{GroupID: 9, RateMultiplier: 0.15, SupportsModel: true},
		{GroupID: 4, RateMultiplier: 0.15, SupportsModel: true},
		{GroupID: 7, RateMultiplier: 0.15, SupportsModel: true},
	}
	ordered := OrderSystemDefaultRoutingCandidates(candidates, GroupStrategyLowestRate)
	require.Equal(t, []int64{4, 7, 9}, []int64{ordered[0].GroupID, ordered[1].GroupID, ordered[2].GroupID})

	// 高倍率优先时，打平同样按 ID 升序（保持确定性，不是简单反转）
	high := OrderSystemDefaultRoutingCandidates(candidates, GroupStrategyHighestRate)
	require.Equal(t, []int64{4, 7, 9}, []int64{high[0].GroupID, high[1].GroupID, high[2].GroupID})
}

// 不支持该模型的成员不能进候选队列 —— 否则智能切换第一步就会撞墙。
func TestOrderSystemDefaultRoutingCandidates_DropsUnsupportedMembers(t *testing.T) {
	candidates := []SystemDefaultRoutingCandidate{
		{GroupID: 1, RateMultiplier: 0.1, SupportsModel: false},
		{GroupID: 2, RateMultiplier: 0.9, SupportsModel: true},
	}
	ordered := OrderSystemDefaultRoutingCandidates(candidates, GroupStrategyLowestRate)
	require.Len(t, ordered, 1)
	require.Equal(t, int64(2), ordered[0].GroupID)

	require.Nil(t, OrderSystemDefaultRoutingCandidates(nil, ""))
	require.Empty(t, OrderSystemDefaultRoutingCandidates(candidates[:1], ""))
}

// 候选里的倍率必须是"该模型的实际倍率"：命中逐模型倍率就取它，否则取分组统一倍率。
func TestSystemDefaultRoutingCandidates_UsesPerModelRate(t *testing.T) {
	members := []Group{
		{
			ID:                   12,
			Name:                 "Claude-1.5折",
			Status:               StatusActive,
			SubscriptionType:     SubscriptionTypeStandard,
			RateMultiplier:       1.5,
			ModelRateMultipliers: map[string]float64{"claude-fable-5-2": 0.15},
			ModelAllowlist:       GroupModelAllowlist{Enabled: true, Models: []string{"claude-fable-5-2", "claude-opus-5"}},
		},
		{
			ID:               13,
			Name:             "只卖 opus 的分组",
			Status:           StatusActive,
			SubscriptionType: SubscriptionTypeStandard,
			RateMultiplier:   1.0,
			ModelAllowlist:   GroupModelAllowlist{Enabled: true, Models: []string{"claude-opus-*"}},
		},
	}

	candidates := SystemDefaultRoutingCandidates(members, "claude-fable-5-2")
	require.Len(t, candidates, 2)

	require.Equal(t, 0.15, candidates[0].RateMultiplier)
	require.True(t, candidates[0].ModelRateOverride)
	require.True(t, candidates[0].SupportsModel)

	// 第二个分组只白名单 opus，不支持 fable → 不进队列
	require.False(t, candidates[1].SupportsModel)
	require.Equal(t, 1.0, candidates[1].RateMultiplier)
	require.False(t, candidates[1].ModelRateOverride)

	ordered := OrderSystemDefaultRoutingCandidates(candidates, GroupStrategyLowestRate)
	require.Len(t, ordered, 1)
	require.Equal(t, int64(12), ordered[0].GroupID)
	require.Equal(t, "Claude-1.5折", ordered[0].GroupName)
	require.Equal(t, PlatformAnthropic, "anthropic") // 平台字段要跟着分组走，便于后台看清落到哪条线

	require.Nil(t, SystemDefaultRoutingCandidates(nil, "claude-fable-5-2"))
}
