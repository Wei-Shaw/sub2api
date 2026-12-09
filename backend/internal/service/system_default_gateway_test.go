//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// 「全部分组」的路由解析（主人 2026-11-14 口径）：
//   候选 = 余额计费 + 公开 + 启用；倍率取"该模型在该分组的实际倍率"；
//   默认低倍率优先；智能切换关掉时只试第一个；非全部分组一律返回 nil。
func TestResolveSystemDefaultRoute(t *testing.T) {
	umbrella := Group{ID: 44, Name: SystemDefaultGroupName, IsSystemDefault: true, RateMultiplier: 1, Status: StatusActive}
	cheap := Group{
		ID: 12, Name: "便宜线", Platform: PlatformAnthropic, Status: StatusActive,
		SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 1.5,
		ModelRateMultipliers: map[string]float64{"claude-fable-5-2": 0.15},
		ModelAllowlist:       GroupModelAllowlist{Enabled: true, Models: []string{"claude-fable-5-2"}},
	}
	expensive := Group{
		ID: 13, Name: "贵线", Platform: PlatformOpenAI, Status: StatusActive,
		SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 0.9,
		ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"claude-fable-5-2"}},
	}
	subscription := Group{ID: 40, Name: "月卡组", Status: StatusActive, SubscriptionType: SubscriptionTypeSubscription}
	exclusive := Group{ID: 43, Name: "专属组", Status: StatusActive, SubscriptionType: SubscriptionTypeStandard, IsExclusive: true}
	inactive := Group{ID: 9, Name: "停用组", Status: "inactive", SubscriptionType: SubscriptionTypeStandard}
	opusOnly := Group{ID: 15, Name: "只卖opus", Status: StatusActive, SubscriptionType: SubscriptionTypeStandard, ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"claude-opus-*"}}}

	svc := func() *GatewayService {
		return &GatewayService{groupRepo: &mockGroupRepoForGateway{activeGroups: []Group{
			umbrella, cheap, expensive, subscription, exclusive, inactive, opusOnly,
		}}}
	}
	ctx := context.Background()

	t.Run("非全部分组返回 nil，不动原逻辑", func(t *testing.T) {
		route, err := svc().ResolveSystemDefaultRoute(ctx, &Group{ID: 5}, SystemDefaultRoutingOptions{SmartSwitch: true, Strategy: GroupStrategyLowestRate}, "claude-fable-5-2")
		require.NoError(t, err)
		require.Nil(t, route)
	})

	t.Run("默认低倍率优先：0.15 的便宜线排第一", func(t *testing.T) {
		route, err := svc().ResolveSystemDefaultRoute(ctx, &umbrella, SystemDefaultRoutingOptions{SmartSwitch: true, Strategy: GroupStrategyLowestRate}, "claude-fable-5-2")
		require.NoError(t, err)
		require.NotNil(t, route)
		require.Equal(t, GroupStrategyLowestRate, route.Strategy)
		require.True(t, route.SmartSwitch)
		require.Equal(t, []int64{12, 13}, []int64{route.Members[0].ID, route.Members[1].ID})
	})

	t.Run("高倍率优先时顺序反过来", func(t *testing.T) {
		key := SystemDefaultRoutingOptions{SmartSwitch: true, Strategy: GroupStrategyHighestRate}
		route, err := svc().ResolveSystemDefaultRoute(ctx, &umbrella, key, "claude-fable-5-2")
		require.NoError(t, err)
		require.Equal(t, GroupStrategyHighestRate, route.Strategy)
		require.Equal(t, []int64{13, 12}, []int64{route.Members[0].ID, route.Members[1].ID})
	})

	t.Run("关掉智能切换只留一个候选，且策略回落默认", func(t *testing.T) {
		// 库里还留着高倍率优先，但开关是关的 → 必须按默认（低倍率优先）并且不换下一个
		key := SystemDefaultRoutingOptions{SmartSwitch: false, Strategy: GroupStrategyHighestRate}
		route, err := svc().ResolveSystemDefaultRoute(ctx, &umbrella, key, "claude-fable-5-2")
		require.NoError(t, err)
		require.Len(t, route.Members, 1)
		require.Equal(t, int64(12), route.Members[0].ID)
		require.False(t, route.SmartSwitch)
		require.Equal(t, GroupStrategyLowestRate, route.Strategy)
	})

	t.Run("订阅计费与专属分组不进候选", func(t *testing.T) {
		route, err := svc().ResolveSystemDefaultRoute(ctx, &umbrella, SystemDefaultRoutingOptions{SmartSwitch: true, Strategy: GroupStrategyLowestRate}, "claude-fable-5-2")
		require.NoError(t, err)
		for _, member := range route.Members {
			require.NotEqual(t, int64(40), member.ID, "月卡（订阅计费）不能进")
			require.NotEqual(t, int64(43), member.ID, "专属分组不能进")
			require.NotEqual(t, int64(9), member.ID, "停用分组不能进")
		}
	})

	t.Run("没有成员支持该模型时给出明确错误", func(t *testing.T) {
		_, err := svc().ResolveSystemDefaultRoute(ctx, &umbrella, SystemDefaultRoutingOptions{SmartSwitch: true, Strategy: GroupStrategyLowestRate}, "gpt-nobody-serves-this")
		require.ErrorIs(t, err, ErrSystemDefaultNoMember)
	})

	t.Run("全部分组自己那层倍率：默认 1 不影响价格", func(t *testing.T) {
		require.InDelta(t, 1.0, SystemDefaultUmbrellaMultiplier(&umbrella), 1e-12)
		// 配置事故（0 或负数）也按 1 处理，避免"免费送"或倒扣
		require.InDelta(t, 1.0, SystemDefaultUmbrellaMultiplier(&Group{IsSystemDefault: true, RateMultiplier: 0}), 1e-12)
		require.InDelta(t, 0.9, SystemDefaultUmbrellaMultiplier(&Group{IsSystemDefault: true, RateMultiplier: 0.9}), 1e-12)
		require.InDelta(t, 1.0, SystemDefaultUmbrellaMultiplier(&Group{RateMultiplier: 0.5}), 1e-12)
	})
}
