//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

// 智能切换（主人 2026-11-14）：打开时"这个分组不行就换下一个"，关闭时只用第一个。
// 这里用假的 attempt 走循环，断言尝试顺序、以及每个成员被带上的三样东西
// （成员分组进 ctx、计费归属改成成员、全部分组那层倍率随行）。
func TestAttemptSystemDefaultMembers_SmartSwitch(t *testing.T) {
	umbrella := Group{ID: 44, Name: SystemDefaultGroupName, IsSystemDefault: true, RateMultiplier: 0.9, Status: StatusActive}
	cheap := Group{
		ID: 12, Name: "便宜线", Platform: PlatformAnthropic, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 1.5,
		ModelRateMultipliers: map[string]float64{"claude-fable-5-2": 0.15},
		ModelAllowlist:       GroupModelAllowlist{Enabled: true, Models: []string{"claude-fable-5-2"}},
	}
	expensive := Group{
		ID: 13, Name: "贵线", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 0.9,
		ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"claude-fable-5-2"}},
	}
	svc := &GatewayService{groupRepo: &mockGroupRepoForGateway{activeGroups: []Group{umbrella, cheap, expensive}}}

	ctxWith := func(smartSwitch bool, strategy string) context.Context {
		ctx := context.Background()
		return context.WithValue(ctx, ctxkey.SystemDefaultRouting, SystemDefaultRoutingOptions{SmartSwitch: smartSwitch, Strategy: strategy})
	}

	t.Run("打开智能切换：第一个失败就换下一个", func(t *testing.T) {
		var tried []int64
		var seenUmbrellaFactor []float64
		var seenCtxGroup []int64
		var seenBillingGroup []int64

		account, err := attemptSystemDefaultMembers(svc, ctxWith(true, GroupStrategyLowestRate), &umbrella, "claude-fable-5-2",
			func(memberCtx context.Context, member *Group) (string, error) {
				tried = append(tried, member.ID)
				seenCtxGroup = append(seenCtxGroup, ctxGroupIDFromContext(memberCtx))
				seenBillingGroup = append(seenBillingGroup, billingGroupIDFromContext(memberCtx))
				seenUmbrellaFactor = append(seenUmbrellaFactor, systemDefaultUmbrellaMultiplierFromContext(memberCtx))
				if member.ID == cheap.ID {
					return "", errors.New("第一个成员没有可用账号")
				}
				return "ok-" + member.Name, nil
			})

		require.NoError(t, err)
		require.Equal(t, "ok-贵线", account)
		require.Equal(t, []int64{12, 13}, tried, "应该先试低倍率的便宜线，失败后换贵线")
		require.Equal(t, []int64{12, 13}, seenCtxGroup, "每个成员都要写进 ctx（计费读它）")
		require.Equal(t, []int64{12, 13}, seenBillingGroup, "计费归属要改成成员分组（否则利润门门槛算错）")
		require.Equal(t, []float64{0.9, 0.9}, seenUmbrellaFactor, "全部分组那层倍率要随行（再乘一层）")
	})

	t.Run("关闭智能切换：只用第一个，失败就返回", func(t *testing.T) {
		var tried []int64
		_, err := attemptSystemDefaultMembers(svc, ctxWith(false, GroupStrategyHighestRate), &umbrella, "claude-fable-5-2",
			func(_ context.Context, member *Group) (string, error) {
				tried = append(tried, member.ID)
				return "", errors.New("不可用")
			})
		require.Error(t, err)
		require.Equal(t, []int64{12}, tried, "关掉智能切换不该再试第二个；且策略回落默认（低倍率优先 → 便宜线在前）")
	})

	t.Run("没有成员支持该模型时返回明确错误", func(t *testing.T) {
		_, err := attemptSystemDefaultMembers(svc, ctxWith(true, GroupStrategyLowestRate), &umbrella, "gpt-nobody",
			func(_ context.Context, _ *Group) (string, error) { return "", nil })
		require.ErrorIs(t, err, ErrSystemDefaultNoMember)
	})
}

func ctxGroupIDFromContext(ctx context.Context) int64 {
	if group, ok := ctx.Value(ctxkey.Group).(*Group); ok && group != nil {
		return group.ID
	}
	return 0
}

func billingGroupIDFromContext(ctx context.Context) int64 {
	if group := gatewayTokenRequestBillingGroupFromContext(ctx); group != nil {
		return group.ID
	}
	return 0
}
