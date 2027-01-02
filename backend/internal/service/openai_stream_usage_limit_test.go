//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestOpenAIStreamUsageLimitStatus(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame string
		want  int
	}{
		{"failed code", `{"type":"response.failed","response":{"error":{"code":"usage_limit_reached"}}}`, http.StatusTooManyRequests},
		{"bare error type", `{"type":"error","error":{"type":"usage_limit_reached"}}`, http.StatusTooManyRequests},
		{"explicit status wins", `{"type":"error","status":401,"error":{"code":"usage_limit_reached"}}`, http.StatusUnauthorized},
		{"unrelated failure", `{"type":"response.failed","response":{"error":{"code":"server_error"}}}`, http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := openAIStreamFailureStatus(nil, []byte(tc.frame), ""); got != tc.want {
				t.Fatalf("openAIStreamFailureStatus() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestClassifyOpenAIOAuth429UsageLimit(t *testing.T) {
	exhausted := http.Header{}
	exhausted.Set("x-codex-primary-used-percent", "100")
	exhausted.Set("x-codex-primary-reset-after-seconds", "604800")
	exhausted.Set("x-codex-primary-window-minutes", "10080")

	for _, tc := range []struct {
		name      string
		headers   http.Header
		body      string
		want      openAIOAuth429Disposition
		wantReset bool
	}{
		{name: "failed event code", body: `{"type":"response.failed","response":{"error":{"code":"usage_limit_reached"}}}`, want: openAIOAuth429UsageLimit},
		{name: "bare error type", body: `{"type":"error","error":{"type":"usage_limit_reached","code":"rate_limit_exceeded"}}`, want: openAIOAuth429UsageLimit},
		{name: "reset time keeps precedence", body: `{"error":{"type":"usage_limit_reached","resets_in_seconds":3600}}`, want: openAIOAuth429QuotaReset, wantReset: true},
		{name: "exhausted window keeps precedence", headers: exhausted, body: `{"error":{"type":"usage_limit_reached"}}`, want: openAIOAuth429Quota7d, wantReset: true},
		{name: "ordinary rate limit", body: `{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded"}}`, want: openAIOAuth429Transient},
		{name: "message text is ignored", body: `{"error":{"type":"rate_limit_error","message":"usage_limit_reached"}}`, want: openAIOAuth429Transient},
		{name: "non-json body", body: `usage_limit_reached`, want: openAIOAuth429Transient},
		{name: "empty body", want: openAIOAuth429Transient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, resetAt := classifyOpenAIOAuth429(tc.headers, []byte(tc.body))
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.wantReset, resetAt != nil)
		})
	}
}

func TestOpenAIStreamUsageLimitAccountState(t *testing.T) {
	const fallbackCooldown = 12 * time.Second
	payload := []byte(`{"type":"response.failed","response":{"error":{"code":"usage_limit_reached","message":"The usage limit has been reached"}}}`)
	parentID := int64(930)

	for _, tc := range []struct {
		name             string
		account          *Account
		model            string
		fallbackDisabled bool
		wantAccountLimit int
		wantModelLimit   int
		wantBlocked      bool
	}{
		{name: "oauth", account: &Account{ID: 931, Type: AccountTypeOAuth}, model: "gpt-5.4", wantAccountLimit: 1, wantBlocked: true},
		{name: "setup token", account: &Account{ID: 932, Type: AccountTypeSetupToken}, model: "gpt-5.4", wantAccountLimit: 1, wantBlocked: true},
		{name: "api key", account: &Account{ID: 933, Type: AccountTypeAPIKey}, model: "gpt-5.4", wantAccountLimit: 1, wantBlocked: true},
		{name: "fallback cooldown disabled", account: &Account{ID: 934, Type: AccountTypeOAuth}, model: "gpt-5.4", fallbackDisabled: true},
		{name: "spark stays model scoped", account: &Account{ID: 935, Type: AccountTypeOAuth}, model: "gpt-5.3-codex-spark", wantModelLimit: 1},
		{name: "spark shadow", account: &Account{ID: 936, Type: AccountTypeOAuth, ParentAccountID: &parentID, QuotaDimension: QuotaDimensionSpark}, model: "gpt-5.4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.account.Platform = PlatformOpenAI
			repo := &oauth429RateLimitRepo{}
			settings := newMockSettingRepo()
			settings.data[SettingKeyRateLimit429CooldownSettings] = `{"enabled":true,"cooldown_seconds":12}`
			if tc.fallbackDisabled {
				settings.data[SettingKeyRateLimit429CooldownSettings] = `{"enabled":false,"cooldown_seconds":12}`
			}
			rateLimits := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
			rateLimits.SetSettingService(NewSettingService(settings, &config.Config{}))
			svc := &OpenAIGatewayService{rateLimitService: rateLimits}
			rateLimits.SetAccountRuntimeBlocker(svc)

			start := time.Now()
			err := svc.newOpenAIStreamFailoverErrorWithModel(nil, tc.account, false, "", payload, "The usage limit has been reached", tc.model, http.Header{})

			require.Equal(t, http.StatusTooManyRequests, err.StatusCode)
			require.False(t, err.RetryableOnSameAccount)
			require.True(t, err.SameAccountRetryDeadline.IsZero())
			require.False(t, svc.ShouldStopOpenAIOAuth429Failover(tc.account, err, openAIOAuth429MaxAccountAttempts, &OpenAIOAuth429FailoverState{}))
			require.Equal(t, tc.wantAccountLimit, repo.setRateLimitedCalls)
			require.Equal(t, tc.wantModelLimit, repo.setModelRateLimitCalls)
			require.Equal(t, tc.wantBlocked, svc.isOpenAIAccountRuntimeBlocked(tc.account))
			if tc.wantAccountLimit > 0 {
				require.WithinDuration(t, start.Add(fallbackCooldown), repo.lastRateLimitedUntil, 2*time.Second)
			}
			if tc.wantModelLimit > 0 {
				require.WithinDuration(t, start.Add(fallbackCooldown), repo.lastModelRateLimitedUntil, 2*time.Second)
			}
		})
	}
}

// usageLimitStateRepo 按真实仓储的写入语义保存冷却状态：SetRateLimited / SetModelRateLimit
// 无条件覆盖，SetRateLimitedIfLater 只延长。
type usageLimitStateRepo struct {
	mockAccountRepoForGemini
	account       *Account
	setErrorCalls int
}

func (r *usageLimitStateRepo) GetByID(context.Context, int64) (*Account, error) {
	return r.account, nil
}

func (r *usageLimitStateRepo) SetError(context.Context, int64, string) error {
	r.setErrorCalls++
	return nil
}

func (r *usageLimitStateRepo) SetRateLimited(_ context.Context, _ int64, resetAt time.Time) error {
	r.account.RateLimitResetAt = &resetAt
	return nil
}

func (r *usageLimitStateRepo) SetRateLimitedIfLater(ctx context.Context, id int64, resetAt time.Time) error {
	if current := r.account.RateLimitResetAt; current != nil && !current.Before(resetAt) {
		return nil
	}
	return r.SetRateLimited(ctx, id, resetAt)
}

func (r *usageLimitStateRepo) SetModelRateLimit(_ context.Context, _ int64, scope string, resetAt time.Time, _ ...string) error {
	r.account.Extra = map[string]any{"model_rate_limits": map[string]any{
		scope: map[string]any{"rate_limit_reset_at": resetAt.UTC().Format(time.RFC3339)},
	}}
	return nil
}

// 并发请求可能先写入了明确的长冷却；随后到达的无重置时间 usage_limit_reached 只有
// 兜底短冷却，不得把账号提前放回调度。
func TestOpenAIUsageLimitFallbackKeepsLongerCooldown(t *testing.T) {
	const spark = "gpt-5.3-codex-spark"
	streamPayload := []byte(`{"type":"response.failed","response":{"error":{"code":"usage_limit_reached"}}}`)
	httpPayload := []byte(`{"error":{"type":"usage_limit_reached"}}`)

	for _, tc := range []struct {
		name  string
		model string
		send  func(*OpenAIGatewayService, *Account, string)
	}{
		{"stream", "gpt-5.4", func(s *OpenAIGatewayService, a *Account, model string) {
			s.handleOpenAIStreamTerminalAccountSideEffects(nil, a, streamPayload, "", http.Header{}, model)
		}},
		{"http", "gpt-5.4", func(s *OpenAIGatewayService, a *Account, model string) {
			s.handleOpenAIAccountUpstreamError(context.Background(), a, http.StatusTooManyRequests, http.Header{}, httpPayload, model)
		}},
		{"spark stream", spark, func(s *OpenAIGatewayService, a *Account, model string) {
			s.handleOpenAIStreamTerminalAccountSideEffects(nil, a, streamPayload, "", http.Header{}, model)
		}},
	} {
		for _, existing := range []struct {
			name   string
			offset time.Duration
			want   time.Duration
		}{
			{"active cooldown is kept", 7 * 24 * time.Hour, 7 * 24 * time.Hour},
			{"expired cooldown is replaced", -time.Hour, defaultRateLimit429CooldownSeconds * time.Second},
		} {
			t.Run(tc.name+"/"+existing.name, func(t *testing.T) {
				start := time.Now()
				repo := &usageLimitStateRepo{account: &Account{ID: 940, Platform: PlatformOpenAI, Type: AccountTypeOAuth}}
				previous := start.Add(existing.offset)
				if tc.model == spark {
					require.NoError(t, repo.SetModelRateLimit(context.Background(), 940, spark, previous))
				} else {
					repo.account.RateLimitResetAt = &previous
				}
				rateLimits := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
				svc := &OpenAIGatewayService{rateLimitService: rateLimits}
				rateLimits.SetAccountRuntimeBlocker(svc)

				// 请求持有的是选号时的旧快照，看不到并发写入的冷却。
				tc.send(svc, &Account{ID: 940, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, tc.model)

				got := repo.account.RateLimitResetAt
				if tc.model == spark {
					got = repo.account.modelRateLimitResetAt(spark)
				}
				require.NotNil(t, got)
				require.WithinDuration(t, start.Add(existing.want), *got, 3*time.Second)
			})
		}
	}
}

// 429 走限流冷却，不触发自定义错误码的停用；未列入 429 时账号状态保持不变。
func TestOpenAIStreamUsageLimitCustomErrorCodes(t *testing.T) {
	payload := []byte(`{"type":"response.failed","response":{"error":{"code":"usage_limit_reached"}}}`)
	for _, tc := range []struct {
		name        string
		code        float64
		wantLimited bool
	}{
		{"429 listed", 429, true},
		{"429 not listed", 500, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{ID: 941, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{
				"custom_error_codes_enabled": true, "custom_error_codes": []any{tc.code},
			}}
			repo := &usageLimitStateRepo{account: account}
			svc := &OpenAIGatewayService{rateLimitService: NewRateLimitService(repo, nil, &config.Config{}, nil, nil)}

			_, disabled := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, account, payload, "", http.Header{}, "gpt-5.4")

			require.False(t, disabled)
			require.Zero(t, repo.setErrorCalls)
			require.Equal(t, tc.wantLimited, account.RateLimitResetAt != nil)
		})
	}
}
