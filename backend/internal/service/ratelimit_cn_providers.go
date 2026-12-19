package service

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/tidwall/gjson"
)

// 国产供应商（kimi/zhipu/deepseek）的响应式冷却辅助。
//
// 与 openai/anthropic 不同：
//   - 余额不足是「可恢复」状态（充值/检测恢复后自动重新调度），不能走 handleAuthError
//     永久置 status=error。这里改为 SetTempUnschedulable，由 CN 余额检测周期任务
//     （cn_provider_balance_check_service.go）在余额恢复后 ClearTempUnschedulable。
//   - Coding Plan 滚动窗口耗尽（429）的冷却终点应是真实的窗口重置时间（已由
//     CNProviderQuotaService 落入 account.Extra 快照），而非默认的秒级兜底。

// cnBalanceExtraSuffixLow 标记账号响应过「余额不足」，供余额检测任务区分
// 「确属余额不足」与「尚未探测」。
const cnBalanceExtraSuffixLow = "balance_low"

// cnBalanceLowReasonPrefix 是余额不足临时停调 reason 的稳定前缀。
// 周期余额检测任务据此识别「是我们停调的」并在余额恢复后安全清除——不会误清
// 其他子系统（阈值/限流/401）写入的临时停调。
const cnBalanceLowReasonPrefix = "cn_balance_low"

const kimiConcurrentRequestLimitMessage = "You've reached your concurrent request limit. Please wait for your ongoing requests to finish and try again."

const cnConcurrencyLimitReasonPrefix = "cn_concurrency_limit"

func isCNProviderConcurrencyLimit403(account *Account, upstreamMsg string) bool {
	return account != nil && account.Platform == PlatformKimi &&
		strings.TrimSpace(upstreamMsg) == kimiConcurrentRequestLimitMessage
}

// cnQuotaExhausted403ErrorType 是 Kimi Coding Plan 配额窗口耗尽的 403 错误类型。
// 与并发限制 403（见 isCNProviderConcurrencyLimit403）不同，这是 5h/weekly
// 窗口耗尽的限流信号：窗口到期后自动恢复，绝不能落入通用 403 升级计数
// （连续 3 次永久 SetError），必须按 429 口径冷却到真实窗口重置点。
const cnQuotaExhausted403ErrorType = "access_terminated_error"

// cnQuotaExhaustedReasonPrefix 是配额耗尽 403 临时停调 reason 的稳定前缀。
const cnQuotaExhaustedReasonPrefix = "cn_quota_exhausted"

// isCNProviderQuotaExhausted403 识别 CN 供应商配额窗口耗尽的 403。
// 先做廉价的文案子串匹配（usage limit / quota will reset），未命中再解析
// 响应体匹配结构化错误类型（Kimi 的 access_terminated_error），以兼容同族
// 供应商的文案变体。与并发限制文案互斥，两类信号不会误判。
// 仅限 Coding Plan 账号：滚动窗口快照（含重置时间）只有 Coding Plan 账号才有，
// 非 Coding Plan 账号的同类 403 语义不明（可能是需要升级套餐的硬上限），
// 应回退到通用 403 升级逻辑而非无限临时冷却。
func isCNProviderQuotaExhausted403(account *Account, responseBody []byte, upstreamMsg string) bool {
	if account == nil || !account.IsCNProvider() || !account.IsCodingPlan() {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(upstreamMsg))
	if strings.Contains(msg, "usage limit") || strings.Contains(msg, "quota will reset") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(gjson.GetBytes(responseBody, "error.type").String()), cnQuotaExhausted403ErrorType)
}

// handleCNProviderQuotaExhausted403 把 CN 供应商配额窗口耗尽的 403 按 429
// 同口径处理：有配额快照时冷却到最早的未来窗口重置点（SetRateLimited，
// 窗口过期后调度自动恢复）；快照缺失（额度探测尚未刷新）时兜底默认 403
// 冷却时长的临时停调，避免过度停调到数天后的窗口。无论哪条路径都不写
// 账号 error 状态。
func (s *RateLimitService) handleCNProviderQuotaExhausted403(
	ctx context.Context,
	account *Account,
	upstreamMsg string,
) {
	if s.cooldownCNProviderToQuotaSnapshotReset(ctx, account, cnQuotaExhaustedReasonPrefix, "cn_quota_exhausted_rate_limited") != nil {
		return
	}

	// upstreamMsg 由调用方（HandleUpstreamError）从同一响应体提取，此处直接复用；
	// 为空时仅存前缀，保证 reason 稳定可检索。
	reason := cnQuotaExhaustedReasonPrefix
	if msg := strings.TrimSpace(upstreamMsg); msg != "" {
		reason += ": " + msg
	}
	until := time.Now().Add(time.Duration(openAI403CooldownMinutesDefault) * time.Minute)
	s.setCNProviderTempUnschedulable(ctx, account, until, cnQuotaExhaustedReasonPrefix, reason, "cn_quota_exhausted_temp_unschedulable")
}

func (s *RateLimitService) handleCNProviderConcurrencyLimit403(
	ctx context.Context,
	account *Account,
) {
	s.apply429FallbackRateLimit(ctx, account, cnConcurrencyLimitReasonPrefix)
}

// cnBalanceLowReason 构造余额不足临时停调的 reason（带稳定前缀）。
func cnBalanceLowReason(upstreamMsg string) string {
	if upstreamMsg = strings.TrimSpace(upstreamMsg); upstreamMsg != "" {
		return cnBalanceLowReasonPrefix + ": " + upstreamMsg
	}
	return cnBalanceLowReasonPrefix + ": 余额不足，账号临时停调"
}

// cnProviderResponseIndicatesInsufficientBalance 通过响应体文案识别余额不足
// （智谱 payg 无独立余额端点，仅能靠响应文案识别）。
func cnProviderResponseIndicatesInsufficientBalance(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	s := strings.ToLower(string(body))
	return strings.Contains(s, "余额不足") ||
		strings.Contains(s, "insufficient balance") ||
		strings.Contains(s, "insufficient_credit") ||
		strings.Contains(s, "balance is not enough") ||
		strings.Contains(s, "no enough balance")
}

// cnFrequencyLimitQuotaGuardPercent 是「频率型 429」降级前必须通过的额度护栏：
// 快照里任一窗口用量达到该百分比，就不再按频控处理，仍冷却到窗口重置点。
// 快照最多滞后一个额度探测周期（默认 10 分钟），因此真实耗尽在极端情况下可能
// 被短暂降级成秒级冷却；5 秒后重试仍会拿到 429，下一轮探测刷新快照后自动纠正。
const cnFrequencyLimitQuotaGuardPercent = 90

// cnFrequencyLimitMarkers 是「请求频率/速率限制」类 429 的文案特征（小写比较）。
// 智谱实测文案：「您的账户已达到速率限制，请您控制请求频率」。
// 智谱平台过载（错误码 1305）的实测文案「该模型当前访问量过大，请您稍后再试」
// 与账号额度无关，同样按秒级冷却处理。
// Kimi（Moonshot）引擎过载的 429 文案「The engine is currently overloaded,
// please try again later」（type engine_overloaded_error）同理（#8371）。
var cnFrequencyLimitMarkers = []string{
	"速率限制",
	"请求频率",
	"访问频率",
	"请求过于频繁",
	"请求太频繁",
	"too many requests",
	"rate limit exceeded",
	"rate_limit_exceeded",
	"ratelimit exceeded",
	"访问量过大",
	"overloaded",
}

// cnQuotaExhaustionMarkers 是额度耗尽类文案；命中任一即认为 429 与额度有关，
// 绝不降级为短冷却（宁可多停调，也不要把真耗尽当成限频反复重试）。
var cnQuotaExhaustionMarkers = []string{
	"额度",
	"已用尽",
	"用完",
	"quota",
	"usage limit",
	"insufficient",
	"balance",
}

// cnProviderResponseIndicatesFrequencyLimit 通过响应体文案识别「请求频率/速率
// 限制」类 429 —— 它与滚动窗口的额度消耗无关，重试即可能成功，不该按额度
// 耗尽冷却到窗口结束。命中频控文案且不含任何额度类文案才算频控。
func cnProviderResponseIndicatesFrequencyLimit(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	s := strings.ToLower(string(body))
	matched := false
	for _, marker := range cnFrequencyLimitMarkers {
		if strings.Contains(s, marker) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	for _, marker := range cnQuotaExhaustionMarkers {
		if strings.Contains(s, marker) {
			return false
		}
	}
	return true
}

// zhipuModelOverloadCode 是智谱「模型级过载」的错误码 1305。
// 实测文案为「该模型当前访问量过大，请您稍后再试」，HTTP 状态可能在 429/529
// 之间摇摆，但语义相同：被限流的是这个模型，不是账号，也与账号额度无关。
const zhipuModelOverloadCode = "1305"

// zhipuModelOverloadCooldown 是模型级过载的冷却时长。上游恢复通常在分钟级，
// 所以只把该模型在账号上短暂移出候选，不写账号级 overload_until /
// rate_limit_reset_at——否则一次模型抖动会把账号上的所有模型一起停掉。
const zhipuModelOverloadCooldown = 2 * time.Minute

// zhipuModelOverloadReason 是模型级限流写入 extra.model_rate_limits 的 reason。
const zhipuModelOverloadReason = "zhipu_model_overload"

// cnProviderResponseIndicatesModelOverload 识别智谱模型级过载信号。
// 只认确定性信号：错误码 1305、error.type=overloaded_error，或实测文案
// 「该模型当前访问量过大」。配额类 429（rate_limit_error / 用量耗尽文案）不会命中。
func cnProviderResponseIndicatesModelOverload(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	if strings.TrimSpace(gjson.GetBytes(body, "error.code").String()) == zhipuModelOverloadCode {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(gjson.GetBytes(body, "error.type").String()), "overloaded_error") {
		return true
	}
	return strings.Contains(string(body), "该模型当前访问量过大")
}

// handleZhipuModelOverload 把智谱模型级过载落成「该模型在账号上的短冷却」。
// 返回 true 表示已写入；模型名缺失或写库失败时返回 false，调用方应 fail-open
// 或落回各自的兜底路径，而不是升级成账号级长冷却。
func (s *RateLimitService) handleZhipuModelOverload(
	ctx context.Context,
	account *Account,
	model string,
	upstreamStatus int,
) bool {
	if s == nil || s.accountRepo == nil || account == nil {
		return false
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return false
	}
	until := time.Now().Add(zhipuModelOverloadCooldown)
	if err := s.accountRepo.SetModelRateLimit(ctx, account.ID, model, until, zhipuModelOverloadReason); err != nil {
		slog.Warn("zhipu_model_overload_set_failed",
			"account_id", account.ID,
			"model", model,
			"upstream_status", upstreamStatus,
			"error", err,
		)
		return false
	}
	slog.Info("zhipu_model_overloaded",
		"account_id", account.ID,
		"model", model,
		"upstream_status", upstreamStatus,
		"until", until.UTC(),
	)
	return true
}

// cnProviderQuotaSnapshotNearExhausted 判断 Coding Plan 账号的滚动窗口用量快照
// 是否已接近耗尽（任一窗口 >= percent）。快照完全缺失（额度探测还没跑过或
// 解析失败）时返回 true：此时无法证明 429 与额度无关，保守沿用窗口冷却。
func cnProviderQuotaSnapshotNearExhausted(account *Account, percent float64) bool {
	if account == nil || len(account.Extra) == 0 {
		return true
	}
	provider := account.Platform
	suffixes := []string{cnExtraSuffix5hUsed, cnExtraSuffixWeeklyUsed}
	if cnQuotaHasMonthlyWindow(provider) {
		suffixes = append(suffixes, cnExtraSuffixMonthlyUsed)
	}
	seen := false
	for _, suffix := range suffixes {
		raw, ok := account.Extra[cnExtraKey(provider, suffix)]
		if !ok {
			continue
		}
		seen = true
		if schedulingPercentValue(raw) >= percent {
			return true
		}
	}
	return !seen
}

// handleCNProviderInsufficientBalance 把余额不足标记为可恢复的临时停调：
// 写入 balance_low 快照 + SetTempUnschedulable 一个余额检测周期，
// 由周期任务在余额恢复后清除。返回前已通知调度阻塞。
func (s *RateLimitService) handleCNProviderInsufficientBalance(
	ctx context.Context,
	account *Account,
	upstreamMsg string,
) {
	msg := cnBalanceLowReason(upstreamMsg)

	if err := s.accountRepo.UpdateExtra(ctx, account.ID, map[string]any{
		cnExtraKey(account.Platform, cnBalanceExtraSuffixLow): true,
	}); err != nil {
		slog.Warn("cn_balance_low_mark_failed", "account_id", account.ID, "error", err)
	}

	until := time.Now().Add(s.cnBalanceCooldownDuration())
	s.notifyAccountSchedulingBlocked(account, until, "cn_insufficient_balance")
	if err := s.accountRepo.SetTempUnschedulable(ctx, account.ID, until, msg); err != nil {
		slog.Warn("cn_balance_set_temp_unschedulable_failed", "account_id", account.ID, "error", err)
		return
	}
	slog.Info("cn_provider_insufficient_balance",
		"account_id", account.ID,
		"platform", account.Platform,
		"until", until.UTC(),
	)
}

// cnBalanceCooldownDuration 返回余额不足临时停调的持续时长（= 2× 余额检测周期，
// 默认 20 分钟）。周期任务会在余额恢复后提前清除，故此处只需保证冷却覆盖到下一次
// 周期检测即可。
func (s *RateLimitService) cnBalanceCooldownDuration() time.Duration {
	if s == nil {
		return cnBalanceCheckCooldown(nil)
	}
	return cnBalanceCheckCooldown(s.cfg)
}

// cnBalanceCheckCooldown 返回余额类冷却时长（= 2× 余额检测周期，默认周期 10 分钟）。
func cnBalanceCheckCooldown(cfg *config.Config) time.Duration {
	minutes := 10
	if cfg != nil {
		if cfgMin := cfg.Gateway.CNProviders.BalanceCheckIntervalMinutes; cfgMin > 0 {
			minutes = cfgMin
		}
	}
	cooldown := time.Duration(minutes) * time.Minute * 2
	if cooldown < time.Minute {
		cooldown = 10 * time.Minute
	}
	return cooldown
}

// cnProviderQuotaSnapshotReset 读取 Coding Plan 账号快照中最早一个仍在未来的窗口
// 重置时间（5h / weekly）。429 多数由 5h 滚动窗口触发，取较早的重置点可避免
// 把账号冷却到 weekly 重置（可达数天）的过度停调；如果确是 weekly 窗口耗尽，
// 周期额度探测刷新快照后阈值评估会再次停调到正确的时间点。
// 无快照或均已过期返回 nil。
func cnProviderQuotaSnapshotReset(account *Account, now time.Time) *time.Time {
	if account == nil || len(account.Extra) == 0 {
		return nil
	}
	switch {
	case account.IsOpenCodeGo():
	case account.IsCommandCode():
		// 有充值积分时上游跳过窗口检查，429 与窗口无关。
		if !commandCodeWindowsBinding(account.Extra) {
			return nil
		}
	case account.IsCNProvider() && account.IsCodingPlan():
	default:
		return nil
	}
	provider := account.Platform
	suffixes := []string{cnExtraSuffix5hReset, cnExtraSuffixWeeklyReset}
	if cnQuotaHasMonthlyWindow(provider) {
		suffixes = append(suffixes, cnExtraSuffixMonthlyReset)
	}
	var earliest *time.Time
	for _, suffix := range suffixes {
		t := parseSchedulingResetAt(account.Extra[cnExtraKey(provider, suffix)])
		if t == nil || !t.After(now) {
			continue
		}
		if earliest == nil || t.Before(*earliest) {
			earliest = t
		}
	}
	return earliest
}

// cooldownCNProviderToQuotaSnapshotReset 把账号冷却到配额快照中最早的未来窗口
// 重置点（SetRateLimited，窗口过期后调度自动恢复），供 429（OpenCodeGo /
// Coding Plan）与配额耗尽 403 共用。仅在冷却成功持久化后返回非 nil；
// 无快照或写库失败时返回 nil，由调用方落入各自的兜底逻辑（避免写库失败
// 时账号完全失去持久冷却）。
func (s *RateLimitService) cooldownCNProviderToQuotaSnapshotReset(ctx context.Context, account *Account, reason, logEvent string) *time.Time {
	until := cnProviderQuotaSnapshotReset(account, time.Now())
	if until == nil {
		return nil
	}
	s.notifyAccountSchedulingBlocked(account, *until, reason)
	if err := s.accountRepo.SetRateLimited(ctx, account.ID, *until); err != nil {
		slog.Warn("rate_limit_set_failed", "account_id", account.ID, "error", err)
		return nil
	}
	slog.Info(logEvent,
		"account_id", account.ID,
		"platform", account.Platform,
		"reset_at", until.UTC(),
	)
	return until
}

// setCNProviderTempUnschedulable 写临时停调（含调度层通知与日志），供 CN 403
// 各分支（并发限制、配额耗尽兜底）共用。告警 key 由 notifyReason 派生，保持
// 各分支既有日志 key 稳定（<prefix>_set_temp_unschedulable_failed）。
func (s *RateLimitService) setCNProviderTempUnschedulable(ctx context.Context, account *Account, until time.Time, notifyReason, storeReason, logEvent string) {
	s.notifyAccountSchedulingBlocked(account, until, notifyReason)
	if err := s.accountRepo.SetTempUnschedulable(ctx, account.ID, until, storeReason); err != nil {
		slog.Warn(notifyReason+"_set_temp_unschedulable_failed", "account_id", account.ID, "error", err)
		return
	}
	slog.Info(logEvent,
		"account_id", account.ID,
		"platform", account.Platform,
		"until", until.UTC(),
	)
}

// applyCNProviderReactive429 处理国产供应商的 429 响应。
// 返回 true 表示已处理（调用方应 return），false 表示未命中、继续走默认 429 逻辑。
func (s *RateLimitService) applyCNProviderReactive429(
	ctx context.Context,
	account *Account,
	headers http.Header,
	responseBody []byte,
	requestedModel string,
) bool {
	if account.IsOpenCodeGo() {
		if s.cooldownCNProviderToQuotaSnapshotReset(ctx, account, "429", "opencode_go_rate_limited") != nil {
			return true
		}
		if resetAt := parseOpenAIRateLimitResetTime(responseBody); resetAt != nil {
			resetTime := time.Unix(*resetAt, 0)
			s.notifyAccountSchedulingBlocked(account, resetTime, "429")
			if err := s.accountRepo.SetRateLimited(ctx, account.ID, resetTime); err != nil {
				slog.Warn("rate_limit_set_failed", "account_id", account.ID, "error", err)
				return true
			}
			slog.Info("opencode_go_rate_limited",
				"account_id", account.ID,
				"platform", account.Platform,
				"reset_at", resetTime,
			)
			return true
		}
		return false
	}
	if !account.IsCNProvider() {
		return false
	}
	// 0) 智谱模型级过载（1305）：上游单个模型瞬时容量不足，按模型级短冷却。
	// 不能落到下面的窗口冷却——那会把「模型忙」误伤成「额度耗尽」，线上出现过
	// 一次 1305 把账号按 weekly 重置停调 3 天的案例。
	if account.Platform == PlatformZhipu && cnProviderResponseIndicatesModelOverload(responseBody) {
		s.handleZhipuModelOverload(ctx, account, requestedModel, http.StatusTooManyRequests)
		return true
	}
	// 1) 余额不足文案：可恢复临时停调（含智谱 payg 这类无余额端点的场景）。
	if cnProviderResponseIndicatesInsufficientBalance(responseBody) {
		s.handleCNProviderInsufficientBalance(ctx, account, extractUpstreamErrorMessage(responseBody))
		return true
	}
	// 2) 智谱 Coding Plan 额度耗尽（1308/1310）文案自带重置时刻：直接冷却到该时刻，
	// 解析失败或写库失败时回退到下面的快照冷却。
	if s.cooldownZhipuQuotaToStatedReset(ctx, account, responseBody) {
		return true
	}
	// 3) 频率型 429（"速率限制"/"请求频率"）：与滚动窗口额度无关，交给默认 429
	// 兜底使用秒级冷却（管理端可配，默认 5s）。否则一次并发突发会把账号冷却到
	// 5h 窗口结束（实测 1.5~4.8 小时），把「限频」误伤成「额度耗尽」。
	// 护栏：快照显示窗口用量已接近耗尽时不降级，仍按窗口冷却（见
	// cnProviderQuotaSnapshotNearExhausted）。
	if account.IsCodingPlan() &&
		cnProviderResponseIndicatesFrequencyLimit(responseBody) &&
		!cnProviderQuotaSnapshotNearExhausted(account, cnFrequencyLimitQuotaGuardPercent) {
		slog.Info("cn_coding_plan_frequency_429",
			"account_id", account.ID,
			"platform", account.Platform,
			"handling", "short_429_cooldown",
		)
		return false
	}
	// 4) Coding Plan 窗口耗尽：冷却到快照中最早的窗口重置点（见
	// cnProviderQuotaSnapshotReset：429 多由 5h 窗口触发，取较早点避免过度停调）。
	if account.IsCodingPlan() &&
		s.cooldownCNProviderToQuotaSnapshotReset(ctx, account, "429", "cn_coding_plan_rate_limited") != nil {
		return true
	}
	return false
}
