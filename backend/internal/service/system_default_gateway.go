package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

// ErrSystemDefaultNoMember 表示这次请求在「全部分组」里找不到任何能服务该模型的成员分组。
//
// 单独定义成哨兵错误，是为了让上层能区分"没模型可用"和"账号都不可用"——
// 前者要提示客户去加白名单/渠道定价，后者是运营侧的问题。
var ErrSystemDefaultNoMember = errors.New("no member group in the system default group serves the requested model")

// SystemDefaultMemberRoute 是「这把密钥这次请求会落到哪个成员分组」的解析结果。
type SystemDefaultMemberRoute struct {
	// Members 是按策略排好序、且都支持该模型的成员分组；智能切换时依次尝试。
	Members []Group
	// Strategy 是本次实际使用的策略（已归一化）。
	Strategy string
	// SmartSwitch 为 false 时只允许试第一个成员（不换下一个）。
	SmartSwitch bool
}

// SystemDefaultRoutingOptions 是「全部分组」密钥上的两个选项。
// 放在 ctx 里传给调度层（中间件写入），调度层不需要再认识 APIKey 结构。
type SystemDefaultRoutingOptions struct {
	SmartSwitch bool
	// Strategy 已归一化（见 NormalizeGroupStrategy）
	Strategy string
	// Members 是**预加载**的候选成员（余额计费+公开+启用），由认证中间件一次算好放进 ctx。
	//
	// 为什么要在认证层算：图片走的调度器是 OpenAIGatewayService，它手上**没有分组仓库**
	// （拿不到 ListActive），只有渠道服务。把成员列表随 ctx 带着走，两个调度服务就都能解析路由，
	// 不用为了"列一次分组"给整个 openai 服务加一个新依赖。
	Members []Group
}

// SystemDefaultRoutingOptionsForAPIKey 从密钥上取选项（缺省：智能切换开、低倍率优先）。
func SystemDefaultRoutingOptionsForAPIKey(apiKey *APIKey) SystemDefaultRoutingOptions {
	if apiKey == nil {
		return SystemDefaultRoutingOptions{SmartSwitch: true, Strategy: GroupStrategyLowestRate}
	}
	return SystemDefaultRoutingOptions{
		SmartSwitch: apiKey.SmartSwitch,
		Strategy:    apiKey.EffectiveGroupStrategy(),
	}
}

// SystemDefaultRoutingOptionsFromContext 读取中间件写入的选项；没有就按默认。
func SystemDefaultRoutingOptionsFromContext(ctx context.Context) SystemDefaultRoutingOptions {
	if ctx != nil {
		if options, ok := ctx.Value(ctxkey.SystemDefaultRouting).(SystemDefaultRoutingOptions); ok {
			return SystemDefaultRoutingOptions{
				SmartSwitch: options.SmartSwitch,
				Strategy:    NormalizeGroupStrategy(options.Strategy),
				// 【2026-11-16 修】原来这里把 Members 丢了 —— 计费侧"按模型重新解析成员"就没数据可用，
				// 结果一切回落到「全部分组」自己的倍率（实测：claude-fable-5-2 记成 1，应该是 0.15）。
				Members: options.Members,
			}
		}
	}
	return SystemDefaultRoutingOptions{SmartSwitch: true, Strategy: GroupStrategyLowestRate}
}

// ResolveSystemDefaultRoute 在密钥绑的是「全部分组」时，解析这次请求的成员分组候选。
//
// 口径（主人 2026-11-14 确认）：
//   - 候选 = 余额计费 + 公开 + 启用（见 system_default_group.go）；订阅计费（月卡）与专属分组**不在内**；
//   - 排序 = 密钥上的分组策略，默认低倍率优先；倍率取"**该模型**在该分组的实际倍率"；
//   - 智能切换打开 = 依次尝试下一个候选；关闭 = 只试第一个（策略同时回落默认值）；
//   - 计费 = 成员分组该模型的倍率 **再乘**「全部分组自己的倍率」一层（见 attemptSystemDefaultMembers）。
//
// 不是「全部分组」的密钥返回 (nil, nil)，调用方照旧走原来的单分组逻辑。
func (s *GatewayService) ResolveSystemDefaultRoute(ctx context.Context, umbrella *Group, options SystemDefaultRoutingOptions, model string) (*SystemDefaultMemberRoute, error) {
	if umbrella == nil || !umbrella.IsSystemDefault {
		return nil, nil
	}
	// 逻辑都在下面这个共用函数里；这里只负责"成员从哪来"
	if len(options.Members) > 0 {
		return resolveSystemDefaultRouteFrom(ctx, umbrella, options, model, options.Members, func(groupID int64) bool {
			return s.checkChannelPricingRestriction(ctx, &groupID, model)
		})
	}
	return s.resolveSystemDefaultRouteViaRepo(ctx, umbrella, options, model)
}

func (s *GatewayService) resolveSystemDefaultRouteViaRepo(ctx context.Context, umbrella *Group, options SystemDefaultRoutingOptions, model string) (*SystemDefaultMemberRoute, error) {
	if umbrella == nil || !umbrella.IsSystemDefault {
		return nil, nil
	}
	// 优先用认证层预加载的成员：图片走的调度器（OpenAIGatewayService）手上没有分组仓库，
	// 只能靠 ctx 里带过来的这份列表（见 APIKeyService.SystemDefaultRoutingMembers）。
	members := options.Members
	if len(members) == 0 {
		if s == nil || s.groupRepo == nil {
			return nil, fmt.Errorf("system default route: group repository is not configured")
		}
		groups, err := s.groupRepo.ListActive(ctx)
		if err != nil {
			return nil, fmt.Errorf("system default route: list active groups: %w", err)
		}
		members = SystemDefaultGroupMembers(groups, umbrella.ID)
	}
	if len(members) == 0 {
		return nil, ErrSystemDefaultNoMember
	}
	return resolveSystemDefaultRouteFrom(ctx, umbrella, options, model, members, func(groupID int64) bool {
		return s.checkChannelPricingRestriction(ctx, &groupID, model)
	})
}

// resolveSystemDefaultRouteFrom 是两个调度服务共用的核心：
// 拿一份成员列表，按平台 + 渠道限制收窄，再按策略排序，取出可以依次尝试的分组。
//
// restricted(groupID) 由调用方提供（Gate 服务的渠道限制检查），
// 这样 GatewayService（文本）和 OpenAIGatewayService（图片）能共用同一套口径。
func resolveSystemDefaultRouteFrom(
	ctx context.Context,
	umbrella *Group,
	options SystemDefaultRoutingOptions,
	model string,
	members []Group,
	restricted func(groupID int64) bool,
) (*SystemDefaultMemberRoute, error) {
	_ = ctx
	_ = umbrella
	// 按"这个模型属于哪个平台"收窄候选。
	//
	// 为什么必须要这一步：绝大多数分组的模型白名单是**未启用**（等于全放行），
	// 所以只按白名单判断的话，claude 的请求会把 12 个分组全当候选 ——
	// 而最便宜的那个可能是 Grok/Codex 组，路由第一步就撞墙（智能切换再换，白费几轮）。
	// 收窄规则：平台匹配的留下；白名单**显式**点名了这个模型的也留下（那是管理员的明确配置）。
	members = NarrowSystemDefaultMembersByPlatform(members, model)
	// 再用"渠道把哪些模型限制掉了"筛一遍 —— 这是调度真正会拒绝的条件
	// （实测教训 2026-11-16：gemini 的请求先挑中 #10 codex 组，被 channel pricing restriction 拒掉）。
	members = filterSystemDefaultMembersByChannelRestriction(members, restricted)

	// 关掉智能切换时一律按默认策略（低倍率优先）—— 双保险：
	// 正常路径由 SystemDefaultRoutingOptionsForAPIKey / EffectiveGroupStrategy 保证，
	// 但这里再挡一次，避免任何一个调用方把"库里过期的策略值"直接塞进来。
	smartSwitch := options.SmartSwitch
	strategy := NormalizeGroupStrategy(options.Strategy)
	if !smartSwitch {
		strategy = GroupStrategyLowestRate
	}

	candidates := SystemDefaultRoutingCandidates(members, model)
	ordered := OrderSystemDefaultRoutingCandidates(candidates, strategy)
	if len(ordered) == 0 {
		return nil, ErrSystemDefaultNoMember
	}

	byID := make(map[int64]Group, len(members))
	for i := range members {
		byID[members[i].ID] = members[i]
	}

	limit := len(ordered)
	if !smartSwitch {
		limit = 1
	}
	picked := make([]Group, 0, limit)
	for _, candidate := range ordered[:limit] {
		if group, ok := byID[candidate.GroupID]; ok {
			picked = append(picked, group)
		}
	}
	if len(picked) == 0 {
		return nil, ErrSystemDefaultNoMember
	}

	return &SystemDefaultMemberRoute{Members: picked, Strategy: strategy, SmartSwitch: smartSwitch}, nil
}
// filterSystemDefaultMembersByChannelRestriction 把"渠道明确限制了这个模型"的成员筛掉。
//
// restricted(groupID) = true 表示这个分组所在的渠道不提供该模型（调度会直接拒绝）。
// 筛完一个不剩时原样返回：宁可让调度去撞一次并给出真实报错，也不要把候选清空、
// 让用户看到"全部分组里没有任何分组"这种更难查的结论。
func filterSystemDefaultMembersByChannelRestriction(members []Group, restricted func(groupID int64) bool) []Group {
	if len(members) <= 1 || restricted == nil {
		return members
	}
	allowed := make([]Group, 0, len(members))
	for i := range members {
		if restricted(members[i].ID) {
			continue
		}
		allowed = append(allowed, members[i])
	}
	if len(allowed) == 0 {
		return members
	}
	return allowed
}
// narrowSystemDefaultMembersByPlatform 按模型所属平台收窄成员列表。
//
// 判不出来（模型名生僻、或平台不是已知的那几个）就原样返回 —— 宁可多试几个，
// 也不要因为"认不出模型"直接把请求判死。
// 收窄后一个都不剩时同样原样返回：让正常流程去报"没有可用账号"，比我们自己空判更准确。
func NarrowSystemDefaultMembersByPlatform(members []Group, model string) []Group {
	target, ok := DetectModelPlatform(model)
	if !ok || target == "" {
		return members
	}
	narrowed := make([]Group, 0, len(members))
	for i := range members {
		member := members[i]
		if member.Platform == target {
			narrowed = append(narrowed, member)
			continue
		}
		// 白名单显式点名了这个模型 → 尊重管理员的配置，保留
		if member.ModelAllowlist.Enabled && member.ModelAllowlist.Allows(model) {
			narrowed = append(narrowed, member)
		}
	}
	if len(narrowed) == 0 {
		return members
	}
	return narrowed
}

// SystemDefaultAttempt 是"用某个成员分组去试一次"的动作：两个调度入口各自实现
// （一个走普通选择、一个走负载感知选择），循环本身只有这一份。
type SystemDefaultAttempt[T any] func(ctx context.Context, member *Group) (T, error)

// attemptSystemDefaultMembers 是「智能切换」的落点：按策略顺序逐个成员分组试一遍。
//
// 口径（主人 2026-11-14）：智能切换**打开**时第一个成员失败就换下一个，直到成功或用完；
// **关闭**时只用第一个成员（界面上连分组策略都不显示，所以也不该悄悄换）。
//
// 每个成员都带上三样东西再试：
//  1. ctxkey.Group = 成员分组（计费/利润门读它）；
//  2. billing group = 成员分组（否则利润门会拿全部分组自己的倍率 1 去算门槛）；
//  3. 「全部分组自己那层倍率」（= SystemDefaultUmbrellaMultiplier，主人要的"再乘一层"）。
func attemptSystemDefaultMembers[T any](
	s *GatewayService,
	ctx context.Context,
	umbrella *Group,
	requestedModel string,
	attempt SystemDefaultAttempt[T],
) (T, error) {
	var zero T
	options := SystemDefaultRoutingOptionsFromContext(ctx)
	route, err := s.ResolveSystemDefaultRoute(ctx, umbrella, options, requestedModel)
	if err != nil {
		return zero, err
	}
	if route == nil || len(route.Members) == 0 {
		return zero, ErrSystemDefaultNoMember
	}

	var lastErr error
	for i := range route.Members {
		member := route.Members[i]
		memberCtx := s.withGroupContext(ctx, &member)
		memberCtx = withGatewayTokenRequestBillingGroup(memberCtx, &member)
		memberCtx = context.WithValue(memberCtx, systemDefaultUmbrellaMultiplierCtxKey{}, SystemDefaultUmbrellaMultiplier(umbrella))

		result, attemptErr := attempt(memberCtx, &member)
		if attemptErr == nil {
			// 把「实际服务的成员分组」带回请求 ctx（2026-12-10 记账修正）。
			// 计费在 handler 里跑、只拿得到原始请求 ctx，所以必须写进那个共享盒子；
			// 不写的话计费只能再解析一次、取候选列表第一个 —— 换过分组就会按错的倍率算账。
			MarkSystemDefaultServedMember(ctx, &route.Members[i])
			slog.Info("system_default_member_selected",
				"umbrella_group_id", umbrella.ID,
				"member_group_id", member.ID,
				"member_group_name", member.Name,
				"model", requestedModel,
				"strategy", route.Strategy,
				"smart_switch", route.SmartSwitch,
				"attempt_index", i)
			return result, nil
		}
		lastErr = attemptErr
		slog.Warn("system_default_member_failed",
			"umbrella_group_id", umbrella.ID,
			"member_group_id", member.ID,
			"model", requestedModel,
			"smart_switch", route.SmartSwitch,
			"attempt_index", i,
			"err", attemptErr.Error())
		if !route.SmartSwitch {
			break
		}
	}
	return zero, lastErr
}
// WithSystemDefaultMemberContext 把"这次请求实际用哪个成员分组"钉进 ctx。
//
// 给**不在 GatewayService 里**的调度入口用（例如图片走的 OpenAIGatewayService：
// 它有自己的调度器，拿不到 attemptSystemDefaultMembers 那套循环，所以由调用方
// 先解析出成员分组，再用这个助手把三样东西钉好）：
//  1. ctxkey.Group = 成员分组（计费/利润门读它）
//  2. billing group = 成员分组（否则利润门拿全部分组倍率 1 算门槛）
//  3. 全部分组自己那层倍率（= 再乘一层）
func WithSystemDefaultMemberContext(ctx context.Context, umbrella, member *Group) context.Context {
	if ctx == nil || umbrella == nil || member == nil {
		return ctx
	}
	next := ctx
	if existing, ok := ctx.Value(ctxkey.Group).(*Group); !ok || existing == nil || existing.ID != member.ID {
		next = context.WithValue(next, ctxkey.Group, member)
	}
	next = withGatewayTokenRequestBillingGroup(next, member)
	return context.WithValue(next, systemDefaultUmbrellaMultiplierCtxKey{}, SystemDefaultUmbrellaMultiplier(umbrella))
}

// systemDefaultUmbrellaMultiplierCtxKey 把「全部分组自己那层倍率」随请求带走（见 applySystemDefaultRoute）。
type systemDefaultUmbrellaMultiplierCtxKey struct{}

// systemDefaultUmbrellaMultiplierFromContext 取那层倍率；没有（不是全部分组的请求）就是 1。
func systemDefaultUmbrellaMultiplierFromContext(ctx context.Context) float64 {
	if ctx == nil {
		return 1
	}
	if value, ok := ctx.Value(systemDefaultUmbrellaMultiplierCtxKey{}).(float64); ok && value > 0 {
		return value
	}
	return 1
}

// SystemDefaultUmbrellaMultiplier 返回「全部分组」自己那层倍率。
//
// 主人 2026-11-14 的口径："全部分组的倍率先调为 1，再乘一层" ——
// 即最终倍率 = 成员分组的实际倍率 × 全部分组自己的倍率。默认 1 时不影响任何价格；
// 以后想搞"全站再打 9 折"，改这一个数就行。
func SystemDefaultUmbrellaMultiplier(umbrella *Group) float64 {
	if umbrella == nil || !umbrella.IsSystemDefault {
		return 1
	}
	if umbrella.RateMultiplier <= 0 {
		// 0 或负数属于配置事故：当成 1，避免"免费送"或倒扣。
		return 1
	}
	return umbrella.RateMultiplier
}

// systemDefaultModelForRouting 取"这次请求的模型名"，用于挑成员分组。
// 优先用客户端原始请求名（与逐模型倍率、使用记录口径一致），拿不到再退到转发模型。
func systemDefaultModelForRouting(original, forwarded string) string {
	if value := strings.TrimSpace(original); value != "" {
		return value
	}
	return strings.TrimSpace(forwarded)
}

// systemDefaultMemberGroupForBilling 计费时确定"这次请求实际由哪个成员分组服务"。
//
// 为什么计费要自己再解析一次：调度阶段虽然把成员分组写进了 ctx，但那个 ctx 只活在
// 调度调用内部；回到 handler 记用量时用的还是**原始请求 ctx**（ctx 不能反向传值）。
// 所以这里按同一个模型再解析一次 —— 输入相同（ctx 里预加载的成员列表 + 策略），结果也相同。
//
// 快路径：ctx 里已经是成员分组（图片链路就是这么钉的，见 WithSystemDefaultMemberContext）。
func (s *GatewayService) systemDefaultMemberGroupForBilling(ctx context.Context, umbrella *Group, model string) *Group {
	if umbrella == nil || !umbrella.IsSystemDefault {
		return nil
	}
	// ① 首选：调度阶段写下的「这次实际服务的成员分组」（2026-12-10）。
	//    这是唯一能与真实服务分组对上的一条 —— 前面的候选失败、换成下一个时才不会记错倍率。
	if served := systemDefaultServedMemberFromContext(ctx); served != nil {
		return served
	}
	// ② 其次：ctx 里已经钉成成员分组（图片链路就是这么做的，见 WithSystemDefaultMemberContext）。
	if member, ok := ctx.Value(ctxkey.Group).(*Group); ok && IsGroupContextValid(member) && !member.IsSystemDefault {
		return member
	}
	route, err := s.ResolveSystemDefaultRoute(ctx, umbrella, SystemDefaultRoutingOptionsFromContext(ctx), model)
	if err != nil || route == nil || len(route.Members) == 0 {
		return nil
	}
	member := route.Members[0]
	return &member
}

// systemDefaultMemberGroupForBillingForAccount 计费时确定「这次请求实际由哪个成员分组服务」——
// 优先看**真正服务的那个账号属于哪个分组**（2026-12-10 主人实测反馈：
// 「账户是 openai-倍率 0.05，销售倍率却记 0.03」）。
//
// 为什么原来那套不够：全部分组自己有 12 个账号（`account_groups` 里直接挂在 44 上），
// 调度直接在 44 的账号池里挑人 —— 挑中的账号**可能只是 0.5 折那一条线上的**。
// 而计费过去只会「按策略重排候选、取第一个」（= 0.1 折的 0.03），完全没看服务账号是谁，
// 于是账按更便宜的线记，盈亏被算反。
//
// 现在的顺序（命中即返回）：
//  1. 调度阶段写下的实际成员分组（attemptSystemDefaultMembers 那条路，最准）；
//  2. **服务账号所属分组 ∩ 候选成员**里最便宜的那条 —— 账号属于哪条线，就按哪条线收；
//  3. 候选里找不到账号所在的线时，**直接按账号自己挂的分组**收（线上实测 7 号不在候选里）；
//  4. 都没有才回落到老的「候选第一个」，保证老路径行为不变。
func (s *GatewayService) systemDefaultMemberGroupForBillingForAccount(
	ctx context.Context, umbrella *Group, model string, account *Account,
) *Group {
	return systemDefaultMemberForBilling(ctx, umbrella, model, account, s.ResolveSystemDefaultRoute, s.loadGroupForBilling)
}

// loadGroupForBilling 按 ID 取分组（只在「账号分组兜底」那一支用到）。
//
// 为什么计费侧需要它：全部分组的成员列表是「按策略算出来的候选」，不一定包含
// 服务账号实际挂在的那条线（线上实测 route.Members 里没有 7 号 0.5 折，而账号只属于 7 号）。
// 这条兜底直接看账号自己挂在谁身上，不再依赖候选列表。读不到就返回 nil，不影响老口径。
func (s *GatewayService) loadGroupForBilling(ctx context.Context, id int64) *Group {
	if s == nil || s.groupRepo == nil || id <= 0 {
		return nil
	}
	group, err := s.groupRepo.GetByID(ctx, id)
	if err != nil || group == nil {
		return nil
	}
	return group
}

// systemDefaultMemberForBilling 是两个 service 共用的实现（只有 route 解析器不同）。
func systemDefaultMemberForBilling(
	ctx context.Context,
	umbrella *Group,
	model string,
	account *Account,
	resolve func(context.Context, *Group, SystemDefaultRoutingOptions, string) (*SystemDefaultMemberRoute, error),
	loadGroup func(context.Context, int64) *Group,
) *Group {
	if umbrella == nil || !umbrella.IsSystemDefault || resolve == nil {
		return nil
	}
	if served := systemDefaultServedMemberFromContext(ctx); served != nil {
		return served
	}
	if member := systemDefaultMemberOfAccount(ctx, umbrella, model, account, resolve); member != nil {
		return member
	}
	// 候选里没有账号所在的线时，直接按「账号自己挂在哪个分组」收。
	// 线上实测：route.Members 里没有 7 号 0.5 折，而服务账号只属于 7 号 —— 只信候选永远算不对。
	if member := systemDefaultOwnedGroupForBilling(ctx, umbrella, model, account, loadGroup); member != nil {
		return member
	}
	route, err := resolve(ctx, umbrella, SystemDefaultRoutingOptionsFromContext(ctx), model)
	if err != nil || route == nil || len(route.Members) == 0 {
		return nil
	}
	member := route.Members[0]
	return &member
}

// systemDefaultOwnedGroupForBilling 候选列表里找不到账号所在的线时的兜底：
// 直接按「服务账号自己挂在哪个业务分组」算（排除全部分组本身），多个时取最便宜的。
//
// 为什么不信候选：候选是「按策略排出来的、看起来该走哪些分组」，而线上实际发生的是
// 账号 46 只挂在 0.5 折（7）上、候选里却没有 7 —— 于是账一直按候选第一个（0.03）记，
// 比实际服务的线便宜 40%。这一支只看事实：账号属于谁。
func systemDefaultOwnedGroupForBilling(
	ctx context.Context,
	umbrella *Group,
	model string,
	account *Account,
	loadGroup func(context.Context, int64) *Group,
) *Group {
	if umbrella == nil || account == nil || len(account.GroupIDs) == 0 {
		return nil
	}
	// ① 先在**全部分组的成员清单**（ctx 里那份原始清单）里找账号所属的分组。
	//    为什么不直接查库：候选 route.Members 是「按策略算出来、还会被平台/渠道收窄」的子集 ——
	//    线上实测它不含 7 号（0.5 折）；而 ctx 里的 Members 是「全部分组自动聚合的全量成员」，
	//    一定含 7 号，而且 Gateway / OpenAI 两个 service 都拿得到，不依赖分组仓库。
	members := SystemDefaultRoutingOptionsFromContext(ctx).Members
	byID := make(map[int64]*Group, len(members))
	for i := range members {
		byID[members[i].ID] = &members[i]
	}
	var best *Group
	for _, id := range account.GroupIDs {
		if id <= 0 || id == umbrella.ID {
			continue
		}
		group := byID[id]
		if group == nil && loadGroup != nil {
			group = loadGroup(ctx, id)
		}
		if group == nil || !IsGroupContextValid(group) || group.IsSystemDefault || group.IsExclusive {
			continue
		}
		if group.ModelAllowlist.Enabled && !group.ModelAllowlist.Allows(model) {
			continue
		}
		if best == nil || group.EffectiveRateMultiplier(model) < best.EffectiveRateMultiplier(model) {
			best = group
		}
	}
	return best
}

// systemDefaultMemberOfAccount 在「服务账号所属的分组」里挑这条模型最便宜的那个。
//
// 三条边界：
//   - 账号没带 GroupIDs（老路径 / 单测假体）→ 返回 nil，交给调用方回落；
//   - 只认候选成员（= 支持该模型、非专属、计费型），账号挂在别的分组上不算；
//   - 倍率取 EffectiveRateMultiplier（逐模型倍率优先），与记账链路同一个口径。
func systemDefaultMemberOfAccount(
	ctx context.Context,
	umbrella *Group,
	model string,
	account *Account,
	resolve func(context.Context, *Group, SystemDefaultRoutingOptions, string) (*SystemDefaultMemberRoute, error),
) *Group {
	if account == nil || len(account.GroupIDs) == 0 {
		return nil
	}
	route, err := resolve(ctx, umbrella, SystemDefaultRoutingOptionsFromContext(ctx), model)
	if err != nil || route == nil || len(route.Members) == 0 {
		ids := []int64{}
		if route != nil {
			for i := range route.Members {
				ids = append(ids, route.Members[i].ID)
			}
		}
		slog.Info("system_default_account_member_miss", "err", err, "route_member_ids", ids,
			"account_group_ids", account.GroupIDs, "model", model)
		return nil
	}
	owned := make(map[int64]struct{}, len(account.GroupIDs))
	for _, id := range account.GroupIDs {
		owned[id] = struct{}{}
	}
	var best *Group
	for i := range route.Members {
		candidate := &route.Members[i]
		if _, ok := owned[candidate.ID]; !ok {
			continue
		}
		if best == nil || candidate.EffectiveRateMultiplier(model) < best.EffectiveRateMultiplier(model) {
			best = candidate
		}
	}
	return best
}

// systemDefaultMemberGroupForBilling 是 OpenAI 侧的同一件事（图片/生图用量走它）。
// systemDefaultMemberGroupForBillingForAccount 是 OpenAI 侧带账号版本的同一件事
// （文字模型 / 图片都走它，见 openai_gateway_usage.go）。
func (s *OpenAIGatewayService) systemDefaultMemberGroupForBillingForAccount(
	ctx context.Context, umbrella *Group, model string, account *Account,
) *Group {
	return systemDefaultMemberForBilling(ctx, umbrella, model, account, s.ResolveSystemDefaultRoute, nil)
}

func (s *OpenAIGatewayService) systemDefaultMemberGroupForBilling(ctx context.Context, umbrella *Group, model string) *Group {
	if umbrella == nil || !umbrella.IsSystemDefault {
		return nil
	}
	// 与 GatewayService 同一条：优先用调度阶段记下的「实际服务的成员分组」（2026-12-10）。
	if served := systemDefaultServedMemberFromContext(ctx); served != nil {
		return served
	}
	if member, ok := ctx.Value(ctxkey.Group).(*Group); ok && IsGroupContextValid(member) && !member.IsSystemDefault {
		return member
	}
	route, err := s.ResolveSystemDefaultRoute(ctx, umbrella, SystemDefaultRoutingOptionsFromContext(ctx), model)
	if err != nil || route == nil || len(route.Members) == 0 {
		return nil
	}
	member := route.Members[0]
	return &member
}
