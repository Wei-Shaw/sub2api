//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestClaudeFiveHourUpstreamClassification(t *testing.T) {
	for _, tc := range []struct {
		name        string
		accountType string
		platform    string
		status      int
		headers     map[string]string
		want        GatewayFailureReason
	}{
		{"confirmed rejection", AccountTypeOAuth, PlatformAnthropic, 429, map[string]string{"5h-status": "rejected"}, GatewayFailureReasonClaudeFiveHourLimit},
		{"rejected five-hour claim", AccountTypeSetupToken, PlatformAnthropic, 429, map[string]string{"representative-claim": "five_hour", "status": "rejected"}, GatewayFailureReasonClaudeFiveHourLimit},
		{"allowed five-hour claim", AccountTypeOAuth, PlatformAnthropic, 429, map[string]string{"representative-claim": "five_hour", "status": "allowed"}, ""},
		{"explicitly allowed window overrides rounded utilization", AccountTypeOAuth, PlatformAnthropic, 429, map[string]string{"5h-status": "allowed_warning", "5h-utilization": "1.0"}, ""},
		{"aggregate limit only", AccountTypeOAuth, PlatformAnthropic, 429, map[string]string{"reset": "2000000000"}, ""},
		{"weekly also exhausted", AccountTypeOAuth, PlatformAnthropic, 429, map[string]string{"5h-status": "rejected", "7d-status": "rejected"}, ""},
		{"weekly claim", AccountTypeOAuth, PlatformAnthropic, 429, map[string]string{"5h-utilization": "1.0", "representative-claim": "seven_day_overage_included"}, ""},
		{"API key", AccountTypeAPIKey, PlatformAnthropic, 429, map[string]string{"5h-status": "rejected"}, ""},
		{"different provider", AccountTypeOAuth, PlatformGemini, 429, map[string]string{"5h-status": "rejected"}, ""},
		{"different HTTP status", AccountTypeOAuth, PlatformAnthropic, 503, map[string]string{"5h-status": "rejected"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := make(http.Header)
			for key, value := range tc.headers {
				headers.Set("anthropic-ratelimit-unified-"+key, value)
			}
			acc := &Account{Type: tc.accountType, Platform: tc.platform}
			require.Equal(t, tc.want, claudeSubscriptionFailureReason(acc, tc.status, headers))
		})
	}
}

func TestClaudeFiveHourSelectionAfterCooldown(t *testing.T) {
	const model = "claude-opus-5"
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	limited := Account{
		ID: 1, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
		RateLimitResetAt: &reset, Extra: map[string]any{claudeFiveHourLimitResetKey: reset.Unix()},
	}
	apiAccount := Account{ID: 2, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}
	unknown := limited
	unknown.Extra = nil
	replaced := limited
	replacedReset := reset.Add(500 * time.Millisecond)
	replaced.RateLimitResetAt = &replacedReset
	unrelatedAPIAccount := apiAccount
	unrelatedAPIAccount.Credentials = map[string]any{"model_mapping": map[string]any{"another-model": "another-model"}}
	expiredReset := time.Now().Add(-time.Hour).Truncate(time.Second)
	expired := limited
	expired.RateLimitResetAt = &expiredReset
	expired.Extra = map[string]any{claudeFiveHourLimitResetKey: expiredReset.Unix()}
	expiredAccount := limited
	expiredAccount.AutoPauseOnExpired, expiredAccount.ExpiresAt = true, &expiredReset
	for _, tc := range []struct {
		name     string
		accounts []Account
		want     bool
	}{
		{"all eligible accounts reached five-hour limit", []Account{limited}, true},
		{"API alternative is not five-hour limited", []Account{limited, apiAccount}, false},
		{"API account cannot serve this model", []Account{limited, unrelatedAPIAccount}, true},
		{"generic account cooldown", []Account{unknown}, false},
		{"cooldown replaced with a different reset", []Account{replaced}, false},
		{"elapsed five-hour limit", []Account{expired}, false},
		{"expired subscription account", []Account{expiredAccount}, false},
		{"no accounts", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &GatewayService{accountRepo: &mockAccountRepoForPlatform{accounts: tc.accounts}}
			err := svc.explainClaudeSelectionFailure(context.Background(), ErrNoAvailableAccounts, nil, PlatformAnthropic, model, true, nil)
			require.ErrorIs(t, err, ErrNoAvailableAccounts)
			if tc.want {
				require.ErrorIs(t, err, ErrClaudeFiveHourLimit)
				_, err = svc.SelectAccountWithLoadAwareness(context.Background(), nil, "", model, nil, "", 0)
				require.ErrorIs(t, err, ErrClaudeFiveHourLimit)
				_, err = svc.SelectAccountWithLoadAwareness(context.Background(), nil, "", model, map[int64]struct{}{limited.ID: {}}, "", 0)
				require.ErrorIs(t, err, ErrNoAvailableAccounts)
				require.NotErrorIs(t, err, ErrClaudeFiveHourLimit)
			} else {
				require.NotErrorIs(t, err, ErrClaudeFiveHourLimit)
			}
		})
	}

	t.Run("scheduler still selects an eligible API alternative", func(t *testing.T) {
		svc := &GatewayService{accountRepo: &mockAccountRepoForPlatform{accounts: []Account{limited, apiAccount}}}
		selection, err := svc.SelectAccountWithLoadAwareness(context.Background(), nil, "", model, nil, "", 0)
		require.NoError(t, err)
		require.Equal(t, apiAccount.ID, selection.Account.ID)
	})
}

func TestClaudeFiveHourForwardThenSchedule(t *testing.T) {
	const model = "claude-3-5-sonnet-latest"
	body := []byte(`{"model":"claude-3-5-sonnet-latest","stream":true,"messages":[{"role":"user","content":"hello"}]}`)
	parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
	require.NoError(t, err)

	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	headers := make(http.Header)
	headers.Set("anthropic-ratelimit-unified-5h-status", "rejected")
	headers.Set("anthropic-ratelimit-unified-5h-reset", strconv.FormatInt(reset.Unix(), 10))
	upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     headers,
		Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"rate_limit_error","message":"Rate limit exceeded"}}`)),
	}}
	repo := &anthropicWindowLimitRepo{}
	svc := newForwardPartialUsageServiceForTest(upstream)
	svc.rateLimitService = NewRateLimitService(repo, nil, svc.cfg, nil, nil)
	account := newAnthropicOAuthAccountForPartialUsageTest()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	result, err := svc.Forward(c.Request.Context(), c, account, parsed)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Nil(t, result)
	require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
	require.Equal(t, GatewayFailureReasonClaudeFiveHourLimit, failoverErr.Reason)
	require.Equal(t, reset, repo.lastRateLimitReset)
	require.Empty(t, recorder.Body.String(), "leave the response open for another eligible account")

	// Subsequent requests skip this account because its cooldown is persisted.
	account.RateLimitResetAt, account.Extra = &repo.lastRateLimitReset, repo.lastExtraUpdates
	svc.accountRepo = &mockAccountRepoForPlatform{accounts: []Account{*account}}
	svc.cfg.Gateway.Scheduling.LoadBatchEnabled = true
	svc.concurrencyService = NewConcurrencyService(&mockConcurrencyCache{})
	_, err = svc.SelectAccountWithLoadAwareness(context.Background(), nil, "", model, nil, "", 0)
	require.ErrorIs(t, err, ErrClaudeFiveHourLimit)
}
