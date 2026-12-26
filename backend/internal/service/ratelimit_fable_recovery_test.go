//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 上游 7d_oi 窗口耗尽会给账号写入 model_rate_limits["claude-fable-5"]，冷却到窗口重置时间。
// 如果期间用户用重置卡让上游额度提前归零，本地原本没有任何撤销路径：请求一直在本地
// 被判为 model_rate_limited，直到旧的 rate_limit_reset_at 到期为止。
//
// 下面锁定恢复规则：只有上游**明确**回报 7d_oi 用量回落到耗尽线以下、且已有记录来自
// 窗口耗尽时，才按单 key 撤销；缺失数据、积分不足、窗口仍被拒、以及其它模型都不受影响。

type fableRecoveryRepo struct {
	sessionWindowMockRepo
	clearedScopes []string
	clearErr      error
	accountClear  bool
}

func (r *fableRecoveryRepo) ClearModelRateLimit(_ context.Context, _ int64, scope string) error {
	r.clearedScopes = append(r.clearedScopes, scope)
	return r.clearErr
}

func (r *fableRecoveryRepo) ClearAnthropicOAuthRateLimitIfObserved(_ context.Context, _ int64, _, _ time.Time) (bool, error) {
	return r.accountClear, nil
}

func newFableRecoveryAccount(reason string, extraLimits map[string]any) *Account {
	limits := map[string]any{
		anthropicFableRateLimitKey: map[string]any{
			"rate_limited_at":     time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
			"rate_limit_reset_at": time.Now().Add(3 * 24 * time.Hour).UTC().Format(time.RFC3339),
			"reason":              reason,
		},
	}
	for scope, payload := range extraLimits {
		limits[scope] = payload
	}
	return &Account{
		ID:       42,
		Platform: PlatformAnthropic,
		Type:     AccountTypeOAuth,
		Extra:    map[string]any{modelRateLimitsKey: limits},
	}
}

func fableUsageHeaders(utilization string, rejected bool) http.Header {
	headers := http.Header{}
	headers.Set("anthropic-ratelimit-unified-5h-status", "allowed")
	if rejected {
		headers.Set("anthropic-ratelimit-unified-7d_oi-status", "rejected")
	}
	if utilization != "" {
		headers.Set("anthropic-ratelimit-unified-7d_oi-utilization", utilization)
	}
	headers.Set("anthropic-ratelimit-unified-7d_oi-reset", strconv.FormatInt(time.Now().Add(7*24*time.Hour).Unix(), 10))
	return headers
}

func TestPassiveUsageClearsExhaustedFableLimitAfterQuotaReset(t *testing.T) {
	ctx := context.Background()
	repo := &fableRecoveryRepo{}
	svc := &RateLimitService{accountRepo: repo}
	account := newFableRecoveryAccount(anthropicFableWindowReason, nil)

	require.True(t, account.isModelRateLimitedWithContext(ctx, "claude-fable-5-2"),
		"前提：窗口耗尽后 Fable 请求被本地拦截")

	// 重置卡生效：上游回报该窗口 0%。
	svc.samplePassiveUsageFromHeaders(ctx, account, fableUsageHeaders("0", false))

	require.Equal(t, []string{anthropicFableRateLimitKey}, repo.clearedScopes,
		"必须只按 claude-fable-5 这一个 scope 撤销")
	require.False(t, account.isModelRateLimitedWithContext(ctx, "claude-fable-5-2"),
		"本实例的账号快照要同步解除，否则当前实例仍会继续跳过该账号")
}

func TestPassiveUsageKeepsFableLimitWhenUtilizationMissing(t *testing.T) {
	ctx := context.Background()
	repo := &fableRecoveryRepo{}
	svc := &RateLimitService{accountRepo: repo}
	account := newFableRecoveryAccount(anthropicFableWindowReason, nil)

	// 缺失不等于 0：上游没给 7d_oi 用量时不得撤销。
	svc.samplePassiveUsageFromHeaders(ctx, account, fableUsageHeaders("", false))

	require.Empty(t, repo.clearedScopes)
	require.True(t, account.isModelRateLimitedWithContext(ctx, "claude-fable-5-2"))
}

func TestPassiveUsageKeepsFableLimitWhileWindowStillRejected(t *testing.T) {
	ctx := context.Background()
	repo := &fableRecoveryRepo{}
	svc := &RateLimitService{accountRepo: repo}
	account := newFableRecoveryAccount(anthropicFableWindowReason, nil)

	// 窗口仍是 rejected 时，即使 utilization 因为口径差异低于 1.0 也不能撤销。
	svc.samplePassiveUsageFromHeaders(ctx, account, fableUsageHeaders("0.5", true))

	require.Empty(t, repo.clearedScopes)
	require.True(t, account.isModelRateLimitedWithContext(ctx, "claude-fable-5-2"))
}

func TestPassiveUsageKeepsFableLimitWhenUtilizationStillHigh(t *testing.T) {
	ctx := context.Background()
	repo := &fableRecoveryRepo{}
	svc := &RateLimitService{accountRepo: repo}
	account := newFableRecoveryAccount(anthropicFableWindowReason, nil)

	svc.samplePassiveUsageFromHeaders(ctx, account, fableUsageHeaders("0.98", false))

	require.Empty(t, repo.clearedScopes, "利用率仍接近耗尽线时不撤销")
}

func TestPassiveUsageKeepsCreditsRequiredLimit(t *testing.T) {
	ctx := context.Background()
	repo := &fableRecoveryRepo{}
	svc := &RateLimitService{accountRepo: repo}
	account := newFableRecoveryAccount(anthropicFableCreditsRequiredReason, nil)

	// 积分不足（credits required）与窗口耗尽语义不同，不能被窗口用量顺手清掉。
	svc.samplePassiveUsageFromHeaders(ctx, account, fableUsageHeaders("0", false))

	require.Empty(t, repo.clearedScopes)
	require.True(t, account.isModelRateLimitedWithContext(ctx, "claude-fable-5-2"))
}

func TestPassiveUsageKeepsOtherModelLimitsWhenRecoveringFable(t *testing.T) {
	ctx := context.Background()
	repo := &fableRecoveryRepo{}
	svc := &RateLimitService{accountRepo: repo}
	otherLimit := map[string]any{
		"rate_limited_at":     time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
		"rate_limit_reset_at": time.Now().Add(6 * time.Hour).UTC().Format(time.RFC3339),
		"reason":              anthropicFableWindowReason,
	}
	account := newFableRecoveryAccount(anthropicFableWindowReason, map[string]any{
		"claude-opus-4-1": otherLimit,
	})

	svc.samplePassiveUsageFromHeaders(ctx, account, fableUsageHeaders("0", false))

	require.Equal(t, []string{anthropicFableRateLimitKey}, repo.clearedScopes)
	require.False(t, account.isRateLimitActiveForKey(anthropicFableRateLimitKey))
	require.True(t, account.isRateLimitActiveForKey("claude-opus-4-1"),
		"其它模型的限流必须原样保留")
}

func TestPassiveUsageKeepsLimitWhenClearFails(t *testing.T) {
	ctx := context.Background()
	repo := &fableRecoveryRepo{clearErr: errors.New("db unavailable")}
	svc := &RateLimitService{accountRepo: repo}
	account := newFableRecoveryAccount(anthropicFableWindowReason, nil)

	svc.samplePassiveUsageFromHeaders(ctx, account, fableUsageHeaders("0", false))

	require.Equal(t, []string{anthropicFableRateLimitKey}, repo.clearedScopes)
	require.True(t, account.isModelRateLimitedWithContext(ctx, "claude-fable-5-2"),
		"写库失败时不能只改内存快照，否则本实例放行而调度快照仍拦截")
}

// Passive projection also receives cached API values. Only the fresh-fetch
// boundary can establish the observation needed to lift a model cooldown.
func TestSyncActiveToPassiveKeepsFableLimitWithoutFreshObservation(t *testing.T) {
	ctx := context.Background()
	repo := &fableRecoveryRepo{}
	svc := &AccountUsageService{accountRepo: repo}

	t.Run("api reports recovery", func(t *testing.T) {
		account := newFableRecoveryAccount(anthropicFableWindowReason, nil)
		usage := &UsageInfo{SevenDayFable: &UsageProgress{Utilization: 3}}

		svc.syncActiveToPassive(ctx, account, usage)

		require.Empty(t, repo.clearedScopes, "a projection of a potentially cached response cannot recover a cooldown")
		require.True(t, account.isRateLimitActiveForKey(anthropicFableRateLimitKey))
	})

	t.Run("api omits the fable window", func(t *testing.T) {
		repo.clearedScopes = nil
		account := newFableRecoveryAccount(anthropicFableWindowReason, nil)
		usage := &UsageInfo{SevenDayFable: nil}

		svc.syncActiveToPassive(ctx, account, usage)

		require.Empty(t, repo.clearedScopes, "上游未下发该窗口时不能当成 0")
		require.True(t, account.isRateLimitActiveForKey(anthropicFableRateLimitKey))
	})
}

func anthropicUsageResponse(t *testing.T, raw string) *ClaudeUsageResponse {
	t.Helper()
	var response ClaudeUsageResponse
	require.NoError(t, json.Unmarshal([]byte(raw), &response))
	return &response
}

func TestRecoverAnthropicOAuthAccountRateLimitRequiresExplicitRecoveredWindows(t *testing.T) {
	limitedAt := time.Now().Add(-time.Hour)
	resetAt := time.Now().Add(24 * time.Hour)
	account := &Account{
		ID:               42,
		Platform:         PlatformAnthropic,
		Type:             AccountTypeOAuth,
		RateLimitedAt:    &limitedAt,
		RateLimitResetAt: &resetAt,
	}
	repo := &fableRecoveryRepo{accountClear: true}

	response := anthropicUsageResponse(t, `{"five_hour":{"utilization":0},"seven_day":{"utilization":0}}`)
	require.True(t, recoverAnthropicOAuthAccountRateLimit(t.Context(), repo, account, response))
	require.Nil(t, account.RateLimitedAt)
	require.Nil(t, account.RateLimitResetAt)

	for name, raw := range map[string]string{
		"missing five hour":          `{"seven_day":{"utilization":0}}`,
		"missing seven day":          `{"five_hour":{"utilization":0}}`,
		"null five hour":             `{"five_hour":null,"seven_day":{"utilization":0}}`,
		"null seven day":             `{"five_hour":{"utilization":0},"seven_day":null}`,
		"null five hour utilization": `{"five_hour":{"utilization":null},"seven_day":{"utilization":0}}`,
		"null seven day utilization": `{"five_hour":{"utilization":0},"seven_day":{"utilization":null}}`,
		"five hour still exhausted":  `{"five_hour":{"utilization":100},"seven_day":{"utilization":0}}`,
		"seven day still exhausted":  `{"five_hour":{"utilization":0},"seven_day":{"utilization":100}}`,
	} {
		t.Run(name, func(t *testing.T) {
			limitedAt := time.Now().Add(-time.Hour)
			resetAt := time.Now().Add(24 * time.Hour)
			account := &Account{ID: 42, Platform: PlatformAnthropic, Type: AccountTypeOAuth, RateLimitedAt: &limitedAt, RateLimitResetAt: &resetAt}
			require.False(t, recoverAnthropicOAuthAccountRateLimit(t.Context(), repo, account, anthropicUsageResponse(t, raw)))
			require.NotNil(t, account.RateLimitResetAt)
		})
	}
}

func TestRecoverAnthropicOAuthAccountRateLimitDoesNotClearNewerGeneration(t *testing.T) {
	limitedAt := time.Now().Add(-time.Hour)
	resetAt := time.Now().Add(24 * time.Hour)
	account := &Account{
		ID:               42,
		Platform:         PlatformAnthropic,
		Type:             AccountTypeOAuth,
		RateLimitedAt:    &limitedAt,
		RateLimitResetAt: &resetAt,
	}
	repo := &fableRecoveryRepo{accountClear: false}

	require.False(t, recoverAnthropicOAuthAccountRateLimit(t.Context(), repo, account,
		anthropicUsageResponse(t, `{"five_hour":{"utilization":0},"seven_day":{"utilization":0}}`)))
	require.NotNil(t, account.RateLimitedAt)
	require.NotNil(t, account.RateLimitResetAt)
}
