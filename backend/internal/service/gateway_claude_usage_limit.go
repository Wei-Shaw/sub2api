package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

const GatewayFailureReasonClaudeFiveHourLimit GatewayFailureReason = "claude_subscription_5h_limit"

// claudeFiveHourLimitResetKey is the account extra field holding the reset time
// of the last confirmed five-hour rejection.
const claudeFiveHourLimitResetKey = "claude_subscription_5h_limit_reset"

// ErrClaudeFiveHourLimit indicates that the selected model's subscription pool
// is cooling down after confirmed five-hour quota rejections.
var ErrClaudeFiveHourLimit = errors.New("five-hour usage limit reached for Claude subscription")

func claudeSubscriptionFailureReason(account *Account, status int, headers http.Header) GatewayFailureReason {
	if status != http.StatusTooManyRequests || account == nil || !account.IsAnthropicOAuthOrSetupToken() {
		return ""
	}
	// The aggregate reset time alone does not identify which window was hit.
	for _, window := range []string{"7d", "7d_oi"} {
		if isAnthropicWindowRejected(headers, window) || isAnthropicWindowExceeded(headers, window) {
			return ""
		}
	}
	claim := strings.ToLower(strings.TrimSpace(headers.Get("anthropic-ratelimit-unified-representative-claim")))
	if claim != "" && claim != "five_hour" {
		return ""
	}
	windowStatus := strings.ToLower(strings.TrimSpace(headers.Get("anthropic-ratelimit-unified-5h-status")))
	if windowStatus == "allowed" || windowStatus == "allowed_warning" {
		return ""
	}
	if windowStatus == "rejected" || isAnthropicWindowExceeded(headers, "5h") ||
		(claim == "five_hour" && strings.EqualFold(strings.TrimSpace(headers.Get("anthropic-ratelimit-unified-status")), "rejected")) {
		return GatewayFailureReasonClaudeFiveHourLimit
	}
	return ""
}

// Bind the reason to the actual scheduler reset so a later, unrelated rate
// limit does not inherit a five-hour diagnosis.
func (s *RateLimitService) recordClaudeFiveHourCooldown(ctx context.Context, account *Account, headers http.Header, resetAt, now time.Time) {
	if claudeSubscriptionFailureReason(account, http.StatusTooManyRequests, headers) != GatewayFailureReasonClaudeFiveHourLimit {
		return
	}
	windowReset, ok := parseAnthropicWindowReset(headers, "5h", now)
	if !ok {
		windowReset, ok = parseAnthropicAggregateReset(headers, now)
	}
	if !ok || !resetAt.Equal(windowReset) || resetAt.After(now.Add(6*time.Hour)) {
		return
	}
	if err := s.accountRepo.UpdateExtra(ctx, account.ID, map[string]any{claudeFiveHourLimitResetKey: resetAt.Unix()}); err != nil {
		slog.Warn("anthropic_5h_limit_reason_persist_failed", "account_id", account.ID, "error", err)
	}
}

func hasClaudeFiveHourCooldown(account *Account, now time.Time) bool {
	if !account.IsAnthropicOAuthOrSetupToken() || account.RateLimitResetAt == nil || !account.RateLimitResetAt.After(now) {
		return false
	}
	reset := time.Unix(int64(parseExtraFloat64(account.Extra[claudeFiveHourLimitResetKey])), 0)
	return reset.Equal(*account.RateLimitResetAt)
}

// explainClaudeSelectionFailure runs only after selection fails. The normal
// scheduler query omits accounts already on cooldown, so use the persistent
// candidate query and require evidence for every account that could serve the
// model before attributing the failure to this subscription limit.
func (s *GatewayService) explainClaudeSelectionFailure(ctx context.Context, err error, groupID *int64, platform, model string, mixed bool, excludedIDs map[int64]struct{}) error {
	if platform != PlatformAnthropic || model == "" || len(excludedIDs) != 0 || s.accountRepo == nil || !errors.Is(err, ErrNoAvailableAccounts) {
		return err
	}
	platforms := []string{platform}
	if mixed {
		platforms = append(platforms, PlatformAntigravity)
	}
	simple := s.cfg != nil && s.cfg.RunMode == config.RunModeSimple
	queryGroupID := groupID
	if simple && (!mixed || s.schedulerSnapshot != nil) {
		queryGroupID = nil
	}
	accounts, lookupErr := s.accountRepo.ListModelAvailabilityCandidates(ctx, queryGroupID, platforms, simple && queryGroupID == nil)
	if lookupErr != nil {
		return err
	}
	now := time.Now()
	found := false
	checkChannel := s.needsUpstreamChannelRestrictionCheck(ctx, groupID)
	for i := range accounts {
		account := &accounts[i]
		if account.AutoPauseOnExpired && account.ExpiresAt != nil && !now.Before(*account.ExpiresAt) {
			continue
		}
		if !s.isAccountAllowedForPlatform(account, platform, mixed) || !s.isModelSupportedByAccountWithContext(ctx, account, model) {
			continue
		}
		if checkChannel && s.isUpstreamModelRestrictedByChannel(ctx, *groupID, account, model) {
			continue
		}
		if !hasClaudeFiveHourCooldown(account, now) {
			return err
		}
		found = true
	}
	if !found {
		return err
	}
	return fmt.Errorf("%w: %w", ErrClaudeFiveHourLimit, err)
}
