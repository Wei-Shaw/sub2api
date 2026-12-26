package service

import (
	"context"
	"strings"
	"time"
)

// resolveAccountStatsCost 计算账号统计定价费用。
// 返回 nil 表示不覆盖，使用默认公式（total_cost × account_rate_multiplier）。
//
// 优先级（先命中为准）：
//  1. 自定义规则（始终尝试，不依赖 ApplyPricingToAccountStats 开关）
//  2. ApplyPricingToAccountStats 启用时，直接使用本次请求的客户计费（倍率前的 totalCost）
//  3. 模型定价文件（LiteLLM）中上游模型的默认价格
//  4. nil → 走默认公式（total_cost × account_rate_multiplier）
//
// upstreamModel 是最终发往上游的模型 ID。
// totalCost 是本次请求的客户计费（倍率前），用于优先级 2。
// serviceTier 是最终参与用户计费的 OpenAI 服务层级，用于优先级 3。
// pricingAt 与本次客户计费使用同一时刻，避免跨峰谷请求的成本与售价错位。
// longContextPricingEnabled 表示上游是否对本次请求收取长上下文费率，用于优先级 3；
// 由 accountStatsLongContextPricingEnabled 按账号开关得出，不受分组售价开关影响。
// upstreamPriceFactor 是上游按实际请求端点计价的倍数（见 ForwardResult.UpstreamPriceMultiplier），用于优先级 3。
// reasoningEffort 是最终转发等级；按账号统计定价中配置的等级倍率计费。
// composite 分组的规则按 ctx 中的 ResolvedTargetPlatform 匹配，调用方必须带上目标平台。
func resolveAccountStatsCost(
	ctx context.Context,
	channelService *ChannelService,
	billingService *BillingService,
	accountID int64,
	groupID int64,
	upstreamModel string,
	tokens UsageTokens,
	requestCount int,
	totalCost float64,
	serviceTier string,
	pricingAt time.Time,
	longContextPricingEnabled bool,
	upstreamPriceFactor float64,
	reasoningEfforts ...string,
) *float64 {
	reasoningEffort := ""
	if len(reasoningEfforts) > 0 {
		reasoningEffort = reasoningEfforts[0]
	}
	if channelService == nil || upstreamModel == "" {
		return nil
	}
	channel, err := channelService.GetChannelForGroup(ctx, groupID)
	if err != nil || channel == nil {
		return nil
	}

	// composite 分组在缓存里登记的平台是 "composite"，规则条目的平台却是具体平台。
	// 不换成实际目标平台，规则就永远匹配不上，账号成本会静默落到优先级 3 的模型定价文件。
	// 其它分组保持分组平台不变。
	platform := channelService.GetGroupPlatform(ctx, groupID)
	if platform == PlatformComposite {
		platform = channelLookupPlatform(ctx, platform)
	}

	// 优先级 1：自定义规则（始终尝试）
	if cost := tryCustomRules(channel, accountID, groupID, platform, upstreamModel, tokens, requestCount, reasoningEffort); cost != nil {
		return cost
	}

	// 优先级 2：渠道开启"应用模型定价到账号统计"时，直接使用客户计费（倍率前）
	if channel.ApplyPricingToAccountStats {
		cost := totalCost
		if cost <= 0 {
			return nil
		}
		return &cost
	}

	// 优先级 3：模型定价文件（LiteLLM）默认价格
	if billingService != nil {
		cost := tryModelFilePricing(billingService, upstreamModel, tokens, serviceTier, pricingAt, longContextPricingEnabled, reasoningEffort)
		if cost != nil && upstreamPriceFactor > 0 {
			*cost *= upstreamPriceFactor
		}
		return cost
	}

	return nil
}

// tryModelFilePricing 使用模型定价文件（LiteLLM/fallback）中的价格计算费用。
// 与用户计费共用同一条定价管线，避免这里维护第二份"单价 × token 数"实现后，
// 每加一个定价特性都要手工镜像一次。解析器不配置渠道或分组，保持优先级 3 的
// 语义：只取模型定价文件，不引入自定义售价。
func tryModelFilePricing(billingService *BillingService, model string, tokens UsageTokens, serviceTier string, pricingAt time.Time, longContextPricingEnabled bool, reasoningEfforts ...string) *float64 {
	reasoningEffort := ""
	if len(reasoningEfforts) > 0 {
		reasoningEffort = reasoningEfforts[0]
	}
	resolver := NewModelPricingResolver(nil, billingService)
	resolved := resolver.Resolve(context.Background(), PricingInput{Model: model})
	// 无分组的解析结果默认开启长上下文，CostInput.LongContextBillingEnabled=false 无法否决，
	// 因此直接覆写解析结果。
	resolved.longContextPricingEnabled = longContextPricingEnabled
	breakdown, err := billingService.CalculateCostUnified(CostInput{
		Ctx:             context.Background(),
		Model:           model,
		Tokens:          tokens,
		RateMultiplier:  1,
		ServiceTier:     normalizeBillingServiceTier(serviceTier),
		ReasoningEffort: reasoningEffort,
		PricingAt:       pricingAt,
		Resolver:        resolver,
		Resolved:        resolved,
	})
	if err != nil || breakdown == nil || breakdown.TotalCost <= 0 {
		return nil
	}
	return &breakdown.TotalCost
}

// tryCustomRules 遍历自定义规则，按数组顺序先命中为准。
func tryCustomRules(
	channel *Channel, accountID, groupID int64,
	platform, model string, tokens UsageTokens, requestCount int,
	reasoningEfforts ...string,
) *float64 {
	reasoningEffort := ""
	if len(reasoningEfforts) > 0 {
		reasoningEffort = reasoningEfforts[0]
	}
	modelLower := strings.ToLower(model)
	for _, rule := range channel.AccountStatsPricingRules {
		if !matchAccountStatsRule(&rule, accountID, groupID) {
			continue
		}
		pricing := findPricingForModel(rule.Pricing, platform, modelLower)
		if pricing == nil {
			continue // 规则匹配但模型不在规则定价中，继续下一条
		}
		cost := calculateStatsCost(pricing, tokens, requestCount)
		if cost != nil {
			*cost *= reasoningEffortBillingMultiplier(reasoningEffort, pricing.ReasoningEffortMultipliers)
		}
		return cost
	}
	return nil
}

// matchAccountStatsRule 检查规则是否匹配指定的 accountID 和 groupID。
// 匹配条件：accountID ∈ rule.AccountIDs 或 groupID ∈ rule.GroupIDs。
// 如果规则的 AccountIDs 和 GroupIDs 都为空，视为不匹配。
func matchAccountStatsRule(rule *AccountStatsPricingRule, accountID, groupID int64) bool {
	if len(rule.AccountIDs) == 0 && len(rule.GroupIDs) == 0 {
		return false
	}
	for _, id := range rule.AccountIDs {
		if id == accountID {
			return true
		}
	}
	for _, id := range rule.GroupIDs {
		if id == groupID {
			return true
		}
	}
	return false
}

// findPricingForModel 在定价列表中查找匹配的模型定价。
// 先精确匹配，再通配符匹配（按配置顺序，先匹配先使用）。
func findPricingForModel(pricingList []ChannelModelPricing, platform, modelLower string) *ChannelModelPricing {
	// 精确匹配优先
	for i := range pricingList {
		p := &pricingList[i]
		if !isPlatformMatch(platform, p.Platform) {
			continue
		}
		for _, m := range p.Models {
			if strings.ToLower(m) == modelLower {
				return p
			}
		}
	}
	// 通配符匹配：按配置顺序，先匹配先使用
	for i := range pricingList {
		p := &pricingList[i]
		if !isPlatformMatch(platform, p.Platform) {
			continue
		}
		for _, m := range p.Models {
			ml := strings.ToLower(m)
			if !strings.HasSuffix(ml, "*") {
				continue
			}
			prefix := strings.TrimSuffix(ml, "*")
			if strings.HasPrefix(modelLower, prefix) {
				return p
			}
		}
	}
	return nil
}

// isPlatformMatch 判断平台是否匹配（空平台视为不限平台）。
func isPlatformMatch(queryPlatform, pricingPlatform string) bool {
	if queryPlatform == "" || pricingPlatform == "" {
		return true
	}
	return queryPlatform == pricingPlatform
}

// calculateStatsCost 使用给定的定价计算费用（不含任何倍率，原始费用）。
func calculateStatsCost(pricing *ChannelModelPricing, tokens UsageTokens, requestCount int) *float64 {
	if pricing == nil {
		return nil
	}
	switch pricing.BillingMode {
	case BillingModePerRequest, BillingModeImage, BillingModeVideo:
		return calculatePerRequestStatsCost(pricing, requestCount)
	default:
		return calculateTokenStatsCost(pricing, tokens)
	}
}

// calculatePerRequestStatsCost 按次/图片计费。
func calculatePerRequestStatsCost(pricing *ChannelModelPricing, requestCount int) *float64 {
	if pricing.PerRequestPrice == nil || *pricing.PerRequestPrice <= 0 {
		return nil
	}
	cost := *pricing.PerRequestPrice * float64(requestCount)
	return &cost
}

// calculateTokenStatsCost Token 计费。
// If the pricing has intervals, find the matching interval by total token count
// and use its prices instead of the flat pricing fields.
func calculateTokenStatsCost(pricing *ChannelModelPricing, tokens UsageTokens) *float64 {
	p := pricing
	if len(pricing.Intervals) > 0 {
		totalTokens := tokens.InputTokens + tokens.OutputTokens + tokens.CacheCreationTokens + tokens.CacheReadTokens
		if iv := FindMatchingInterval(pricing.Intervals, totalTokens); iv != nil {
			p = &ChannelModelPricing{
				InputPrice:         iv.InputPrice,
				OutputPrice:        iv.OutputPrice,
				CacheWritePrice:    iv.CacheWritePrice,
				CacheWrite1hPrice:  iv.CacheWrite1hPrice,
				CacheWrite12hPrice: iv.CacheWrite12hPrice,
				CacheReadPrice:     iv.CacheReadPrice,
				PerRequestPrice:    iv.PerRequestPrice,
			}
		}
	}
	deref := func(ptr *float64) float64 {
		if ptr == nil {
			return 0
		}
		return *ptr
	}
	cacheCreationCost := float64(tokens.CacheCreationTokens) * deref(p.CacheWritePrice)
	if p.CacheWrite1hPrice != nil {
		cache5m, cache1h := allocateCacheCreationBillingTokens(tokens)
		if cache5m > 0 || cache1h > 0 {
			cacheCreationCost = float64(cache5m)*deref(p.CacheWritePrice) +
				float64(cache1h)*deref(p.CacheWrite1hPrice)
		}
	}
	if cost, ok := openAICacheCreationTTLCost(tokens, deref(p.CacheWritePrice), p.CacheWrite12hPrice); ok {
		cacheCreationCost = cost
	}
	cost := float64(tokens.InputTokens)*deref(p.InputPrice) +
		float64(tokens.OutputTokens)*deref(p.OutputPrice) +
		cacheCreationCost +
		float64(tokens.CacheReadTokens)*deref(p.CacheReadPrice) +
		float64(tokens.ImageOutputTokens)*deref(p.ImageOutputPrice)
	if cost <= 0 {
		return nil
	}
	return &cost
}

// applyAccountStatsCost resolves the account stats cost for a usage log entry.
// It resolves the upstream model (falling back to the requested model) and calls
// the 4-level priority chain via resolveAccountStatsCost.
func applyAccountStatsCost(
	ctx context.Context,
	usageLog *UsageLog,
	cs *ChannelService, bs *BillingService,
	accountID int64, groupID int64,
	upstreamModel, requestedModel string,
	tokens UsageTokens,
	totalCost float64,
	pricingAt time.Time,
	longContextPricingEnabled bool,
	upstreamPriceFactor float64,
) {
	model := upstreamModel
	if model == "" {
		model = requestedModel
	}
	requestCount := 1
	if usageLog != nil && usageLog.ImageCount > 0 {
		requestCount = usageLog.ImageCount
	}
	serviceTier := ""
	reasoningEffort := ""
	if usageLog != nil && usageLog.ServiceTier != nil {
		serviceTier = *usageLog.ServiceTier
	}
	if usageLog != nil && usageLog.ReasoningEffort != nil {
		reasoningEffort = *usageLog.ReasoningEffort
	}
	usageLog.AccountStatsCost = resolveAccountStatsCost(
		ctx, cs, bs, accountID, groupID, model, tokens, requestCount, totalCost, serviceTier, pricingAt, longContextPricingEnabled, upstreamPriceFactor, reasoningEffort,
	)
}

// applyAccountStatsCostWithTurns evaluates account stats cost per turn when a
// single downstream request executed multiple internal turns (such as server-side
// video_read), preventing aggregate token counts from crossing long-context tiers
// while still charging per-request rules and ApplyPricingToAccountStats once.
func applyAccountStatsCostWithTurns(
	ctx context.Context,
	usageLog *UsageLog,
	cs *ChannelService, bs *BillingService,
	accountID int64, groupID int64,
	upstreamModel, requestedModel string,
	tokens UsageTokens,
	turnUsages []OpenAIUsage,
	totalCost float64,
	pricingAt time.Time,
	longContextPricingEnabled bool,
	upstreamPriceFactor float64,
) {
	if len(turnUsages) == 0 {
		applyAccountStatsCost(
			ctx, usageLog, cs, bs, accountID, groupID, upstreamModel, requestedModel,
			tokens, totalCost, pricingAt, longContextPricingEnabled, upstreamPriceFactor,
		)
		return
	}
	model := upstreamModel
	if model == "" {
		model = requestedModel
	}
	if cs == nil || model == "" {
		return
	}
	channel, err := cs.GetChannelForGroup(ctx, groupID)
	if err != nil || channel == nil {
		return
	}
	requestCount := 1
	if usageLog != nil && usageLog.ImageCount > 0 {
		requestCount = usageLog.ImageCount
	}
	serviceTier := ""
	reasoningEffort := ""
	if usageLog != nil && usageLog.ServiceTier != nil {
		serviceTier = *usageLog.ServiceTier
	}
	if usageLog != nil && usageLog.ReasoningEffort != nil {
		reasoningEffort = *usageLog.ReasoningEffort
	}
	platform := cs.GetGroupPlatform(ctx, groupID)

	modelLower := strings.ToLower(model)
	for _, rule := range channel.AccountStatsPricingRules {
		if !matchAccountStatsRule(&rule, accountID, groupID) {
			continue
		}
		pricing := findPricingForModel(rule.Pricing, platform, modelLower)
		if pricing == nil {
			continue
		}
		effortMult := reasoningEffortBillingMultiplier(reasoningEffort, pricing.ReasoningEffortMultipliers)
		switch pricing.BillingMode {
		case BillingModePerRequest, BillingModeImage, BillingModeVideo:
			cost := calculatePerRequestStatsCost(pricing, requestCount)
			if cost != nil {
				*cost *= effortMult
				usageLog.AccountStatsCost = cost
				return
			}
		default:
			var sum float64
			var anyPositive bool
			for _, turn := range turnUsages {
				if c := calculateTokenStatsCost(pricing, turn.billingUsageTokens()); c != nil {
					sum += *c * effortMult
					anyPositive = true
				}
			}
			if anyPositive && sum > 0 {
				usageLog.AccountStatsCost = &sum
				return
			}
		}
		break
	}

	if channel.ApplyPricingToAccountStats {
		if totalCost > 0 {
			cost := totalCost
			usageLog.AccountStatsCost = &cost
		}
		return
	}

	if bs != nil {
		var sum float64
		var anyPositive bool
		for _, turn := range turnUsages {
			turnTier := serviceTier
			if turn.HasBillingServiceTier {
				turnTier = turn.BillingServiceTier
			}
			if c := tryModelFilePricing(bs, model, turn.billingUsageTokens(), turnTier, pricingAt, longContextPricingEnabled, reasoningEffort); c != nil {
				if upstreamPriceFactor > 0 {
					*c *= upstreamPriceFactor
				}
				sum += *c
				anyPositive = true
			}
		}
		if anyPositive && sum > 0 {
			usageLog.AccountStatsCost = &sum
		}
	}
}

// accountStatsLongContextPricingEnabled 判断账号统计成本是否计入长上下文阶梯。
// 账号统计成本反映上游实际成本：OpenAI 账号由开关声明上游是否收取长上下文费率；
// 其它平台没有该开关（accountGate 为 nil），按官方阶梯计。分组开关只决定客户售价，
// 不参与成本判断。
func accountStatsLongContextPricingEnabled(accountGate *bool) bool {
	return accountGate == nil || *accountGate
}
