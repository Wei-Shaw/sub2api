package service

import "context"

// ChannelModelFilter 按渠道的调度前规则筛选公开模型，nil 表示不限制。
type ChannelModelFilter func(string) bool

// FilterIDs 保留公开别名和原顺序，不修改共享目录切片。
func (f ChannelModelFilter) FilterIDs(ids []string) []string {
	if f == nil {
		return ids
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if f(id) {
			out = append(out, id)
		}
	}
	return out
}

// ChannelModelFilter 只用于客户端目录，在分组筛选和默认模型补全后执行。
// 不改变账号模型缓存和管理端的映射候选项。
func (s *GatewayService) ChannelModelFilter(ctx context.Context, groupID *int64) ChannelModelFilter {
	if s == nil || groupID == nil {
		return nil
	}
	return s.channelService.modelListingFilter(ctx, *groupID)
}

func (s *ChannelService) modelListingFilter(ctx context.Context, groupID int64) ChannelModelFilter {
	if s == nil {
		return nil
	}
	lk, err := s.lookupGroupChannel(ctx, groupID)
	if err != nil || lk == nil || !lk.channel.RestrictModels {
		return nil
	}
	// upstream 计费依赖选中账号的映射，与调度前检查一致，留到逐账号调度时判断。
	if lk.channel.BillingModelSource == BillingModelSourceUpstream {
		return nil
	}
	return func(id string) bool {
		if lk.platform == PlatformAnthropic {
			id = normalizeClaudeCodeLongContextModel(id)
		}
		mapping := resolveMapping(lk, groupID, id)
		billed := billingModelForRestriction(mapping.BillingModelSource, id, mapping.MappedModel)
		return billed == "" || !checkRestricted(lk, groupID, billed)
	}
}
