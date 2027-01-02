package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
)

// ObservedRateLimit identifies the cooldown on the account loaded before an
// upstream request. The UI uses the same identity to reject late responses.
type ObservedRateLimit struct {
	AccountID   int64     `json:"account_id"`
	Platform    string    `json:"platform"`
	AccountType string    `json:"account_type"`
	LimitedAt   time.Time `json:"rate_limited_at"`
	ResetAt     time.Time `json:"rate_limit_reset_at"`
}

type rateLimitRecoveryRepository interface {
	ClearRateLimitIfObserved(context.Context, ObservedRateLimit) (bool, error)
}

func hasRemainingQuota(usedPercent float64) bool {
	return usedPercent >= 0 && usedPercent < 100
}

// Callers must establish recovery from a fresh, provider-specific signal.
// Never fall back to the broad admin reset: overload, model limits and
// temporary scheduling blocks are independent of the account quota.
func clearObservedRateLimit(ctx context.Context, repo AccountRepository, account *Account) *ObservedRateLimit {
	if account == nil || account.IsShadow() || account.RateLimitedAt == nil || account.RateLimitResetAt == nil ||
		ctx.Err() != nil || adminaccess.RestrictedFromContext(ctx) != nil {
		return nil
	}
	recovery, ok := repo.(rateLimitRecoveryRepository)
	if !ok {
		return nil
	}
	observed := ObservedRateLimit{
		AccountID: account.ID, Platform: account.Platform, AccountType: account.Type,
		LimitedAt: *account.RateLimitedAt, ResetAt: *account.RateLimitResetAt,
	}
	cleared, err := recovery.ClearRateLimitIfObserved(ctx, observed)
	if err != nil {
		slog.Warn("account_rate_limit_recovery_failed", "account_id", account.ID, "platform", account.Platform, "error", err)
		return nil
	}
	if !cleared {
		return nil
	}
	return &observed
}

// The Claude usage endpoint reports quota, not request throughput. Only
// reconcile a cooldown attributable to a known 5h or weekly quota window.
func anthropicQuotaRecovered(account *Account, resp *ClaudeUsageResponse, now time.Time) bool {
	if account.Platform != PlatformAnthropic || account.Type != AccountTypeOAuth || resp == nil ||
		account.RateLimitResetAt == nil || !account.RateLimitResetAt.After(now) {
		return false
	}
	for _, window := range []ClaudeUsageWindow{resp.FiveHour, resp.SevenDay} {
		reset, err := parseTime(window.ResetsAt)
		if err != nil || !reset.After(now) || !window.reported || !hasRemainingQuota(window.Utilization) {
			return false
		}
	}
	until := account.RateLimitResetAt.Unix()
	fiveHour := account.SessionWindowEnd != nil && account.SessionWindowEnd.Unix() == until &&
		(account.SessionWindowStatus == "rejected" || parseExtraFloat64(account.Extra["session_window_utilization"]) >= 1)
	weekly := int64(parseExtraFloat64(account.Extra["passive_usage_7d_reset"])) == until &&
		parseExtraFloat64(account.Extra["passive_usage_7d_utilization"]) >= 1
	return fiveHour || weekly
}

// Antigravity returns per-group windows. Require an exhausted window observed
// during this cooldown with the same reset time, and a complete, healthy
// replacement for all previously observed groups.
func antigravityQuotaRecovered(account *Account, old *antigravityUsageCache, fresh *UsageInfo, now time.Time) bool {
	if account.Platform != PlatformAntigravity || account.Type != AccountTypeOAuth ||
		account.RateLimitedAt == nil || account.RateLimitResetAt == nil || old.timestamp.Before(*account.RateLimitedAt) ||
		old.usageInfo == nil || fresh == nil || fresh.IsForbidden || fresh.Error != "" || fresh.ErrorCode != "" {
		return false
	}
	healthy := make(map[string]bool)
	for _, group := range fresh.AntigravityQuotaGroups {
		if group == nil || group.Key == "" {
			return false
		}
		var short, weekly bool
		for _, window := range group.Windows {
			if window == nil || window.ResetsAt == nil || !window.ResetsAt.After(now) ||
				!hasRemainingQuota(window.Utilization) {
				return false
			}
			short = short || window.Window == "5h"
			weekly = weekly || window.Window == "weekly"
		}
		if !short || !weekly {
			return false
		}
		healthy[group.Key] = true
	}
	for _, model := range fresh.AntigravityQuota {
		if model == nil || !hasRemainingQuota(model.Utilization) {
			return false
		}
	}
	matched := false
	for _, group := range old.usageInfo.AntigravityQuotaGroups {
		if group == nil || !healthy[group.Key] {
			return false
		}
		for _, window := range group.Windows {
			if window != nil && (window.Window == "5h" || window.Window == "weekly") &&
				window.Utilization >= 100 && window.ResetsAt != nil && window.ResetsAt.Unix() == account.RateLimitResetAt.Unix() {
				matched = true
			}
		}
	}
	return matched
}
