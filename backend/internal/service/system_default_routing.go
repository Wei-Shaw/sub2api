package service

import (
	"sort"
	"strings"
)

// 「全部分组」的候选排序与策略（2026-11-13 主人要求）。
//
// 客户原文：「支持智能切换、分组策略的功能（仅针对"全部分组"）……分组策略的意思是，
// 可以选择低倍率优先、高倍率优先这两种选项，以低倍率优先为例，当某个模型有多个分组、
// 多个倍率的分组绑定的情况下，优先调用低倍率的分组。」
//
// 这个文件只做"排序与筛选"这一件事，**不碰请求链路**：
// 真正接进网关之前，后台可以先用预览接口看到"某个模型现在会依次落到哪些分组"，
// 免得口径没确认就把最热的调度路径改了。
const (
	// GroupStrategyLowestRate 低倍率优先（默认）。
	GroupStrategyLowestRate = "lowest_rate"
	// GroupStrategyHighestRate 高倍率优先（留给以后做"先跑满贵的额度"之类玩法）。
	GroupStrategyHighestRate = "highest_rate"
)

// NormalizeGroupStrategy 归一化分组策略。
//
// 认不出来的一律按默认（低倍率优先）：策略是路由的输入，不能因为某个客户端
// 传了个拼错的字符串就把请求卡住 —— 宁可走默认，也不要让用户看到 500。
func NormalizeGroupStrategy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case GroupStrategyHighestRate, "highest", "high", "high_rate", "rate_desc":
		return GroupStrategyHighestRate
	default:
		return GroupStrategyLowestRate
	}
}

// SystemDefaultRoutingCandidate 是"这个模型在这个成员分组上会被收多少倍率"的一条候选。
type SystemDefaultRoutingCandidate struct {
	GroupID   int64
	GroupName string
	Platform  string
	// RateMultiplier 是该模型在这个分组的**实际**倍率（命中逐模型倍率就取它，否则取分组统一倍率）。
	RateMultiplier float64
	// ModelRateOverride 表示这个实际倍率来自逐模型配置（而不是分组统一倍率）。
	ModelRateOverride bool
	// SupportsModel 表示这个分组看起来支持该模型（当前口径：分组模型白名单允许）。
	// 渠道定价里的模型限制不在这里判断 —— 它由现有的 checkChannelPricingRestriction
	// 在调度前拦，接路由时"被它拦下"要当成"换下一个候选"。
	SupportsModel bool
}

// SystemDefaultRoutingCandidates 把成员分组转成候选（**包含**不支持该模型的分组）。
//
// 包含不支持的，是为了后台预览能把"为什么不选它"讲清楚；真正排队时用
// OrderSystemDefaultRoutingCandidates 过滤掉。
func SystemDefaultRoutingCandidates(members []Group, model string) []SystemDefaultRoutingCandidate {
	if len(members) == 0 {
		return nil
	}
	model = strings.TrimSpace(model)
	out := make([]SystemDefaultRoutingCandidate, 0, len(members))
	for i := range members {
		group := &members[i]
		rate := group.EffectiveRateMultiplier(model)
		_, overridden := group.ModelRateMultiplierFor(model)
		out = append(out, SystemDefaultRoutingCandidate{
			GroupID:           group.ID,
			GroupName:         group.Name,
			Platform:          group.Platform,
			RateMultiplier:    rate,
			ModelRateOverride: overridden,
			SupportsModel:     group.ModelAllowlist.Allows(model),
		})
	}
	return out
}

// OrderSystemDefaultRoutingCandidates 只保留支持该模型的候选，并按策略排序。
//
// 排序规则：先按倍率（默认从低到高），**倍率相同再按分组 ID 升序**。
// 那个 tie-break 不是凑数：没有它，同一个请求两次可能落到不同分组，
// 客户看到的是"同样的调用忽快忽慢、扣费忽多忽少"，属于最难查的一类问题。
func OrderSystemDefaultRoutingCandidates(candidates []SystemDefaultRoutingCandidate, strategy string) []SystemDefaultRoutingCandidate {
	if len(candidates) == 0 {
		return nil
	}
	ordered := make([]SystemDefaultRoutingCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.SupportsModel {
			ordered = append(ordered, candidate)
		}
	}
	highestFirst := NormalizeGroupStrategy(strategy) == GroupStrategyHighestRate
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].RateMultiplier != ordered[j].RateMultiplier {
			if highestFirst {
				return ordered[i].RateMultiplier > ordered[j].RateMultiplier
			}
			return ordered[i].RateMultiplier < ordered[j].RateMultiplier
		}
		return ordered[i].GroupID < ordered[j].GroupID
	})
	return ordered
}
