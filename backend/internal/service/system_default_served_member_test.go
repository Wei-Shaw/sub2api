//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

// 全部分组的「实际服务分组」必须一路带到计费（2026-12-10 真实账务事故的回归测试）。
//
// 事故形态（主人报的原话）：「用户在用全部分组时实际的分组是 0.5 折，但是算成本却是以
// 0.1 折的算的」。
//
// 根因：调度是「按策略排队 → 逐个试 → 谁成功用谁」，而计费在 handler 里、只拿得到原始
// 请求 ctx，看不到调度循环里的成员分组，只能「按同一个模型再解析一次」= 取候选列表
// **第一个**（最便宜那条）。只要发生过一次「换下一个分组」，账就按错的倍率算了。
//
// 修复后：调度成功时把实际成员写进请求 ctx 里的盒子（ServedMemberHolder），
// 计费优先读它。下面第一条用例钉的就是这个；第二条钉「没有盒子时行为不变」。
func TestSystemDefaultBilling_UsesServedMemberAfterFailover(t *testing.T) {
	const model = "gpt-6.2-sol"

	umbrella := Group{
		ID: 44, Name: SystemDefaultGroupName, IsSystemDefault: true,
		RateMultiplier: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
	}
	cheap := Group{
		ID: 12, Name: "codex-官方0.1折", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard,
		RateMultiplier:   0.1,
		ModelAllowlist:   GroupModelAllowlist{Enabled: true, Models: []string{model}},
	}
	pricey := Group{
		ID: 13, Name: "codex-官方0.5折", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard,
		RateMultiplier:   0.5,
		ModelAllowlist:   GroupModelAllowlist{Enabled: true, Models: []string{model}},
	}
	svc := &GatewayService{groupRepo: &mockGroupRepoForGateway{activeGroups: []Group{umbrella, cheap, pricey}}}

	// 中间件做的事：把「智能切换 + 低倍率优先」和「实际成员盒子」写进请求 ctx。
	ctx := context.WithValue(context.Background(), ctxkey.SystemDefaultRouting,
		SystemDefaultRoutingOptions{SmartSwitch: true, Strategy: GroupStrategyLowestRate})
	ctx = WithServedMemberHolder(ctx)

	var tried []int64
	_, err := attemptSystemDefaultMembers(svc, ctx, &umbrella, model,
		func(_ context.Context, member *Group) (string, error) {
			tried = append(tried, member.ID)
			if member.ID == cheap.ID {
				return "", errors.New("0.1 折这条没有可用账号")
			}
			return "ok", nil
		})
	require.NoError(t, err)
	require.Equal(t, []int64{cheap.ID, pricey.ID}, tried, "低倍率优先：先试 0.1 折，失败换 0.5 折")

	// 计费：必须是**实际服务的** 0.5 折，而不是候选第一个 0.1 折。
	member := svc.systemDefaultMemberGroupForBilling(ctx, &umbrella, model)
	require.NotNil(t, member)
	require.Equal(t, pricey.ID, member.ID, "计费必须跟着实际服务的分组走")
	require.Equal(t, 0.5, member.EffectiveRateMultiplier(model), "销售倍率应取 0.5，不能是 0.1")
}

func TestSystemDefaultBilling_FallsBackToFirstCandidateWithoutHolder(t *testing.T) {
	const model = "gpt-6.2-sol"

	umbrella := Group{
		ID: 44, Name: SystemDefaultGroupName, IsSystemDefault: true,
		RateMultiplier: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
	}
	cheap := Group{
		ID: 12, Name: "codex-官方0.1折", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 0.1,
		ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{model}},
	}
	pricey := Group{
		ID: 13, Name: "codex-官方0.5折", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 0.5,
		ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{model}},
	}
	svc := &GatewayService{groupRepo: &mockGroupRepoForGateway{activeGroups: []Group{umbrella, cheap, pricey}}}

	// 没有盒子（老路径 / 单测 / 图片链路）：行为必须与改之前一致 ——
	// 再解析一次、取候选第一个（最便宜那条），绝不能因为少个盒子报错或返回 nil。
	ctx := context.WithValue(context.Background(), ctxkey.SystemDefaultRouting,
		SystemDefaultRoutingOptions{SmartSwitch: true, Strategy: GroupStrategyLowestRate})
	member := svc.systemDefaultMemberGroupForBilling(ctx, &umbrella, model)
	require.NotNil(t, member)
	require.Equal(t, cheap.ID, member.ID, "没有盒子时保持原来的兜底口径")
}

func TestServedMemberHolder_IgnoresUmbrellaAndNil(t *testing.T) {
	holder := NewServedMemberHolder()
	holder.Set(nil)
	holder.Set(&Group{ID: 44, IsSystemDefault: true})
	require.Nil(t, holder.Get(), "写进伞分组等于没写，必须被忽略")

	served := &Group{ID: 13, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true}
	holder.Set(served)
	require.Same(t, served, holder.Get())
}

// 计费必须跟着**实际服务的账号**走（2026-12-10 主人线上实测）：
// 账户标签写着 openai-倍率 0.05（账号只属于 0.5 折那条线），销售倍率却记成 0.03。
//
// 现场数据：全部分组（44）自己挂着 12 个账号，调度直接在 44 的池子里挑人，
// 挑中的账号可能只是 0.5 折那条线上的；而计费过去只按策略重排候选取第一个（0.1 折的 0.03）。
func TestSystemDefaultBilling_UsesServingAccountGroup(t *testing.T) {
	const model = "gpt-6.2-sol"

	umbrella := Group{
		ID: 44, Name: SystemDefaultGroupName, IsSystemDefault: true,
		RateMultiplier: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
	}
	cheap := Group{
		ID: 10, Name: "codex-官方0.1折", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard,
		RateMultiplier:   0.01,
		ModelRateMultipliers: map[string]float64{model: 0.03},
		ModelAllowlist:   GroupModelAllowlist{Enabled: true, Models: []string{model}},
	}
	mid := Group{
		ID: 37, Name: "codex-官方0.3折", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard,
		RateMultiplier:   0.03,
		ModelRateMultipliers: map[string]float64{model: 0.03},
		ModelAllowlist:   GroupModelAllowlist{Enabled: true, Models: []string{model}},
	}
	pricey := Group{
		ID: 7, Name: "codex-官方0.5折", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard,
		RateMultiplier:   0.05,
		ModelRateMultipliers: map[string]float64{model: 0.05},
		ModelAllowlist:   GroupModelAllowlist{Enabled: true, Models: []string{model}},
	}
	svc := &GatewayService{groupRepo: &mockGroupRepoForGateway{activeGroups: []Group{umbrella, cheap, mid, pricey}}}

	// 服务这条请求的账号只属于 0.5 折那条线（+ 全部分组本身），与线上账号 46 一致。
	account := &Account{ID: 46, Platform: PlatformOpenAI, GroupIDs: []int64{7, 44}}

	ctx := context.WithValue(context.Background(), ctxkey.SystemDefaultRouting,
		SystemDefaultRoutingOptions{SmartSwitch: true, Strategy: GroupStrategyLowestRate})

	member := svc.systemDefaultMemberGroupForBillingForAccount(ctx, &umbrella, model, account)
	require.NotNil(t, member)
	require.Equal(t, pricey.ID, member.ID, "计费要跟着实际服务的账号所在分组")
	require.Equal(t, 0.05, member.EffectiveRateMultiplier(model), "销售倍率应为 0.05，不是候选里最便宜的 0.03")
}

func TestSystemDefaultBilling_AccountWithoutGroupsFallsBack(t *testing.T) {
	const model = "gpt-6.2-sol"
	umbrella := Group{
		ID: 44, Name: SystemDefaultGroupName, IsSystemDefault: true,
		RateMultiplier: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
	}
	cheap := Group{
		ID: 10, Name: "codex-官方0.1折", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 0.01,
		ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{model}},
	}
	svc := &GatewayService{groupRepo: &mockGroupRepoForGateway{activeGroups: []Group{umbrella, cheap}}}
	ctx := context.WithValue(context.Background(), ctxkey.SystemDefaultRouting,
		SystemDefaultRoutingOptions{SmartSwitch: true, Strategy: GroupStrategyLowestRate})

	// 没带 GroupIDs（老路径 / 假体）→ 回落「候选第一个」，行为与改之前一致。
	member := svc.systemDefaultMemberGroupForBillingForAccount(ctx, &umbrella, model, &Account{ID: 9})
	require.NotNil(t, member)
	require.Equal(t, cheap.ID, member.ID)
}

// OpenAI（codex / gpt-*）这条路的成员分组排队（2026-12-10 主人：「低倍率优先这个也改」）。
//
// 现场问题：这个调度器没有分组仓库，过去拿 group_id=44 直接在该组的**账号池**里挑人，
// 44 自己挂着 12 个账号（分属 0.1/0.3/0.5 折等不同的线），所以「低倍率优先」对这些模型
// 从来没生效，还会把请求派到只属于 0.5 折那条线的账号上。
func TestSystemDefaultRoutingMembersFromContext(t *testing.T) {
	const model = "gpt-6.2-sol"

	umbrella := Group{ID: 44, Name: SystemDefaultGroupName, IsSystemDefault: true,
		Platform: PlatformComposite, Status: StatusActive, Hydrated: true}
	cheap := Group{ID: 10, Name: "0.1折", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 0.01,
		ModelRateMultipliers: map[string]float64{model: 0.03},
		ModelAllowlist:       GroupModelAllowlist{Enabled: true, Models: []string{model}}}
	mid := Group{ID: 37, Name: "0.3折", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 0.03,
		ModelRateMultipliers: map[string]float64{model: 0.03},
		ModelAllowlist:       GroupModelAllowlist{Enabled: true, Models: []string{model}}}
	pricey := Group{ID: 7, Name: "0.5折", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 0.05,
		ModelRateMultipliers: map[string]float64{model: 0.05},
		ModelAllowlist:       GroupModelAllowlist{Enabled: true, Models: []string{model}}}

	baseCtx := func(smartSwitch bool, strategy string) context.Context {
		ctx := context.WithValue(context.Background(), ctxkey.Group, &umbrella)
		return context.WithValue(ctx, ctxkey.SystemDefaultRouting, SystemDefaultRoutingOptions{
			SmartSwitch: smartSwitch,
			Strategy:    strategy,
			Members:     []Group{pricey, cheap, mid}, // 故意乱序：排序由 OrderSystemDefaultRoutingCandidates 负责
		})
	}

	t.Run("低倍率优先：0.1/0.3（0.03）在前，0.5（0.05）在后", func(t *testing.T) {
		members, smart, ok := systemDefaultRoutingMembersFromContext(baseCtx(true, GroupStrategyLowestRate), model)
		require.True(t, ok)
		require.True(t, smart)
		require.Equal(t, []int64{10, 37, 7}, []int64{members[0].ID, members[1].ID, members[2].ID})
	})

	t.Run("不是全部分组：ok=false，调用方走原来一条路", func(t *testing.T) {
		normal := Group{ID: 12, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true}
		ctx := context.WithValue(context.Background(), ctxkey.Group, &normal)
		_, _, ok := systemDefaultRoutingMembersFromContext(ctx, model)
		require.False(t, ok)
	})

	t.Run("没有成员清单（单测假体 / 中间件没注入）：ok=false，不炸", func(t *testing.T) {
		ctx := context.WithValue(context.Background(), ctxkey.Group, &umbrella)
		_, _, ok := systemDefaultRoutingMembersFromContext(ctx, model)
		require.False(t, ok)
	})

	t.Run("没有成员支持这个模型：ok=false，交给下游报「无可用账号」", func(t *testing.T) {
		_, _, ok := systemDefaultRoutingMembersFromContext(baseCtx(true, GroupStrategyLowestRate), "gpt-nobody")
		require.False(t, ok)
	})
}

// 候选成员里**没有**账号所在的分组时，计费必须按「账号自己挂的分组」收。
//
// 这条对应线上真实数据：route.Members（按策略算出来的候选）里没有 7 号 0.5 折，
// 而服务这条请求的账号 46 只属于 7 号（+全部分组 44）—— 只信候选就永远按 0.03 记。
func TestSystemDefaultBilling_FallsBackToAccountOwnedGroup(t *testing.T) {
	const model = "gpt-6.2-sol"

	umbrella := Group{ID: 44, Name: SystemDefaultGroupName, IsSystemDefault: true,
		RateMultiplier: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true}
	cheap := Group{ID: 10, Name: "codex-官方0.1折", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 0.01,
		ModelRateMultipliers: map[string]float64{model: 0.03},
		ModelAllowlist:       GroupModelAllowlist{Enabled: true, Models: []string{model}}}
	owned := Group{ID: 7, Name: "codex-官方0.5折", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		SubscriptionType: SubscriptionTypeStandard, RateMultiplier: 0.05,
		ModelRateMultipliers: map[string]float64{model: 0.05},
		ModelAllowlist:       GroupModelAllowlist{Enabled: true, Models: []string{model}}}

	// 候选里只有 0.1 折那条线 —— 这正是线上看到的形状。
	resolve := func(context.Context, *Group, SystemDefaultRoutingOptions, string) (*SystemDefaultMemberRoute, error) {
		return &SystemDefaultMemberRoute{Members: []Group{cheap}, Strategy: GroupStrategyLowestRate, SmartSwitch: true}, nil
	}
	loadGroup := func(_ context.Context, id int64) *Group {
		if id == owned.ID {
			return &owned
		}
		return nil
	}

	account := &Account{ID: 46, Platform: PlatformOpenAI, GroupIDs: []int64{7, 44}}
	// ctx 里带着「全部分组的全量成员」（线上是 12 条，含 7 号）—— 这一支就靠它。
	ctx := context.WithValue(context.Background(), ctxkey.SystemDefaultRouting,
		SystemDefaultRoutingOptions{SmartSwitch: true, Strategy: GroupStrategyLowestRate, Members: []Group{cheap, owned}})

	member := systemDefaultMemberForBilling(ctx, &umbrella, model, account, resolve, loadGroup)
	require.NotNil(t, member)
	require.Equal(t, owned.ID, member.ID, "候选里没有账号所在的线时，按账号自己挂的分组收")
	require.Equal(t, 0.05, member.EffectiveRateMultiplier(model))
}