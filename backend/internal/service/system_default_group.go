package service

import "strings"

// 「全部分组」是系统托管的底层默认分组（2026-11-13 主人要求）。
//
// 三条硬约束，全部在这个文件里集中表达，避免各处各写一份判断：
//  1. **删不掉**：别的分组都删了它也要在（删除入口在 admin_group.go 的 deleteGroup 里挡）；
//  2. **自动聚合**：只收「余额计费(standard) + 公开(非专属) + active」的分组。
//     订阅型分组不进 —— 订阅走的是另一套额度口径（按天/按月限额），
//     混进按余额扣费的聚合里会把订阅额度算成余额扣费；
//  3. **自己不进成员列表**：否则会出现"全部分组路由到全部分组"的死循环。
const SystemDefaultGroupName = "全部分组"

// isSystemDefaultGroupMember 判断 candidate 是否属于「全部分组」聚合的成员。
//
// umbrellaID <= 0 表示调用方拿不到全部分组自己的 ID（例如冷启动扫描），
// 这时只跳过 is_system_default 标记为真的行，行为等价。
func isSystemDefaultGroupMember(candidate *Group, umbrellaID int64) bool {
	if candidate == nil || candidate.ID <= 0 {
		return false
	}
	if candidate.IsSystemDefault {
		return false
	}
	if umbrellaID > 0 && candidate.ID == umbrellaID {
		return false
	}
	if !candidate.IsActive() {
		return false
	}
	if candidate.IsExclusive {
		return false
	}
	return normalizeSubscriptionType(candidate.SubscriptionType) == SubscriptionTypeStandard
}

// SystemDefaultGroupMembers 从候选分组里挑出「全部分组」的成员，保持传入顺序。
//
// 为什么是「从候选里挑」而不是在数据库里写死一张成员表：
// 主人明确要求"自动关联所有当前已创建的分组"。存成成员表就会出现
// 「新建了分组但忘了加进去」的幽灵问题，而且删分组还得维护级联。
// 运行时按条件过滤，新建的余额公开分组下一分钟就自动可用。
func SystemDefaultGroupMembers(candidates []Group, umbrellaID int64) []Group {
	if len(candidates) == 0 {
		return nil
	}
	members := make([]Group, 0, len(candidates))
	for i := range candidates {
		if isSystemDefaultGroupMember(&candidates[i], umbrellaID) {
			members = append(members, candidates[i])
		}
	}
	return members
}

// normalizeSubscriptionType 把空值当成 standard。
//
// 数据库对 subscription_type 有 NOT NULL DEFAULT 'standard'，正常不会为空；
// 但聚合判断宁可从宽：空值当成余额计费（老分组的实际语义），
// 万一真出现空值，用户至少不会因为这个分组莫名消失。
func normalizeSubscriptionType(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return SubscriptionTypeStandard
	}
	return trimmed
}
