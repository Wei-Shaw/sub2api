package repository

import (
	"fmt"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
)

// 使用记录「账号类型」筛选与「不计入账单」排除的 SQL 条件。
//
// 识别依据（2026-11-19 查证，勿凭印象改）：
//   - 管理员账户：users.role = 'admin'（backend/internal/domain/constants.go:15，
//     ent schema 里是 users.role，默认 'user'）；
//   - 检测账号：内部探针写的行，inbound_endpoint 以 "internal://" 开头 ——
//     智力检测 "internal://intelligence-check"（service/intelligence_check_usage.go:32）、
//     渠道监控直连探针 "internal://channel-monitor"（service/channel_monitor_usage.go:27）。
//     这类行没有真实用户，user_id / api_key_id 统一挂在「第一个管理员 + 专用 disabled Key」
//     名下（service/internal_usage_attribution.go）。
//
// 因此「检测账号」天然也满足「管理员账户」。为了让三档筛选互不重叠
// （真实用户 ∪ 检测账号 ∪ 管理员账户 = 全部记录），管理员那一档把检测行排除掉。
// 「不计入账单」的排除口径 = 管理员 ∪ 检测，与「真实用户」那一档完全同一套条件 ——
// 这样管理员在列表里看到的集合与账单实际计算的集合永远一致。
const (
	// internalProbeEndpointPrefix 是 LIKE 的模式串（检测行的 endpoint 前缀），
	// 与 service 里的两个常量保持同一前缀；改前缀要两边一起改。
	internalProbeEndpointPrefix = "internal://%"

	// adminUserExistsCondition 判断这一行的用户是不是管理员。
	// 用 EXISTS 而不是 users 子查询拼列表：沿用户主键做半连接，规划器能选反连接，
	// 不会因为管理员数量变化而改变执行计划。
	adminUserExistsCondition = "EXISTS (SELECT 1 FROM users u WHERE u.id = usage_logs.user_id AND u.role = 'admin')"
)

// appendUsageLogNonBillingExclusionConditions 加「不计入账单」的排除条件：
// 管理员账户与检测账号整行摘掉。
//
// 账单统计用它；列表的「真实用户」档也用同一套，保证两者是同一个集合。
func appendUsageLogNonBillingExclusionConditions(conditions []string, args []any) ([]string, []any) {
	conditions = append(conditions,
		"NOT "+adminUserExistsCondition,
		fmt.Sprintf("COALESCE(inbound_endpoint, '') NOT LIKE $%d", len(args)+1))
	args = append(args, internalProbeEndpointPrefix)
	return conditions, args
}

// appendUsageLogAccountTypeCondition 给明细列表加「账号类型」筛选条件。
// accountType 为空（不筛）时原样返回，一条 SQL 都不多加。
func appendUsageLogAccountTypeCondition(conditions []string, args []any, accountType string) ([]string, []any) {
	switch accountType {
	case usagestats.AccountTypeReal:
		conditions, args = appendUsageLogNonBillingExclusionConditions(conditions, args)
	case usagestats.AccountTypeDetection:
		conditions = append(conditions, fmt.Sprintf("COALESCE(inbound_endpoint, '') LIKE $%d", len(args)+1))
		args = append(args, internalProbeEndpointPrefix)
	case usagestats.AccountTypeAdmin:
		conditions = append(conditions,
			adminUserExistsCondition,
			fmt.Sprintf("COALESCE(inbound_endpoint, '') NOT LIKE $%d", len(args)+1))
		args = append(args, internalProbeEndpointPrefix)
	}
	return conditions, args
}
