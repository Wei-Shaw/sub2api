//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// 2026-11-16：图片走的调度器（OpenAIGatewayService）**没有分组仓库**，
// 成员列表由认证中间件放进 ctx（options.Members）。这条用例锁住：
// 没有 groupRepo 时也必须能解析出成员分组，否则「全部分组」出图必然失败。
func TestResolveSystemDefaultRoute_UsesPreloadedMembersWithoutRepo(t *testing.T) {
	umbrella := Group{ID: 44, Name: SystemDefaultGroupName, IsSystemDefault: true, RateMultiplier: 1, Status: StatusActive}
	member := Group{
		ID: 19, Name: "Claude-官方0.2折", Platform: PlatformAnthropic, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 0.02,
		ModelRateMultipliers: map[string]float64{"claude-fable-5-2": 0.15},
	}
	options := SystemDefaultRoutingOptions{
		SmartSwitch: true,
		Strategy:    GroupStrategyLowestRate,
		Members:     []Group{member},
	}
	ctx := context.Background()

	t.Run("GatewayService：没有 groupRepo 也能解析（用预加载成员）", func(t *testing.T) {
		svc := &GatewayService{} // 故意不装 groupRepo
		route, err := svc.ResolveSystemDefaultRoute(ctx, &umbrella, options, "claude-fable-5-2")
		require.NoError(t, err)
		require.NotNil(t, route)
		require.Len(t, route.Members, 1)
		require.Equal(t, int64(19), route.Members[0].ID)
	})

	t.Run("OpenAIGatewayService：图片链路同样能解析", func(t *testing.T) {
		svc := &OpenAIGatewayService{}
		route, err := svc.ResolveSystemDefaultRoute(ctx, &umbrella, options, "claude-fable-5-2")
		require.NoError(t, err)
		require.NotNil(t, route)
		require.Len(t, route.Members, 1)
		require.Equal(t, int64(19), route.Members[0].ID)
	})

	t.Run("预加载为空时给出明确错误（不是空指针）", func(t *testing.T) {
		svc := &OpenAIGatewayService{}
		_, err := svc.ResolveSystemDefaultRoute(ctx, &umbrella, SystemDefaultRoutingOptions{SmartSwitch: true}, "claude-fable-5-2")
		require.ErrorIs(t, err, ErrSystemDefaultNoMember)
	})
}
