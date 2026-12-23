//go:build unit

package service

import (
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
			if got := openAIStreamFailureStatus([]byte(tc.frame), ""); got != tc.want {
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
