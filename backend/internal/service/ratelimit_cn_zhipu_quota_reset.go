package service

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// zhipuQuotaResetPattern 匹配智谱 Coding Plan 额度耗尽 429 文案中的重置时刻。
// 实测文案（1308 五小时 / 1310 每周或每月上限）：
//
//	已达到 5 小时的使用上限。您的限额将在 2026-01-22 17:57:30 重置。
//	您已达到每周/每月使用上限，您的限额将在 2026-12-07 18:05:04 重置。
var zhipuQuotaResetPattern = regexp.MustCompile(`将在\s*(\d{4}-\d{2}-\d{2})\s+(\d{2}:\d{2}:\d{2})\s*重置`)

// zhipuQuotaResetLocation 是智谱文案时间的时区：北京时间且不带偏移。
// 用固定 +08:00 而非 Asia/Shanghai，避免依赖运行环境的 tzdata。
var zhipuQuotaResetLocation = time.FixedZone("UTC+8", 8*60*60)

// zhipuQuotaResetMaxAhead 是可信重置时刻的上限（月度窗口 + 余量），
// 超出视为异常文案，回退到快照冷却。
const zhipuQuotaResetMaxAhead = 35 * 24 * time.Hour

// parseZhipuQuotaResetTime 从智谱 429 响应（JSON error.message 或纯文本）中解析
// 上游声明的额度重置时刻；仅返回 (now, now+zhipuQuotaResetMaxAhead] 内的时间。
func parseZhipuQuotaResetTime(responseBody []byte, now time.Time) *time.Time {
	msg := extractUpstreamErrorMessage(responseBody)
	if strings.TrimSpace(msg) == "" {
		msg = string(responseBody)
	}
	m := zhipuQuotaResetPattern.FindStringSubmatch(msg)
	if m == nil {
		return nil
	}
	resetAt, err := time.ParseInLocation("2006-01-02 15:04:05", m[1]+" "+m[2], zhipuQuotaResetLocation)
	if err != nil || !resetAt.After(now) || resetAt.Sub(now) > zhipuQuotaResetMaxAhead {
		return nil
	}
	return &resetAt
}

// isZhipuQuotaExhausted429Body reports whether a Zhipu 429 response carries a
// quota-exhaustion error code (1308 5h limit or 1310 weekly/monthly limit).
// Transient frequency/overload codes (1302/1305) and fair-use pauses (1313) return false.
func isZhipuQuotaExhausted429Body(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	switch extractUpstreamErrorCode(body) {
	case "1308", "1310":
		return true
	}
	switch strings.TrimSpace(gjson.GetBytes(body, "code").String()) {
	case "1308", "1310":
		return true
	}
	return false
}

// cooldownZhipuQuotaToStatedReset 把智谱 Coding Plan 账号冷却到 429 文案声明的
// 额度重置时刻。快照只能取最早的窗口重置点，周/月额度耗尽时会在 5h 窗口重置后
// 过早恢复调度并再次 429（#9277）。仅在冷却成功持久化后返回 true；无可用时间或
// 写库失败时返回 false，由调用方回退到快照冷却。
func (s *RateLimitService) cooldownZhipuQuotaToStatedReset(ctx context.Context, account *Account, responseBody []byte) bool {
	if !account.IsZhipu() || !account.IsCodingPlan() {
		return false
	}
	resetAt := parseZhipuQuotaResetTime(responseBody, time.Now())
	if resetAt == nil {
		return false
	}
	s.notifyAccountSchedulingBlocked(account, *resetAt, "429")
	if err := s.accountRepo.SetRateLimited(ctx, account.ID, *resetAt); err != nil {
		slog.Warn("rate_limit_set_failed", "account_id", account.ID, "error", err)
		return false
	}
	slog.Info("zhipu_coding_plan_quota_reset_rate_limited",
		"account_id", account.ID,
		"platform", account.Platform,
		"reset_at", resetAt.UTC(),
	)
	return true
}
